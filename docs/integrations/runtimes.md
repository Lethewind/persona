# Integrating Agent runtimes

Agents in Persona come from two kinds of places, integrated differently:

| | Host | Runtime |
| --- | --- | --- |
| What it is | Where the terminal lives: herdr, Herdr App, Orca, Tern (`docs/integrations/engines.md`) | An Agent runtime that manages its own sessions and has no terminal: DSH (`docs/integrations/dsh.md`), later the pi extension, platforms built on DSH… |
| Where sessions come from | node reads panes, recognizes sessions by process, reads Claude / Codex transcripts | The runtime reports its sessions and provides their content |
| Interactions (questions / plans / permissions) | Claude Code hooks | The runtime asks itself (`interaction.create`) |
| Where the code lives | One host implementation in Persona (`internal/host`, `node/host*.go`) | **No code added to Persona**: the runtime implements the same protocol with the SDK |
| Per machine | Exactly one engine | Any number, alongside the engine |
| How the App knows what it can do | The host's capabilities (terminal, keys…) | Sessions carry `source_kind: "runtime"` and `capabilities` (the same fields as Codex app-server sessions), computed from the `caps` the runtime declares |

Paseo is a bit of both: it has no terminal and connects over the runtime protocol, yet it's an engine a machine can choose (`docs/integrations/paseo.md`).

This doc specifies the second kind: how a new runtime plugs in, what it must implement, and how it's accepted. The wire protocol is in `docs/protocol/protocol.md` ("Runtime ↔ node");
node's implementation is `server/internal/node/runtimes.go`.

## How multiple machines are aggregated

A runtime only connects to the **local** personad node (`~/.persona/runtime.sock`). Aggregating machines isn't the runtime's job; it's Persona's existing structure:

```
 phone / watch / web / Mac ── hub (one, always on) ── node (one per machine, over ssh or tailcat)
                                                 ├─ engine: Claude, Codex in herdr / Herdr App / Orca
                                                 └─ runtime.sock ◄── DSH, other runtimes (on this machine)
```

So "DSH on ten machines" = ten machines each with a node, each DSH plugin connected to its own node, and the hub merges them into one list (grouped by machine → space).
The runtime doesn't need to know where the hub is, open ports or authenticate (a 0600 socket for the same system user); networking (NAT, hole punching) is all handled on the node ↔ hub leg.

A runtime that can't reach the local socket (it's a long-running service: another system user, in a container, on another machine) connects the other way round and is called a **daemon** (`docs/integrations/daemons.md`):
it opens a WebSocket endpoint and node connects to it per `~/.persona/daemons.json`, with a token. Once connected it speaks the same protocol, and the SDK driver doesn't change a line
(`createRuntime(driver, {listen: {port, token}})`). The name comes from config and session ids are namespaced.
The daemon's config can enroll it in [A2A](a2a.md) for its own sessions.

For [A2A](a2a.md) tools, use `rt.tools({sessionId})` and
`rt.callTool({name, args, session_id: sessionId})` with the executing Agent's
session ID. The node checks runtime ownership before a call. A local runtime
that configures a provider's stdio MCP server can request a ticket with
`rt.a2aMcpToken(sessionId)`. Pass it as `PERSONA_A2A_TOKEN`, alongside
`PERSONA_SESSION_ID`, to a private `personad mcp` process. The ticket grants
that provider A2A tools for its own session and should stay in its MCP environment.

A runtime that runs each session in a process of its own, and does not isolate a
visitor's, asks `await rt.visitorRun(sessionId)` each time before it starts such a
process, and puts the answer in front of the program and its arguments. It waits
until the node has answered `hello`, and rejects when the node cannot say: do not
start the program then. The answer is always a list: empty for a session that is not a visitor's, and on systems other
than Linux. There it is `personad visitor-run <session> --`: whatever leaves the
program stays that session's for as long as it runs
(`server/internal/node/nodekit/visitor_left.go`).
Exit code, signals, input and output are the program's own. Hermes and Kiro do this.

A runtime that releases idle sessions and can safely wake them with an
ordinary send may set `capabilities.a2a_wake_on_send` on those rows. The
node passes `a2a_wake_on_send: true` to `send` when delivering a task update
through that path. Decline if the session was manually stopped or archived.

## What to implement

With the JavaScript SDK (`integrations/runtime-sdk`, Node 22+, no dependencies) or the standalone Go client (`integrations/runtime-sdk-go`, Go 1.24+, standard library only) you only write a driver. Two methods are required:

| Driver method | Returns |
| --- | --- |
| `listSessions()` | Session rows: `session_id`, `title`, `cwd`, `status` (`working` / `blocked` / `done` / `idle` / `offline`), `updated_at`, `rev` (changes whenever content changes; the App fetches new content based on it), `last_text`, `space_id` / `space_name` (sessions in the same space are grouped together in the App; a runtime without workspaces of its own gives the session's directory, and the node puts the session in that folder's space on the computer, the terminal workspace rooted there when there is one: `docs/protocol/agent-states.md` ("One folder, one space (#13533)")), `model`; optionally `permission_mode` / `effort` (the current mode), `queued` (the messages that wait in the session, in the order it takes them, `""` for one of pictures alone), `transcript` (this session's chat is a local Claude transcript: the content belongs to node, see "Runtimes that run Claude Code" below) and beside it `earlier_transcripts` (the Claude sessions that chat ran in before, newest first, same section), `codex_thread` (this session's chat is a local Codex thread, see "Runtimes that run Codex" below), `agy_conversation` (this session's chat is a local Antigravity CLI conversation, see "Runtimes that run Antigravity" below), `is_subagent` / `parent_session_id` (another of the runtime's sessions started this one, see "Sub-Agents and background tasks" below), `started_at` (when the session began: a child's card counts its running time from it) and `started_by_persona` (the hub started this session through the runtime or had it take the session over: the manager finds a start whose answer it lost among these, so say it after a restart too; a daemon's is dropped, #8130). A session `start` answered before it really began (see below) is listed with `starting: true` until it has, and once it failed as `offline` with `start_error` (why) for a while, as the node lists its own starts (`docs/protocol/protocol.md` ("New session")) |
| `items(params)` | One page of items (same params and result as `session.items`: from the end backwards by `turns` / `limit`, `before_seq` to page back, `after_seq` to catch up, `from_seq` + `through_seq` for a range), with `history` and `to_seq` |

A row's `last_text` is the agent's reply preview. When botmux delivers a reply to its topic, the agent can finish with a line containing only `BOTMUX_NOTHING_TO_SEND`. The node removes standalone marker lines from reported previews. A marker-only update retains the previous words for that session or subagent when available. Runtime drivers that shorten previews should remove marker lines before joining lines or clipping text. The full message remains available in `session.items`.

Optional (for each one present, the SDK declares the capability in `runtime.hello`; for those missing, node answers "not supported" for you and the App displays as usual):

| Driver method | Capability |
| --- | --- |
| `cursor(sessionId)` | The current `to_seq`, or `{to_seq, history}` (with history, a rewrite with the same item count can still be detected; if omitted, the `to_seq` and `history` of a `turns: 1` page are used) |
| `image(params)` / `item(params)` | Raw image data / the full text of a truncated item |
| `send({session_id, text, images, client_msg_id, steer?})` | Sending a message from the phone. **Dedup by `client_msg_id`**: the App resends on reconnect. Resolve to `{queued: true}` when the message only waits behind the running turn, so that nobody takes it for read (#8097). It may also give `timing`: the milliseconds after it had the call that it began the send's turn, checked the sign-in, had its worker to itself, had the agent's process running, had the conversation loaded and wrote the prompt (`turn`, `credentials`, `worker`, `process`, `session`, `sent`, each only when reached), and `ready` when it answered; the SDK passes on the numbers only, and the node places them on its span of the send (`runtime_*` phases, protocol.md "Spans a node relays"; #36136). With `caps.steer` (or on `agy`), the node forwards `steer: true` for mid-turn interjections such as `agent_send` (#24726) |
| `input({session_id, task, wait_id, line})` | `caps.input` on the local runtime socket. Deliver one owner-supplied line to the waiting command. See "Commands waiting for input" below. |
| `editQueue({session_id, keep, expected_queue?})` | `caps.queue_edit`: keep the given queue indexes in that order. Return the original `{queue, images?}`; each `images` entry is the message's image array or `null`. `expected_queue` is the queue as the app shows it, given whenever the app names it. Refuse an empty queue with `nothing_queued`, and invalid indexes, or a queue that has changed since, with `queue_changed`. A row may take `queue_edit` and `queue_send_now` away from its own session in its `capabilities` (`false`: an Orca without the methods, #41192). |
| `sendNow({session_id})` | `caps.queue_send_now`: start delivering the waiting messages without waiting for the active turn to finish naturally. Refuse an empty queue with `nothing_queued`. The SDK answers `{sent: true}` on success. |
| `interrupt({session_id})` | Stop the running turn. Resolve to `{settled: true}` once the turn has actually ended, and throw when it could not be stopped; resolving to nothing means "asked to stop, not confirmed" (#8097). A turn waiting on the user (a dialog, a card) must end too |
| `rename` / `close` / `start({cwd, prompt, client_msg_id, defer_mcp?})` | Interrupt, rename, close, create from the phone (with `start` and a configured `launcher`, the new-session form gains a launcher field). If present, `client_msg_id` identifies the first message, just as in `send`. Antigravity can also receive `images` on start, with or without text. The apps offer Rename and Close on its rows from `capabilities.rename` / `capabilities.close`, which carry `caps.rename` (not on a sub-Agent's row) and `caps.close` (#6294) |
| `hasLocalClient(sessionId)` | Whether this runtime's own UI is open for that session (decides who gets permission requests first, see below) |
| `unlistedTranscripts()` | The Claude session ids of sessions of its own that `listSessions()` no longer lists (archived in the runtime), or nothing while it cannot say yet; no capability is declared. See "Runtimes that run Claude Code" below |
| `modes({session_id, permission_mode, effort, model})` | Switching permission mode / reasoning effort from the phone (`caps.modes`; optional model changes require `createRuntime` option `modelSwitch: true`, advertised as `caps.model`; values are Persona's: `default` / `acceptEdits` / `plan` / `auto` / `bypassPermissions`, `low` … `max`). The apps show the mode chips on its rows whose agent is `claude` or the runtime's own, never Paseo's catch-all `paseo` (`capabilities.modes`, `docs/protocol/protocol.md` "Codex sources and capabilities"). A row may take modes and model away from its own session in its `capabilities` (`modes: false`, `model: false`: Paseo's archived agents, #8133), and a row whose agent is not `claude` may list the levels `effort` takes for it (`efforts`, weakest first), which the apps offer alone on it, and the permission modes it takes (`capabilities.permission_modes`, #8261: `default`, its own approval, and `bypassPermissions` where it has an Allow all), between which the apps offer a two-state switch, "Launcher default" and Allow all; node drops both where the runtime declared no `caps.modes` or the row took modes away, and `permission_modes` where the Claude Code chips stand (except Antigravity, Cursor, and Orca chats whose permission mode changes are restricted to Orca itself, #41220). Besides the `permission_mode` it settled on, `modes` may answer a model change it keeps for after a running turn: `queued`, `cancelled` or `applied` (only `true`, passed on as they are). Such a runtime lists the waiting change on the row as `pending_model` and marks the row `capabilities.model_queue` (Antigravity, #38181; `docs/protocol/protocol.md` "Queuing a model change") |
| `rewind({session_id, prompt, occurrence, prompts_after, restore})` | Rewinding a conversation to before one of the user's messages (`caps.rewind`): find the message by its text, its occurrence counting from the end and how many of the user's came after it, and refuse (`rewind_mismatch`) rather than cut elsewhere. Its rows may narrow it per session in their own `capabilities` (`rewind: false`), and only a row's `rewind_code: true` lets `restore: "code_and_conversation"` through (`docs/protocol/protocol.md` "Codex sources and capabilities") |
| `fork({session_id, at_item_id})` | Branch an Agent or Assistant conversation (`caps.fork`) through the selected reply's turn, or copy all history when `at_item_id` is empty. Return `{session_id}` and publish the branch; an optional `session` row lists it before the next push. Refuse active turns (`fork_turn_running`) or stale replies (`fork_mismatch`). |
| `models({launcher, refresh})` / `check({launcher, cwd, prompt})` | The launcher's models as the runtime has them now (`caps.models`, the pickers' refresh) / Settings › Models "Test" run through the runtime with its own login (`caps.check`): one real prompt in the node's empty check directory, answered as `{ok, model, answer, error}` |
| `seen({session_id, runtime_read_turn?})` | The user saw the session in Persona (`caps.seen`, #6299). The manager tells the node in the background for a `done` result. A runtime can supply an opaque `runtime_read_turn` on that row to have it echoed on the receipt (#41291). Check that it still identifies the same result before applying the read. A `runtime_marked_unread` on such a row means the user explicitly marked this turn unread again, and a `runtime_read_at` how far they have read the session in the runtime's own app (#41190). Older peers omit these fields. |
| `archive({session_id})` / `unarchive({session_id})` | The runtime's own reversible archive (`caps.archive`, declared only when both exist): when the user archives a session in Persona, it is archived in the runtime too, and restored with it. Archive an idle session without stopping or closing anything (Persona refuses busy sessions first) and keep it restorable; both must be idempotent (already archived / restored is success). A runtime whose archive also stops the session, or that has no way back, leaves them out: the archive is then Persona's alone (`docs/protocol/protocol.md`, "Agent session archives") |
| `createWorkspace({cwd, workspace_id, branch, create_branch, base, name, key})` / `prepareWorkspace({cwd, repo_root})` | Workspaces of its own (`caps.workspaces`, declared only when both exist: the node asks where the worktrees go before each one it has made): a worktree it makes as a workspace of its own / the folder it puts a repository's worktrees in. With them it lists its workspaces through `rt.workspacesChanged(list)`. Only an engine's are used; see "Workspaces" below |
| `renameWorkspace({workspace_id, title})` / `renameWorkspace({space_id, title})`, `archiveWorkspace({workspace_id})` | With `caps.workspaces`: a workspace's title (resolves to `{workspace}`, its row now) or a space's name (resolves to `{space_name}`, the name it shows now) / the workspace archived, a worktree it made removed from the disk (its branch kept). Without them those requests are `unsupported`; see "Workspaces" below |
| `listHistory({since, until, cursor, limit})` | Sessions active in a time window, archived, finished and offline ones too (`caps.history`); returns `{rows, next_cursor, complete}`. See "History" below |
| `watchChanged(id, watching, {transcript})` | The phone starts / stops watching a session (when a new node connects or the runtime stops, all stop): for runtimes that only follow a session while someone is watching (Paseo subscribes to the timeline per session). A watch is the one sign that someone has the chat open: every App watches a chat it opens, the manager watches only the turn of a message a channel delivered there, and background reads never watch. A runtime whose engine would start a stopped agent just to read it (Paseo loads an agent it let go, relaunching its provider, #8132) reads such a session only while it is watched, and answers other reads from what it already has or refuses them with `RpcError(…, 'not_loaded')` (`items`, `item`) |

The SDK caches send results in memory. A driver that owns pending input can opt into
`createQueueJournal` in `integrations/runtime-sdk/lib/queue-journal.js` (#17774). Restore before listing the queue,
save changes before acknowledging them and mark dispatch immediately before the native write. The driver supplies
private atomic storage, decides which settings can be reused and confirms delivery from native evidence.
Antigravity uses this helper. Drivers that hand off to a native queue keep that queue as the sole owner.

In `createRuntime`'s options, a runtime that runs several Agents can also pass `launchers: [{name, model, agent, models, auto_accept}]`: besides `launcher`, the new-session form then has these entries, one per provider,
each with the Agent and models it starts; when they change later, call `rt.launchersChanged(list)`. `auto_accept: true` marks an entry whose Agents ask for approval
unless a switch is on, which its `start` turns on for `permission_mode: "bypassPermissions"` (Paseo's Auto Accept): the manager starts its own Agents there in
`bypassPermissions`, as it starts Claude Code's (#8141). An entry may say what the apps call it (`display_name`, Paseo's label for the provider) and, when its
agent is not Claude Code, the permission modes a start on it takes (`permission_modes`, #8261): New Agent then offers those ("Launcher default", sent as no
mode, and Allow all with two of them) and only the efforts its model lists, rather than Claude Code's five modes or none. `resume: true`: `start` accepts `{resume: <Claude session id>}` to take over a Claude session it doesn't have
and keep that id (`caps.resume`, for runtimes acting as the engine to continue "Not running" sessions). `start` also receives the form's choices (`launcher`, `model`, `permission_mode`, `effort`,
`workspace_id`) and the id the hub named for the new session (`session_id`, #8130): give the session that id when it is valid and no
session of the runtime's has it, so that a start whose answer the hub never got is found by it; otherwise pick one's own. See
`docs/protocol/protocol.md` ("Runtime ↔ node"). A `start` that takes longer than the node waits (30 s) may answer with the row the session
will have, `starting: true`, and finish in the background: keep listing that row until the session runs, and should it fail, list it
as `offline` with `start_error` for a while rather than letting it vanish; a message sent to it meanwhile waits for it (resolve to
`{queued: true}` when it goes later than the call's wait), and is refused once the start failed (Paseo, `docs/integrations/paseo.md`).
An Antigravity supervised-task start may carry `defer_mcp: true`. A Companion that supports it creates the real ACP session and applies its model and mode, but returns its row with `starting: true` before attaching MCP or sending the first prompt. After the hub has linked the session's task role and supervision relationship, it activates that row with the ordinary first `session.send` (the same `client_msg_id`): the send resumes the ACP session with its Persona MCP servers, then prompts it. Closing the row before that send discards the unused session. An older Companion ignores the unknown field and completes the start normally, so the hub sends the first message separately only when the answer actually has `starting: true`; an immediate answer is never given a duplicate prompt.
The node does not take a session it saw listed only as starting or as failed for one of the runtime's once it leaves the list: a
Claude session whose takeover failed is the machine's again, sent to as a session not running. `readonly: true` (`caps.readonly`): a `start` with `permission_mode: "plan"` (an ordinary
plan-mode start, or a read-only task on a non-Claude runtime, #3238) runs in a read-only mode before its first prompt, or throws `readonly_unsupported` — never falling back to a writable
provider, and a takeover that cannot set the mode refuses too. Without it the node refuses plan starts for the runtime itself. Claude task dispatches use `bypassPermissions` and do not require this capability.
A launcher entry may carry `prompt_optional: true`: a Codex one the runtime starts with no first message too, so the apps do not ask for one.
`sameKind: true` (`caps.same_kind`, #8140, Paseo): its starts run only its own launchers. A `start` naming a launcher it does not have carries
`agent_type`, the kind of agent that launcher starts (`claude`, `codex`…): the runtime starts one of its own launchers of that kind, or throws
`launcher_kind_missing`, never another kind of agent nor a default of its own. Whatever the start asked for that it does not run with (that
launcher, a model its stand-in does not offer, an effort the model does not offer, lowered to the nearest it does) its answer says as
`instead: {launcher?, model?, effort?}`, the row saying what it runs with; the node passes it on, and the hub and the manager tell the user.
Where such a runtime is the machine's engine, its launchers are then all the new-session form lists for a start there (`launchers.list` with
that host), and a name it shares with a launcher of the login shell or of Persona is its own there (`docs/integrations/paseo.md` "A launcher
Paseo does not have"). Without it, a launcher it does not have reaches it as `shell_launcher` (it picks its own of that name, or its default).

Call the SDK when things happen:

| Call | When |
| --- | --- |
| (no call needed) | The list only needs recent sessions: node still recognizes older unlisted sessions as yours (ones listed before are remembered; ones never listed get one `items` query), and calls are still routed to you, so `send` / `items` must handle sessions not in the list |
| `rt.sessionsChanged()` | Sessions added or removed, a turn started / ended, a rename |
| `rt.append(id, {items, fromSeq, toSeq, history, update})` | New content was persisted (when no one is watching, the SDK just has the list refresh `rev`). `items` can be empty: content not shown in the chat must still advance seq. Set `update: true` to replace existing items by id without advancing seq; a batch keeps the flag if any append sets it. This flag stays inside the runtime-to-node protocol: App `items` events omit it because clients already merge by id and reserve `update` for the hub-update object |
| `rt.stream(id, text)` / `rt.streamEnd(id)` | The full text being generated / that segment ended (the SDK throttles to at most once every 120 ms) |
| `rt.workspacesChanged(list)` | Its workspaces changed (one made, renamed or archived, a branch moved): the whole list, which the SDK also tells every node it connects to later. Only with `createWorkspace` and `prepareWorkspace` ("Workspaces" below) |
| `rt.poolsChanged(list)` | A bounded pool of workers changed its limit or occupancy: the whole list `[{name, limit, busy, waiting}]`, which the SDK says again to every node it connects to and sends only to a node offering `runtime_pools`. The hub then waits before starting a task on the runtime's launchers while a pool is full (#23413) |
| `rt.ask(interaction, {signal})` | A person must decide: the card goes to the phone and waits for an answer. Returns a `Resolution`; `{dismiss: true}` = handed back to the computer (tapped on the phone, expired, no hub), for the runtime's own UI. A transport/update interruption that prevented the ask also sets `unavailable: true` and `error_code`; bridges must not present that as the person denying the request. Meanwhile the session shows "Needs you" automatically. A read-only card (`terminal_only: true`, optional `answer_in`, #41220) stays up for up to 24 hours (`runtimeextras.ReadCardWait`), stays with the owner without answer buttons, and is withdrawn once the source app clears the request |
| `rt.phoneFirst(id)` | Whether to ask the phone or the local UI first |
| `rt.tools()` / `rt.callTool({name, args, session_id})` | The hub's tools (the phone's `phone_*`, `mail_*`) for your own Agent: list them and register as your own tools; calls go through node to the hub (`createRuntime`'s `onHub` is called after hello and whenever the hub comes and goes, which is the right time to fetch tools) |
| Throw `RpcError(…, 'handover', {delivered: 'none'})` on send | A disk-only companion process: the session doesn't run here, and the program that can run it has been started; node hands the message to the runtime taking over (`requires: ['handover']`, DSH's `dsh-files`) |

`rt.streamEnd(id)` retires a published live text even after the final viewer leaves. It cancels pending text and
sends the empty boundary to the node while a stream entry exists, so the Hub clears its cached reply before a later
viewer subscribes. Call it whenever the generated segment ends, including while the session is unwatched.

What the SDK handles (no runtime needs to write it again): connect / reconnect / `runtime.hello` (with this process's `instance`: if another process uses the same runtime id, node refuses the connection; the SDK logs one line and retries every 30 seconds, without taking over), list pushes, watch backfill and continuity (marking honestly when `from_seq` / `to_seq` don't line up,
so the phone fills the gap), byte-by-byte streaming, the session turning "Needs you" while asking the phone, asking again with the same id for the same interaction when node restarts or its hub link drops (`interactionId(...)`; it waits up to 2 minutes from when the node or hub went away, however long the card was up before, #8128; a card under an id the runtime gives is resumable on the hub, so the phone keeps the card meanwhile and an answer given then is not lost),
withdrawing retracted interactions from the phone, handing the same `client_msg_id` to the driver only once for ten minutes (retries get the first result; a refusal with `delivered: 'none'` or an ordinary error can be resent at once, while `delivered: 'unknown'` stays cached so a reconnect cannot send it twice), the "who answers first" policy (when node says there's no hub, always the local UI first, `rt.hubConnected`), and reconnecting quickly after a drop (one attempt per second while the socket file exists). After the owner approves Retry and the node proves the original attempt `known_unseen`, `session.send_unseen` supersedes only that completed ambiguous attempt: a pending or acknowledged attempt keeps its outcome. An older SDK refuses the method as `unsupported` rather than risking a second send.

Things shared across runtimes but not part of the protocol are in the SDK too, for runtimes to use directly:

| What | Does what |
| --- | --- |
| `rt.recent(rows, {days, max, pinned})`, `rt.touched(id)` | Picks the sessions to list: running / waiting for an answer (`pinned`) and ones the phone touched (last 50) are always listed; the rest within `days` days fill up to `max`, newest first. A session open on the phone must stay listed |
| `rt.history(rows, {since, until, cursor, limit}, {complete})` (also `historyPage`) | Answers `listHistory` from all the runtime's session rows (or what it read from storage): window, order, paging and cursor. See "History" below |
| `page(items, params, {history, toSeq})` | Paging for `session.items` (from the end by turns / count, backwards, catch-up, by range) |
| `appToolName(name, own)` | Maps tool names to the set the App draws (`bash`→`Bash`, `read`→`Read`…); the runtime adds its own (DSH's `ask_user_question`, pi's `find`); parameter names are converted by each runtime |
| `scriptedModel()` in `testing/model.mjs` | A scriptable fake model for end-to-end tests (DSH's llm-mock-server, switching scripts by phase) |
| `conformance()` in `testing/conformance.mjs` | Generic end-to-end acceptance: text turns (thinking, reply, turn end, paging), approval, denial with a reason, questions, streaming, interrupt, push continuity; a runtime only passes its own tool parameters and then checks what's specific to it |

Not in the SDK (used by only one runtime, or the two read different things): each one's way of reading its session storage, and keeping companion processes alive.

## History

The list carries only recent sessions (`rt.recent`). A caller reading an older period (an extension looking back 90 days) asks for sessions by a time window instead (`docs/protocol/protocol.md`, "Session history"). A runtime that keeps older sessions implements `listHistory({since, until, cursor, limit})` → `{rows, next_cursor, complete}`:

- `since` / `until`: RFC 3339 (the SDK passes `until` as now when the caller left it out). A session is in the window when its time is in `[since, until)`; its time is `active_at`, else `updated_at`, else `started_at`.
- Archived, finished and offline sessions are listed too; archived ones with `archived: true`. Deleted ones never are (the SDK drops rows with `status: "deleted"` or `deleted: true`).
- Rows are `listSessions` rows, plus these optional fields when the runtime knows them: `active_at` (when it was last active, e.g. its last message; give it when archiving moves `updated_at`), `started_at`, `origin` (`user`, or `automation` for a session a scheduled job started) and `user_messages` (how many messages the user wrote in it).
- Newest first, ties by `session_id`; `limit` defaults to 200, at most 500; `next_cursor` is an opaque string, empty on the last page.
- `complete`: whether it can vouch that the window is fully listed (false when its storage was pruned).

`rt.history(rows, params)` does all of that from the rows it is given, so most runtimes write `listHistory: (p) => rt.history(allRows(), p)`. A session listed only here is still read with `items` (node asks the runtimes about a session it does not know); `send` and `watch` may refuse it with `not_found`.

Implementations with history support (#24036 and its follow-up): `pi` / `pi-files` / `pi-web` (`integrations/pi/lib/pi.js`), `dsh-files` (`integrations/dsh/lib/files.js`, which includes the `workspace.json.global.archivedSessionIds` rows with `archived: true` while `listSessions` keeps hiding them), and both Antigravity drivers — `agy` in `integrations/antigravity/lib/runtime.js` and `antigravity-desktop` in `integrations/antigravity/lib/desktop.js`, sharing `integrations/antigravity/lib/history.js`. Each enumerates the full on-disk catalog beyond `rt.recent`'s 7-day / 80-session window, preserves the real disk/step timestamps instead of stamping read time, merges the current in-memory live sessions by id, and answers `complete: false` when the disk enumeration fails so the node/hub can treat the window as incomplete. The assistant-conversation read (`assistant.conversations`) uses the same node history window with `assistant: true` (Claude/Codex assistant scans including Codex `archived_sessions`, plus assistant-classified runtime rows) when `since` is older than the live 7-day window or `include_archived` is set.

The remaining platform gaps are covered by the same #24036 follow-up:

- The node's own built-in `traex` (TRAE CLI state/history SQLite threads, including archived ones) and `omp` (stopped omp session files) sources now answer `sessions.history` through `traexHistory` / `ompHistory` (`server/internal/node/sessions_history.go`, `traex_history.go`, `omp_history.go`), with no 7-day / 80-row bound and explicit `SourceState` entries. The omp source uses an uncapped catalog index; sessions older than the live scan still resolve for `session.items`.
- A stopped omp session now serves its read-only pi-compatible JSONL transcript (`server/internal/node/omp_transcript.go`): entries map to Persona items with line-number seqs, persisted timestamps (stable file-mtime fallback only when a record has none), canonical tool names, and the `after_seq` / `more_after` forward paging contract — instead of the single stopped notice. The notice constant and its hub localization stay for rolling upgrade from older nodes.
- The remaining external companions implement `listHistory` on the shared `rt.history` contract: `cursor-cli` (`integrations/cursor-cli/companion.mjs`, full transcript catalog), `opencode` (the SQLite-backed companion in `integrations/opencode/lib/companion.js` and the in-process plugin host in `lib/opencode.js`, v1/v2 schemas and archived roots), `grok` (`integrations/grok/lib/runtime.js`, full `~/.grok/sessions` catalog with the same ownership filters as the live scan and no 7-day cutoff), `managed-agents` (`integrations/managed-agents/lib/runtime.js`, paginated REST catalog across profiles), `paseo` (`integrations/paseo/lib/bridge.js`, live plus archived agent catalogs), and the main `dsh` plugin runtime (`integrations/dsh/lib/dsh.js`, the controller's full session catalog including archived ids; `dsh-files` is the disk companion).
- Timestamp fidelity fixes for replay: `hermes` (`integrations/hermes/lib/items.js`) and `grok` (`integrations/grok/lib/map.js`) no longer stamp replayed items with the read moment; they use the event's persisted time and a stable session/file fallback. `cursor-cli` (`integrations/cursor-cli/store.mjs`) always emits a valid stable `ts` (record/envelope time, then the transcript file mtime) instead of omitting it for undated records.
- The node's `sessions.list` no longer emits an empty `Agent` for warm Claude headless assistant processes (the agent assignment was gated on the Codex app-server context); history rows also fall back to their source/runtime name when an agent is missing. Pure terminal agents without a transcript reader (for example the Gemini CLI and Amp panes matched as `otherAgent`) still show the terminal-only notice; a stable disk reader for them is a separate follow-up, not part of this change.

### Offline and retired runtimes

A session id is opaque and is unique only within its machine and runtime. Persona stores and relays it as a string: it does not parse a namespace prefix, infer from the id whether the runtime is still installed, or rewrite the id when that runtime disconnects. A history or archive read therefore degrades by source, not by rejecting the ids it cannot resolve:

- A connected node returns the rows and source states it can. A machine or runtime source that is offline, unsupported or failed is reported in `history.sources` and makes `history.complete` false; the request still returns the rows available from the other sources. One unavailable runtime must not discard another runtime's or machine's history.
- History rows are read-only. Listing them does not add them to the live session list, change unread state, notify supervision, or call `send`, `start`, `watch` or `seen`. Opening a row may ask the node for its content; an offline runtime can refuse that read, and the App shows the unavailable or read-only state rather than creating a replacement session or turning the read into a write.
- Archive metadata retained by the hub remains available through exact lookup and the archived-session info route while the node is away. An archive read owned by an unavailable manager is reported as explicit unavailability or as unsupported, and a merged read rejects partial success instead of presenting one manager's rows as the complete archive.

This is a generic compatibility contract, not a special case for one product. When an interactive runtime is retired but its historical records remain useful, keep send and start disabled and expose only the records the caller may read. The records can continue through the existing history and archive contracts or through a separate read-only information integration: a connector, extension or info API authenticated with read-only credentials, offering only read operations and stable opaque source ids, and reporting availability or an empty result explicitly. That integration owns its source-specific mapping; Persona's core keeps the generic machine and session identity and learns neither the retired product's id format nor its storage layout.

## Content

- **seq**: each session has one monotonically increasing sequence number, starting at 1 (0 means "nothing yet"). An item's seq is the number of the record that produced it; one record can yield several items,
  with ids `<seq>#<index>`. DSH's event seq starts at 0, so it maps to seq + 1. **Ids are unique only within a session**: across sessions, and especially across two branches split from the same session,
  the same id is different content. Anything a client caches by id (render results, parse results) must key on the session too (#372).
- **history**: the identity of the session's content (`docs/protocol/protocol.md` ("Continuity of items")). It changes when content is rewritten (branch, reset), and the App refetches the whole page; it stays the same on pure appends. A batch with a new history doesn't need a larger seq (switching back to a branch with the same count, shorter after a rollback); the SDK pushes it anyway and continues from its `toSeq`.
  An explicit `fromSeq: 0` also resets the cursor, even with the same history; it promises that the batch contains the complete range through `toSeq`. Node and Hub retain the new cursor for reconnects. Catch-up pages report the actual cursor even below `after_seq`. An empty rewind notification retains its positive `from_seq` so clients reload the missing history. Node and Hub pass the known history in internal `session.watch` requests, so a same-length rewrite is reported after reconnect too. An unchanged idle watch sends no empty batch.
- **Item kinds** follow what the App already has: `text` (user / assistant), `thinking`, `tool_use` (`tool_name`, `tool_input`, `tool_use_id`), `tool_result`
  (`tool_use_id`, `is_error`), `image` (`lazy: true` placeholder, data via `image`), `notice` (system: interrupt, error, compaction).
- **Tool names match Claude's**: the App draws commands, diffs and files for `Bash`, `Read`, `Edit`, `Write`, `Grep`, `Glob`, `WebFetch`, `WebSearch`, `TodoWrite`,
  and parameter names are Claude's too (`command`, `file_path`, `old_string` / `new_string`, `pattern`). Unrecognized names are shown as is.
- **Length**: in a page, at most 24 KB of text per item and 4 KB of tool output, cut with the SDK's `light(item)` (with the "truncated" note the App recognizes and `full_size`); the full text goes via `item`.
  Tool input objects use `clipInput`, which follows the hub's `clipJSON` in three passes. First keep at most 12 KB per string at any
  depth, including arrays such as MultiEdit's `edits[]`; if the input still exceeds 24 KB, share the remaining budget among strings
  longer than 256 bytes, accounting for JSON escapes and the truncation note. Cuts respect UTF-8 boundaries and the second pass only
  cuts when the string becomes strictly shorter as JSON. A plain ASCII tail of at most the note's encoded size stays whole (37 bytes
  for a three-digit original length); a longer or more heavily escaped tail may be cut.
  If the result is still over budget, a third pass drops tail items from the currently longest arrays (the most retained items,
  preorder breaking ties), then trailing fields from the currently widest objects the same way. Object children use Unicode
  code-point order for removal and preorder ties, matching the hub's UTF-8 byte-wise sort rather than JavaScript's UTF-16 or
  integer-first enumeration order. Surviving array items keep their order; surviving object fields keep each implementation's
  own output order and value types. For every top-level object accepted by the JSON decoder, the final encoded input is at
  most **24,576 bytes**, including the marker: one collision-safe top-level field named `zz_persona_clipped` (suffixed `_2`,
  `_3`, … if needed), whose value is an object of the form `{"note":"Omitted X array items and Y object fields.\n…（已截断，共 N 字节）"}`.
  The note counts direct removals and ends with the usual cut note and the original whole-input byte size. The object wrapper
  is deliberate: old and new clients' "first string argument" subject and summary fallbacks cannot mistake the marker for the
  call's subject. Typed tool projections ignore the unknown root field; generic argument and Raw Input views show it.
  Inputs at or under budget are untouched. Each implementation measures its own wire encoding: both leave `<>&` raw, but
  `JSON.stringify` also leaves U+2028/U+2029 raw while the hub's Go encoder escapes them, so their shares and output bytes can differ.
  Malformed input, trailing JSON and nesting the decoder rejects (deeper than 10,000 levels) pass through unchanged as before.
  A valid number outside float64 range, such as `1e1000`, is retried with `UseNumber` so its object is still clipped. Top-level
  arrays and other non-object inputs stay unchanged.
- **Only what people need to see**: context injected for the model (time, skill list, system instructions) and internal scheduling events don't become items.

## Commands waiting for input

For a new session started by Persona, a local runtime that implements `start` and `input` can include a `waiting_inputs` array in each live session returned by
`listSessions()`. For example, a command asking which workspace to use could report:

```json
{"session_id":"setup","waiting_inputs":[{"task":"setup-1","wait_id":"step-2","command":"example setup","prompt":"Workspace name?","output":"Choose a workspace.","masked":false}]}
```

The driver must honor the session ID requested by `start`. The SDK retains a node-issued proof in memory for that session and attaches it only to its negotiated live reports. This lets the node verify the destination again after a socket reconnect. A session discovered only through inventory, or returned under a different ID, has no binding and cannot request a protected input card. A new node or driver process needs a fresh bound start.

Use a fresh `wait_id` for each occurrence, even if the task repeats the same question. Keep it stable in subsequent
snapshots. Call `rt.sessionsChanged()` when a wait appears, changes or ends. Omit finished waits from the next snapshot.
The node creates the standard command-input card for the current owner of the session. Use `rt.nodeHas("input")` to check support. The SDK omits waits when a node lacks the feature.

In `input`, atomically verify and claim that exact session, task and wait before typing the line and pressing Enter.
Preserve the line's whitespace. Resolve to `{typed:true}` only once delivery is confirmed. If the wait has moved on,
throw an error with `code: "prompt_changed"`. A definitive refusal may also use `command_input_line`,
`command_input_unreachable` or `command_input_refused`. If delivery is uncertain the SDK returns
`command_input_unconfirmed`. Never route the line through a model, log it, store it or replay it after reconnecting.
Keep any terminal echo of secret input out of reported output and chat history. The node masks recognized secret prompts, or any prompt marked `masked: true`. **Not now** dismisses this occurrence without calling the driver.

The SDK exports the `WaitingInput`, `SessionInput` and `InputHandler` JSDoc types. In a driver test, use
`startFakeNode(t)` and call `node.peer.call("session.start", {session_id, input_binding: randomUUID()})` to start a bound test session. Inspect its next `runtime.sessions` snapshot and call
`node.input({session_id, task, wait_id, line})` to exercise the same wire request.

## Interactions

- Three kinds: `question` (`questions[{question, header, options[{label, description}], multi_select}]`; the answer is "question text → option text", multi-select joined with `, `,
  anything not among the options is what the user typed), `plan` (`plan` body; answer `approve` + `feedback`), `permission` (`tool_name`, `tool_input`, `summary`; answer `allow`).
- **Who answers first** (`answerFirst`): `auto` (default) = the phone first if the phone sent this session a message or created it in the last 6 hours, or the local UI isn't open; otherwise the local UI first.
  `phone` / `local` pin one side. "Hand back to computer" on the phone and expiry both return `{dismiss: true}`, and the runtime then hands it to the local UI, so it never ends up unattended on both sides.
  A hub/node restart or a runtime-update rejection is not a hand-back: resumable asks keep the bounded same-id reconnect wait, the node preserves the first ask's `created_at` across hub and node restarts (keyed on what is asked, so another request under an old id is still told apart) and withdraws no resumable card as it stops (#41354), and if the ask still cannot be delivered or completed the SDK returns `{dismiss: true, unavailable: true, error_code}`. The Antigravity ACP bridge answers that with a JSON-RPC error, not `outcome: "cancelled"`, because agents report a cancelled permission request as the user denying it. The tool call stays blocked; only an explicit allow can execute it.
  A session the hub started through another runtime counts as phone-driven here too: the node says so with `runtime.driven` (#8097).
- **Waiting in its own UI**: while a session waits on the user in the runtime's own dialog, call `rt.waitingOnUser(sessionId)` and the returned
  release when it ends: the session lists as `blocked` meanwhile, as for a card on the phone. A dialog nobody may be looking at (a web page
  with no browser open) must also be withdrawable: pass the turn's abort signal to it, so that an interrupt ends it (#8097).
- **Cards belong to the runtime**: node tags cards it asks with `agent` (the Agent the runtime runs, or the one the session's row names) and `agent_label` (its name: the row's own `agent_label` whenever it has one, else the runtime's `name`; a runtime running several Agents under its own id names each in its rows, as Paseo's providers, #8142), and the App draws them as "another Agent's card"
  (the same kind as Codex's: "DSH Needs Your Permission", Approve / Deny, `reason` above the command). **Always Approve** only appears when the card has `always_label` (saying exactly what is always approved);
  don't send it if the runtime can't do it. `always_label` itself is just text; "always" is enforced by the runtime (opencode's save rules and Paseo's suggestions are both narrower than the whole tool).
  If a runtime can't remember session rules itself (or withholds native session rules on Assistant sessions so Persona's command gate and revocation stay authoritative, as Antigravity does), it declares `caps.keep_always: true` in hello (the SDK's `keepAlways`):
  - For local `assistant_environment` runtimes (Antigravity), node computes scoped `tool:*` keys matching Claude Code hooks (`tool:Read(//dir/**)` / `tool:Edit(//dir/**)` for absolute non-root, non-home, non-space, non-escaping file paths, `tool:Bash` for inspected non-empty non-truncated Bash outside `origin:inbox`, and `tool:<tool_name>` for safe non-file/non-command tools — failing closed on unknown tools carrying path or command inputs); Assistant cards always clear `always_label` and keep ACP on `allow_once`, while non-assistant cards carrying a native `always_label` keep their native rule without hub keys so narrow rules are never widened.
  - For other `keep_always` runtimes (DSH), when a `permission` card carries `always_label`, node writes `always_keys: ["runtime:<runtime id>:tool:<tool_name>"]` (still withholding whole-tool Bash on `origin:inbox`).
  The hub remembers `always_keys` per session id, and later cards whose keys are all kept are answered directly with "allow + always + remembered" (#3974).
  `always_keys` sent by a runtime are always cleared; no key is written for runtimes without `keep_always`, `remote_agent` runtimes or sessions, spaces, or cards with `fields`. When the runtime runs Claude Code (`agent: "claude"`), cards are drawn as Claude's.
- **The text written on deny**: `Resolution.message`. If the runtime's permission can carry a reason, pass it; otherwise deny first, then steer that sentence into the turn (DSH does this).
- **"Needs you" doesn't mean there's a card**: a session waiting for a person in its local UI reports `blocked`, the phone shows "Needs you", and the hub doesn't read the screen to build a terminal card (never for sessions without terminal capability).
- Use the runtime's own "timed question" if it has one: if the local side times out first, the card on the phone can stay, and a late answer is handed back to the runtime (DSH's `userQuestions.answer`).

## Naming

- `runtime` id: lowercase, `[A-Za-z0-9][A-Za-z0-9_.-]*`; it's also the `space_kind` and the sessions' default `agent`. `name` is what the App calls it (sessions carry `agent_label`).
- If the runtime runs an Agent the App knows (say, a platform running Claude Code), set `agent` to that (`claude`) and the App displays it accordingly; otherwise leave it unset.
- A runtime id can be used by only one process per machine: to run the same program twice on one machine (two DSH profiles), make the id, `name` and `launcher` configurable;
  node rejects a second process with the same id (`runtime_conflict`). If a runtime changes its id but still runs the same kind of Agent, set `agent` to that Agent (a renamed DSH sets `dsh`), and session rows carry `agent_label`.
- Session ids are unique on the machine, at most 128 characters, and can't be paths. `launcher` names shouldn't clash with launchers in `~/.zshrc` (on a clash the shell's wins and the runtime's isn't listed, except where every start goes to the runtime as an engine with `caps.same_kind`: there its own wins);
  if two runtimes' launchers clash, only the one that connected first provides it.
  A local `agy` launcher supplies the model catalog and starts in a pane when the selected host is herdr (#10237),
  including when herdr is the default and the node detects the local CLI. The connected companion serves Assistant
  and terminal-less Agent requests (the node RPC can target `host: "agy"`); the assistant's `task_plan` and `agent_start`
  target it for an agy launcher it runs when they name no host, and a start targeting it while it is not connected is
  refused with `agy_companion_offline` (#13447). A shell alias, function or helper definition
  named `agy` still has precedence over automatic companion selection (#9181).

## Minimal example

`integrations/runtime-sdk/examples/echo-runtime.mjs`: sessions in memory; it "thinks" briefly and then echoes back whatever it receives, asking for a permission first if the message contains `ask`.
About a hundred lines, and it's the skeleton for a new runtime: replace `sessions` with your session storage, `reply` with your Agent, and the item mapping with your own
(see `integrations/dsh/lib/map.js`). Keep its entry check, which compares real paths: Node loads the entry module by its real path, so
comparing `process.argv[1]` with `import.meta.url` as given skips the program when the path goes through a symlink (#12848).

```js
import { createRuntime, light } from '<Persona>/integrations/runtime-sdk/index.js'

const rt = createRuntime({
  listSessions: async () => [...],          // session rows
  items: async (params) => ({ items, history, to_seq }),
  send: async ({ session_id, text, client_msg_id }) => { /* hand to the Agent, dedup by client_msg_id */ },
}, { runtime: 'acme', name: 'Acme', launcher: 'acme' })
rt.start()
// When content is persisted: rt.append(id, { items: [light(item)], fromSeq, toSeq, history })
// When a person must decide: const res = await rt.ask({ id, kind: 'permission', session_id, tool_name, tool_input })
```

## Runtimes that run Claude Code (optional)

When a runtime runs Claude Code (via the SDK, e.g. Paseo, `docs/integrations/paseo.md`), its sessions already have a local Claude transcript. If the session row carries
`transcript: <Claude session id>`, node serves the content from that transcript: items, images, watch, `session.info`, sub-Agents, the row's last line and "what it's doing",
with the same parsing and the same look as Claude sessions in herdr; the transcript's own "Not running" row is no longer listed. The runtime only handles state, sending, cards and modes;
on watch it receives `transcript: true` and only pushes streaming text (the SDK automatically drops `append` for such sessions). Sessions whose transcript hasn't been written yet get content from the runtime as usual,
and node switches over automatically once the file appears. A daemon can't do this (it would read other sessions on the machine).

A row with a `transcript` may also carry `earlier_transcripts`: the Claude sessions its conversation ran in before that transcript,
newest first (#26214). T3 Code starts a thread's Claude anew when the thread's provider thread is replaced (its first message edited and
sent again, its provider session started again), and the earlier session's transcript stays on the computer. node names them on the row's
`aliases` after the transcript and the sessions it was forked from (each once, never one another row lists), lists none of them beside it
as a session not running, also while the runtime is away, and the manager shows no archive record under them
(`docs/protocol/protocol.md`). At most 32 count, ids Claude itself uses only; a row without a `transcript` names none, and an older node
ignores the field.

A row with a `transcript` whose turn is over may also carry `background_held`: the ids of the background tasks the runtime still holds for
that session (Claude's task ids; `[]` for none). The transcript has a background command or Monitor running until its
`<task-notification>`, which never comes when the runtime ended the session that ran it (Stop in T3 Code, #31310); node ends the
transcript's running background commands and Monitors not among these ids, as it ends gone ones in a terminal. A row without the
field, and one listed `working` or `blocked`, leaves the transcript to say alone; at most 64 ids count, and an older node ignores the
field.

Four things stay the runtime's word on such a row. Its `queued`: Claude Code has not seen a message that waits in the runtime (#41192). When the row lists none, a session at work
shows its transcript's queue, the messages the runtime handed over that Claude has not read, and `queue_edit` and `queue_send_now` read false meanwhile: the runtime can no longer change
those or send them sooner. Its own `background` list is kept beside the background tasks the transcript shows (#4494): work the runtime started for the
session outside Claude Code. If both sources name the same task ID, it counts once and the transcript keeps its richer local details
(including its output file, #9320). Its `model` decides the context window when it names a 1M variant (`…[1m]`, #4496): Claude Code writes the id without the suffix into the
transcript, and a gateway writes an id of its own, so the transcript alone reads as 200K, or as no window. A window the transcript records itself keeps the transcript's word,
and so does a session answering as another model: after a refusal's fallback, or when the reply came from a Claude model that is not the one the runtime names. And its `title`
(#8133): where the transcript records no title (a custom or an AI one), node takes a terminal session's title for its first prompt (`title_source: "prompt"`, which Persona's
automatic naming may replace), but a runtime's title is the first prompt only when it is what Paseo makes of that prompt (`server/internal/node/agentexec/runtimereg/title.go`). Any other
title (a rename in the runtime, one another agent gave) has no known provenance, and nothing replaces it.

**Sessions the runtime no longer lists** (#4521). A runtime that starts Claude Code's command line itself (Paseo does; a host on the Agent SDKs does not) writes transcripts
that say `sdk-cli`, like a script's one-shot `claude -p` run, and node leaves those out of the sessions not running. While the runtime lists a session, its row is the session.
Once it stops listing it (archived in the runtime), only the transcript is left and nothing in it says whose it was. So the runtime names them: `unlistedTranscripts()` returns
their Claude session ids, the SDK sends them with every list (`unlisted_transcripts` beside `sessions`, the feature `unlisted_transcripts`), and node lists those transcripts as
sessions not running, under the usual limits (7 days, the 80 newest). Name only the user's own sessions: not the ones another session started, not ones the user deleted. At
most 2000 count, the last ones named; a transcript that a row also names is that row. A named transcript is node's from then on, even when the runtime listed it before under
that id: node reads its content, and a message to it starts it in the engine again (`start({resume})`), never a call to the runtime about a session it no longer has (#8131).

- An empty list says there are none. While the runtime cannot say (it was just started and has not read its archive), `unlistedTranscripts()` returns nothing, the SDK leaves
  the field out, and node keeps what the runtime named before. If the method throws, the list still goes out, with the ones named last.
- After the runtime disconnects, node keeps them for as long as its list of sessions not running goes back (7 days), and with them the runtime's rows that name a transcript
  here (#8131): those stay listed under their ids, not running, read from their transcripts, with no controls but reading and sending, until the runtime lists again. A
  message, a rename or closing one is refused as `runtime_away`, nothing sent. So a runtime that restarts does not take its sessions off the list and bring them back, and
  one that stays away (its program stopped, the computer moved to another engine) leaves its Claude conversations readable meanwhile. Rows that name no transcript here
  leave with it. Node remembers none of this across its own restart.
- Name only a session whose id is its transcript's. Node lists a named transcript under the transcript's id, so a session the runtime lists under an id of its own (a session
  Persona started before Claude Code had a session id, as Paseo's `paseo-<agent id>`) would come back under another id once archived, and everything Persona keeps under
  its id (a to-do's link, a pin, an archive mark, its read state) would be left behind (#4771). Keep listing such a session yourself instead: an `offline` row under the same
  id, with `transcript`, bounded like node's own list (Paseo: the latest 80 of the last 7 days, beside its other rows). Node reads its content from the transcript and lists
  no second row for it, as for any row naming a transcript, so this needs nothing new from node. A message to it reaches the runtime, which continues it under that id.
- A row under an id of its own also names, for the manager, the other ids its conversation went by: node puts the transcript and the sessions it was forked from (each
  transcript's first record names its source in `forkedFrom`) in the row's `aliases`, lists none of them beside it, and the manager shows no archive record under one
  (`docs/protocol/protocol.md` "Agent session archives", #8131).

## Runtimes that run Codex (optional)

When a runtime runs Codex itself (e.g. Paseo), each of its sessions is also a Codex thread with a rollout on this computer, which node finds on its own and would list a second
time as Codex history. If the session row carries `codex_thread: <thread id>` (the feature `codex_thread`, #4495), node lists the chat once, as the runtime's session: the
thread's history row is not listed, and the thread's own sub-Agents (Codex thread spawns) carry the runtime's session as `parent_session_id` and sit in its space. Content,
sending and state stay the runtime's. When two rows name one thread, the one that is not `offline` counts, then the one used last. A thread is matched by its id, in whichever
Codex home its rollout is. A daemon can't do this: its threads are on another computer.

While the runtime's session is `offline`, another program may take the thread up (the Codex App runs it, a shared app-server has it loaded). That program's row is then listed
as well, with the thread's sub-Agents under it, so a message from the phone goes where the thread is open. Once the runtime's session runs again, the chat is that session alone. When more than one Persona-side route reaches the session (for example, a runtime row naming `codex_thread` alongside a connected app-server instance, or two runtimes listing the same session), a node announcing `session_routes_v1` reports all candidate routes in `routes` on the session row and lists the session in `personad node doctor` (`server/internal/node/session_routes.go`, #12604). When both node and devices manager announce `session_route_leases_v1`, the manager chooses the holder route (preferring an available owner pin, then a live runtime, then live/loaded evidence, then last successful Persona write, then stable order) and passes `route: {kind, id}` (plus `route_epoch` when both sides announce `session_route_fencing_v1`) on session writes; the node checks `route_epoch` (refusing stale epochs before dispatch with `stale_route` and `delivered: "none"` so the manager re-routes at most once) and strips `route` and `route_epoch` before forwarding to an external runtime or routing directly to the leased app-server/terminal (`server/internal/node/route_dispatch.go`). On the manager side, `server/internal/devices/session_lanes.go` serializes message writes FIFO per session while letting control writes (`session.interrupt`, `codex.answer`, modes/rewind/keys/rename) bypass blocked messages and draining both before lifecycle writes.

## Runtimes that run Antigravity (optional)

When a local runtime runs the Antigravity CLI itself (e.g. Paseo's `antigravity` provider), each of its sessions also writes to the local Antigravity CLI store (`~/.gemini/antigravity-cli`), which the built-in Antigravity companion (`agy`) discovers on its own and would list a second time as `agy-<conversation>`. If the session row carries `agy_conversation: <conversation uuid>` (the local-only feature `agy_conversation`, #31599), node lists the chat once, as the runtime's session:

- The local Antigravity companion's `agy-<conversation>` row is suppressed, and any Antigravity sub-Agents whose `parent_session_id`, `root_session_id` or `asking_parent_session_id` points to `agy-<conversation>` hang off the runtime's session and inherit its space. Content, title, workspace, and sending stay the runtime's.
- While the runtime's session is `offline` (for example, Paseo closed an idle Agent with `a2a_wake_on_send` or retained an archived Persona-started Agent), a resting companion row stays suppressed so the conversation remains one wakeable row under the runtime's title and workspace. If the Antigravity companion itself is actively driving `agy-<conversation>` while the runtime's session is `offline`, both rows are listed and sub-Agents stay on the active companion row until the runtime runs again.
- When two runtime sessions name one conversation, the one that is not `offline` wins, then the one updated last, then the lower session id. Assistant rows are never suppressed, and daemons cannot use `agy_conversation` (the feature is withheld and the field is stripped because a daemon's conversations live on another computer).

## Claiming a Codex app-server instance (optional)

node attaches to every Codex app-server it finds on this computer and reads each one's loaded threads every 5 seconds (`docs/integrations/codex-app-server.md`). A runtime
that serves an app-server-compatible daemon's chats itself (a companion that ships with the daemon and talks to its app-server like any client) would have node follow the same
endpoint a second time: node keeps reading the threads the runtime already lists, and lists the threads the runtime's rows do not name (`codex_thread` hides only those they
name). So the runtime claims the instance in hello (#12571):

- hello carries `codex_claims: [{home?, endpoint?}]`; with the SDK, the `createRuntime` option `codexClaims` is a list, or a function that returns the list synchronously,
  asked at every hello. An entry names the instances with that Codex home, the instance at that endpoint (`unix://<absolute path>` or `ws://<loopback IP>:<port>`), or, with
  both, only the instance that has both. If other app-servers (the desktop App, for one) use the same home, claim by endpoint, or by home and endpoint together. node
  compares them as it resolves its own instances: a home absolute with its links followed (`~/` is node's home), a socket alias as its target. At most 16 entries count.
- node answers with the feature `codex_claims` (`rt.nodeHas('codex_claims')`); an older node ignores the field. Only a runtime on the local socket can claim: a daemon's
  app-servers are another computer's, and the link passes no claims on.
- While a claim holds, node closes its connection to a matching instance before it answers the hello, makes no `thread/*` call to it, and does not dial a matching instance it
  discovers later. The instance's live chats are then listed only as the runtime's rows. The home's rollouts are still read as history, and `codex_thread` keeps hiding the
  history row of each thread the runtime names.
- A claim holds for 60 seconds after the runtime's last connection leaves, so a runtime that restarts does not have node attach to the instance, list its threads under node's
  own rows and drop them again once the runtime is back. The runtime's own rows still leave the list while it is gone: as for any runtime, only rows whose conversation is a
  Claude transcript on this computer stay. After the 60 seconds node attaches again within 5 seconds, with no restart. A hello without `codex_claims` ends that runtime's
  claims at once. node logs when an instance becomes claimed, by which runtime, and when the claim ends.

A claim removes a duplicate reader; it is not a write lock. The daemon still orders the writes of all its clients, and the phone, the web app, the desktop App and the terminal
can all still write. Unlike `codex_discovery: false` (every discovered instance, `docs/operations/config.md`), a claim leaves out only the instances the runtime
serves.

## Sub-Agents and background tasks (optional)

When an Agent hands work off and ends the turn (background sub-Agents, workflows, commands running in the background), the session is "done" after the turn while the work isn't. The runtime reports them on the session row,
with the same fields as Claude sessions (`Session.subagents` / `background` in `docs/protocol/protocol.md`), which the App and hub already understand:

- `subagents`: `[{id, description, type, running, tool_use_id, started_at, updated_at, last_text}]`. `id` is the sub-Agent's id in the runtime (same character set);
  **its content is read by session id `<session>@<id>`**: node routes `session.items` / `item` / `image` / `watch` for that id to the runtime owning the parent session,
  and the runtime also uses that id when pushing `session.items` / `session.delta`; node always rewrites `session_id` to `<session>@<id>`, whatever the runtime writes.
  `tool_use_id` is the tool call that started it, and the App opens it from that call (the call name must map to `Agent`, parameters `{description, prompt}`). Sub-Agents aren't listed as separate sessions.
- `background`: tasks still running that will come back after the turn ends, `[{id, kind, description, command, started_at}]`; `kind` is `shell` (`command` is the command) or `agent`.
  `output_file` is a local file; runtimes don't provide it (node clears it). Foreground calls that are waiting for their result don't count.
- While any are running, the session counts as Working (#2228), and the hub's "done" push waits until they finish and the turn in which the session is woken up ends. Re-push `runtime.sessions` when they start and end.
- At most 50 sub-Agents and 50 background tasks per row, text cut to 500 characters; invalid ids are dropped. A daemon's sub-Agent ids are prefixed the same way: `<daemon>.<session>@<id>`.
- Controls such as messaging or renaming a sub-Agent: if the runtime doesn't support them, it returns `unsupported` (DSH doesn't: sub-Agents are managed by the parent session).
- **A session of its own that another session started** (Paseo's Agents created by another Agent, #4494) is not a `subagents` entry: it is opened, sent to and can need the user
  like any session. List it as its own row with `is_subagent: true` and `parent_session_id: <the starting session's id>`; node fills in `root_session_id`, and a daemon's
  parent ids get the daemon's prefix like its session ids. The hub sends no "done" push for it and holds its parent's while it runs or has background work. It is its parent's
  subtask: an App that folds subtasks lists it under its parent, and the fleet counts (the Live Activity, a phone's notification and widget) count the parent, not it.
  - While its `status` is `blocked` (it waits for the user) node lists it without its parent, so it is a row of its own in every App that folds subtasks by those fields: it
    shows it and counts it under Needs you, whatever it folds. Node names the parent in `asking_parent_session_id` meanwhile, so the Apps that show children as cards in
    their parent's chat keep it there (`docs/protocol/protocol.md` ("Session hierarchy")). It is listed under its parent again once it was answered.
  - List every session between a listed one and the session the line starts at: a row whose parent is not listed hangs nowhere.
  - Give the parent's row a `background` entry of kind `agent` for each one that has not finished (running, or waiting for an answer), so the parent reads Working until they
    report back. A parent that is `offline` meanwhile is left out of lists of what runs, and its subtasks with it: do not list it as `offline` while they run.

DSH's approach is in `docs/integrations/dsh.md` ("Subagents and background tasks").

## Workspaces (optional)

A runtime with workspaces of its own (Paseo's checkouts, worktrees and folders, #6295) can make them the computer's: the
workspace catalog lists them with or without sessions in them, its sessions sit in them, and "New worktree…" makes a
worktree as one of them. It implements `createWorkspace` and `prepareWorkspace` (the SDK then declares `caps.workspaces`)
and calls `rt.workspacesChanged(list)` with the whole list whenever it changes (`docs/protocol/protocol.md` ("Runtime ↔ node")).

- **A row** is `{workspace_id, title?, cwd, kind, branch?, space_id?, space_name?, repo_root?, owned?, pinned_at?}`. `workspace_id` is
  what its sessions name in their own `workspace_id` (the session id rule); `cwd` is absolute; `kind` is `checkout` (a
  repository's main checkout), `worktree` (a linked worktree) or `folder` (no repository; anything else counts as one);
  `space_id` / `space_name` are the space its sessions are grouped in; `repo_root` is the repository's main checkout;
  `owned` says the runtime made the checkout and removes it with the workspace. Optional `pinned_at` is the host's native
  workspace pin time (RFC3339), separate from Persona's session/project pins; absent, cleared or invalid means unpinned.
  A changed timestamp or an unpin is part of the next full push. The node numbers the catalog's native pins into
  `pin_order` (`docs/protocol/protocol.md`, "Workspace catalog lineage (#1399)"), a runtime's newest first. At most 2000
  rows; invalid ones are dropped.
- **Only an engine's count**: the node uses the list while the runtime is one of the computer's enabled engines (Paseo) on
  its own socket; a runtime that is connected but not enabled makes, lists and deletes no workspaces. Its rows are then `workspaces.list` rows whose `source` is the runtime id (`project_id` its `space_id`, `is_main`
  true for a checkout, `workspace_kind` `git` or `folder`), and its session rows keep their `workspace_id`. Any other
  runtime's `workspace_id` is cleared, as before, and a daemon never gets the feature.
- **Starting in one**: `start` gets the catalog row's id as `workspace_id`, sessions in it or not. One the runtime no longer
  has is refused (`workspace_missing`) rather than the session going elsewhere; a space id or a folder names no workspace.
- **Making a worktree** (`workspace.create`: "New worktree…", a new Agent's own worktree and the assistant's `agent_start`
  with a worktree): the node first checks what it checks for a terminal host (the source in a repository with a commit,
  a valid branch not checked out in another worktree, a folder that holds nothing), then asks for `{cwd, workspace_id?,
  branch?, create_branch, base?, name?, key}`: an existing branch checked out as it is (`create_branch: false`), else a new
  one cut from `base` (the source checkout's branch, or its commit when detached), `name` the folder's name; with neither
  branch nor name, the runtime names both. `key` is the same for a retried call. It answers `{workspace}`, the new
  workspace's row with the folder and branch it actually has, once the checkout exists; the node lists it at once.
  `name` comes as Paseo names a folder (`[a-z0-9]` runs joined by single hyphens, at most 50 characters), and the node
  has checked that nothing is at `<checkouts>/<name>`, an empty folder included: make the worktree there, never beside it,
  so the path the user was shown is the one made. The node gives the whole create one deadline (145 s, inside the hub's
  150 s), the time `workspace.prepare` took included.
- **Where** (`workspace.prepare {cwd, repo_root}` → `{checkouts}`): the folder the runtime puts that repository's worktrees
  in. The dialog's path must be in it; only the worktree's own folder name can be chosen.
- **Deleting one** (`workspace.archive`, #6297): only a worktree the runtime made (`owned`, which the catalog row carries
  too), and only when nothing could be lost that the user did not confirm: the node refuses while one of the workspace's
  sessions is at work (starting, working, waiting for the user, a state it does not say) or an Agent of another engine
  runs in the folder, and checks the changes the preview showed. Archive the workspace and its sessions, remove the
  folder, keep the branch; answer once it is done. A closed Agent's own worktree (`worktree/remove`) goes the same way,
  refused while a session in the workspace still runs.
- **Renaming** (`workspace.rename`, #6297): "Rename" on a catalog row sends `{workspace_id, title}` (its title only), and
  "Rename space" `{space_id, title}`: the space its sessions are grouped in, also when the apps named it by one of its
  workspaces. Answer `{workspace}` / `{space_name}`, and list the new names (rows and workspaces) at once.
- **Deleting** (`workspace.archive {workspace_id}`, #6297): sent only for a worktree the runtime made (`owned`), once the
  user confirmed the node's preview (the changes it showed, the sessions in it, the checkout's identity). Archive the
  workspace and its sessions, remove the worktree from the disk and keep its branch; answer once that is done. The node
  counts it deleted when the workspace has left the list and the folder is gone. Closing a workspace (archiving it and
  keeping its folder) is not asked of a runtime.

## Auto-update (optional)

When a runtime is **a plugin installed inside another program** (the DSH plugin), that program loads it once and keeps it; replacing the files has no effect until someone reloads it inside that program.
To avoid going to the computer and clicking every time, the plugin is split into two layers, and node brings the code over (#619):

- **Loader**: the file the host loads (DSH's `integrations/dsh/index.js`) only does "pick a version, load it, swap versions", using the SDK's `createLoader`
  (`runtime-sdk/lib/loader.js`), and is no longer changed. The **implementation** (`dsh/lib/plugin.js` and everything it imports) is stored per version under
  `<store>/<hash>/`, and the loader imports from there. The bundled copy is also copied there first and then loaded, because the host's module cache is keyed by path: when the plugin is reloaded in the same process,
  an unchanged path means the old code. The store sits next to node's socket: `~/.persona/runtime-packages/<package name>/`, with `current.json` recording which one is running.
- **Package**: a set of files and their hash (sorted by path, one `path\0sha256 of content\n` per file, then a sha256 over the whole). Which files belong to a package is listed twice, in Go
  (`Packages` in `server/internal/runtimepkg`) and JS (`PACKAGES` in `runtime-sdk/lib/package.js`), and the two must match
  (guarded by `TestPackagesMatchTheLoader`). Before building personad, run `go generate ./internal/runtimepkg`, which packs these files from `integrations/` and embeds them in the binary
  (in one zstd archive, a directory several packages share stored once; a package is unpacked the first time node needs it)
  (the Dockerfile, `deploy.sh` and `publish.sh` all run it), so node always carries the plugin from the same build as itself. A build that skipped generation carries no package and offers nothing.
  The compressed form never leaves the program that carries it. The archive is named `packages-<hash>.tar.gz` although it is zstd: before a released program installs a new one,
  it looks for such a name inside it (`update.CheckRuntimePackages`) and refuses a program that has none.
- **Packed without comments and layout** (#28442, #42431): `Generate` packs the `.js` and `.mjs` files of the runtime packages (`Packages`, not `Assets`) without their `//` and `/* */` comments,
  the spaces that no two tokens need, and the line breaks that cannot end a statement (`server/internal/runtimepkg/jscomments.go`). A leading `#!` line stays, and so do
  `/*!`, `///`, `//#` and `//@` comments, comments naming `@license`, `@preserve`, `@ts-…`, `@jsx…` or `__PURE__`, and HTML-like comments (`<!--`, `-->`, which are code in a module). Each file is parsed before and after with
  `github.com/tdewolff/parse/v2/js`. If either does not parse, or the two syntax trees differ, the file keeps its lines; `TestRuntimePackagesStripCleanly` fails when a file in
  `integrations/` would fall back that way. The package hash is computed over the packed files, which is what a loader hashes after unpacking. A runtime started straight from an
  `integrations/` checkout hashes its own files, so node offers it its own package once ("Which wins" below).
  The TypeScript of the Claude Code plugin (`Assets`) loses only its comments (#43046, `server/internal/runtimepkg/tscomments.go`): nothing there parses types, so its spaces and
  line breaks stay and every other token stays on its line. A file is packed as it is when it does not lex, when a line in it does not end in a line feed alone, or when it has a `/` that only a parser
  could read (a division or the start of a regular expression, as in `a! / b`); `TestAssetsStripCleanly` fails then. The plugin's `version` does not change for
  this: node writes the files of the same version over the old ones.
- **A stack trace of a packed script** names lines that `integrations/` does not have. Token for token the two files are the same, so the place can be found again. From `server/`, with the
  package's hash (it is in the path of the file, `runtime-packages/<package>/<hash>/`, and in hello) and one or more places:

  ```sh
  go run ./internal/runtimepkg/gen -src ../integrations -find <package hash> antigravity/lib/runtime.js:12:3456
  # integrations/antigravity/lib/runtime.js:345:12	<that line>
  ```

  It looks at the sources in the checkout first, then at the last 300 commits that touched `integrations/`, and says at which commit it found the package. When the packer itself has
  changed since, check out the commit the program was built from.
- **Flow**: hello carries `package: {name, hash}`; when node carries a package with the same name and a different hash, the reply includes `update: {name, hash, version}`.
  The SDK passes it to `onUpdate`; the loader fetches the files with `runtime.package`, checks paths, sizes and hashes, and writes them to `<store>/<hash>/` (written alongside and then renamed, so there's never a half-written version).
  It then **waits until the phone has no cards from this runtime** (`rt.busy()`, at most 2 hours), stops the old one, imports the new one and starts it. If the new one fails to start, it goes back to the old one
  and doesn't retry this hash in this process. When the new one connects to node, hello reports the new hash and node stops offering it. If the `current.json` receipt cannot be saved, the loader stops the new version
  before restarting the previous one and doesn't retry the failed hash in this process. Removing older stored versions is best-effort: a cleanup failure is logged and the new version stays running.
- **Which wins**: whatever node carries is what runs; versions aren't compared as newer/older (if node rolls back, the plugin rolls back too). One exception: if the bundled files were replaced by someone (a new copy installed by hand),
  their hash differs from what `current.json` records, so the hand-installed copy runs first, and node offers its own if different.
- **Security**: only runtimes connected over the local `runtime.sock` (same user as node) can get packages. Daemons can't (the link doesn't forward `package`,
  and `runtime.package` returns `unsupported`), and the DSH plugin in daemon mode doesn't accept updates by default either (`autoUpdate`); to change its version, restart it.
- **The first time**: an old plugin without a loader has to be reloaded once by hand in the host to switch to the loader; after that it's always "release → hub → node → plugin". Changing the loader itself also needs one manual reload, so it should be as thin as possible.
- **Another kind of host: one that reloads by itself (pi)**: pi reads extensions from disk on reload and doesn't cache modules, so it doesn't need the loader layer. The extension is installed from a fixed path in the store,
  `<store>/current/…` (`current` is a symlink to `<hash>`, replaced by rename via `installCurrent`). On an offer it fetches the package, installs it as the new `current`,
  and when idle asks the host to reload (pi uses a command the extension registers itself); the new version's host connects to node with the same process identity (`createRuntime`'s `instance`) and replaces the old one.
  A long-running standalone process (pi's and Antigravity's `companion.mjs`) exits once idle after installing and is brought back up by launchd / systemd (`--no-update` opts out). The installer passes its own running hash to `installCurrent`, which retains that version, `current`, the previous version and the three most recently installed other generations; older idle versions and day-old temporary files are still removed, so a busy companion survives consecutive upgrades without unbounded idle-version growth. Antigravity companions also register their hash under `<store>/.active/<hash>/` for their process lifetime, protecting every active companion when another process installs. Installation and registration share a nonblocking, crash-recoverable `.install.lock`; lock contention retries asynchronously with the already verified package and without blacklisting the offered hash. A transient package-fetch failure also remains retryable, while a hash/content mismatch is not fetched again. Every completed hello cancels an older pending retry before that hello's offer is handled, so reconnecting to a node that rolled back to the running hash cannot later publish a stale offer. Updates wait for that completed hello (`rt.ready`, rather than merely an open socket) and check that its offer is still current after every asynchronous fetch; a retry therefore cannot install or recreate itself while disconnected, negotiating a replacement hello, or after a no-offer rollback. A valid response whose package hash differs from the hello's offered hash is not installed or cached for a later retry. Process start identities detect PID reuse (Unix `ps` reads are pinned to UTC and the C locale), cleanup reclaims registrations whose process is gone, and it preserves all generations if registrations cannot be read. Reinstalling a cached generation, including a rollback, refreshes its modification time so it counts as recently used. `selfPackage(import.meta.url, name)` tells a module which package it's running from
  and whether it's inside the store (if not, it doesn't update). The lock coordinates installers and Go built-in writers that use this SDK contract; an already-running legacy installer does not know the lock and cannot be made mutually exclusive with new cleanup in the same store. The supervisor must restart old companions once onto the fixed code, and rollback to an unlocked installer brings back its old pruning behavior. Details in `docs/integrations/pi.md` ("Automatic updates") and "Antigravity CLI" below.
- An implementation module that can be swapped exports `api` (`LOADER_API`, currently 1) and `start(host)`, returning `{stop, busy, fetchPackage}` (the methods of the same name on `createRuntime`).
  `host` holds the loader's `context` (for DSH, `{ctx, config}`) plus the `package` and `onUpdate` to pass to `createRuntime`. To add such a runtime: register its files in both lists,
  and change the entry point the host loads to `createLoader`.

## Acceptance

A connected runtime must pass these (`integrations/runtime-sdk/e2e/echo.mjs` is the template: a real `personad node`, with the script acting as the hub;
`integrations/runtime-sdk/testing/node-harness.mjs` starts node, and `testing/fake-node.js` is for unit tests):

- [ ] After connecting, its launcher (if any) is in `launchers.list`, and its sessions appear in `sessions.list` with `agent`, `agent_label`, `space_kind`, `source_kind: "runtime"` and `capabilities`, and no `pane_id`
- [ ] Create from the phone, send messages (resending the same `client_msg_id` gets in only once), interrupt
- [ ] Content: the person's messages, thinking, replies, tool calls and results are all there; paging back from the end and catching up both work
- [ ] Every batch watch pushes continues the previous one (`from_seq` = the previous batch's `to_seq`)
- [ ] Streaming output
- [ ] Permissions / questions / plans reach the phone and answers get back to the Agent; when the phone hands it back, the local UI pops up as usual
- [ ] Terminal-type calls return `unsupported`; after the runtime exits, its sessions disappear from the list
- [ ] (With sub-Agents / background tasks) when the turn ends while they're still running, the session row's `subagents` / `background` list them; `<session>@<sub-Agent>` can page and watch; when they're done, the row says so
- [ ] (Installed inside another program, using the loader) when node carries another version, it swaps it in and keeps working, and after the host restarts it runs the swapped-in one (`integrations/dsh/e2e/update.mjs` is the template)

These checks are `testing/conformance.mjs`: the end-to-end tests for DSH (`integrations/dsh/e2e/run.mjs`, a real `dsh web`) and pi (`integrations/pi/e2e/run.mjs`,
`herdr.mjs`) are all "start the host + open a session + `conformance()` + a few checks of its own".

## Assistant (optional)

A runtime can be the backend of the "Persona" tab's assistant, Lark `/agent`, and scheduled tasks (all of which go through node's `assistant.send`), alongside Claude Code and Codex.
Three things stay off a third-party runtime, whatever it declares: the Inbox's AI twin and guest conversations (`origin: inbox` / guest) run only on the Claude, Codex or TRAE command lines or the verified built-in Antigravity companion, and are refused with `inbox_launcher_unsupported` / `launcher_incompatible` elsewhere; the purposes the manager calls a model for directly (Inbox triage, judging and drafts, the knowledge base) need an API provider or a command-line launcher; and a main chat supervises the Agents it hands work to only when its runtime declares `caps.supervision_policy` (otherwise set `assistant.supervise` to a Claude or Codex launcher). A runtime's launcher also has to be switched on under Settings › discovered tools before a picker offers it.
A runtime becomes one this way:
`createRuntime(…, {assistant: true})` (the driver must have `start` and `send`) declares `caps.assistant` in hello; its launcher in `launchers.list` then carries
`assistant: true`, the App's assistant launchers include it (`Launcher.runsAssistant`), and the hub accepts it as `assistant.launcher`. The assistant layer stays in node
(`server/internal/node/assistant_runtime.go`, which names no runtime in code): chat state, the live snapshot sent with each message, permission mode, shared memory,
Lark tokens and gates. node drives it with calls the protocol already has:

| node sends | With (all optional fields; runtimes that don't declare `caps.assistant` never receive them) |
| --- | --- |
| `session.start {cwd, assistant: true, supervision_instructions?}` | `cwd` is the assistant directory (`~/.persona/assistant`, containing bounded `AGENTS.md` / `CLAUDE.md` entry files, generated native rules and `.agents/skills/`); no `prompt`. The runtime reports this `cwd` for the chat's whole life (`runtime.sessions`, its cards), not where a tool's `cd` left the shell: the hub places assistant and health chats by that directory exactly (#2368). `supervision_instructions` is sent only when nonempty and the runtime also declared `caps.supervision_policy` (#11173) |
| `session.send {session_id, text, images, client_msg_id, assistant: true, context, mode, memory_dir, supervision_instructions?}` | `context`: a `<persona-context>` block given to the model (the live snapshot; the first message of a new chat also has Lark notes and, without standing memory, the memory index), not shown in the chat, and left out of a message that is only a slash command (`/compact`, one line, no picture) so the runtime can run it: the snapshot goes with the next message, and after `/compact` in full. For an Antigravity native workflow command (`/boost`, `/teamwork`, `/swarm`, `/goal`, `/plan`, `/grill-me`, `/learn`, `/schedule`, `/browser`), `text` is already trimmed to start at byte 0, and the runtime puts its text block before images and the context resource last, so agy sees the command before Persona's context body. Ordinary text also precedes the resource. Other slash-leading messages keep the resource first. `mode`: Persona's permission mode (`default` / `acceptEdits` / `auto` / `plan` / `bypassPermissions`); `memory_dir`: the memory directory; `client_msg_id`: the id the message came with (the App's, a channel's), absent when it came without one: put it on the message's item, or leave the item without one, never another (`docs/protocol/protocol.md` "Matching pending messages"); `supervision_instructions`: sent only when the runtime declared `caps.supervision_policy` (always present, including explicit `""` to clear a prior role on demotion) |
| `session.interrupt` | Stop on the phone; closing the assistant chat = stopping the running turn, the chat stays in the runtime |

A runtime with `supervisionPolicy` can also opt into `openingRecord: true` (`caps.opening_record`, #42159). Start and send
then carry `opening: {revision, hide_skills?}` for a conversation with an opening record. A new `revision` means the
record was replaced after a compaction: load the session again so that its MCP servers list the current tools.
`hide_skills` are absolute paths of skill directories that `supervision_instructions` already lists, to keep out of the
runtime's own listing. A send without `opening` changes nothing. Antigravity writes the paths as `exclude` in a
`.agents/skills.json` of the conversation's own, attached through `additionalDirectories`.

Local Assistant runtimes can opt into `standingMemory: true` (`caps.standing_memory`). The node sends `memory_dir` and
`memory_instructions` on start and each Assistant input. The runtime reads `MEMORY.md` locally and applies both the instructions
and the bounded index outside chat history. Antigravity uses a private rule directory per session. The pi extension rebuilds
its system prompt before each turn. Neither needs a memory pointer in the compaction summary. An omitted directory on an
internal continuation keeps the current session's setting. An explicit empty directory clears it. Guest, meeting and Inbox
sessions never receive shared memory. Remote runtimes keep the first-message index and memory tools.

A **local** runtime can opt into `caps.assistant_environment`. Node then supplies `env` as an object mapping environment variable names to values on `session.start`, `session.send`, `session.modes`, and an assistant `session.fork`. This is the existing generic Assistant environment: the generated `assistant-bin` / `assistant-bins` command directory first on `PATH`, `PERSONA_ASSISTANT_BIN`, `PERSONA_SPACE`, non-proxied gate variables, and—for Auth-backed or relayed (`socket_env`) command gates—a session-scoped local gate proxy address in `base_env` reused idempotently per `(session, command)` across turns, mode changes, forks, interrupt-only assistant closes, and same-instance reconnects until an explicit runtime close, instance replacement, or disconnect past the reconnect grace window. It never contains Auth-held credentials, raw `socket_env` paths, a direct upstream replacing their proxy address, or raw secret references; the node's gate proxy injects credentials and enforces gate and space rules. Missing credentials stay absent rather than substituting the raw configuration. For eligible static proxy-authenticated Lark send/reply commands routed through `assistant_command_gate` or the node's MCP command-gate tool (`assistantGateTool`), node also declares `editable_text`, applies edited Allow answers by rewriting the JSON body inside the gate proxy (bound once to the unmodified original request), preserves detached `pending: true` dismissals so the runtime cancels or finishes the turn cleanly without executing or retrying, and returns explicit owner deny notes (without `reason: "gate_rule"` on `assistant_command_gate`, and in the tool error result on `assistantGateTool`).

A local Antigravity runtime that advertises `caps.assistant_write_boundary` accepts `assistant_write_boundary` and an optional
`assistant_sandbox` argv prefix for its main conversations. While enabled, it forwards native file writes and shell calls before
applying local approval shortcuts. A changed profile replaces the worker before its next prompt. A runtime that also advertises
`caps.assistant_write_profiles` accepts profile-only `session.modes` requests when the manager changes policy. It applies the
newest `assistant_write_generation` to queued prompts and honors `assistant_write_blocked` if a required sandbox cannot start.
Older runtimes cannot start a protected main conversation. The manager settings are documented in
[configuration](../operations/config.md#managerjson).

Apply a snapshot only when spawning that conversation's **dedicated Assistant worker**. Keep it with the conversation for an idle/crash replacement and use the newest supplied snapshot for the next worker; changing an already-running process's environment is neither required nor possible. Never put it on the companion, model probes, or the shared ordinary-Agent worker, and never log its values. Runtimes without the capability and daemon / remote runtimes receive no `env` field. Their wire contract and gate-only credential boundary stay unchanged.

Antigravity sends ordinary user text before the ACP embedded context resource. Native workflow commands also start
with their text and put the resource after any images and the refused-image notice. Other slash-leading messages
with context put the resource first to preserve their interpretation. The resource keeps snapshot text out of slash
expansion. An explicit standalone command uses a single text block, unless it joins a request on a borrowed model (below).
Antigravity natively loads the generated flat `.agents/rules/` files with `trigger: always_on` on every turn. Other
runtimes have no verified native rule-directory contract: when the complete instructions exceed the bounded entry,
node includes the exact remainder in `context` on every non-command message, so later turns and post-compaction turns
do not lose it. This is not a replacement or summary of the runtime's `AGENTS.md`; it is the continuation of that file.

For sessions it starts, the node restores persisted ownership and launcher metadata before publishing runtime rows.
The original assistant or health directory identifies the conversation after rediscovery and reconnects. Runtime
status, model, permissions and capabilities continue to describe the running session.

For shell calls to `personad tool --cli`, a runtime can use `rt.assistantPid(sessionId, pid)` from the runtime SDK.
Report a dedicated local worker for each assistant conversation and pass `0` when that worker is dropped. Never report
the main runtime process or a worker shared with ordinary Agent sessions. The node checks the session's ownership and
assistant status, and verifies the worker is a strict process descendant of the connected runtime. It derives the
caller's session from the worker's process tree, not from the CLI request. Antigravity runs each active assistant chat
in its own ACP process, separate from the Agents' shared process. Both an idle assistant worker and the shared Agent
ACP process exit after five minutes without work, preserving each session's reported context window; the next send or
mode change resumes the conversation in a fresh process (#15253). A forked assistant chat gets its own
worker when first used. An active turn or unanswered permission keeps the worker alive, and an Agent turn
running in the same companion keeps assistant workers warm too: the assistant that supervises it hears from it when it
ends, so the five minutes count from the end of the last such turn (#13471).

A runtime that declares `caps.assistant` must:

1. For **assistant chats** (started with `assistant: true`, or whose directory is the assistant directory), always send permissions and questions to the phone first (when there's a hub), regardless of whether the local UI is open.
2. Attach the tools from `mcp.tools {assistant: true}` to the model (the phone's and mail's, plus assistant-only ones like `ask_user`, `schedule_followup`… and the tools declared by extension command gates);
   assistant-only tools go only to assistant chats, called as `mcp.call {…, assistant: true}`. node treats a call as the assistant's only when "this runtime declared the assistant, the session is its, and it's an assistant chat";
   otherwise as a regular tool (with no assistant-only tools).
   A runtime that gives an assistant chat Persona's MCP server instead (`personad mcp` with `PERSONA_ASSISTANT=1` and the chat's `PERSONA_SESSION_ID`, as the Antigravity runtime does)
   must start that server in its own process tree: node takes the server's word only from a descendant of the process connected to its runtime socket with `caps.assistant` (`node/clicall.go` `mcpAssistantOf`),
   and only for a session id of the runtime's own shape (not empty, not a Claude or Codex uuid) that, once the runtime lists it, is this runtime's assistant chat.
3. Lark always goes through tools declared by extension command gates (`proto.CommandGate.Tool`): node first passes the Lark gate (reads allowed, writes others will see confirmed on the phone, configured rules deny), then runs
   the skill's script on node; Auth-held credentials live only in node's proxy, never in the runtime. The generic opt-in snapshot above excludes those credentials and their proxy address. The tools carry `shell` (the command name and the skill script's path); when the runtime sees them in the assistant chat's shell
   it blocks them and says which tool to use (DSH's `onPreExecute`).
4. Give `context` to the model before the user's text and don't show it in the chat (a `<persona-context>` block without attributes; context quoted from the phone has attributes and is shown as usual).
5. Set its own permissions per `mode` (plan = read-only); changes inside `memory_dir` aren't asked about outside plan mode.
OpenCode's companion follows the same dedicated-worker boundary as agy: Assistant conversations use separate ACP process trees, ordinary Agents share a process, and only dedicated worker PIDs are reported. A conversation's tools are a `personad mcp` below its worker, and end with it; resume uses `session/resume` and replays acknowledged options. Its plugin path cannot isolate a server process and rejects ambiguous same-directory tool ownership. Its separate instruction channel is advertised only after a pinned version and effective-config startup self-check; prefer advertised ACP systemPrompt append, otherwise use process-local instructions. The plugin always lacks that capability. See `docs/integrations/opencode.md`.

6. **Optional supervision policy channel (`supervisionPolicy: true` → `caps.supervision_policy`)** (#11173): only declare this if the runtime can apply `supervision_instructions` on an authoritative channel separate from user message text, persisting across compaction and isolated per session (never rewriting shared `~/.persona/assistant/AGENTS.md` and never leaking policy into concurrent ordinary chats). The runtime must refuse a policy change while the session is busy with `code: "busy"`, clear its per-session policy when `supervision_instructions` is `""` or the session closes, and fail closed with `code: "assistant_supervision_runtime"` (never sending the prompt) if the policy cannot be applied. Runtimes that do not declare `caps.supervision_policy` never receive `supervision_instructions` and keep the existing refusal boundary for supervision deliveries (`docs/assistant/assistant.md` "Role-scoped supervision instructions (#8251)").
   A runtime that can satisfy this only by moving the conversation to a new native session when its policy changes (OpenCode 2.x, whose sessions keep their creation-time instructions in the system prompt) also declares `supervisionPolicyRotates: true` → `caps.supervision_policy_rotates`. Its conversation keeps its Persona `session_id`; the new native session has none of the model-side context, so the node sends the input that changes the policy with the full `<persona-context>` and the compaction recovery, as after a compaction. The runtime rotates exactly when the `supervision_instructions` text it receives differs from the text the conversation runs on (policy and style card as the node joins them; `spec/fixtures/runtime-policy-rotation`), and answers that `session.send` with `context_reset: true`; a `context_reset` the node did not expect makes the next input carry the full context.
7. **Optional remote assistant runtime (`remoteAgent: true` → `caps.remote_agent`, `nwverse/persona#13305`)**: runtimes that back the assistant remotely (cloud APIs or sandboxed extensions without local filesystem access to `memory_dir`) declare `caps.remote_agent: true` alongside `caps.assistant: true`. The node advertises two additional MCP tools (`memory_read` and `memory_write`, implemented in `server/internal/node/assistant_runtime_memory.go`) in `mcp.tools {assistant: true}`, executes them in `mcp.call` scoped to the assistant shared memory directory (`memory_read` returns empty content when the memory directory or note does not exist yet; `memory_write` is refused in `plan` mode; both are refused for guest or non-assistant sessions), instructs the model in `runtime_instructions.md` to read/write shared memory via those tools, and enforces confirm-writes posture on command gates (converting configured write allow rules to confirm, ignoring `larkAlways`, and omitting `AlwaysKeys` even under `bypassPermissions`).

The assistant launcher's entry in `launchers` may also carry `assistant_for`: the name of an Agent launcher on the same computer that runs the same agent with the same
account but can't run the assistant itself (a Paseo provider; the Grok companion's `--assistant-for grok`, `integrations/grok/README.md`). The person setting the runtime up
declares it; nothing guesses it from names. `launchers.list` passes it on only for the launcher that runs the assistant, and the main chat's picker then points that
launcher at this one (`unavailable[].instead`, [model-config.md](../assistant/model-config.md) "A conversation's own model"). Nothing is ever run on one in place of the other.

Model and reasoning effort are up to the runtime (DSH picks them in its Web GUI); Persona's model config doesn't pick a specific model for such launchers. DSH's approach is in `docs/integrations/dsh.md` ("Assistant"),
end to end in `integrations/dsh/e2e/assistant.mjs`.

### Visitor sessions

A private-chat visitor's session can run on Hermes, Kiro and OpenCode (`proto.RuntimeTakesSessionID`): Agents on Hermes
and Kiro, conversations on Kiro and OpenCode. They run a session under the `session_id` its start gives. The manager keeps that ID as the
visitor's first, and names the runtime it chose (`visitor_runtime`). A node announcing `visitor_given_id_v1` (for OpenCode
`visitor_opencode_v1`; `proto.VisitorRuntimeCapability`) refuses a
start that would go to another runtime, or to one the start does not name (`visitor_unsupported`, nothing started), and saves the visitor mark and the process the session will run in before it
asks the runtime (`StartVisitor` in `server/internal/node/assistant/guest/visitor_start.go`), so both hold when the node starts again.
The same start may be asked again under its ID. An answer under another ID refuses the start: a session nothing was known
of is noted as the visitor's and stopped, and one that was there, or that another start may have made meanwhile, is left as
it is (`visitorAstray`). What the runtime started counts as the visitor's until it is stopped or has ended
(`nodekit/visitor_stray.go`).

The node tells which session a command is of by its process and that process's parents, as [for Pi](pi.md#visitor-sessions).
These runtimes run each session in a process of its own and tell the node which: `rt.sessionPid(sessionId, pid)`
(`runtime.session_pids`), `0` once it is retired. The node keeps the process as that session's until it exits, by its ID
and its start (`nodekit/session_processes.go`), whatever the runtime lists or tells by then. So a command below it is that
session's for as long as the process runs, and the owner's sessions in the same runtime keep their tools. A process that
was not told is one the node cannot tell, not the owner's: while the runtime lists a visitor's session, a command there
gets Persona's tools only when it names that session. On OpenCode the owner's Agents share a process that is not told. A
visitor's conversation there runs in its own process or not at all, so while that process is known, what else runs below
the companion keeps its tools ([opencode.md](opencode.md)).

On Windows the node cannot tell which process is calling (#40033), so a visitor's start on these runtimes is
refused there (`visitor_system_unsupported`). The visitor is told why in their language.

These runtimes have no isolation: a visitor there can read and write files and run commands on that computer as the owner.
The descriptions of the two visitor model settings say so (`desc_larkx_guest`, `desc_larkx_guest_agent`).

## Existing runtimes

| Runtime | Where | Doc |
| --- | --- | --- |
| DSH (`dsh`, configurable) | `integrations/dsh`: a Cordis plugin for `dsh web`; companion process `companion.mjs` (`dsh-files`) for when DSH isn't running | `docs/integrations/dsh.md` |
| pi (`pi-<pid>`, `pi-web`, `pi-files`) | `integrations/pi`: pi extension (one connection per pi process) + pi-web companion process | `docs/integrations/pi.md` |
| omp (`omp-<pid>`) | `integrations/omp`: the pi host under omp's identity (agent and name `omp`); no companion and no auto-update | `docs/integrations/omp.md` |
| opencode (`opencode` / `opencode-<pid>`) | `integrations/opencode`: embedded `persona-opencode-runtime` ACP companion (`companion.mjs`, auto-supervised by `personad` via `server/internal/node/opencodebridge.go` when `opencode` is installed and no external companion or `opencode serve` plugin is connected; `start`, `models`, `modes`, `assistant: true` with loopback HTTP MCP proxy, lazy/idle ACP cleanup, reads 1.x & 2.x `opencode.db`) and opencode server plugin (`index.js`, one connection per `opencode serve` process, merges with herdr TUI panes) | `docs/integrations/opencode.md` |
| Grok CLI (`grok-chat`) | `integrations/grok/companion.mjs`: optional standalone ACP companion with assistant tools, permission hooks, native renaming and restart recovery; also lists conversations started in a terminal (read-only while the terminal holds them). Outside the assistant's directories it lists only those and the conversations it started or continued, so a session another client opened through ACP (an Orca chat, a Paseo agent or one of Paseo's helper calls) is left to that client (#20079) | `integrations/grok/README.md` |
| Hermes Agent (`hermes`) | `integrations/hermes/companion.mjs` provides an opt-in workspace launcher via the official `hermes acp` transport | `integrations/hermes/README.md` |
| Kiro CLI (`kiro`) | `integrations/kiro/companion.mjs`: embedded `persona-kiro-runtime` companion, supervised by the node when `kiro-cli` is installed and no external Kiro companion is connected (`server/internal/node/kirobridge.go`, `PERSONA_BUILTIN_KIRO=0` turns it off); workspace launcher over `kiro-cli acp --agent-engine v2`; lists saved v2 sessions through `kiro-cli chat --list-sessions`, models through `--list-models`, switches models in chat, and offers Launcher default / Allow all (Allow once, never Allow always); declares `caps.supervision_policy`: a supervised conversation runs on its own agent `~/.kiro/agents/persona-sup-<native id>.json` (a full copy of `chat.defaultAgent` with the policy appended to its prompt), started with `--agent` and moved there with `session/set_mode` when `session/load` restores the session's previously saved agent; declares `caps.readonly`: a plan start runs on its own read-only agent `~/.kiro/agents/persona-ro-<id>.json` (read, search and web tools only, no shell, no MCP); declares `caps.keep_always`: Kiro is only ever answered Allow once, and a write card carries its single absolute `path` as `file_path` too, for directory-scoped hub rules; declares `caps.assistant_environment`: the node's `env` goes to the conversation's dedicated worker, which runs on `~/.kiro/agents/persona-assistant.json`, a copy of `chat.defaultAgent` without local auto-approvals (an allowed-command prefix becomes a deny rule for every other command), so every write and command is asked of Persona; renames a conversation in the `title` of Kiro's session file (`caps.rename`) and closes one by ending its turn and worker and clearing its policy and read-only agent files (`caps.close`, not reversible); no message queue, fork or rewind | `integrations/kiro/README.md` |
| Antigravity CLI (`antigravity`) | `integrations/antigravity/companion.mjs`: companion process; reads CLI transcripts and runs terminal-less Agent and assistant sessions through `agy acp` | "Antigravity CLI" below |
| Antigravity Desktop (`antigravity-desktop`) | `integrations/antigravity/desktop.mjs`: embedded `persona-antigravity-runtime` desktop companion, auto-supervised on macOS and Linux by `personad` via `server/internal/node/agydesktopbridge.go` while Antigravity Desktop is running and no external desktop companion is connected | "Antigravity Desktop (macOS and Linux)" below |
| Managed Agents (`managed-agents`, configurable) | `integrations/managed-agents/companion.mjs`: standalone companion for Volcengine Ark Managed Agents and compatible endpoints (cloud or self-hosted, the user's own key); reads sessions over the REST API, sends, interrupts, starts, and answers tool confirmations and question / plan tools on the phone; `--listen` makes it a daemon | `docs/integrations/managed-agents.md` |
| Cursor CLI (`cursor-cli`) | Built into the node (`server/internal/node/agentexec/cursor/cursor_history.go`) once Cursor is switched on for the computer; `integrations/cursor-cli/companion.mjs` remains the optional companion that adds Herdr Core follow-ups | [Cursor CLI history](#cursor-cli-history) |
| Cursor ACP (`cursor-acp`) | Built into `RuntimeHost` (`server/internal/node/agentexec/cursor/cursoracp_bridge.go`) over `net.Pipe()`; default start path for Persona-started Cursor sessions via `cursor-agent acp`, with on-demand `session/load` recovery, hub-side `KeepAlways` approvals, plan cards, and question cards | [Cursor ACP](#cursor-acp) |
| echo (example) | `integrations/runtime-sdk/examples/echo-runtime.mjs` (with `--listen <port>` it's a daemon) | "Minimal example" in this doc, `docs/integrations/daemons.md` |

### Separate task follow-up instructions

Assistant support and supervision support are independent. A launcher may run an ordinary
Assistant chat without an authoritative instruction channel; its tasks then use the existing
compatible-supervisor fallback. Launcher inventory exposes `supervision_policy` only on the
runtime's primary Assistant launcher after its verification succeeds. An absent capability
never grants supervision. Inventory is descriptive; the execution path checks again before sending.

| Engine / path | Separate supervision instruction channel |
| --- | --- |
| Claude Code / Messages | Node-owned appended system instructions |
| Codex app-server | Node-owned developer instructions |
| Antigravity CLI | Isolated worker policy directory in each Assistant conversation's own process; checked against agy 1.5.14 (#12883) |
| OpenCode ACP companion | Isolated worker; pinned-version startup verification of process instructions, preferring ACP append when advertised |
| OpenCode plugin | No isolated instruction channel; supervision refused |
| DSH / Grok | No verified separate channel; supervision refused |
| Cursor ACP / TRAE ACP | No verified channel or per-session MCP identity contract; supervision refused |
| Cursor SDK | Optional separate runtime under evaluation; no capability is advertised until account and permission contracts pass |
| pi / omp / other runtimes | Only an explicitly advertised, verified runtime channel permits supervision; unknown capability is refused |

Refusals list the compatible launchers in the destination computer's inventory, without
starting a provider or assuming that Claude/Codex are installed. An unreadable/empty inventory
says that none was detected. `assistant_supervision_account` distinguishes an engine whose
system instructions are supported but not enabled for the current account; runtimes must use
that code only after an authoritative account rejection, never infer it from a generic failure.
Its translated explanation asks the owner to enable the account feature with the engine provider.

### Cursor ACP

Persona-started Cursor sessions default to Cursor's stdio Agent Client Protocol (`cursor-agent acp`)
through an in-process `RuntimeHost` bridge connected over `net.Pipe()`
(`server/internal/node/agentexec/cursor/cursoracp_bridge.go`, `cursoracp_protocol.go`, `cursoracp_history.go`,
`cursoracp_interactions.go`). The node routes new sessions in `server/internal/node/cursoracp_route_wire.go`.
Manually opened terminal Cursor sessions continue
to use terminal panes, hooks, and the disk history reader below.

- **Routing, switch, and fallback.** Ordinary new Cursor starts (`session.start`) route to `cursor-acp`
  by default. Starting Cursor inside an existing terminal pane (`in_pane` or `adoptedPane`) always stays
  in that terminal. Set `node.configure {"cursor_acp": false}`, `PERSONA_CURSOR_ACP=0`, or create
  `cursor-acp.off` in the node directory to fall back all new Cursor starts to terminal mode. Automatic
  fallback to terminal occurs only when the `acp` subcommand is missing or `initialize` handshake fails
  and a local terminal engine is available; authentication errors (`-32000`, prompting
  `cursor-agent login`) and environments without a terminal engine return explicit errors directly.
- **Assistant chats.** Cursor can run Main Chat, and nothing else of the assistant's (no Inbox, guests, schedules or
  supervision), while the bridge is connected and switched on. The bridge names no launcher of its own, so
  `launchers.list` puts `assistant: true` on the shell's `cursor` launcher (`cursor.WithAssistantCap`), and the node
  sends `launchers.changed` when the bridge connects, leaves or is switched: the hub keeps the last list it read. A
  computer that does not advertise it is refused with a reason that names what to check there. A signed-out
  `cursor-agent` refuses the message with `cursor_acp_auth_required` and `delivered: "none"`; it is never sent to
  another launcher, tried again by itself or kept as one that may have gone in, and a message that was already waiting
  stops there too. A sign-in that expires while the worker runs is met by the turn instead, which says the same words in
  the language `session.send` named (`lang`; without it, the English text of an older manager's sends).
- **Process isolation and recovery.** Each active session runs its own `cursor-agent [--model <id>] acp`
  subprocess with `cmd.Dir = cwd` and strips terminal pane variables (`HERDR_PANE_ID`, `HC_TERMINAL_ID`,
  `TMUX_PANE`) so user hooks in `~/.cursor/hooks.json` never mis-associate ACP turns with a pane.
  `initialize` sends `clientCapabilities._meta.parameterizedModelPicker: true`. Startup passes `--model`;
  mid-session switches call `session/set_model`, `session/set_mode`, and `session/set_config_option`.
  Idle workers with no active turn or pending interaction are reclaimed after 5 minutes and transparently
  reloaded on demand via `session/load`.
- **Storage, history, and concurrency guards.** The bridge scans
  `<cursorRoot>/acp-sessions/<uuid>/{meta.json,store.db}` (honoring `PERSONA_CURSOR_HOME`) under session
  ids `cursor-cli-<uuid>` and answers `sessions.history` across all ages. An in-process per-session gate,
  an advisory lock on `.persona-acp.lock`, and an open-file check on `store.db` prevent two processes
  from opening the same ACP session simultaneously.
- **Approvals, plans, and questions.**
  - `session/request_permission` recovers the full unescaped command or path from the preceding
    `tool_call` / `tool_call_update` event for the same `toolCallId` (with sanitized IDs and title/diff
    fallbacks). The runtime declares `caps.keep_always: true`, and `Node.runtimeAlwaysKeys` assigns
    scoped session keys (`cursor-command:<cmd>`, `cursor-edit:<path>`, `cursor-read:<path>`,
    `cursor-delete:<path>`, `cursor-tool:<tool>`). The bridge **always** answers Cursor with `allow-once`
    — never `allow-always` — so `~/.cursor/cli-config.json` is never modified while the hub remembers
    session-scoped "Always allow" grants and auto-approves matching requests. Denials answer
    `reject-once` and forward any user explanation back to the Agent in a follow-up prompt.
  - `_cursor/create_plan` (and `cursor/create_plan`) renders a `proto.IxPlan` confirmation card,
    replying `accepted` (with post-plan mode switching) or `rejected` with the user's feedback.
  - `_cursor/ask_question` (and `cursor/ask_question`) renders a `proto.IxQuestion` card; the bridge
    also handles Cursor's `session/request_permission` fallback carrying `__ask_question_skip__`.
- **Context observation (`preCompact`) and ~75% early warning.** Cursor ACP exposes no compact RPC and
  reports no per-turn token usage; Cursor auto-summarizes server-side around **90%** of the context
  window within the same `sessionId`. Persona therefore adds `preCompact` to its report-only entries in
  `~/.cursor/hooks.json` (`server/internal/node/agentexec/cursor/cursorhooks.go`, `server/internal/nodeclient/cursorhook.go`;
  the same `cursor-hooks.off` opt-out and `personad node cursor-hooks [status|install|uninstall]` CLI
  apply). Unlike pane events, `preCompact` accepts pane-less ACP workers and routes directly by
  `conversation_id`, persisting the latest per-conversation snapshot under
  `<node-dir>/run/cursor-precompact-snapshots.json` (`server/internal/node/agentexec/cursor/cursor_precompact_store.go`). Between
  compactions, the bridge (`server/internal/node/agentexec/cursor/cursor_context.go`) estimates context usage
  from session items, calibrates the estimator against `PreCompact` ground truth (`context_tokens`,
  `context_window_size`), publishes `context_tokens` / `context_window` on the session row, and emits a
  one-shot system notice at **75%** (independent of Claude/Codex's 85% `ContextNearlyFullShare`) noting
  that Cursor will auto-summarize around 90%. The warning gate resets after compaction or in a new session.

### Cursor CLI history

The node reads Cursor CLI conversations itself, with no companion to keep running, once an active
Cursor launcher is present on that computer (the core `cursor-agent` launcher automatically once
detected unless hidden in `launchers.hidden`, or an opted-in external Cursor wrapper under
**Settings › Discovered tools** / `execution.discovered_opt_in`). The manager sends
`node.configure {"cursor_history": bool}` on every new connection and whenever the opt-in changes. Until it says `true`, the node reads nothing
under `~/.cursor`, and a full configuration without the field turns the reader off, so an older
manager leaves the old behavior. The node reads the same files as the companion: chat metadata
under `chats/<workspace>/<id>/` (`meta.json` with `hasConversation` and an absolute `cwd`, plus
`store.db`), and the matching transcript under `projects/<slug>/agent-transcripts/`. A transcript
without CLI metadata is an editor chat and is skipped.

The rows are read-only (`capabilities: {read: true}`) and use the companion's ids
(`cursor-cli-<uuid>`). A row updated in the last 72 hours is `idle`, as a recent Codex desktop thread, so the
apps' running lists show it; an older one is `offline`. Items are the transcript's text and its `tool_use` calls
(the tool name as Cursor writes it, its input clipped as any tool input), as the companion's prompt-v4 projection;
the history generation is `cursor-v2`, so pages read before are reloaded. The title is the metadata's `title`, else the first prompt without
Cursor's `<timestamp>`/`<user_query>` envelope. The live list shows the 80 newest conversations
of the last 7 days. `sessions.history` lists every conversation in the window as source `cursor`.
`session.items` (including seq ranges for chat navigation), `session.item` and `session.info`
read the transcript (at most 16 MiB). `session.watch` reads it every 2 seconds and pushes newly
committed records; a rewritten transcript gets a new `history`. Anything that would drive the
conversation is refused as `unsupported`. When the companion runs as well, its rows win: the
live list skips ids it already has, history skips ids a runtime answered, and calls go to the
runtime that lists the session. A conversation therefore appears once.

#### Cursor CLI panes

A Cursor CLI that herdr runs in a pane is listed under its native conversation id (`cursor-cli-<uuid>`) once known,
falling back to the pane's placeholder id (`cursor-<pane>`, aliased automatically once upgraded) only until linked
(`server/internal/node/agentexec/cursor/cursor_pane.go`, `placement.go`). The node reads the linked transcript like a stored one whether
or not Cursor's history is switched on: Persona started the pane, or the person runs it in a pane Persona shows. Because
the live pane uses `cursor-cli-<uuid>` directly (and excludes it from `sessions.history`), the conversation is one row.

- **Hooks.** The node keeps report-only entries in Cursor's user hooks file, `~/.cursor/hooks.json`
  (`server/internal/node/agentexec/cursor/cursorhooks.go`): `<binary> hook --cursor <event>` for sessionStart, beforeSubmitPrompt,
  beforeShellExecution, beforeMCPExecution, postToolUse, stop, sessionEnd and preCompact, each with a 5-second timeout. It writes
  them asynchronously when Cursor is enabled for this computer (Cursor CLI history is switched on or a Cursor launcher
  is configured) and Cursor is installed, or right before each Persona Cursor start, merging with the person's entries
  (kept as they are, in order; Persona's are told apart by their command). `cursor-hooks.off` in the node's directory
  keeps them out; `personad node cursor-hooks [status|install|uninstall]` manages them. The hook
  (`server/internal/nodeclient/cursorhook.go`) reports the conversation id, the transcript path once Cursor names it,
  a stop's status and the exact shell command or MCP tool, never the prompt, and always prints `{}` at once: Cursor's
  own approvals decide as before. Outside a pane (the Cursor editor runs the same user hooks) it reads and dials nothing.
- **Link.** sessionStart and beforeSubmitPrompt name the pane's conversation (a `/new` or `/resume` moves it); a
  subagent's tool events do not. Reports from before Persona last started Cursor in that pane do not count. Without
  reports (for example after a node restart, a manual start, or `--resume`), the node probes the foreground process's
  open Cursor files (`chats/<workspace>/<uuid>/store.db` or `agent-transcripts/<uuid>.jsonl`), then falls back to the
  pane's persisted binding (`n.panes`), and finally to a unique guess for a pane Persona started: a conversation under
  `chats/<md5(cwd)>/` created after the start whose title is the pane's terminal title. Two candidates link none.
- **Reading.** `session.items` (seq ranges and chat navigation too), `session.item`, `session.info` and `session.watch`
  read the linked transcript; the watch follows a link that changes or comes later and pushes the new history. A pane
  not linked yet reads as one localized notice (`node-cursor.pane_unlinked`). The row's `rev`, preview and time
  follow the transcript.
- **Status** follows the reported turn (`docs/protocol/agent-states.md`, "Non-Claude herdr agents").
- **Approvals** in a pane that is not in Allow all become permission cards (`docs/integrations/launchers.md`).
- **Herdr restore.** When herdr restarts and restores a Persona-started Cursor pane, it relaunches `cursor-agent` with
  the pane's launcher, model, `--trust` and mode flags. Once the pane has been linked to a native conversation
  (`cursor-cli-<uuid>`), the node updates the pane's resume record and reports `--resume <uuid>` to herdr (including
  after `/new` or `/resume` moves the pane to another conversation, and via `backfillResume` after a node restart) so
  the restored pane resumes that conversation. While a pane is still unlinked (`cursor-<pane>`), no `--resume` flag is
  passed and the restored pane starts a new conversation.

#### Companion

The companion is still useful for [follow-ups in Herdr Core](#follow-ups-in-herdr-core), and on
nodes or managers that predate the built-in reader. With Node.js 22 or later and the Persona node running, start the companion from the checkout on the computer where Cursor CLI runs, under the same OS user:

```sh
node integrations/cursor-cli/companion.mjs
```

The companion reads the CLI's local chat metadata and matching JSONL transcripts under
`~/.cursor`. Agents can show recent conversations and committed user and assistant text,
including new records while a conversation is open. A transcript needs matching CLI chat
metadata to appear, so editor-only chats are skipped. The companion lists up to 80 recent
conversations by default and skips transcripts over 16 MiB. Session status is unknown. The companion
advertises read-only history, and terminal interaction remains available through the existing
Herdr launcher. Start the companion only where you want to make the local CLI history available
through the connected Persona node.

#### Follow-ups in Herdr Core

To enable sending, set `PERSONA_CURSOR_HERDR_CORE_SOCKET` to the absolute path of the local
Herdr Core socket before starting the companion. Launch Cursor as a Core terminal's own
program with terminal recovery disabled (for example, `hc run --bg --cwd <workspace> cursor-agent`).
This lets the Core abort a send when Cursor exits. The hook must see the same socket through
`PERSONA_CURSOR_HERDR_CORE_SOCKET` or `HC_SOCKET`. Add these entries to Cursor's existing
hook configuration, substituting the checkout path:

```json
{
  "version": 1,
  "hooks": {
    "sessionStart": [{ "command": "node /path/to/persona/integrations/cursor-cli/herdr-core-hook.mjs" }],
    "beforeSubmitPrompt": [{ "command": "node /path/to/persona/integrations/cursor-cli/herdr-core-hook.mjs" }],
    "sessionEnd": [{ "command": "node /path/to/persona/integrations/cursor-cli/herdr-core-hook.mjs" }]
  }
}
```

The hook binds the conversation ID to the terminal and its foreground process. Native idle
state takes precedence when available. For Cursor versions without native reports, turn on
`/status-indicators`. The companion checks the `Ready` title, visible empty composer and
foreground program. It requires cancellable Core input and monitors those checks while a send
waits. Core exposes no atomic check of the title and screen, so a changed or unrecognized
composer refuses the send and the transcript determines delivery after a dispatch. Shell-owned
and unmanaged terminals remain read-only. A short deadline prevents stale queued input.

Set `PERSONA_CURSOR_HOME` to use a different Cursor data directory (the node's built-in reader
honors it too) or `PERSONA_RUNTIME_SOCKET` to use a different local Persona runtime socket.

### Antigravity Desktop (macOS and Linux)

On macOS and Linux, when `personad node` runs (`--attach` or `--stdio`), Node.js 22.5+ (`node:sqlite`) is available,
Antigravity Desktop is running (a live current-user `0600` hub descriptor under
`~/.gemini/antigravity/daemon/hub_<port>.json`, or `$ANTIGRAVITY_APP_DATA_DIR/daemon/`), and no external
`antigravity-desktop` runtime is connected on `runtime.sock`, the node automatically unpacks the embedded
`persona-antigravity-runtime` package into `runtime-packages/persona-antigravity-runtime-builtin/<hash>/`
and supervises `integrations/antigravity/desktop.mjs` (`--desktop-dir`, `--parent-stdin`, `--instance`;
`server/internal/node/agydesktopbridge.go`). When Antigravity Desktop exits (two consecutive missing probes),
the node stops the built-in companion cleanly; when Antigravity Desktop restarts on a new process or port,
the node restarts the companion; and unexpected companion exits back off exponentially (capped at 1 minute
after connecting, or 1 hour when exiting without connecting). On Windows, and on macOS or Linux hosts without
Antigravity Desktop running, the node does not start the desktop companion.

To run the desktop companion manually from a checkout (for development or custom options), start it directly:

```sh
node integrations/antigravity/desktop.mjs
```

When an idle Desktop trajectory ends one step past an exported user input, the companion checks that single
native step in the background. A confirmed terminal error uses the existing session error fields. The reader
limits concurrent probes to two and never resumes or resends a prompt. An unavailable or ambiguous tail leaves
the existing session state unchanged. When the CLI streams only a generic execution error with its native warning
prefix, the companion reports an unclassified failure without replaying the request.

An answer given in Persona to a Desktop card (a permission, a question, a plan) goes to the exact trajectory and step
that asked, after the companion has read both again. Desktop keeps the whole turn running while a step waits for the
user, on the trajectory and on the conversation, so "running" alone does not mean that it has moved on. Desktop also
answers without an error to a call it ignores, and may have taken an answer whose call failed, so the companion sends an
answer once and then reads the step back. If the step still waits or cannot be read, the card stays as one to read
(`terminal_only`) that says to check in Desktop. Only an answer that certainly never left (nothing listened, or the checks
refused it) is asked once more, on a card that says so; after a second one the card is only to read too. Questions with
the same text cannot be answered apart, so their card is only to read from the start. A permission to run a command
shows the command. Desktop can name it in several places of the step; where these differ in any way, the card shows all of
them under a sentence that says so (`integrations/antigravity/src/desktop-answers.ts`). The web
app shows the reason of these cards on their face, not in Details.

The built-in supervisor yields cleanly whenever an external `antigravity-desktop` companion is already
connected or connects later (draining pending calls before handing over, with no duplicate processes or
sessions), and resumes automatically if the manual companion disconnects while Antigravity Desktop is still
running.

The companion discovers the local desktop hub through the current user's private descriptor under
`~/.gemini/antigravity/daemon/`, advertises an `antigravity-desktop` launcher, lists active
conversations, watches exported transcript items, starts new conversations through
`ConversationService/CreateConversation` (with model and effort selection via `launchers.models`
and `session.start`), forwards text replies and settled interrupts, and supports native `rename`,
`archive`, and `unarchive` controls through `ConversationService/UpdateConversation`.
Desktop-UI-created conversations without an initialized configuration still require an initial turn
in the desktop app so replies can reuse their model and tool configuration. The desktop and CLI
companions can run together. Override the desktop data
directory with `--desktop-dir` (or `ANTIGRAVITY_APP_DATA_DIR`), the Persona runtime socket with
`--socket`, or the runtime identity and default model with `--runtime`, `--launcher`, `--display-name`,
`--instance`, and `--model` (pass `--parent-stdin` when supervised over stdin). The desktop RPC
is private and version dependent.

**Permission mode** (`integrations/antigravity/src/desktop-permissions.ts`). Desktop keeps a permission preset on each
conversation (the `permissionPreset` annotation), which counts before its project's and the global one. A row lists
`capabilities.permission_modes` `["default","bypassPermissions"]`, and its `permission_mode` is `bypassPermissions` when the
preset in effect is Turbo, wherever it comes from, and `default` for every other. It is left out where Desktop does not say
what the conversation's project has. Lists wait only for the first read of the settings; later reads run beside them and
push a new list when they change a row.

`session.modes` writes only the conversation's annotation (`LanguageServerService/UpdateConversationAnnotations` with
`mergeAnnotations`), never the project or global settings, then reads it back: Desktop accepts a field it does not know
without an error, so a preset that does not read back is refused (`desktop_modes_not_applied`). Changes of one conversation
run one after another, so the last one asked for stays. `bypassPermissions` writes Turbo. `default` goes back to what the
conversation had before Persona switched it, and to Request Review where that is unknown or would be Turbo again. Where it
had no preset of its own, `AGENT_PERMISSION_PRESET_UNSPECIFIED` takes the annotation off again (checked on 2.43.1). The
companion keeps the earlier preset in memory from before the write, so a lost connection does not lose it; it is unknown
after a companion restart or a profile change, or when Turbo was chosen in Desktop. The other Persona modes have no
counterpart.

A row says `modes: false`, and a change is refused with its reason, where Desktop does not have both the `permission-v2` and
`enable-conversation-scoped-permissions` flags on (`desktop_modes_outdated`) or an organization locks or caps the preset
below Turbo (`desktop_modes_managed`), and for sub-agents, which the row and the change tell by the same rule. A change is
also refused for a conversation archived in Desktop and when Desktop moves to another profile meanwhile. Persona's guards
are the same as for any runtime: an Agent's `agent_modes` needs the owner's approval, and a read-only dispatch or a visitor
is refused before Desktop is asked.

The desktop runtime implements `listHistory` and advertises `caps.history`: it enumerates every
`brain/<uuid>` directory on disk as the uncapped catalog (the live list asks the hub for at most 200
conversations with `includeArchived: false` and then applies the 14-day / 80-row `rt.recent` window),
best-effort enriches titles, timestamps and the archived mark from `ConversationService/ListConversations`
with `includeArchived: true`, keeps archived rows with `archived: true`, preserves real mtimes and hub
times, merges Persona-created sessions not yet on disk, and pages through `rt.history`. A failure reading
the brain catalog answers `complete: false`.

For Persona tools inside Desktop-opened conversations (`server/internal/node/agy_desktop_tools.go`,
`server/internal/node/agy_desktop_mcp.go`), the node idempotently reconciles a scoped `"persona-desktop"`
MCP server entry (`PERSONA_MCP_SCOPE=desktop`) in `~/.gemini/config/mcp_config.json` whenever Antigravity
Desktop is present (preserving all user entries and top-level keys, leaving malformed files untouched,
preserving symlinks, and honoring the `~/.persona/agy-desktop-mcp.off` opt-out manageable via
`personad node agy-desktop-mcp [status|install|uninstall]`). Desktop conversations are restricted server-side
in the node to a narrow allowlist (`web_publish` only in phase 1, creating pending owner confirmation drafts;
`persona-node tool web_publish` also works as a secondary CLI path). Only a connected local
`antigravity-desktop` companion may vouch for Desktop callers via `runtime.host_pids` (guarded against PID
reuse with `osproc.ProcIdentity`), strict live ownership (`ownsLive`, never falling back to historical
sessions), on-demand `session.verify` (`caps.verify_session`), and fail-closed live-step correlation
`session.resolve_call` (`caps.resolve_call`) when MCP `_meta` or shell environment is unavailable. Non-Desktop
clients spawning the `"persona-desktop"` entry receive an empty tool list.

### Antigravity CLI

Panes (agy in a terminal) are not read by the companion: the node learns a pane's conversation from Persona's own hooks
in agy's global `hooks.json` (group `persona`, `PreInvocation` and `Stop`, #13729) or from herdr's integration, under any
engine, and reads its transcript itself; see `docs/integrations/engines.md`. The ACP companion is for sessions without a
terminal.

The CLI companion implements `listHistory` and advertises `caps.history` (`integrations/antigravity/lib/runtime.js` with
the shared scan in `integrations/antigravity/lib/history.js`): the full catalog of `brain/<uuid>` directories plus the
`cache/conversation_metadata.json` and summary-state indexes, with no 7-day / 80-row recent cap. Persona-closed or
archived conversations are included with `archived: true` (the live list skips them), conversations in the assistant
directory carry the assistant mark, real transcript/metadata mtimes and step times fill `updated_at` / `active_at`
(history never stamps read time as `now`), and the in-memory Persona session registry merges by id. A failed catalog
scan falls back to the in-memory registry and answers `complete: false`.

The live list holds the newest conversations of the last 14 days, up to 80 (`listDays` / `maxSessions`), plus those
`rt.recent` always lists. Conversations in the assistant directory are always listed too, but on top of that window
rather than inside it: however many accumulate, the other conversations still get all 80 places (#33405). Before,
80 or more assistant conversations left no place for any other conversation, so a coding Agent the hub no longer kept
(a finished task's) dropped out of the list and could not be opened.

The companion lists the recent conversations in agy's data directory whoever ran them, also those an agy CLI in a
terminal ran and has since left: its pane closed, agy quit, or another conversation started in it (#21257). A row for a
conversation Persona neither started nor continued carries `agy_native: true`. Starting a conversation makes it
Persona's (`.persona-session.json`), and so does sending it a message: the companion then writes `.persona-driven` in the
conversation's directory (mode 0600), and when that write fails it keeps the conversation as Persona's in memory and
writes the file again with the next message. The node lists an at-rest `agy_native` row as `offline` when the
presence file `presence/<id>.lock` is free, or when the lock file and the session's workspace are both gone and its
conversation is in the node's agy data directory (`server/internal/node/agyexited.go`). The node reads `/proc/locks`
on Linux and queries `F_GETLK` on macOS without taking the lock (#14561). For reported work on Windows, the node checks the presence file and uses
the process table to confirm CLI exit.

agy can defer background completion notices until the next user turn (#25468). A local external session with a
completed foreground reply and unfinished background entries goes offline when the node confirms CLI exit, even
if agy still reports it working. The node keeps the live status and task count while the lock is held, a possible
CLI owner is alive, the companion is still working on the conversation, or the required evidence is unreadable.
The companion reports on every row with `agy_acp_active` whether it has the conversation loaded or runs a turn on it,
independently of the native summary. Exit detection reads it on `agy_native` rows only.
An ACP process outside the node keeps the row in place because it may belong to another companion. With an older
companion, a running ACP worker also keeps the row in place when the node has no per-conversation activity report.
The offline row can be archived in Persona. Completed task outcomes still come from agy's records.

A held lock with no pane the node
knows running the conversation (agy in Warp, Terminal or any terminal no engine runs) lists any of the companion's rows,
whoever started it, view only, unless that agy was started with a token the node can read ("agy in your own terminal"
below): `send` and `interrupt` off and a `read_only_reason` the hub words in the app's language,
so the app says it can only be answered in that terminal before a message is typed; those calls are refused
(`agy_in_terminal`) anyway, and `session.seen` is not (#22517). Not while the companion itself runs a turn on it. An offline row keeps
its history and search, a message to it goes to the companion as before, and its stop cause stays unknown, as for a
Claude Code pane that was closed; By Project shows it with the sessions that are not running, not as a project of its
own. A companion from before `agy_native` does not send it, and the node lists its rows unchanged. Only the local `agy`
companion's rows are read this way: a remote-agent instance (`agy-remote`, "Antigravity remote agents" below) lists from
its own agy directory, and the node lists its rows as it sends them.

The list leaves out a conversation agy ran in print mode (`agy -p`), before the newest are chosen, so such runs never
take a place in it: a script running `agy -p` is a program using agy once, not a conversation of the user's, and Claude
Code's `claude -p` runs are left out the same way (#3828, `docs/integrations/claude-integration.md`, "Claude outside
Persona's terminals"). agy records the mode in the conversation's summary (the `raw_summary` column of
`conversation_summaries.db`, `trajectory_metadata.interaction_mode`): print mode is `INTERACTION_MODE_NON_INTERACTIVE`,
while the terminal UI and `agy acp` record `INTERACTION_MODE_INTERACTIVE`, so the conversations Persona runs through
`agy acp` and the agy it starts in panes are unaffected. A print-mode conversation stays listed when Persona has a hand
in it (it started it, sent it a message, runs a turn on it, or the phone drove it), and when agy has titled it, since
agy titles only the conversations it runs interactively and leaves print-mode runs untitled (#14629), so a print run agy
later titled, for example one the user went on with in agy's terminal UI, is listed. A conversation whose summary
records no mode (an agy from before the field) is listed as before. The summary is read once per conversation and again
only after agy updates it (`integrations/antigravity/src/summary-db.ts`, `printMode`).

#### Multiple Antigravity CLI accounts

Under Settings → Model providers → Antigravity, add an isolated account on the computer that runs it. A profile
with ID `work` appears as `agy@work`. Complete sign-in on that computer with `personad node agy-profile login work`
or add `--no-browser` for a headless computer. The Hub shows sign-in and duplicate-binding status. OAuth credentials
stay on the node.

- **Explicit isolation** is the default. Select the account for each conversation. A per-model limit leaves the
  account selection in place and offers a manual switch. An owner can also configure `assistant.limit_fallbacks`.
- **Automatic fallback** allows an eligible Assistant conversation to continue on another account after a limit.
- **Pooled scheduling** also distributes eligible fresh starts across accounts on the selected computer.

Both cross-account modes require owner confirmation. Use them for legitimate paid subscriptions or enterprise seats.
Cycling free or personal accounts to bypass an individual's quota may trigger the upstream service's terms-of-service
and abuse controls. Each managed profile still uses its own credential file and conversation index.

The scheduler ranks eligible accounts by headroom for the selected model family, then by fewest active sessions and
configured priority. An account running low, with 10% or less left in a current window of the model's family (its
5-hour or weekly window, `agyLowWaterUsed` in `server/internal/assistant/models/agy_schedule.go`), goes after every
account that is not, those without a reading included, because pace headroom alone rates it the same as a healthy
account that is merely ahead of its pace. It stays eligible: when every account runs low, the one with the most left
is picked first. Explicit isolation keeps its saved order. Duplicate bindings are excluded from the automatic
candidate pool. Changing the account for
an existing Assistant conversation creates a new segment with a summary handoff.

An API purpose that runs on an Antigravity account through `model.run` follows the same modes
(`server/internal/assistant/models/agy_run_rotation.go`). In either cross-account mode, a run that finds its account's
quota used up is sent again to the best-ranked other account on the same computer, at most once per account. The
used-up account cools down until the reset its CLI named, or for 30 minutes when it named none, and at most 7 days.
While it cools, runs that name it start on the next account, and conversations' automatic fallbacks skip it. A
successful run on it ends the cooldown early. Explicit isolation never moves a run, and a run that fails for any
other reason, such as a sign-out, is not retried elsewhere. The cooldowns live in the manager's memory, so a restart
forgets them until the next limit. Each account keeps its own warm `agy acp` worker, keyed by the profile and its
sign-in, so moving a run never touches another account's worker or a token refresh in progress there.

An account already signed in to agy's file storage can become a profile without a browser:
`personad node agy-profile import <id> --token-file <path> [--replace]` copies a token in the format agy writes to
`~/.gemini/antigravity-cli/antigravity-oauth-token`, including a copy another tool kept, into the profile's private
sign-in. The source must be an absolute path to a regular file you own with mode 0600. A symlink, a file others can
read, one larger than 1 MiB, or one that is not an agy token is refused. The command reads the source once and never
changes it. It writes a 0600 staging file and renames it into place under the profile's sign-in lock, which `login`
also takes, so a concurrent import or login is refused rather than interleaved. A profile that already has a sign-in
is overwritten only with `--replace`. A profile on agy's newer unified sign-in is never overwritten; use `login`
instead. From then on, the profile's agy refreshes its own copy. A tool that keeps swapping
`~/.gemini/antigravity-cli/antigravity-oauth-token` among accounts changes only agy's own sign-in (`agy`), never a
profile's. Signing an account out with `agy logout` in either place can revoke the refresh token both copies share.
On macOS, agy's own sign-in normally lives in the keychain, which Persona never reads or writes. Profiles always use
file storage, so add such an account with `login`.

Removal first disables the profile and tries to stop its active workers currently connected to the node.
If the node cannot confirm they stopped, the profile stays disabled and keeps its local credential files so you can retry.
Removing a profile in the Hub clears its local sign-in and private conversation index. On the node,
`personad node agy-profile remove <id>` only unregisters the profile and leaves its files on disk.
Use `personad node agy-profile remove <id> --purge` to delete the entire private profile directory.
All three operations preserve shared MCP configuration, skills, rules, and `brain/` artifacts.

#### agy in your own terminal

A message from the phone reaches an agy you run yourself, in Warp, Terminal or any terminal no engine runs, when that agy
was started through Persona: `~/.persona/bin/persona-node agy [agy arguments]` (or `personad agy` where personad runs),
usually as an alias, `alias agy="$HOME/.persona/bin/persona-node agy"` in `~/.zshrc` or `~/.bashrc`. It runs the `agy` on
`PATH` (a wrapper such as agy-swap's included) with `ANTIGRAVITY_SERVER_CSRF_TOKEN` set to a fresh random 256-bit token,
the token agy's language server asks every call for; an agy started from such a terminal keeps the one it inherits.

A terminal agy does not always hold the presence lock of the conversation it has open: one that opens a conversation
while another process holds that lock runs it without one and never takes it later (agy 1.5.24, #23231). Every agy
keeps `brain/<id>` open for each conversation it has opened, the current one included, while it runs, idle too. So a
conversation whose lock is missing or free (or unreadable) still counts as open in a terminal while an `agy` other than
an `agy acp` has its brain directory open (a companion's `agy acp`, under the node or an external one, opens brain
directories too), and a missing or free one also when the node cannot read the agy processes' open files: a message, a
side chat or a routed call is refused (`agy_in_terminal`), never handed to the companion, whose second agy would fork
the conversation (#13603). The session list and the checks on each companion event reuse a read of those open files for
up to 3 seconds; a call that drives the conversation reads them again. A terminal that switched away from a conversation keeps its brain directory open
too, so that conversation stays view only until that agy exits; the cost is a refused message, never a forked one. Linux
is read from `/proc/<pid>/fd`; whether agy there keeps a descriptor on `brain/<id>` (it watches it, and Linux watches
take none) is not yet checked.

For a conversation an agy holds (its presence lock, or with no lock its only open `brain/<id>`) while no pane runs it,
and that no other `agy` has open, the node looks for the `agy` process holding it whose environment names a token (`/proc/<pid>/environ` on Linux, `ps -E` on macOS: only the same user's
processes), takes the loopback port that same process serves its language server on (the one answering `GET /healthz`
over plain HTTP; no token goes with the probe), and calls `SendUserCascadeMessage` with the token
(`server/internal/node/agyoutside.go`). agy takes the message as the user's turn of that one conversation: the terminal
shows it at once and agy answers it there, so the conversation stays one line and nothing forks it. While a turn runs,
agy folds the message into that turn, as Codex's steer does. `session.interrupt` calls `CancelCascadeInvocation`. Neither
goes in while the companion runs its own turn on the conversation or within its settle window (`not_delivered`, reason
`agy_acp_active`, as for a pane). A held message the manager sends again (`session.send_unseen`) is answered as the
companion's rows answer it: delivered when its line was seen, else `echo_unconfirmed`, and never sent twice. The
row stays sendable in the session list (rescanned at most every 5 seconds); a send scans again. An agy started any other
way has no token the node can read: its conversation is view only and a message is refused (`agy_in_terminal`) as before.

Why the token is set at start: agy 1.5.24 gives the language server's address and token to the commands its model runs
only, not to its hooks or MCP servers, and writes no discovery file for a terminal session (#22517); its language server
does take the token it asks for from `ANTIGRAVITY_SERVER_CSRF_TOKEN`. The token stays on the computer: the node reads it
when it sends, never stores, logs or forwards it, and sends it only to a loopback port of the process that holds the
conversation. Any process of the same user can read that agy's environment, as it can the user's other files; agy's own
commands inherit the token, and they already get a token for the same language server.

The companion lists every conversation in the assistant's directory, whatever its age or number, and the node bounds
them as it bounds the assistant's own transcripts (`server/internal/node/agy_desktop_pids.go`): an assistant
conversation that is quiet (not working or blocked, not starting, no unseen result, pending interaction, background
work, queued or undelivered message) and that the manager does not keep (`node.configure keep_sessions`, which takes
`agy-<uuid>` ids, with logical conversations resolved to their active physical segments by
`server/internal/assistant/logicalrow/keep.go`) is listed only within the last 7 days and only among the 100 newest
such conversations. A scheduled task that starts a fresh conversation each run left hundreds of them on one computer's
list. A conversation left out stays readable through `session.info`, as any unlisted session. The node also forwards
its bounded `keep_sessions` list to connected local runtimes in the `runtime.hello` reply (`keep_sessions`, advertised
via feature `keep_sessions`) and via live `runtime.keep` notifications (`{"sessions": [...]}`). `runtime-sdk`'s
`rt.recent()` always retains candidates matching that set past both the age and 80-row limits without consuming the
recent quota, while staying fail-closed for deleted, missing, or closed physical sessions (never fabricating rows absent
from disk).

The web Agent session overview requests `session.info` while open for a terminal pane or a local Antigravity runtime session.
For a runtime row without a transcript, the node adds the saved `stop_cause` to this answer, alongside the
transcript-backed path. A runtime-owned session Persona did not start keeps that cause on its current runtime
connection, never as a Persona-owned session record; a later working or blocked observation clears it, as a running
terminal does.
The node reads the conversation's `.system_generated/swarm/members.json` and adds the optional `swarm_workers`
roster to that response. A running worker in `working` or `mentions` wake mode shows as Working or Waiting,
respectively. Stopped and killed workers show as Stopped. The overview shows the worker count and an expandable
roster. The coordinator and board messages are outside that count.

A coordinator ends its own turn while its workers go on, and is woken when one posts to it. So the node lists each
`working` worker in the coordinator's `background` (kind `agent`, id `<conversation>/swarm/<name>`), for panes and local
Antigravity runtime rows alike (`server/internal/node/agyswarm/working.go`, #34430). The session then stays Working and its
finished notice waits, as for a subagent. Waiting, stopped and killed workers are not listed. agy writes
`members.json` only when a member changes state, and a killed agy or a failed turn leaves `working` in it. A worker
therefore counts for 20 minutes after its last sign of life, the limit native subagents have: the roster that put it to
work, or a write to its own database or transcript. The brain is shared, but a worker on a managed profile keeps its
database in that profile's data directory, so the node looks there too. A row that is offline lists none, and neither
does one the companion reports with `agy_acp_active: false` while no terminal holds its presence lock, since the
workers run in their coordinator's agy. Idle compaction and replacing an assistant conversation's segment wait for working workers too.

The companion sends live Assistant snapshots and ephemeral per-turn typed context blocks (such as
`compaction-recovery`, `skill-instructions`, `file-instructions`, `pinned-shared-skills`, and transient
`context`/connector envelopes) as an embedded whole-file ACP resource (`file:///.persona-snapshot`). No file is
created. agy puts the editor buffer in `ADDITIONAL_METADATA` for the current turn only. Only two short mentions
enter `USER_REQUEST`, which agy copies into the checkpoint's user request list. The companion and pane readers
remove that pair. Durable user-request and provenance records (`forward`, `quote`, `quoted-message`,
`message-source`, `owner-request`, `side-conversation`, `engine-switch`, `meeting-speech`, `selection`, `file`,
`skill`, `workspace`) stay in `persona-context:///typed.txt` when passed through `context` so downstream history,
pagination, and authorship readers see them in `USER_REQUEST`. The native trajectory owns existing requests. Editing
the exported logs cannot change them, so both readers still recognize historical
`Content of persona-context:///typed.txt:` recovery/skill-instruction envelopes and the old
`Content of persona-context:///snapshot.txt:` envelope (#12813, #32861, #35311). A complete trailing
envelope may contain literal `<persona-context>` tags and attributed recovery / skill-instruction blocks; malformed or
whitespace URIs, bare labels, other URI schemes and ordinary quoted text retain their existing behavior. If ordinary
prose follows a resource, only the envelope is removed and the prose stays. History format versions invalidate
cached items from before this cleanup.

The session's `last_text` preview contains assistant response text after the latest explicit user input. A new user
input clears the previous reply preview, including input with no visible text. Thinking and tool records leave it empty
until the assistant writes response text. This keeps user-authored questions out of awaiting-reply detection while
preserving genuine assistant questions. User messages and tool records remain available in the conversation items.

A row may report a long `title` or `last_text` (a whole opening prompt, a whole reply): the node lists the row with the
title cut to 256 characters and `last_text` to 200, as it cuts its own rows, after reading the question a long reply
ends with into `asks` (#16343). The conversation items keep the whole text.

agy leaves print-mode (`agy -p`) conversations untitled. Before falling back to the folder name, the session title uses
the first non-empty line of the cached metadata `summary.Preview`, with agy's request wrapper and Persona's context
removed, cut to 60 characters (#14629). Several one-shot runs in one folder then show their own prompts. Such a title
carries `title_source: "prompt"`, so the node keeps that provenance for the agy pane and Persona's naming may replace it.
A preview whose first line is Persona's context (`Content of persona-context:…`, `<persona-context …>`) gives no title:
agy keeps only that line, so the block cannot be removed whole.

Antigravity CLI sessions show background work in Agents for both herdr panes and the ACP companion (#13594). Each
running command, scheduled task, workflow or subagent counts once. Scheduled tasks use the Monitor row, including
the cron description when available. Persona's `/loop` control applies to Claude Code's scheduler.

The readers match a task's ID across the native start, finish, cancellation and kill records. A tool result that
changes from running to done or error also ends its task. Up to 20 outcomes from the last day stay in Completed.
Running background tasks keep their loaded ACP worker alive through the idle timeout.
When a pane stops or the ACP session is no longer loaded, its running tasks disappear. Losing the session does
not record an outcome. A joined live pane uses the companion's inventory after the native rewind cut. When ACP
does not have that session loaded, its companion row carries projected running tasks in `agy_pane_background`
for the live pane only. The companion uses its loaded session to answer whether an interrupt found active background
work. Without a companion row, the pane reads its local export. The node links a task log when
the local export names the corresponding file in that conversation's task directory.

When the export confirms the foreground reply and only background tasks keep the ACP prompt open, the companion
publishes the foreground turn as done. A task completion message starts a new foreground round. The next matching
reply can settle that round, and the companion can deliver the head of the queue through the loaded worker when its
options match. The tasks keep running and the hub can deliver relays during this background wait.

A task can also finish by changing the status of an earlier exported step without sending a message (#33980).
While the native prompt stays open, the companion compares the running and finished tasks on each changed export.
A change refreshes the session list without reopening the foreground turn or replaying the input.

The companion includes `agy_acp_pid` in its local session update when the foreground is done and background work
remains. The node checks that the worker belongs to the companion, then samples its command processes and each
remaining shell's task log. A quiet shell-only session can report `background_waiting`. After ten minutes without
observed CPU use or new task output, it reports `background_stalled_since`. An intentional waiter keeps the waiting
state. Foreground work, CPU activity and new log output clear the stall.

A session is listed `unknown` when the evidence cannot say working, idle or done (`transcriptState` in
`integrations/antigravity/lib/map.js`). It is never guessed as idle: an idle native summary closes a turn only when its
step count covers the last exported step (or when both the export and an idle summary have zero steps). A freshly
`session.start`-ed conversation with no completed turns also stays `idle` if `agy` writes a 0-byte `transcript.jsonl`
before populating a summary row (provided the summary store is readable and shows zero steps and no active/unrecognized
status). Active native
states (`CASCADE_RUN_STATUS_RUNNING`, `CASCADE_RUN_STATUS_CANCELING`, `CASCADE_RUN_STATUS_BUSY`, and `not_fully_idle`)
all report `working`. The companion logs why, as reason counts, each time the tally across listed
sessions changes (`agy unknown status: no_summary 1, summary_behind 2`, then `none` once it clears, #12003):
`read_failed` (the native summary database could not be read), `no_summary`, `summary_not_idle`, `summary_behind` (the
summary's step count does not cover the last exported step), `no_step_index`, and `no_relevant_step` (no user input,
response, tool result or error has been exported). Any non-empty unrecognized summary status value is also logged once
as a sanitized enum token (`agy unrecognized summary status: …`). A failed summary read is logged when it starts or its cause changes,
with SQLite's result-code text only, and once more when reads recover, with the number of failures. The lines carry no
session IDs, message text or paths; under `personad node` they appear in the node log after `agy runtime:`.

Antigravity does not correct a status when the process that worked on the conversation is killed, so the companion does
(`withoutStaleWorking`). The list, a parent's row and an update that waits for idle all read its answer:

- **A turn the companion drives** has the companion and its `agy` on record (`.persona-stale-working`, `p:<pid>:<pid>`).
  A companion that stops settles what it cut at the last step count, once its `agy` is gone. When it cannot, the record
  stays, and the next companion settles the turn when both processes are gone, or when the record is older than the
  computer's or container's start, since process numbers are given out again. A later step makes the row work again.
- **Any other conversation** (a subagent's, a terminal's) has no owner on record (`src/dead-conversations.ts`). Whoever
  wrote to it last was there then, so it is dead when every `agy` that lives now, whoever runs it, started more than five
  seconds later (nearer than that, the clocks of files and processes cannot tell). That takes two looks ten seconds apart
  with nothing written between them or in the minute before, and nobody taking the conversation up. An older `agy` that
  still runs, or processes that cannot be read, leave the row as it is, with one exception: an `agy` in a terminal locks
  `presence/<id>.lock` for the conversation it has open and leaves the file behind, so on Linux one that holds such a lock
  does not count for a conversation when neither it nor a parent of it has that file (`hadTerminal`, `oldest_unplaced`).
  Its parents are those that its row, its `raw_summary` or a parent's transcript name. When its root is not known, or no
  parent is known though it is not its own root, a terminal may have had one, and every `agy` counts.
  Otherwise one terminal left open for days would keep every conversation that died since at work. An open database is
  no evidence: `agy` closes it while a command runs. An empty `-wal` is no write: SQLite makes one for whoever only
  reads, and Persona reads all the time. A subagent runs in its parent's `agy`, so with a parent that was cut it is
  settled once it was quiet for a minute, unless something was written to it since (`settleSubagents`). An `agy` on
  another computer or in another container that writes to the same data directory is not seen. So a conversation without an
  owner is judged only when its data is on this system's own disk, links followed (`onOwnDisk`): in a container on its own
  file system, on a Linux host on one of the file systems that one computer has alone (`LOCAL_DISK`), on a Mac on the disk
  with the homes. With the data on a network disk, in a volume of a container, or where that cannot be read, one that died goes on showing that it works. A folder of
  this disk that is lent to a container, or over the network, is not noticed. Subagents of a cut turn are settled on any
  disk. What runs is read by
  Persona's node program (`node agy-processes`, `agentexec/agy/agyprocs`), which the companion starts only when a
  conversation has been at work without a write for a minute, or when a turn is found cut. It asks once a minute at most
  for each conversation, and for ten minutes not again while the `agy` that runs longest lives. No answer within five
  seconds counts as not known. After each time without an answer it waits twice as long, up to an hour, since some
  systems can never tell (`askSparingly`).
- **A background command that a cut turn waited for** has nobody left to report to. The row then carries a turn error
  (`foreground_unconfirmed`) that says that the session stopped, and whether the command still runs, is gone, or may still
  run (`cutCommandText`; the list says it in the reader's language, `fleetview.LocalizeSession`). On Linux it is found by
  the conversation ID in its environment and its start time; a process that started with it and whose environment cannot
  be read leaves that open. A service (`IsDaemon`) does not count, and an error of the turn's own stays. A command whose
  record does not say whether it was one may be what the last turn waited for: the row says so, as open, until it is gone.
  A task's supervisor gets these words, so that it does not start the command twice. `.persona-cut-turn` tells the next companion
  that the turn was cut there.

A settled Persona-owned ACP reply writes `.persona-turn-completion` beside the conversation's history-epoch file (mode
0600). It stores SHA-256 fingerprints of the branch and actual settled reply index: one for the full reply and one for
its byte length and first/last eight characters so truncated exports can match, never message text (a clean tool-only
turn ending without trailing text writes an `idle:` fingerprint of the completed `GENERIC` step instead). After a restart,
a `summary_behind`, `no_summary` (with a readable summary store), or unspecified `summary_not_idle` (`""` or
`CASCADE_RUN_STATUS_UNSPECIFIED`, with no unexported native steps past the export) row becomes `done` (or `idle` for a
settled tool-only turn) only while the current export matches that settled turn; a missing or mismatched marker, an
unrecognized future summary status, or later native work leaves `unknown`. When `GetCascadeTrajectory` has already
verified an idle native trajectory matching every exported step past a lagging `summary_behind` count, that cached
verification resolves the row until the export or summary changes. Starting another prompt, an autonomous wake, or a
native rewind clears the marker and verification cache, and a known or pending native-cut check suppresses recovery.
Transcript-only status rules and the step-count coverage check above are unchanged. If list polling observes an idle
session continuously stuck at `unknown` / `summary_behind` for 20 seconds, it starts a nonblocking native-cut check
(#29259). The existing native-read safety guards, in-flight deduplication, negative cache and failure backoff still
apply; recent external writes can defer the check further. A confirmed rewind masks the abandoned export tail without
truncating files. Observation stops when the state recovers, the session leaves the list, or the runtime stops.

The companion lists a conversation the agy CLI has open in a terminal too, but leaves it to that agy (#13451, #51469,
`integrations/antigravity/src/cli-presence.ts`). It never takes the presence lock (#14561). A conversation counts as
open when an agy has its presence lock or its `brain/<id>` directory open. That agy must be outside the companion's own
process tree, and not an `agy acp`. The brain directory matters because an agy that opens a conversation while another
process holds its lock runs it without one (#23231). On Linux the companion matches the lock file's device and inode
against `/proc/locks`, and reads each agy's descriptors from `/proc/<pid>/fd`. One read answers for 3 seconds. On macOS
it asks `lsof` and `ps` in the background and keeps the answer for 3 seconds. Until an answer comes, the conversation
counts as open (#18988: the earlier fallback missed a terminal agy that had been idle for over a minute). Whenever the
holders cannot be read, the conversation counts as open: a refused message is said, a forked conversation is lost.
Windows can only see the presence file, so there it counts as open while another process wrote the conversation in the
last minute. All of this applies only to a conversation with a presence file; one no CLI ever opened has none.

For a conversation counted as open, the companion runs no native cut check and reads no native tail. It also refuses a
send, Send Now, fork, rewind or mode change with `agy_in_terminal` (`delivered: none`), the code the node gives a call it
stops itself (#13635). A driving call asks afresh before the refusal, so a cached answer cannot let it through. A cut
check whose transcript changed while the native snapshot was taken installs no cut and retries later. A session the
companion resumed only to read it is closed again with `session/close` once its last native read is done, unless a call
of its own is loading it at that moment. A cut check and a tail read can share one such session. While agy's summary
lags (`summary_behind`), or has no run state, for a conversation a CLI opened, the status comes from the transcript. The
conversation reads `working` while another process wrote it in the last minute. It reads `done` once its last step is a
complete reply and the CLI closed it or nobody wrote it for a minute. Anything else stays `unknown`. A status agy sets
that the companion does not know stays `unknown` too.

Foreground completion lets the runtime offer the first queued message to the same open ACP worker. The worker,
model, mode, policy and origin must match. The runtime removes the queue head when it writes the request and keeps its
message ID and input ordinal for matching against the native export. The new foreground settles on its own ACP result
or verified export. One passive ACP request per conversation can still receive a late response and release that request.
If the head needs a different configuration, the runtime waits for the native request to end. After the runtime's
settle interval (10 seconds by default), it reports a retryable busy result and keeps the original message at the head.

What subagents and background tasks send back reaches the CLI companion's chat (#14625). agy 1.5.15 writes each
as a `SYSTEM_MESSAGE` step whose body is `[Message] … sender=<id> … content=<text>`; the companion maps it to a
`notice` item with a `task` note (`integrations/antigravity/lib/map.js`): a subagent's report or its "has gone idle"
response is `kind: "agent"` with the report as `detail`, a background task's result (`sender=<conversation>/task-N`)
is `kind: "task"` titled `task-N` with its status and exit code, and agy's own notices (stopped by a server restart)
are `kind: "task"` too. A page cuts a `detail` longer than 24 KiB and sets `full_size`; `session.item` returns it
whole. `SYSTEM_MESSAGE` steps without that header, such as agy's injected "Reminder" prompts, stay hidden. These
notices never carry `wake`: when one wakes the agent after its reply, the generic `wake` notice described below still
opens the new exchange with the resumed step, because a client may already hold the earlier notice. `invoke_subagent`
cards take their description from `toolSummary`, else `Role`, else `TypeName`, and their prompt from `Subagents`,
else `Prompt`. Panes read by the node (`server/internal/node/agentexec/agy/transcript/transcript.go`) do not map these yet.

The companion can release the foreground while agy holds a native ACP prompt open. It can verify a streamed reply
against the export after five seconds when the worker has background work, or use the verified export after ten
quiet minutes. The ordinary inactivity probe runs after eight quiet minutes. The same wait has a sixteen-minute
limit from the last attributable foreground progress. Setting `PERSONA_AGY_PROMPT_INACTIVITY_MS` to zero disables
the ordinary probe. The foreground limit still applies. Open approval and question cards retain their blocked state.

At the limit a verified final export completes the turn. A coordinator explicitly parked in `swarm_wait` can return
the foreground to idle while its rostered workers continue. A worker must be running in the native summary and
have recent writes to its own conversation files or background task logs. Otherwise an unresolved turn gives the user an unknown-result
notice with a prompt to reconcile the conversation before retrying. The notice follows the companion's locale.
An exported report becomes visible through the existing transcript cursor. Subsequent model work can open another
foreground segment. Transport updates, a steer write, and background log growth leave the deadline in place.

A message that joins a turn is an ACP request of its own, and agy can leave one of the requests unanswered when a model
error ends the turn (#41373). The companion does not wait for the limit then. It ends the turn when the record shows an
error, every message of the turn and nothing but older messages behind the error, when agy's own summary is idle with
all steps written, and when nothing more was written or streamed for five seconds. A background command, an open card,
a message on its way, a stop or a newer message leaves the turn as it is. The conversation shows the recorded error, as after any
failed turn, and an answer that still arrives is dropped. The hub's automatic continue follows its usual rules
(`docs/assistant/agent-work.md`): it covers assistant conversations and Agents with an open to-do, not a plain Agent
conversation, which rests as `idle`.

Process protection uses the complete inventory of tasks owned by the worker. The foreground decision uses the
current input and the task it is waiting for. A silent automatically backgrounded shell can protect its process
without retaining the foreground. The compatible queue head can continue on the same worker after the handoff.
Automatic handoff leaves the native request alive and uses no session cancellation. (#25841)

CLI companion sessions and herdr panes show images from exported tool results. Conversation pages carry only image
references; Persona loads the bytes when an image is shown. It accepts PNG, JPEG, GIF and WebP up to 1,152 KiB from
the result's inline data or local file. The Desktop companion still omits these images.

A picture the model service cannot decode never enters a conversation (`integrations/antigravity/lib/media-guard.js`, #11789).
agy's own `read_file` sends a picture's bytes to the model and keeps them in the history, so one truncated JPEG (a chat
attachment served cut short) makes every later request fail with `400 INVALID_ARGUMENT` / `INVALID_MEDIA`, a Continue
included. The CLI companion writes an agy plugin, `<agy config>/../config/plugins/persona-media-guard`, whose
`PreToolUse` hook checks the file `read_file` / `view_file` is about to open. A complete PNG, JPEG, GIF or WebP, and any
file that is no picture, gets no opinion (`ask`: agy's own permissions decide). A cut or damaged one is refused (`deny`,
which wins over another hook's `allow`) with a reason the model passes on, and the file is left as it is. A truncated
JPEG whose image data began also gets a terminated copy under `<agy config>/persona-media-guard/`, named in the reason,
so the model can still look at the part that arrived. The companion atomically copies its `media-guard.mjs` and decision helper into the plugin
directory and the hook executes those installed copies, so later upgrades, another companion's exit or a changed `current`
cannot strand it in a deleted generation. The installed `package.json` gives the copied `.js` decision helper an explicit ES-module scope even under a CommonJS parent. The hook answers `ask` when an installed copy is gone, so a stale plugin never blocks agy; `--no-media-guard` keeps the companion from writing it. agy runs a hook through
`/bin/sh` on macOS and Linux and through `cmd.exe` on Windows, so the Windows hook is a `cmd` command with every path
quoted that checks Node.js and the installed scripts with `if exist` and answers `ask` when any is gone (a cmd that cannot find
the program prints no JSON at all). Pictures attached to a
message from Persona get the same check: a broken one is left out of the prompt with a line saying so.

A foreground read waits up to 500 ms for an in-flight native error lookup. A reply can reach the export during
that wait even if the lookup has not returned. At the deadline, reuse the snapshot only if it still matches
the settled export. Otherwise reload the page without waiting for the native service again (#33999).
The check also applies when joining an expired probe or when the wait is set to zero (#34045).

Native model errors can be omitted from the JSONL export even when ACP reports a completed prompt. When an idle
summary has unexported steps among its final eight, the companion reads them with `GetCascadeTrajectorySteps`, starting
at the first unexported index, and puts every `ERROR_MESSAGE` back at its own index (#14627). A conversation another agy
process created is not in the companion's service, so when the read returns no step for an unexported index the companion
loads the conversation (`session/resume`) and reads once more; a step still absent is not in the native trajectory (a
summary ahead of a rewind) and shows nothing. A step that came back is not read again on the same exported branch;
inserting an error before the export's last step adds `:native-errors:<indices>` to the history token so clients
reload. If the read or the load fails, the turn shows `Persona could not read this turn's result from Antigravity.` as
its error and the history token gains `:native-read-failed`, so a later read that replaces or drops that error
reloads clients and refreshes the row. The read is retried at most twice, 30 seconds apart, while the summary and export stay the same. Discovery opens the
native service through read-only session listing. An omitted error uses the shared assistant-text `API Error:`
representation for the existing error card, and a terminal one populates the session's `turn_error`
fields, including a subscription reset timestamp supplied in native quota metadata. When Antigravity gives only its
generic `Agent execution terminated due to error.`, the text is the native short error with the `ErrorInfo` reason
(`INVALID_ARGUMENT (code 400): … (INVALID_MEDIA)`). A 4xx other than 401, 408 and 429 is a request the service refuses
as it is (a picture in the history it cannot decode, an invalid argument): a Continue sends it again, so it is published
as `turn_error_kind: "user"` (#11742). One exception is the service's bare generic 400 with nothing naming a cause (no
reason, no field violation, the generic provider message): it is `turn_error_kind: "transient"` with `turn_error_code:
"upstream_invalid_argument"`, which the default tier never continues by itself and only the autonomous tier recovers within a bounded 1+1 budget (`docs/assistant/agent-work.md`, "Upstream invalid
argument"). New input clears the session's `turn_error` while the error stays in the
history; a rewind drops recovered errors past its cut. Rejected ACP prompts also publish their failure through the session's error state.
agy can also stream a failed model request as the turn's only message text, `⚠ FAILED_PRECONDITION (code 400): …`, end
the prompt normally, leave the error out of the export and leave its summary behind (#14628). A standalone terminal
warning is classified like a native error even after tool activity (`streamedErrorInfo` in
`integrations/antigravity/src/errors.ts`). It is kept as an `API Error:` notice on the
turn's input, so it stays in history after later steps export, and that input settles the session `idle`.
The history token includes the error format so connected clients refresh items cached before this representation.

The other exception is `NOT_FOUND (code 404): Requested entity was not found.` without a specific cause (#19451).
When agy streams just this warning and ends the prompt normally, the companion can make up to two more attempts.
After each cancellable delay it checks the session, queued input and transcript again. It needs the original
user input in the export before sending anything. Before work starts it can reuse the original prompt blocks.

After tool work the companion can ask the same session to continue from its results only for completed local
file reads, directory listings and searches. Each live call must match an exported call and its completed result.
A command, write, unknown tool, permission request, ambiguous tool ID or missing result stops automatic recovery.
This limits the effect of a model repeating a previous action. A continuation can still request another read.
Both transcript readers hide the automatic inputs and intermediate warnings while preserving user messages,
tool results and specific errors. Cancellation takes precedence over the warning. A missing model stays a user error.

If recovery stops or exhausts its budget, the remaining warning is a `transient` error with
`turn_error_code: "runtime_retry_stopped"`. The manager, scheduled runs and Inbox respect that decision so
the same input does not start a second round of automatic retries. The user can still continue manually.

**Gemini API key provider** (#13762). agy can run on a Gemini API key (`"modelProvider": "gemini"` in agy's `settings.json`, with
`GEMINI_API_KEY` and, for a self-hosted gateway, `GOOGLE_GEMINI_BASE_URL`) instead of a Google sign-in. The companion is in this mode when
`PERSONA_AGY_MODEL_PROVIDER=gemini` is in its environment, or, when that is unset, when `<agy config>/settings.json` says `modelProvider: gemini`
(`PERSONA_AGY_MODEL_PROVIDER=oauth` forces the sign-in).

For a Persona-managed Antigravity launcher, set the key and gateway address on that launcher and select it for both
model discovery and sessions. The node sends its settings to the local companion for each request. Each channel has
its own model catalog and ACP pool (see `server/internal/node/agybridge.go` and `docs/integrations/launchers.md`).

If a session starts but listing models reports `GEMINI_API_KEY is not set`, check where the key is set (#30782).
An `--agy-bin` wrapper can export the key for the CLI it starts. The companion itself calls the gateway, so it cannot
see exports made in that child process. When starting the companion yourself, put `GEMINI_API_KEY` and any
`GOOGLE_GEMINI_BASE_URL` in its environment and point `--agy-bin` at the CLI. Both processes then inherit the same
configuration. Keep secrets out of command arguments and logs.

In this mode:

- Every `agy acp` process is authenticated with the ACP method `gemini-api-key` right after `initialize` (when agy offers it), which reads the key from
  its environment. `--settings` is not needed for `agy acp`; without that `authenticate`, `session/new` answers `Authentication required`.
- The model list is agy's ids that the provider serves. `agy --settings '{"modelProvider":"gemini"}' models` lists agy's whole built-in catalog
  without a sign-in, and `session/set_model` refuses ids that catalog does not have, so the companion keeps an id when `GET {base}/v1beta/models`
  (header `x-goog-api-key`; the Google endpoint when no base is set) has a model of that name or of that name without agy's effort suffix
  (`-low`, `-medium`, `-high`, `-xhigh`, `-max`). The models agy's own sessions report are not published in this mode. A provider that cannot be
  reached or has none of agy's ids is an error in the model list, never the built-in catalog.
- There are no account quota windows: the native quota read is skipped, and one line (`agy usage windows: not available with a Gemini API key provider`)
  is logged.
- The companion passes the key to agy through its environment. Log lines (the companion's own and agy's stderr) have it replaced by `***`, and
  provider errors carry neither the key nor the address. It is in no item, in no `runtime.hello` and in no file the companion writes.

The CLI companion runs the **Antigravity CLI (`agy`)**. When `personad node`
runs (`--attach` or `--stdio`), `agy` is installed, Node.js 22.5+ (`node:sqlite`) is available, and no external `agy`
runtime is connected on `runtime.sock`, the node automatically writes out the embedded `persona-antigravity-runtime`
package and supervises `antigravity/companion.mjs` (passing `--no-update --parent-stdin`, and its own program as
`--personad-bin`), yielding whenever an external
`agy` runtime connects (`server/internal/node/agybridge.go`). The companion runs in a stdio session host runner of
its own (`server/internal/node/sessionhost_external.go`), not as the node's child, so `--parent-stdin` watches its
runner: a node update's hot exit lists it as a companion of the handover snapshot, with its instance and `runtime.sock`
registration as adapter state, and the next node process's bridge takes it over under the same instance instead of
starting another one, so its agy turns go on. New starts are never refused while a restart waits; a companion taken
over from an image that carried another package is replaced once it is idle. The built-in package is unpacked under the separate
`runtime-packages/persona-antigravity-runtime-builtin/<hash>/` store, so its cleanup never scans external companions'
generations or changes their `current`. The sibling layout also keeps built-in files out of legacy external-store pruning. Go writes and pruning use the same `.install.lock` and process-start identity format as JavaScript registration, so a reused PID cannot strand a lock or inherit a lease. The node reserves the generation with its own process lease before launching the companion; a cached launch refreshes that reservation and retries cleanup. Once the companion registers its own lease, it releases the node's reservation for that generation. Reserving a newly launched generation also removes this node's reservations from other generations, which is necessary after a Unix `exec` upgrade retains both PID and start identity. This closes the window before the companion can register its own lease, while idle generations and dead-process leases remain reclaimable. The node resolves `agy` when it starts the companion and
looks again every 30 seconds while it runs (#14533): when the path or the file there changed (replaced by an update,
installed elsewhere, removed) and two looks in a row agree, it restarts the companion on the `agy` found now, waiting
while one of its sessions is working or a call to it is pending (the old file keeps running until then). A session whose
turn ended still counts as working while finite background work it started runs in the companion's `agy acp` (a
command, workflow or subagent the companion matched to its call, #17200); an agy `schedule` (kind `monitor`) does not,
as a cron job never ends, and neither does a task the companion could not match to its call (kind `shell` with no
command line), which the row cannot tell from a schedule, so a one-shot timer or an unmatched task is still stopped by
the restart, as before. That wait has
no deadline, so a background command that never exits holds the restart until it is stopped; the handoff to an external
`agy` runtime waits for the same work at most 5 seconds, as for a working turn, then stops the companion. The node sees
only the sessions the companion lists (its recent ones) and at most 50 running tasks each, so work outside those limits
does not hold the restart yet; a drain signal from the companion is the follow-up. You can also start
`node integrations/antigravity/companion.mjs` manually from the repository root, or install into the runtime package store
with `node integrations/antigravity/install.mjs` and supervise
`node ~/.persona/runtime-packages/persona-antigravity-runtime/current/antigravity/companion.mjs` under launchd / systemd.
When run from that store without `--no-update`, the companion reports `persona-antigravity-runtime` in `runtime.hello`,
installs the version `personad` carries as the new `current` ("Auto-update (optional)" above), waits for active ACP turns,
availability probes, rewinds, phone permission cards and finite background work to finish, then stops `agy acp` and exits so
its supervisor restarts it on the new code; direct launches outside the store leave self-update off. Finite background work
is what the node's drain counts above, found in every session an `agy acp` process has loaded; the companion's own check for this wait is `acpProtected(acp, true)` in `integrations/antigravity/lib/runtime.js` (the node-side `agyFiniteBackground` in `server/internal/node/agybridge.go` only reads the session rows the companion reports): a
command matched to its call, a workflow, a subagent, never a `schedule`, and only tasks started after that process did
(#17138), since stopping the process stops them all; an unreadable summary database counts as work, as in the
stalled-prompt recovery. `updateDrainMaxMs` (10 minutes by default) still bounds that wait. The same work keeps the
process when it would be replaced for being stale (such as after agy reported a sign-in error; a new sign-in still
replaces it once `signInGraceMs` ends — 10 minutes by default, configurable via `PERSONA_AGY_SIGNIN_GRACE_MS` — so healthy
running turns finish cleanly while idle old-account workers recycle immediately) or when an Assistant switches
channel, and the next turn runs on the old process until the work ends (#17200). The companion connects to the node's runtime
socket, lists CLI transcripts, and uses `agy acp` for terminal-less session creation, sending and interruption. It can also
serve as an assistant backend through the optional assistant contract above. It requires an installed, authenticated `agy`
with ACP support; `--agy-bin`, `--agy-dir`, `--personad-bin`, `--socket`, `--no-update` and `--parent-stdin` override the
executable, CLI data directory, node program, node socket, automatic updates and parent-pipe shutdown. When `--agy-dir` is passed explicitly, the companion also sets `ANTIGRAVITY_CLI_CONFIG_DIR` for its spawned `agy` child processes (`acp` and `models`) so discovery, ACP sessions, and transcript reads share the same directory.
On macOS the node-supervised native sign-in can require a local HTTP or HTTPS forward proxy. Put its URL on a single
line in `agy-proxy` beside the node runtime socket (normally `~/.persona/agy-proxy`, or under `PERSONA_HOME`).
Use a loopback address such as `http://127.0.0.1:<port>`. The port is configurable. The setting is read when the
companion starts and lives outside the versioned runtime package. Remove the file to restore inherited proxy settings
at the next companion start. An empty, unreadable or invalid setting fails closed. Embedded credentials and remote
proxy addresses are unsupported.

With the file present, native `agy models` and `agy acp` override ambient proxy and bypass variables. A TCP check
reports a stopped proxy before launching a request. A macOS per-process network sandbox restricts the CLI and its
descendants to outbound IP connections to the loopback proxy port, including retries on a live ACP session.
Unix sockets, ACP stdio and the companion's connection to AGY's local API continue to work. Tools started by a guarded
AGY process must also use the proxy for outbound IP traffic. Other runtimes, shell sessions and managed provider
channels retain their own networking. On systems without this macOS enforcement, an explicit setting returns an error.

To run an additional companion instance alongside the default `agy` companion (for example, a wrapped `agy` executable or separate configuration directory), pass a distinct `--runtime <id>` (default `agy`), and optionally `--launcher <name>` (default `<runtime>`), `--display-name <label>` (default `Antigravity`), `--prefix <prefix>` (default `<runtime>-`), and `--assistant-for <launcher>` to point a non-assistant Agent launcher at this companion in the main-chat picker. Custom runtime IDs keep `agent: "agy"` and do not cause the node's built-in `agy` companion to yield.
The companion always sends `companion_source`, `companion_hash` and `companion_version` in hello, and the local instance also sends `data_dir`, the agy directory it runs `agy` with (`--agy-dir`, else `ANTIGRAVITY_CLI_CONFIG_DIR`, else `~/.gemini/antigravity-cli`): with it the node can tell an external companion on its own agy sign-in, whose launcher API purposes may then run on (`docs/assistant/model-config.md`, "Running API purposes on a launcher (#5823, #12027)"). `--companion-source` / `--source` override the source; otherwise `--parent-stdin` selects `builtin`, and standalone launches select `external`. When the node carries an embedded `persona-antigravity-runtime` package and supervises companions, an external `agy` companion whose `companion_hash` differs from (or is omitted compared to) the node's built-in package hash does not displace the built-in companion: if `runtime.hello` advertises self-update support for `persona-antigravity-runtime` with a differing hash (installed in the runtime package store without `--no-update`), the node accepts `runtime.hello` in update-only mode (`hub: false`, not registered as the active `agy` runtime) with the package `update` offer and serves `runtime.package` on that connection so the companion can install the node's version and restart onto the matching hash; otherwise (no `package`, `--no-update`, direct checkout launch, or unrelated package) the node refuses registration with `runtime_conflict` so the built-in companion keeps precedence. Media-guard hooks prefer executable Homebrew or PATH Node.js paths outside `/Cellar/`, preserving symlinks across upgrades.
Models come from authenticated `agy models` discovery and ACP session metadata. The companion discovers the catalog once
at startup. `models({launcher})` reuses the cache within its five-minute TTL. Discovery runs again on demand after the TTL
expires or when the picker requests `models({launcher, refresh: true})` (`caps.models` and `launchers.models`, #15253).
Once a catalog has been discovered, an unforced lookup after the TTL answers it at once and the discovery it starts
refreshes it for the next lookup: a cold `agy models` takes seconds, longer than the manager's 3-second model checks
allow (#35382). Until the first discovery succeeds, and after a sign-in change, lookups wait for discovery; a forced
refresh always waits.
The companion leaves periodic refresh disabled because each refresh cold-starts `agy` and signs in again (#18722).
Discovery never sends a prompt. The native settings file determines the advertised
default. New sessions and availability checks explicitly apply that model through ACP, since ACP may ignore the
settings file when choosing its initial model. An idle conversation resumed on a fresh ACP connection also applies
the configured model before its first prompt. An explicit caller model takes precedence, and an acknowledged model
choice stays in effect on that connection. Reading history does not change the model or resume the session. An
unavailable catalog returns the native error instead of advertising a built-in model list.
A CLI whose stored sign-in expired long ago does not fail `agy models`: it hangs. The companion kills it after 25 seconds
and reports that the sign-in may have expired and that running `agy` once on the computer signs in again; each
discovery in a row that times out doubles the backoff for unforced lookups (from five minutes up to an hour), while an
explicit `refresh: true` retries immediately and a successful discovery clears the backoff (#11106, #15253). Whether a
call that sends no prompt can refresh such a sign-in is not established: a `agy models` run refreshed a token close to
its expiry, but one expired for months stayed hung until a prompt in print mode signed in silently.
One `agy acp` process can keep the model list it had when the account's plan lapsed or the CLI signed out (#10368), so
a session's model list replaces the catalog only when its ACP process started after the latest successful discovery
began. When ACP rejects a model as unknown and a fresh discovery lists it, the companion replaces the ACP process and
runs the start, model change or availability check once more. Every runtime call, turn and native read that uses ACP
holds a lease for its whole run, and the process is replaced only when no lease other than the caller's, ACP request
or permission card is open. That last check and the replacement run without an await between them, and calls that
arrive during a replacement wait for the old process to exit and start on the new one. A replacement that rejects the
same model is not replaced again while the catalog stays the same. A successful discovery after one that found the CLI
signed out replaces the ACP process the same way: at once when nothing uses it, otherwise before the next start, send,
model change or check that finds it idle.

Assistant ACP workers stay warm for 25 minutes, scaling their default idle cap from available system memory and usable
CPU cores: the smaller of 1 worker per 1.5 GiB available (1 per 3 GiB total RAM on macOS, where `os.totalmem()` is
used instead of free-page counts) and 2 per usable core, clamped to 1–24, fallback 4 when memory cannot be read.
Under live low-memory pressure on Linux and Windows (below 25% of startup available memory capped at 3 GiB, or below
1 GiB available), the auto-sized cap tightens immediately and sheds idle workers down to 0 below 1 GiB so low-memory
hosts and containers do not OOM. When auto-sized, capacity eviction applies hysteresis: a short grace window (default
`min(60s, idleMs / 4)`, up to 10 minutes via `PERSONA_AGY_ASSISTANT_CAPACITY_GRACE_MS` / `assistantAcpCapacityGraceMs`)
and a bounded burst hard cap (`softCap + max(2, floor(softCap / 4))`, up to 64) avoid churning sessions that just
finished a turn while keeping memory strictly bounded; live memory pressure collapses the burst and grace window to 0.
The reaper checks at least every five seconds (or faster when a shorter grace window is configured), retires stale and
idle-expired workers before evaluating capacity, and prefers retaining watched foreground sessions over ordinary
sessions and isolated Inbox/Guest sessions (oldest `lastUsed` first within each tier). Active turns, permission
requests, leases, forks and native/background work remain protected; this bounds idle retention, not active
concurrency. Operators can override `PERSONA_AGY_ASSISTANT_IDLE_MS` (0 disables age eviction, maximum 24 hours),
`PERSONA_AGY_ASSISTANT_MAX_IDLE` (0 retains no eligible idle workers, maximum 64; explicit overrides default to 0 grace
so capacity eviction is immediate unless `PERSONA_AGY_ASSISTANT_CAPACITY_GRACE_MS` is also set), and
`PERSONA_AGY_ASSISTANT_CAPACITY_GRACE_MS` (0 disables hysteresis, maximum 10 minutes). The runtime API equivalents are
`assistantAcpIdleMs`, `assistantAcpMaxIdle` and `assistantAcpCapacityGraceMs`; invalid values use the defaults.

On Unix, a dedicated Assistant worker resuming a known conversation reserves an empty, private launch directory at
a stable path. This keeps the process workspace entry in Antigravity's prompt stable across worker restarts. The ACP
session still receives its own workspace directory, and a fresh `persona-agy-*/native.log` stays discoverable by the
node's usage probe. The launch path is released with the worker. Session creation, shared Agent workers, Inbox and
Guest workers, and launches that cannot safely reserve the stable path use a fresh temporary launch directory.
If that temporary directory is deleted or replaced while its `agy` keeps running, the worker is stale: the runtime
replaces it as soon as no turn or background work runs on it, and until then the client recreates the directory (only as a
new directory of its own) so Persona MCP receipts still work; the native log does not come back (#32251).

Before any cold ACP start, or native CLI model discovery, the companion waits for other recently started active turns
and native RUNNING conversations in its data directory to settle (idle pending permission prompts never block cold
starts), polling every 100 ms for at most 1 second by default (`PERSONA_AGY_COLD_START_GATE_MS` / `coldStartGateMs`
overrides the window; 0 disables it, maximum 15 seconds). Turns already running longer than the courtesy window do not
delay new starts, concurrent cold starts coalesce onto one deadline, and after a busy stretch hits the courtesy timeout,
further cold starts skip the wait while activity stays continuous, backing off up to 15 minutes (`15x` base cooldown)
until activity goes idle again. Concurrent requests to one worker share its startup
with caller refcounting; stopping, `rpc.cancel`, or `timeout_ms` expiry aborts only once the last caller leaves without
spawning, and any undelivered session created during a cancel race window is cancelled, closed without cold-spawning,
persisted closed, and retired if its shared worker is otherwise idle. Existing turn receipt and working-state publication continue before execution; structured
`agy_cold_start_gate` logs distinguish waiting, idle release, timeout and `skipped_sustained`. At timeout the start
proceeds even if work remains: this reduces agy restart-revival collisions but cannot guarantee mutual exclusion.
External CLI starts and other companions still require an upstream live-process lock. Shared Agent workers retain their
existing five-minute idle deadline, scale their default cap `PERSONA_AGY_SHARED_MAX` from available system memory
and CPU (the smaller of 1 worker per 2 GiB and 2 per usable core, clamped to 1–64, fallback 4; #23413), report the
pool's limit and occupancy to the node (`runtime.pools`) so the hub's admission gate waits while it is full, fail fast with `agy_pool_full` after `PERSONA_AGY_SHARED_ADMISSION_WAIT_MS`
(default 5 seconds) when all slots stay busy, and cut over live to an updated `agy` binary (`runtime.binary_update`)
while active turns finish on their existing workers.

A sign-in with another account while the CLI stays signed in triggers neither of those, and an `agy acp` process keeps
the account it read at startup and writes it back at every hourly token refresh (#17860). Each native OAuth ACP process
(shared, per-channel or assistant) therefore remembers the stamp of the CLI's sign-in it started under
(`lib/sign-in.js`): which account the stored token belongs to, as hashes of its `id_token_email` and refresh token, read
from `antigravity-oauth-token` and, on macOS, the login-keychain item (`-s gemini -a antigravity`). The stamp is the
account, not the write: agy rewrites the token at every hourly access-token refresh, which changes the file's metadata
and the keychain item's dates for the same account, and stamping those replaced every process each hour (#20670). The
companion reads the item's dates without its secret, and reads the secret (`-w`) only after the dates changed; it keeps
only the hash. A secret that cannot be read falls back to `cdat` initially and recovers once `-w` succeeds; while `cdat`
is unchanged, transient `-w` read failures preserve an already-resolved identity without advancing the cached dates and retry `-w` after a bounded cooldown (60 seconds). The warm model.run worker's key uses the same
identity (`server/internal/node/agentexec/agy/account.go`; the node-only GOOS/keychain composition `agyEffectiveSignInStamp` lives in `server/internal/node/launchercheck.go`). The
companion compares the stamp every 15 seconds while a process runs and before each call; a change makes the processes
that started under the old stamp stale. A sign-in error such as "please sign in" marks the affected channel's
processes stale at most once every five minutes. "Verification Required" only marks the reporting process.
Quota exhaustion (`RESOURCE_EXHAUSTED` or `usage_limit`) alone keeps the workers and their loaded sessions
intact, even if the credential stamp is unavailable (#19409). A stale process is replaced by the
reaper as soon as it is idle (no lease, request, permission card, running turn or background task), or before the
next call that finds it idle; it is never replaced under a running turn. Interactive `agy` sessions in a terminal that
are still on the old account keep writing it back; that is the CLI's behavior, and Persona follows whatever the CLI is
signed in with at the time.

For enforced read-only, Assistant write-boundary, Inbox and Guest workers, the companion supplies its own
`--settings` before `acp`. It removes inherited settings, mode and skip-permissions options from the worker arguments,
including single-dash and inline forms. Other options such as `--sandbox` stay in place. Ordinary workers keep their
original arguments. Enforced read-only still requires a separate worker with the node's OS sandbox.

Idle sessions can switch model, thinking level and permission mode through ACP. Native configuration updates determine
the displayed model and effort. Each accepted field is published even if another field fails, and failures reach the caller.
`auto` keeps native safe-operation approval when agy accepts it. If agy applies `default` instead, the companion changes
to `bypassPermissions` through agy's `accept-edits`, answers later permission requests automatically, publishes that final
mode and adds one reloadable notice through the existing localized runtime-notice path. A session's explicit mode remains
authoritative over later settings-file changes. A mode taken from agy's settings is read again on each session projection
and applied again before the next prompt, so changing `agentMode` needs no companion restart. External session models stay
unspecified until native metadata is available. Session discovery does not resume them.
An Antigravity CLI from before `session/set_mode` answers it with -32601 (#14533): a request for `default` is then a no-op
(the session is already in the CLI's own default), and any other mode fails with "This Antigravity CLI (agy) is too old to
switch to the … mode … Please update agy.", which launcher health classes as `cli_outdated`.

In Full access (`bypassPermissions`) the companion answers agy's permission requests itself, with one exception: an
Assistant conversation's Bash (`run_command`) still goes to the node when the node advertises `assistant_command_gate`,
so the shared command gate can apply deny rules and mint one-use grants for proxied calls; in a local, non-Inbox Full access conversation it asks for nothing (#25228).
Operators who want Full access to cover that Bash too can set `PERSONA_AGY_ASSISTANT_COMMAND_GATE=0` (or `false`, `off`,
`no`; runtime API `assistantCommandGate: false`). The companion then answers it with allow once, never allow always,
without asking the node, so a command that needs a one-use proxy grant fails instead of asking for confirmation. Other
modes still ask the node with the session's mode, Inbox and Guest conversations keep their own gates, and the gate stays
on by default.

Availability checks use optional `check({launcher, cwd, prompt})` (`caps.check`) through the companion's authenticated
ACP client. They switch the probe session to `default` only when `session/new` lists that mode (or lists none), and a CLI
without `session/set_mode` skips the switch. They run the existing one-word probe, cancel tool permission requests, and close their temporary session
on success, failure or timeout. Completed probe workspaces stay out of the user inventory after companion restarts.
The runtime bounds native calls to a 75-second budget, followed by bounded session cleanup. Older runtimes keep the
node's shell check. Shell and managed launchers keep their own execution context.

A chat gets Persona's MCP server, named `persona`, through ACP `mcpServers`. Regular Agent chats can also get
`persona_a2a` with a session-scoped ticket. Both run the node's own program as `<program> mcp`: the node names it with
`--personad-bin`, and a companion started some other way takes `personad` from a state directory's `bin`, or
`persona-node` beside it, the name a Persona Link install has (#14582). Local companion turns report a setup error
if the node program cannot be found. The companion logs the missing program once at startup. `agy` defers tools over its
declaration budget, largest first. Older builds cannot call deferred tools on servers passed through ACP, so `persona` runs behind
`integrations/antigravity/mcp-proxy.mjs`, which adds a small `persona_call` tool that calls any Persona tool by name
(#7333). The proxy declares only the tools larger than `persona_call`, so it is always the smallest declared and never
the one deferred, however many small tools connectors add (sizes are what agy declares of a tool: its name, description
and input schema). The others stay callable through it: `persona_call` with no name lists every tool, and those left out
with their description and arguments (#10756). Local verified setup uses the proxy in the companion's leased
generation so both ends use the same receipt format. Other setups resolve `<store>/current/antigravity/mcp-proxy.mjs`
when available. The proxy is self-contained across package pruning. It retains enum constraints that are nonempty
arrays of nonempty strings for Gemini, and clips large tool results at UTF-16 character boundaries.
Results past 9600 bytes (`PERSONA_MCP_RESULT_MAX_BYTES`) keep their head and tail around a marker. Before that guard can
cut a read a second time, the proxy lowers a larger `max_bytes` on `conversation_read`, `agent_read`, `a2a_read`,
`agents_list` and `kb_get` to 600 bytes under the cap, so the tool's own notice (what was left out, the offset to read
on) describes what the caller sees, and puts `[max_bytes N lowered to M: …]` first in the result (#31561).
For assistant sessions, when the upstream catalog marks core tools with `_meta["anthropic/alwaysLoad"] === true`,
the proxy declares only those always-load tools (larger than `persona_call`) and keeps deferred tools reachable through
`persona_call`; when all tools carry `alwaysLoad` (e.g. `assistant.load_all_tools = true`) or none do (older servers),
it falls back to declaring every tool larger than `persona_call`. For non-assistant Agent sessions (`--agent`),
the proxy prioritizes core task, leader and supervision tools and caps secondary declarations within the eager budget so
`agy` does not evict leader or supervision tools while keeping secondary tools reachable through `persona_call` (#15822);
`persona_a2a` stays on its separate scoped server. When `personad mcp` advertises server-side tool folding
(`persona_tool_call` and `persona_tools_search`, #23568), compact tool lists pass through with only schema cleaning,
while oversized folded cores (such as the leader core exceeding Agy's declaration budget) are trimmed to the 26 KB
weighted budget with both meta-tools kept strictly smaller than every other declared tool (#10756); withheld core tools
are merged into `persona_tools_search` (and `work_tools_search` / empty-name `persona_call`) responses and rewritten
from `persona_tool_call` / `persona_call` into direct upstream `tools/call` requests so server-side per-name rules and
gates keep working without deadlocking (#25770). agy 1.5.26 and later load an ACP server's tools lazily through
`call_mcp_tool` and refuse a name missing from its `tools/list` ("tool X is not enabled for server persona_<hex>"), so
for them the proxy passes a folded list through whole, with schema cleaning only and no eager-load hint. The companion
hands the proxy the version agy reports in its ACP `initialize` reply (`agentInfo.version`) as `PERSONA_AGY_VERSION` on
the `persona` server's `mcpServers` entry; an older, unknown or unreported version keeps the trim (#31520).

Ordinary local sessions get an ACP identity before their first Persona MCP discovery. A managed prompt requires
the current ACP worker and a nonempty tool list from its Persona proxy. A preload timeout or failed discovery
triggers up to two resumes on the same worker within a 15-second recovery budget, then a retryable setup error.
Before each reconnect the companion polls the current receipt for up to two seconds (25 ms interval); under a
loaded host after a cutover, spawning `mcp-proxy` and completing `tools/list` can take several seconds, so the
first check is immediate and a late pid confirms without another resume. Reconnect backoff is 500/1000/2000 ms
(last entry reused), capped by the remaining budget.
agy starts no MCP server while it cannot fetch its account settings from Google, so when the failed preload's native
log shows `failed to get load code assist response`, the reason is `google_unreachable`: each retry first waits for
agy's next successful settings fetch (`loadCodeAssist Trace`) or an even share of the remaining budget, and the final
error says Antigravity can't reach Google (data `reason: "google_unreachable"`, worded by the hub in every language,
#31745). An agy process that started offline logs `Plugins disabled by admin controls: true` and never starts the
session's MCP server later, even after a later `…: false` line (agy 1.5.32): such a worker's unconfirmed discovery
marks it stale for the idle replacement path, as a warm worker's does (#33248, #34285). A cold worker with no loaded
session on the shared process (the pool reuses one worker per channel+cwd across sessions) and no plugin-control line
is also flagged once after its bounded recovery, so the same bad process cannot keep failing every later resume; the
marker is consumed by the existing idle/busy-guarded replacement path. If another session is already loaded on that
worker, the cold marker is withheld to avoid dropping its live MCP connection. To avoid an unbounded replace loop
when tools genuinely cannot start, at most two distinct cold generations are flagged, after which new generations
wait ten minutes before another round; successful discovery resets the budget. The generation/cooldown ledger is
keyed by the stable worker identity (assistant id or channel+cwd pool key) and held outside the client, so retiring
and rebuilding an assistant-bound or non-default pool worker cannot reset the bound. The newest admin-control line
still saying plugins are disabled always withholds the cold marker. The next
independent turn after compaction checks a fresh list. Guest and Inbox workers complete attestation
before MCP attachment. A completed model turn can also resume native OAuth recovery from its outage pause
(#21466). If interactive authentication times out, the companion replaces that worker.

With `assistant.sota_tool_surface` enabled, compact catalogs in the main conversation and direction chats use the budget declared to Persona
and the proxy forwards every selected tool with Antigravity's eager-load hint. Antigravity refreshes its list after
`notifications/tools/list_changed`, which only a conversation without an opening record gets. A turn that has already sent its model declarations can still call a newly opened
tool through `persona_tool_call`; subsequent turns can use the tool's original schema directly.

A role-bearing task start targeting the Companion (including read-only and explicit `agy` host starts) uses `defer_mcp`
as described under "What to implement": the real ACP session id exists and the task's role link is committed before the
first MCP attach and prompt, and deferred activation preserves separate `task_instructions` and `task_attachments`, so
that first catalog already has the correct leader or worker scope (#15327, #15822).

Implementation: `integrations/antigravity/lib/runtime.js`, `integrations/antigravity/lib/acp.js` and `integrations/antigravity/lib/policy.js`.

For assistant supervision and frozen per-conversation opening instructions (`caps.supervision_policy`, #11173, #42159), the companion stores each session's policy and opening block in an isolated directory `<agyDir>/persona-supervision/<rawId>` outside `~/.persona/assistant` and attaches it to that session through ACP `additionalDirectories` (verified against `initialize`'s `agentCapabilities.sessionCapabilities.additionalDirectories`). `agy` loads both `AGENTS.md` and `GEMINI.md` from each directory in `additionalDirectories` directly into `<user_rules>` on every turn (24,000-byte per-file cap), so content above 24,000 bytes splits across `AGENTS.md` and `GEMINI.md`, and content above 48,000 bytes overflows into `p2/`, `p3/`, ... subdirectories (up to 16 part directories / 768 KB total, each file `<= 24,000` bytes, passed via `policyDirsOf`), while shared `~/.persona/assistant/AGENTS.md` stays a constant stub and concurrent chats stay isolated. A directory once attached stays visible to the later sessions of the same `agy` process too (agy 1.5.14, #12883). So the isolation rests on each Assistant conversation running in its own ACP process (`acpFor`) while ordinary Agents share another, and a policy directory is never attached on the shared process. Policy updates and demotions (`""`) synchronize atomically (removing stale overflow `pN/` parts when content shrinks) and reload the session via `session/resume`. `agy` reads the rules again on every turn: a rewritten file applies from the next turn, and a directory removed and left out of the resume no longer applies (agy 1.5.14, #12883); busy role changes are refused with `busy`; missing ACP `additionalDirectories` support, unwritable directories or oversized policies fail closed with `assistant_supervision_runtime` before any prompt runs; and `session.close` removes the session's policy directory.

Live text belongs to the ACP prompt currently executing. Queued prompts acquire the stream when they start, with an
empty boundary. A tool call ends the current text message, so the next message replaces its words in the live slot.
Each prompt clears its live text on completion, including when another prompt is queued.

An unsolicited ACP update after a delivered reply opens its own exchange before streaming text. In an exported
Antigravity transcript, a `SYSTEM_MESSAGE` after a completed answer marks the same boundary once the model
resumes before the next owner input. Multiple notifications for that resumption share one generic `wake` notice.
The notice shares the first resumed activity's sequence, ahead of its content. Its ID derives from the preceding
delivered native answer. Private scheduling text stays in the export. If ACP observed the wake and its matching
reply lands without a scheduling record, the companion records the two native step fingerprints in the conversation's
`.persona-observed-wakes` file. The companion and terminal pane can then reconstruct the same exchange on
reconnect or restart. A read-only conversation keeps this evidence for the life of the companion. An older export
with neither a scheduling record nor an observed boundary retains its original grouping.

While a conversation is watched, the companion polls its native export every 400 ms. Persona-owned ACP turns reuse
their existing poll. Unwatch, disconnection and shutdown release the watched poll. Native records that update an
existing step carry a stable content revision in the history token, so a response completed at the same sequence
replaces retained content. Ordinary appends preserve that revision and continue through incremental item batches.

Until the native export catches up, a Persona-owned prompt's steps come from ACP: the sent message, thinking, tool
calls and results, and the settled reply; a background wake's steps the same way. While they only grow they keep the
conversation's history token, so a send and every live update arrive as appends and clients keep their page (#12014).
Their item IDs are not the export's, so the token changes once when the export replaces them, or when an interrupt
drops some (a send that takes over a running wake included). The token that follows is written to the conversation's
`.persona-history-epoch` file before the first such step shows, so a restarted companion never reports the token
clients hold those steps under, and an idle conversation keeps its token across restarts. Where that file cannot be
written, the token changes as soon as such steps appear.

Session inventory, watch cursors, item pages and live item pushes read `transcript_full.jsonl` when available.
Antigravity Agent and Assistant sessions publish waiting messages in `Session.queued`, using an empty string for a
photo-only message. Send Now cancels only the active prompt and starts the next queued message when it settles.
Interrupt cancels the active prompt and clears the queue.

Once Antigravity returns `queued: true`, the companion owns the input (#17774). It flushes a private queue file
in the conversation's brain directory and replaces it atomically before acknowledging an enqueue or an edit.
The file is scoped to the runtime, launcher and session prefix. It holds the ordered text, pictures and client IDs.
It excludes environment variables, context, policies and credentials. A write failure leaves the old queue intact.

After a restart the queue is visible again. Send Now can resume plain inputs in order when their execution
settings still match. For requests that need fresh context or authorization, including the main Assistant's write
policy, use Edit to return each input to the composer and resend it with the current settings from the node.
For several such inputs, take them back and resend them in order, then use Send Now once all are refreshed.

A turn failure or interrupt notice the companion records for a prompt is also written to a bounded, atomic
`.persona-prompt-notices` receipt in the conversation's brain directory (mode 0600). Each entry keys the notice to the
explicit input ordinal, start time and prompt digest. The companion and the node's local transcript reader reload the
receipt after a restart and emit the notice at the tail of that turn, after its tool work and before the next
non-steered user input, so the client keeps it with the exchange instead of reporting an empty response.

Before writing a queued prompt to ACP, including a steer into a running turn, the companion saves a dispatch
marker. If delivery is uncertain, the input stays visible for review. Its zero-based index in `Session.queued`
appears in `queued_unconfirmed`. Send Now and automatic handoff skip these inputs. Check the conversation before
using Edit to recover one or Delete to withdraw it. A review edit can include `expected_queue` and
`expected_unconfirmed` so a late receipt cannot shift a different input into the selected position.

**When Send Now cuts a turn.** Antigravity answers `cancelled` for a message it has taken, always: of 118 messages cut right
after they were sent (CLI 1.6.4), all 118 were in its own database, and the model got them with the next one. But 104 were
missing from its export for good, because an input is written there only 20 to 60 ms after it was sent. The companion reads
the export, so such a message would vanish from the conversation although it was read. Two rules keep that from happening:

- Before Send Now cuts, it waits until the export shows every message of the running turn (`awaitExported` in
  `lib/runtime.js`), at most one second for a turn, before and after its cut together. A turn that ends or is stopped
  meanwhile is not cut, and neither is one when the message Send Now was pressed for was withdrawn. Stop never waits.
  A message from the queue that is still being prepared is let out first in the same second, so messages go in the order of the
  presses, also after a restart. One that takes longer than that to prepare goes behind the message pressed after it.
- After any cut, the next requests wait until 100 ms have passed, and go out in their order (`prompt` in `src/acp.js`). A cut
  that arrives just as the turn ends hits the request that follows within some 10 ms.

A message from the queue that was cut and that the export still does not show stays in `queued_unconfirmed`: it was
probably read, so it is not sent again, and the next ones go on. One that was sent directly is not listed there. A message
that Send Now cut before it was written goes back to the queue, behind the one Send Now was pressed for, unless its sender
heard that it was not sent. A message belongs to a sender that still waits for its answer, or to the
queue (`promiseForEntry`). One in the queue stays there until it goes out, is withdrawn, or a turn's setup is refused for good.
That drops every queued message without a channel of its own, with the error on the row (`refuseQueued`).

An explicit native user input with a matching client ID clears the marker and payload. Without a client ID, a
completed input is recognized by what it says and when (`claimSteps` in `src/queued-inputs.ts`): the same normalized
text without the characters nobody sees (zero-width spaces and joiners, which Antigravity leaves out), as many photos,
and a timestamp from the second of the write to a minute later. Its ordinal and step number do not count: both can
shift. Each message that waits for its receipt remembers every other send of the same words, from the queue or directly:
all later ones, those of the minute before, and those into a turn that still ran (`others`). So a lost message is never confirmed by the record of another
send. Sends less than a minute apart take one input each, in the order they were written; with more or fewer inputs than
sends none is recognized. A message without words goes by its photos. An input at the expected ordinal, after the saved
step, at or after dispatch, is still accepted when no other send of the same words can have left it, or when there is an
input for every send. Each photo requires the same media type and exact bytes from the native export or a readable
local file.
The hub and the node do not wait for an unconfirmed message (`proto.WaitingQueued`): supervision, relays and messages
from other Agents go in past it, and the conversation patrol does not take it for a stuck queue. It still counts as
queued where the hub archives, compacts, continues or switches a conversation by itself, and where it settles or
recovers a task.
The companion keeps the last 512 confirmed or withdrawn client IDs to suppress retries after a restart. Among them is a
note for each message of the last minute, from the queue or sent directly: a digest of its words, the time and the
number of photos, no text. So a restart does not forget what else can have left an input. The file exists as soon as a
message was sent. A branch ignores a copy of the file that names the conversation it came from.

An explicit `/compact` settles (`session.compaction.settled`) as soon as the export shows a new completed `CHECKPOINT` (#28400).
For local Antigravity maintenance the node sends bare `/compact` when the generated `AGENTS.md` already
contains the configured instructions. agy otherwise treats text after the command as a question to answer.
When instructions must travel inline, the node marks the command with `compact_only: true` so the companion
can cancel the extra reply after the checkpoint. A real question or a steer keeps its reply. Messages arriving
during cancellation wait for a separate turn (#32861).
For automatic compaction the node sends `silent_compaction: true`. The companion reports `session.compaction.checkpoint`
to let waiting input reach the queue, then settles when the prompt finishes or a new message is successfully steered
into it (#31119). This keeps the previous reply and timestamp in the session list while agy runs tools or acknowledges
the checkpoint. A runtime without checkpoint notifications releases waiting input on settlement. Input waits only for
a compaction close to the model's hard limit: one the node starts at an Assistant conversation's turn end below it
lets input reach the queue at once, before the checkpoint (#35565;
see `docs/assistant/assistant.md`, "Antigravity idle compaction").

For a task already loaded on a local Antigravity ACP worker, `capabilities.idle_compact_if_full` lets
`agent_send` and wait wakes request checked compaction with both `compact_if_full: true` and
`require_idle_compact: true` on `session.send`. Without that announcement, managers send ordinary task input.
Older managers send only `compact_if_full` on nearly full wakes. That flag alone remains best effort on Agy,
including terminal panes and busy tasks. The companion confirms it has the worker and the node checks
ownership and safe idle state. Older nodes or companions, remote agents, terminal panes, unmanaged
sessions, tasks with a pending model change or a remapped rewind history, and busy or stopped tasks
omit the capability. Ordinary sends keep their existing behavior.
This capability grants neither a deferred send nor a resume.

Under the input lock the node checks usage again. Below 85% or without a known window it sends directly.
At 85% or above, it shares the idle compaction quota, cooldown and concurrency limit but skips the idle timer.
The silent maintenance prompt carries a fresh `compaction_generation`. Only its matching
`session.compaction.settled` with `generation`, `checkpoint: true` and no error allows delivery.
Before writing the prompt, the companion reads the native trajectory tail on the loaded worker with
`disableRehydration`. It starts at the last exported step so it can count native steps still waiting for
export. An empty or partial response fails closed. Polling and settlement both require a completed checkpoint
on the same history branch, past both boundaries, with a creation time at or after the prompt write began.
A missing or ambiguous timestamp cannot authorize delivery.

Both requests pin the worker, child process and loaded session through the actual ACP write. The final
`session.send` carries `require_idle: true`, the original client message ID and, after compaction,
`require_compaction_generation`. Only the loaded session that proved that generation can consume it.
Compaction invalidates the Persona tool receipt. The companion can renew it with `session/resume` on
that same live process with unchanged settings. It cannot start a replacement, reload an evicted session
or replay a rejected prompt. A refusal before the write returns `compact_failed` with `delivered: "none"`.

For bare, compact-only and silent compaction, a complete agy restart notice (bare or sent by `system`) alone
does not keep the prompt open after the checkpoint if no background task or subagent was working at dispatch.
Other system messages still keep it open. Once exported work follows the checkpoint, the queued messages are steered into
that prompt in order, under the same conditions as Send Now, and later messages are steered instead of queued. A
`/compact` that answers at its checkpoint leaves its queue to run as turns of their own, and other turns keep the
queue as described above.

Antigravity declares `caps.rewind` for idle Agent conversations. The selected message, duplicate occurrence from the
end, and following user-input count are checked against `GetCascadeTrajectory`. The owned ACP process's private log
identifies its loopback native service. `RevertToCascadeStep` receives `conversationOnly: true` and the preceding step
index, including `-1` for an empty conversation. Native refusal propagates to the caller. The bridge uses the current
native summary and replacement step indices to discard the abandoned export tail, then publishes a changed history
token. This survives companion restarts without modifying native transcript files. When the export instead numbers
later steps after the abandoned tail, they show behind the kept steps once `GetCascadeTrajectory` confirms them, and a
later rewind cuts at the matching visible step (#14297).
A reused lower index is not proof of a rewind: when the export goes past the replaced steps before the replacement run
reaches their last index, another process wrote the same conversation. The bridge then keeps both runs, ordered by
step index (old steps first), and changes the content revision (#14626). If the replacement run later exports an index
inside the restored steps (a rewind whose parallel results arrived out of order, #11086), it did re-cover them: the bridge
drops them again for good. A second writer that goes on into those indices is treated the same way.

Antigravity declares `caps.fork` for Agent and Assistant chats. `ForkConversation` keeps the existing workspace and
copies through an inclusive native step index. The bridge resolves a reply from the exported transcript and stops
before the next user turn so tool calls keep their results. A whole-chat fork sends `-1`; omitting the native index
would select step zero. A fork of the main Assistant chat opens as a separate chat.

The compact `transcript.jsonl` export can contain native `<truncated N bytes>` placeholders and can be ahead of
the complete export. Use one source for sequences and content so a watch cannot advance past unread complete items.
Older histories fall back to the compact export when the complete file is unavailable. Persona applies the SDK's
normal page limits to complete native records and serves larger items through the full-item endpoint. The history
scope includes `:full` to invalidate previously cached compact pages. Parsed files are cached by file identity, size
and nanosecond modification/change times, bounded to 16 files and 64 MiB of source data. Files modified within the
last second bypass the cache because rapid same-size writes can share a filesystem timestamp tick.

#### Antigravity remote agents

`agy --remote-agent [--project <id or name>]` runs a conversation in a hosted remote project instead of on this
computer. The companion supports it as a **separate instance**, never inside the local one:
`companion.mjs --remote-agent [--remote-project <id or name>]` (code: `integrations/antigravity/lib/remote-agent.js`).

- The instance has its own runtime id, launcher, session prefix and agy config directory (`agy-remote`, `agy-remote`,
  `agyr-`, `~/.gemini/antigravity-cli-remote`, signed in on its own; `--runtime`, `--launcher`, `--prefix` and `--agy-dir`
  override them, but never with the local companion's `agy` id or launcher, a prefix overlapping `agy-`, or its config
  directory, since both instances would then list the same conversations under different postures) and declares
  `remoteAgent: true`.
  `caps.remote_agent` is per connection and the node latches it on every session the connection lists, so one
  connection carries one posture: the remote instance gets the remote posture (no `assistant_environment`, no
  `inbox_policy` or `guest_isolation`, `memory_read` / `memory_write`, writes always confirmed, no always-allow keys)
  while the local `agy` companion keeps its local one. The instance requires the node's `remote_agent` feature.
- It starts only when the agy it would run (`--agy-bin`, else `~/.local/bin/agy`, the runtime's default) lists
  `--remote-agent` in `agy acp --help`, and then runs
  `agy acp --remote-agent [--project <p>]`; when the flag is missing or the probe cannot run it exits with status 2
  before it says hello. Up to at least agy 1.5.22 the flag exists only on the interactive top-level command
  (`agy acp` rejects it, and `agy --remote-agent -p` answers "does not support --print yet"), so on those versions the
  instance always refuses to start and nothing changes for anyone.
  Meanwhile the interactive command runs in a herdr pane through the node's built-in `agy-remote-cli` launcher
  (`docs/integrations/launchers.md`, "Work agents: pi, the Cursor CLI, the Antigravity CLI"): a terminal session, not
  this instance, with its own name so the two never meet.
- Not covered yet: listing and reading remote conversations without a local brain directory, remote-aware file links
  and media, a project picker, and the node starting the instance itself. `agy --remote-control` (Google's own web
  console) stays out of scope, and a daemon (`--listen`) can never be a remote agent (daemons never get `remote_agent`).

#### Compatibility probe and live smoke (#16311)

The companion reads three private agy surfaces with no compatibility promise: the language server's HTTP Connect
RPC port (the `random port at N for HTTP` line in agy's `--log-file`) and its `GetCascadeTrajectory` /
`GetCascadeTrajectorySteps` methods, the `conversation_summaries` table in `conversation_summaries.db`, and the step
fields of `brain/<id>/.system_generated/logs/transcript(_full).jsonl`. Both agy and the runtime package update
themselves, so `integrations/antigravity/lib/probe.js` checks these surfaces once per agy version reported by ACP
`initialize`. The production companion turns the probe on (`compatProbe`); library callers and tests leave it off.

- **What runs**: the probe runs once per agy version, after an ACP process initializes. It does one
  `pragma_table_info` query, reads the first and last 256 KiB of the newest transcript export, and makes two
  trajectory reads for a nonexistent conversation, which a served method answers with `not_found`. If the port line is
  missing, it makes the one `session/list` call that starts agy's lazily started language server, as native requests
  already do, and shares it with them. Later processes of the same version reuse a conclusive verdict, one where every
  surface is ok or incompatible. If any surface is absent, unverified or unreachable, the probe runs again for the
  next process and logs only a changed line. Session reads never wait for it.
- **What it reports**: one log line, either `agy <version> compatibility: native ok, summaries ok, transcripts ok` or
  `agy <version> is not compatible with this Persona Antigravity runtime: <surface>: <reason>`. An incompatible
  (missing table, column, field, method or port line) or unreachable surface fails `launchers.check` with code
  `agy_incompatible` before any prompt, and that check is what the apps show as launcher health. The check waits at
  most 25 seconds for an unfinished probe. Only a plain 404 or a Connect `unimplemented` answer counts as a missing
  method; other server errors count as unreachable. A busy database, a database with no tables yet, an
  empty agy log or a process that ended mid-probe counts as unverified, not as a failure. A native request to a
  method agy no longer serves fails with the same readable reason, not a JSON parse error.
- **Versions**: `VERIFIED_AGY` is the newest agy version `scripts/test/agy-live-smoke.mjs` passed. A newer version is
  only noted in the log line.

After agy updates, run `node scripts/test/agy-live-smoke.mjs` on a machine with agy installed. It starts that agy under
a disposable `HOME`: `ANTIGRAVITY_CLI_CONFIG_DIR` alone still lets agy 1.5.18 log to and list from `~/.gemini`.
The script runs signed out, sends no prompt and spends no tokens. It checks:

- the ACP handshake and capabilities;
- that every ACP method the runtime calls is still routed. A known method answers `Authentication required` and an
  unknown one -32601;
- the native service;
- the real summaries schema;
- the longest and newest conversations, read-only: the transcript is parsed with the runtime's mapping, the native tail
  is read from a `VACUUM INTO` copy, and one full trajectory is read.

It prints one `PASS` / `FAIL` / `TIMEOUT` line (exit 0 / 1 / 2) and removes its copies. Raise `VERIFIED_AGY` in
the same PR as a passing run on a new agy version.

To see what agy actually sends, run `scripts/test/agy-sandbox/run.sh --mode all` on a Linux machine (#31540). It is a
troubleshooting tool for a new agy version or an odd behaviour, not part of CI or any merge check. It runs agy
unmodified (the official release, sha512 checked against its manifest and cached per version, or `--agy-bin`) in
bwrap, where only `/usr`, a synthetic `/etc` and the run directory are visible, or, where bwrap cannot run (a
container that refuses mounts), in unshare namespaces, where the host's files stay visible. The network namespace has
only `lo`. A fake egress answers DNS with 127.0.0.1, terminates TLS with a throwaway CA (agy trusts `SSL_CERT_FILE` and
`AGY_CA_CERT`) and plays a scripted Gemini model at `GOOGLE_GEMINI_BASE_URL` with a fake API key, so no account is
used. A fake MCP server offers 10 probe tools; the script calls one of them and ends the turn. Every request is
recorded with secrets redacted. The verdict says, per probe tool, whether the first model request that declares tools
declares it with its schema, lists it in the system prompt's `<mcp_servers>` block (eager or lazy) or leaves it out,
and lists the hosts agy contacted and what the sandbox could see and write. The modes differ in how the tools are
attached (agy's default, `alwaysLoad`, the `_meta.antigravity` placements) plus `update`, which runs `agy update`
against the fake release server. What it found for agy 1.5.30 is in `docs/lessons/agents.md` ("What a real agy
sends, seen without an account or a network").

### Runtime token usage

For an agent without local token records, call `rt.usage({session_id, ts, model, request_id?, input, output, cache_read, cache_write, reasoning?})` once per completed model request. `ts` is an RFC3339 timestamp; counts are nonnegative safe integers. Input excludes cache reads and writes; output already includes reasoning. Reasoning is an optional part of output, never added again. All-zero reports are ignored.

The node advertises `usage` in hello features. The SDK returns false while disconnected, without a hub or with an older node; it does not queue or replay reports. A true result means the event was written, not acknowledged or durably saved. Reports can be lost during a reconnect, node restart or storage failure; there is no backfill. Upgrade the Hub storage support before using the new node feature.

Only currently listed, owned sessions count. The row's agent must match the runtime's registered default agent or an advertised launcher agent. The node supplies the recorded launcher name. Claude Code, Codex, TRAE CLI, pi, omp and opencode remain metered from their local records, including when hosted in Paseo. For other agents, a nonempty request ID deduplicates within one runtime connection and session for 30 minutes. Without an ID each report counts. The cache retains at most 65,536 request IDs and evicts its oldest entry when full. Reports outside the last 26 hours of minute buckets, more than a minute in the future, or with any token count over 1,000,000,000 are rejected. The file meter's 10-second tick sends the buffered per-minute totals. The manager restores persisted runtime minute buckets at startup.

Daemon links allow the same event and prefix its session ID as usual. Runtime usage goes to the same token totals and agent buckets as file usage. It is added, rather than replacing a minute's total, and full file scans preserve these unreconstructable buckets.

### Runtime subscription usage windows

A runtime with read-only access to a subscription's rate-limit windows calls `rt.usageWindows({provider, name, plan?, sampled_at, windows})`. Each window is `{label, window_minutes, used_percent, resets_at?, model?}`; timestamps are RFC3339, lengths are positive safe-integer minutes, percentages are finite numbers from 0 through 100, and one report has at most 32 windows. This is the same account shape that `docs/server/usage-windows.md` defines; it is separate from the per-request token counts above.

The node advertises `usage_windows` only to runtimes on the local socket, not to daemons (their accounts must not be attributed to the node's machine). The SDK returns false while disconnected from the node or with an older node and does not queue reports. The runtime host forwards reports to the node serving the hub connection, where they are stored in memory. Reports replace the source named by the runtime id, so a companion restart does not duplicate its account. An older sample cannot replace a newer one; a valid empty `windows` array explicitly clears the source. The machine's existing `usage_windows` off switch rejects these reports too.

Antigravity samples quota through `RetrieveUserQuotaSummary` with `forceRefresh: false` when an ACP session opens or a turn completes. Where a read would otherwise launch a worker, agy 1.5.22 and later answer the zero-token `agy usage --json` instead (`AgyAcpClient.usageCli`: the default worker's environment, proxy and `ANTIGRAVITY_CLI_CONFIG_DIR`, a private directory, its own process group killed on exit, timeout or stop). It is used only while a worker's `GetUserStatus` from the past six hours is cached under the current sign-in stamp, and the reading carries that account and plan; otherwise, or when agy refuses the subcommand (remembered for a day), the worker read below applies. A manual **Check quota now** still reads the started worker with `forceRefresh: true`. On hub connect it republishes a sample less than five minutes old or checks a live worker, then refreshes the session list. Session listing can launch a shared worker for a settled conversation updated in the past 20 minutes when it needs a fresh sample; active native conversations or companion turns prevent quota-only cold starts. Concurrent reads share one attempt, and failures wait five minutes before retrying. A quota read leaves the idle timer alone, and a worker launched just to read quota retires after the normal five minutes of idle time. Idle computers with no recent conversation activity keep the default of no background quota worker (#15253).

### Shared runtime behavior

Antigravity item identities include native creation time and the replacement branch's generation (#9410). Native
step indices remain pagination sequences, not globally reusable item or tool-call IDs: after rewind a repeated input
must not inherit the abandoned branch's pending-send binding or reply cache. Retained prefix records and same-step
completion updates keep their identities. The history scope includes `:step-ids-v2` to discard older numeric-only
item caches; full-item lookup resolves only the current branch's exact ID. Identity metadata is computed with parsed
records, kept outside native JSON and reused by list, push, page and full-item reads.

When two runtimes list the same session (pi's companion lists it from disk while pi-web or a pi terminal is running it), node makes the one running it responsible (ones listing it as `offline` go after),
and on a tie the newer connection wins. Listing a session as `offline` tells node "I can open it, but it isn't running here".

Paging uses the SDK's `page(items, params, {history, toSeq})`: the runtime just needs its items sorted by seq.

A runtime that depends on a new node capability uses `createRuntime(…, {requires: ['prefer_running']})`: with an old node that doesn't support it, it doesn't connect (logs one line),
and retries when the socket file is replaced (the resident node restarted, e.g. after an upgrade) or after 10 minutes; `rt.nodeHas(feature)` checks the current node. Sessions started via node that run elsewhere (pi's companion creating one in pi-web) are reported as `offline`,
and `session.start` returns the row of the runtime actually running it.

**An Agent in a host paired with a runtime plugin** (pi and its family, omp, opencode): panes, state and terminal belong to the host (herdr), chat and control to the runtime. When the runtime's session row has the same `session_id` as the session id the host reports,
node merges the two rows into one (`mergePiRow`, `mergeOpencodeRow`: title, last line, model, context usage and revision come from the runtime, state from the host, and the runtime saying `blocked` counts as "Needs you").
Without the runtime, the row is terminal-only: the chat is a single note and sending is refused (`terminalOnly`, `server/internal/node/opencode.go`). Agents herdr reports that Persona has no way to read are listed as terminal-only rows too.
Don't put host pane information in the runtime id: panes are matched on node's side, and `pane_id` in a runtime row is only an optional hint.

Platforms built on DSH that don't run `dsh web` (multi-tenant, running DSH in containers) implement the same protocol on the platform side and connect as a daemon (`docs/integrations/daemons.md`),
reusing the SDK and `integrations/dsh/lib/map.js` directly, with no code added on the Persona side.

**Queue-to-turn handoff and feedback continuity (#22388)**: when a runtime drains its follow-up queue between turns, it flushes the completed turn's transcript via `session.items` before shifting the next queued entry, and publishes the dequeued turn's synthetic user item (preserving `client_msg_id`) before slow ACP session setup or mode switches run. If setup fails before execution starts, the runtime rolls back the unstarted synthetic item cleanly while keeping `turn_error`. Receipt and `Processing` feedback remain distinct from turn execution so preparation latency never hides a submitted message.

### Assistant admission evidence (#11936)

`TestCodexAndPiAssistantConversationRoles` exercises manager admission and actual
fake-node delivery for `codex` and `pi`, each with `main`,
`background_supervisor`, `direction_supervisor`, and `scheduled_task` subtests.
Supervisor inputs carry the exact manager policy; scheduled runs resume the same
conversation and retain their execution binding. The managed Codex launcher and
the policy-capable pi-web companion use the contracts merged in #12569
(`7085c82a1f`). Pi's runtime hook contract is also covered by
`assistant policy/context and tool authority are isolated to the actual pi session`
in `integrations/pi/test/assistant.test.js`. Tests use fake runtimes/models.

Unproven supervision channels (plugin paths, DSH, Grok, Cursor ACP and TRAE)
remain refused by the isolation rules. Their refusal does
not imply that Codex or a verified pi companion is ineligible.

## Driver SPI (optional)

An out-of-process driver can advertise its capability descriptor and optional driver-level methods over `runtime.sock` using the additive `driver.*` namespace specified in `docs/protocol/protocol.md` ("Optional driver SPI namespace (`driver.*`)").

- **Pure Go client (`integrations/runtime-sdk-go`)**: standalone Go module (`github.com/nwverse/persona/integrations/runtime-sdk-go`) with zero dependency on `server/internal` or `sdk/go`. It exports `Client`, strongly typed `DriverDescriptor` DTOs aligned field-by-field with `server/internal/proto/driver.go`, `runtime.hello` negotiation, automatic reconnect, request-response correlation, event deduplication, and `client_msg_id` send deduplication.
- **Handshake negotiation**: pass a `DriverDescriptor` and optional `DriverSPIHandlers` in `runtime.hello` (`driver` field + `caps.driver_spi: true`). The node advertises `"driver_spi"` in `runtime.hello`'s `features` array when it supports the namespace.
- **Optional `driver.*` methods**: `driver.descriptor` (on-demand descriptor fetch), `driver.descriptor.changed` (runtime → node push event), `driver.health`, `driver.models`, `driver.invoke`, and `driver.takeover`. Any optional method a driver does not implement returns `code: unsupported`.
- **Backward compatibility**: if an older node omits `"driver_spi"` from `runtime.hello` `features`, the client never emits any `driver.*` request or event on the wire and returns `ErrDriverSPIUnsupported` (`code: unsupported`) locally. Likewise, if a runtime omits `caps.driver_spi`, the node never calls `driver.*` methods on that connection. A descriptor is presentation and capability metadata only and never grants execution authority.
