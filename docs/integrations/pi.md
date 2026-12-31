# pi and pi-web

Sessions from [pi](https://pi.dev) (`@earendil-works/pi-coding-agent`) and its web client pi-web (`@agegr/pi-web`) appear in “Agents”:
lists and status, chat content (text, thinking, tool calls and results, images), token-by-token output, sending messages from the phone, interrupting, renaming, creating sessions in pi-web,
and answering pi questions (`ask_user`) and approving tools you specify from the phone.

Supported since 2026-11-01 (issue #170). pi is the second integration under the runtime specification (`docs/integrations/runtimes.md`): `integrations/pi/` contains a pi extension and a small companion process,
both built on `integrations/runtime-sdk/`. pi follows the route of whichever host manages it:

| Where pi runs | What it is in Persona | Responsibilities |
| --- | --- | --- |
| **In a herdr pane** (pi TUI) | A herdr session, like Claude in herdr | Panes, spaces, labels, terminal display, keys: herdr; chat content, sending, interrupting, cards, token-by-token output: the extension in the same pi process (`server/internal/node/pi.go`) |
| **In pi-web** | A session of runtime `pi-web` | Extension (in the pi-web server process) + companion process (on-disk sessions, creation, wake-up) |
| In another terminal (not herdr) | A session of runtime `pi-<pid>` | Extension; no terminal display |

## Structure

```
 App ── hub ── node ── ~/.persona/runtime.sock ◄─┬─ persona extension (one connection per pi process)
                                                 │    · pi terminal / pi --mode rpc: runtime `pi-<pid>`, only sessions running in this process
                                                 │    · pi-web server process: runtime `pi-web`, sessions running in pi-web
                                                 └─ pi-web companion process companion.mjs: runtime `pi-files`
                                                      · Lists recent on-disk pi sessions (within 7 days, at most 80), paginates files
                                                      · Creates sessions and sends to non-running sessions through pi-web HTTP APIs
```

- **Why one connection per process**: pi-web runs many sessions in one process (embedded SDK, no child processes); pi loads the extension module only once and calls the factory function once per session (verified in testing).
  The extension keeps a host at module level (`globalThis`); each session registers its own extension API with it.
- **Why a companion process**: pi-web loads extensions only when a session is open. After a restart, before anyone opens a session in the web client, the extension alone would leave Persona unable to see any pi sessions
  or create one from the phone. The companion uses the same host code (`createPiHost({listDisk: true})`) and pi's own `SessionManager`.
- **How pi in herdr becomes one row**: herdr reports the Agent as `pi`; its pi integration (`herdr integration install pi`) also reports the session file (`agent_session {kind: "path"}`,
  filename `<time>_<session id>.jsonl`). Without herdr's integration, the extension reports its pane in the list (`pane_id` = `HERDR_PANE_ID`), so node can still match it.
  This row belongs to herdr (`source_kind` empty, terminal available); its title, last message, model, and revision come from the extension's listing. The extension's row no longer appears separately. Calls are routed by type:
  `session.keys` / `screen` / `terminal.watch` / close / label names go to herdr; everything else (content, sending, interrupting, title changes, cards) goes to the extension.
- **pi panes without the extension**: Still listed, with only the terminal. Chat shows an explanation; sending is rejected (`pi_no_extension`: do not blindly type into pi's input box), and interrupt sends Esc.
- **Both sides list the same session**: The companion lists on-disk sessions (including ones it just asked pi-web to create) as `offline`; the process running the session (the extension in pi-web, or a pi terminal) lists it as running.
  node chooses the running owner (`runtimeRegistry.recomputeOwners`): pi session files have no lock, so messages must never go to a second process writing the same file.
  When pi-web reclaims an idle session, the companion takes over. On the next message, it asks pi-web to reopen the session, and the extension takes ownership again.

## Who manages sessions, and where offline sessions resume

At session start, the extension records where it runs using `pi.appendEntry("persona-host", {host})` (`herdr`, `terminal`, `pi-web`; only when it changes, excluded from model context;
not recorded for sessions launched by other programs, such as `pi --mode rpc` or `pi -p`). After a session stops, the companion lists it from disk and uses the last record to decide:

- Previously run in herdr or a terminal: the row carries `resume_argv: ["pi", "--approve", "--session", <file>]` (`--approve`: "Project trust" below). When the phone sends a message, node opens a new tab in the herdr space for that directory
  (with Orca the computer's engine, a new terminal in the Orca worktree holding that directory, which `cd`s there, #17044),
  runs it through `personad tab-start <0600 file>` (commands and paths do not pass through a shell or appear on screen), waits for the new pi extension to list the session, then sends the message.
  If the engine is unavailable, it rejects the request (`engine_missing`); it does **not** open it in pi-web instead. If node is too old to recognize `resume_argv`, the companion also rejects the request rather than waking pi-web.
- Previously run in pi-web, or no record (sessions from before the extension was installed): pi-web wakes it, as before.

## Installation

On the computer running pi / pi-web (it must be in the hub's machine list, and node must be able to run). The companion requires node support for `prefer_running` (personad after this PR).
It does not connect to old nodes; it connects automatically after node restarts (upgrades). The extension keeps working (but without on-disk sessions or session creation from the phone):

1. Install pi and pi-web: `npm i -g @earendil-works/pi-coding-agent @agegr/pi-web`. Models: nothing to configure when Persona's model providers cover this computer ("Persona's model providers" below); otherwise, or for models of your own, configure them in pi (`~/.pi/agent/models.json`, see pi's documentation).
2. Install with automatic-update support (“Automatic updates” below): `node <Persona repository>/integrations/pi/install.mjs`. This installs the package into
   `~/.persona/runtime-packages/persona-pi-runtime/current/` and prints the exact paths for the next two steps.
   Then run `pi install ~/.persona/runtime-packages/persona-pi-runtime/current/pi` (it uses the adjacent `runtime-sdk` through a relative path).
   pi terminals, `pi --mode rpc`, and pi-web all load it. Restart pi-web after installation.
   Alternatively, run `pi install <Persona repository>/integrations/pi` directly (a local directory is linked, not copied), but this does not auto-update: you must update the checkout and restart pi-web yourself.
3. Keep the companion running: `node ~/.persona/runtime-packages/persona-pi-runtime/current/pi/companion.mjs [--port <pi-web port>]`, supervised by launchd (`KeepAlive`) /
   systemd (`Restart=always`). During an automatic update it exits after installing the new version, letting the supervisor restart it with the new code.
   It lists all on-disk sessions (stopped herdr sessions and sessions reclaimed by pi-web); install it even if you use pi only in herdr.
4. To use pi in herdr: `herdr integration install pi` (herdr's own pi integration, which reports status and session files; optional, since the extension can report the pane).

### Configuration (optional)

`~/.pi/agent/persona.json` (under `PI_CODING_AGENT_DIR`):

| Field | Default | Description |
| --- | --- | --- |
| `approve` | `[]` | Tools that require approval on the phone (or in pi's own dialog), such as `["bash", "write"]`. pi itself has no permission confirmation; nothing is blocked by default. The phone card has “Always approve” (“Don't ask about Bash again in this session”): after tapping it, that tool no longer asks in this session. This is recorded in the session file (custom entry `persona-allow`, excluded from model context) and remains effective when another pi process resumes the session. One-time approvals and denials are not recorded |
| `askUser` | `true` | Gives the model an `ask_user` tool: ask the user a question (optionally with choices). The card goes to the phone whenever a hub is connected, and pi's own dialog (terminal / pi-web page) opens beside it: the first answer wins and the other is taken back. A message sent to the session while it waits is the answer. The session shows as needing you meanwhile, and stopping the turn withdraws the question (#8097) |
| `answerFirst` | `auto` | Who gets approvals first: `auto` = the phone if it has driven this session within the last 6 hours (a session the hub started through the companion counts: the node tells pi-web's extension, `runtime.driven`), or no local UI is open (in pi-web: no browser has the session open, read from pi-web's `GET /api/agent/debug`); otherwise local first (pi terminal / pi-web page); `phone` / `local` fixes one side. If no local dialog is available (`pi -p`, JSON mode), approval cards go to the phone (when connected to the hub); if the phone also does not answer, execution is blocked. A local approval dialog shows the session as needing you and is withdrawn when the turn is stopped |
| `socket` | `~/.persona/runtime.sock` | node runtime socket; the `PERSONA_RUNTIME_SOCKET` environment variable also works |
| `providers` | `true` | Register Persona's model providers in pi ("Persona's model providers"); `false` leaves pi to its own configuration |
| `autoUpdate` | `true` | Extensions installed from the package store accept versions supplied by node (“Automatic updates”); `false` prevents switching. The companion uses `--no-update` |

### Persona's model providers

A computer whose pi has no `models.json` still runs pi and pi-web sessions on the providers in Settings › Model providers (#8194),
as Claude Code does (`docs/integrations/launchers.md`, "Device scope and on-demand delivery"):

- **What pi gets**: each Persona-managed provider this computer is in scope for and that speaks a protocol pi has: a Messages provider for
  Claude Code or Oh My Pi becomes an `anthropic-messages` provider (bearer providers also send `Authorization: Bearer`), a Codex provider an
  `openai-responses` one. Not offered: Antigravity providers, Responses / Chat Completions API connections (the node never gets them), providers with a
  proxy of their own (pi sends straight to the gateway), and providers without a key. They are registered as `persona-<provider id>` with the
  provider's models (its default model first, context windows from what the provider knows, no prices). Output limits, image input and thinking
  support use the provider's reported model metadata when available; otherwise pi receives the existing estimates based on the context window
  and model name. A reported output limit is capped at the context window.
- **How**: when pi loads the extension (`lib/providers.js`; every pi process, `pi -p` included, and every pi-web session), it reads the node's launch
  key beside `node.sock` and asks `launcher.pi`. The node (`server/internal/node/pi_providers.go`) pulls what it does not have yet with `launchers.pull`,
  under the provider's scope and own-service rule, and answers. The extension passes the keys to `pi.registerProvider()`: they live in pi's memory
  and the node's, never in a file (no `models.json`, no `auth.json`). A process that cannot read the launch key (a sandbox hiding the data directory),
  a computer with no node, or one out of every provider's scope registers nothing and pi behaves as before.
- **Your own configuration wins**: a provider id already in your `models.json` is left to it; a `defaultProvider` / `defaultModel` in pi's settings
  (global or the project's `.pi/settings.json`), or `--model` / `--provider` / `--models` on the command line, keeps pi's choice; so does a model of your
  own provider that is already selected and signed in, and a resumed session keeps its model. Otherwise a new session starts on Model Settings ›
  Agents (manager `launchers.agents_default`) with its thinking level, when that is one of these providers.
- **Where you see it**: the web's Settings › Model providers marks these providers "pi too"; New Agent's model panel says "pi can use it too" on their group.
- **Limits**: the manager must be reachable the first time a provider is used since the node started (choose "Keep a copy on each computer" for
  providers that must work while it is away). Needs an updated node, manager and extension; an older node refuses `launcher.pi` and an older manager
  names no default.

### Automatic updates

personad embeds this package at build time (the extension, companion, and `runtime-sdk` in `integrations/pi`; `persona-pi-runtime` in `internal/runtimepkg`).
The package carried by node is the version to run (see `docs/integrations/runtimes.md`, “Auto-update (optional)”, for the general approach). Only installations from the package store (pi loads `<store>/current/pi`) update:

- **Extension** (pi terminals, `pi --mode rpc`, pi-web server process): reports its package hash when connecting to node. If node carries a different package, it fetches, verifies, and installs it as the new `current` (replacing the symlink by rename),
  then waits until **all sessions in this process are between turns and none has a card on the phone**, stops its connection, and has each session run `/persona-reload` on itself. The extension registers this command,
  which calls pi's `ctx.reload()` (pi grants extensions this ability only inside commands), so `sendUserMessage("/persona-reload", {expandPromptTemplates: true})` executes it as a command
  rather than sending it to the model. When pi reloads the extension it reads from disk (jiti, no module cache), reading the new `current`: the same process and session now use the new code. The new host connects to node with the same
  process identity (`instance`), replacing the old connection. pi-web does not permit reloading while replying, so it must wait until idle.
  With no session open in pi-web, there is nothing to reload. The next session still opens with cached old code, then switches immediately after opening.
- **Companion process**: likewise fetches and installs the package, then exits; launchd / systemd restarts it with the new code (without supervision it would stay stopped, so supervision is required).
- If switching fails (old pi cannot register commands, or the reload returns the old version): stay on the old version and do not retry that version in this process; retry after pi restarts.
- To see the running version: node logs `msg="runtime connected" ... event=connected runtime=pi-web ... detail=<version>` (older builds print `runtime pi-web <version> #N connected`); extension logs require `PERSONA_PI_DEBUG=1`.

The first switch (from a version without this mechanism, or an installation from a checkout) must be manual: run `install.mjs`, `pi install` the new path, run the companion from the new path, and restart pi-web and the companion.
These are all terminal commands on that computer (or ask an Agent to do it); there is no UI to click through.

The companion's `--port` / `--host` must match pi-web (default `127.0.0.1:30141`). If pi-web sets `PI_WEB_PASSWORD`, the companion needs the same environment variable.

### Project trust

pi asks before it loads project-local files (`.pi/`, `.agents/`, `AGENTS.md` and the like) from a directory it has no saved decision for. A pi Persona starts or resumes in a herdr pane has nobody at that prompt: a `task_plan` / `agent_start` start, herdr's resume of one, and a stopped session woken by a phone message would wait there, the extension would never list the session, and the first message would not be sent (#9462).
So those runs pass `--approve` ("trust project-local files for this run"): the directory the task or the person chose is trusted for that process only. Nothing is written to `~/.pi/agent/trust.json`, so a pi the user starts in a terminal still asks, and a saved decision there stays the user's. pi versions without project trust also lack the flag and refuse it; update pi (`pi update self`).
Persona's own health check runs `pi -p … --no-session` in an empty temporary directory, which has nothing to trust.

## Mapping

`integrations/pi/lib/map.js`, entries in a pi session file → Persona items:

| pi | Persona |
| --- | --- |
| user message (text, images) | user `text` / `image` (images are placeholders; data uses `session.image`) |
| assistant message: `thinking` / `text` / `toolCall` | `thinking` / `text` / `tool_use`; tool names and arguments use Claude's presentation: `bash`→`Bash`, `read`→`Read` (`path`→`file_path`), `edit`→`Edit` (one change) / `MultiEdit` (multiple), `write`→`Write`… |
| `stopReason: aborted / error` | notice “已中断” (“Interrupted”) / “出错了：…” (“Error: …”) |
| `stopReason: length` (output reaches the limit) | notice “输出达到上限，这一轮停了” (“Output limit reached; this turn stopped”) |
| `toolResult` | `tool_result` (with `tool_use_id`, `is_error`); images inside become separate `image` items (with the same `tool_use_id`; the app displays them on this call's card) |
| Command the user runs with `!` in pi (`bashExecution`) | A `Bash` `tool_use` + `tool_result` pair |
| Compaction, branch summaries, visible custom messages | notice |
| System prompts, model / thinking-level changes, labels, session names, usage | No item (seq still advances) |

- **seq** is the entry's position in the session file (starting at 1). pi is append-only, so it is stable and increasing.
- **Branches**: pi sessions are trees (“Edit from here” creates a branch). A page contains only entries on the current branch; `history` = session ID + the entry where the branch leaves file order.
  It stays unchanged for appends, changes when switching branches, and makes the app refetch the whole page rather than stitch two branches together.
- **Session history (`caps.history`, #24036)**: the host implements `listHistory` over pi's full on-disk `SessionManager.listAll()` catalog (not the live list's 7-day / 80-session window), merged with the current process's live sessions. Windowing, ordering and cursors use the shared `rt.history` helper; each row keeps the session file's real mtime as `updated_at`. The extension host and the pi-web companion both advertise the cap.
- Sending: while the session waits in `ask_user`, the message is the answer to the question. Otherwise, while the session is running, `pi.sendUserMessage(…, {deliverAs: "steer"})` inserts it into the current turn, read after the step under way, and the send answers `queued` (the manager says "queued", not "sent"); when idle, it starts a new turn.
- Interrupt: inside pi-web through pi-web's own Stop (`POST /api/agent/<id> {type: "abort"}`: it also cancels the dialogs extensions have open and takes back what was queued for the turn), elsewhere `ctx.abort()`; `ask_user` gives up on the turn's abort signal. The interrupt then waits up to 10 seconds for `agent_settled` and answers `settled`, or fails with `interrupt_timeout` (#8097). Rename uses `pi.setSessionName`.
  A given `client_msg_id` is sent only once.

## Token usage

The node meters pi's token usage from its session files (`$PI_CODING_AGENT_DIR` or `~/.pi/agent`), whether or not Persona started the session: each assistant message's
usage, cache warming's `usage` entries and the compaction and branch summaries' calls, under the agent `pi` on the token calendar (`docs/server/machines.md`, "Token usage").

## Limitations

- Only sessions running in pi processes with this extension installed are visible, plus on-disk sessions from the last 7 days (with the companion). Without pi-web running, non-running sessions can be viewed but not messaged.
- pi terminals outside herdr have no terminal display and cannot be closed from the phone; those inside herdr can.
- The phone cannot yet create a new pi in herdr by itself (the app's create goes through pi-web); `task_plan` and `agent_start` with `launcher: pi` do, in a herdr pane (`docs/integrations/launchers.md`, “Work agents”). Stopped pi sessions in herdr can be resumed from the phone.
- pi itself has no plan approval, so there is no corresponding card.
- pi-web's HTTP API is not a public, stable API (the companion uses only `POST /api/agent/new` and `POST /api/agent/<id>`). Run the end-to-end tests below after upgrading pi-web.

## Headless RPC companion (`rpc-companion.mjs`)

`integrations/pi/rpc-companion.mjs` is a standalone, headless runtime that runs a pool of independent `pi --mode rpc` worker processes and speaks the Persona runtime protocol on the node socket (`~/.persona/runtime.sock` by default). It provides the same session surface as the pi-web companion (`session.start`, `session.send`, `session.modes`, `session.items`, `session.watch`, `session.close`, …) without requiring pi-web or a terminal pane. The library entry point `createPiRpcCompanion` (`integrations/pi/lib/rpc/index.js`) embeds the same driver in other hosts.

### Architecture

- The parent process owns the Persona socket connection, the worker pool, the durable session store and the bridge IPC server (`<data-dir>/bridge/bridge.sock`).
- The node uses `session.items` to check which runtime owns a session. The companion returns `not_found` for IDs absent from its store. A recorded Pi session can return an empty page before its first turn writes a history file.
- Every session runs in its own Pi RPC child process. The Persona pi extension inside that child connects back to the private bridge socket using a one-shot, per-epoch bootstrap token; tokens are bound to exactly one session and a token presented under another session id is rejected.
- Session state is written atomically (`0700` directory, `0600` files, temp-file plus rename) and reset safely after a crash. Session history is rebuilt from the JSONL session file; unknown or foreign session files are quarantined rather than trusted.
- Projection is incremental: item sequence numbers, history pages and watch deltas are derived from the store, with mtime/size caching for the on-disk session file.

### Command line

```sh
node integrations/pi/rpc-companion.mjs [options]
```

| Flag | Meaning |
| --- | --- |
| `--socket <path>` | Persona runtime socket (default: `~/.persona/runtime.sock`) |
| `--data-dir <path>` | Companion state directory (default: `~/.persona/pi-companion`) |
| `--config <path>` | Required JSON config file; a missing file fails startup |
| `--config-optional <path>` | JSON config file that may be absent |
| `--models-file <path>` | Standard `models.json` provider catalog (default: `~/.pi/agent/models.json`). A missing default file means an empty catalog and startup still succeeds; an explicit `--models-file` path that does not exist is a startup error |
| `--default-model <id>` | Default `provider/model` id |
| `--runtime <id>` | Runtime identity reported to the hub (advanced override) |
| `--launcher <name>` | Launcher name reported to the hub (advanced override) |
| `--pi-cli <path>` | Path to the Pi CLI entry (`dist/bundle/cli.js`); also `PERSONA_PI_CLI` |
| `--bwrap-bin <path>` | Path to the bubblewrap binary; also `PERSONA_PI_BWRAP_BIN` |
| `-h`, `--help` | Print the flags and exit |

The `PI_COMPANION_SOCKET`, `PI_COMPANION_DATA_DIR`, `PI_COMPANION_CONFIG`, `PI_COMPANION_CONFIG_OPTIONAL`, `PI_COMPANION_MODELS_FILE` and `PI_COMPANION_DEFAULT_MODEL` environment variables provide the same defaults. The process stays alive while the runtime socket is absent (the SDK reconnects in the background) and exits cleanly on `SIGINT`/`SIGTERM`.

### Model catalog and cost normalization

The catalog is loaded from an explicit `providerConfig`, `--models-file`/config, or the standard `~/.pi/agent/models.json`. A missing default catalog is an empty catalog, not a startup failure; an explicit `--models-file` that does not exist fails startup (`models_file_unreadable`). A session start or `session.modes` call that explicitly names a model absent from the resolved catalog is rejected with `bad_request`; when no model is named, the configured default id is used even if the catalog is empty. Each provider/model is normalized before Pi sees it: every model receives complete `cost` rates (`input`, `output`, `cacheRead`, `cacheWrite`) while any existing `cost.tiers` are preserved. Pi 1.6 and later call `calculateCost` while processing Responses usage and throw a `TypeError` when a model lacks the cost structure, which surfaces in the conversation as a system notice; normalization keeps that path valid. Provider ids `__proto__`, `constructor` and `prototype` are rejected, and every provider must carry a `models` array of plain objects with non-empty string `id` values (`invalid_provider_config`). Custom HTTP headers are supported only at provider level: a `headers` field on an individual model is rejected with `invalid_provider_config`, so header policy cannot differ per model; the child projection strips model-level `headers` as well. A provider `apiKey` must be a `$ENV_VAR` or `${ENV_VAR}` reference; literal keys, including command-substitution forms such as `!printenv KEY`, are rejected with `unsafe_api_key` before any directory or process is created. Parse errors in a catalog file are reported with the file name and the parse error type only, never the offending config line.

The selected provider catalog is written into the per-session agent directory as `models.json` (`0600`) through the runtime agent-directory writer. The default model resolves from `--default-model`, a model marked `default`, the first catalog model, or an empty string.

### Provider credentials stay in the parent

When the LLM proxy is enabled (the default), the parent process runs a loopback HTTP proxy for the OpenAI Responses API, one route per provider (`/p/<provider>/v1/responses`). Each session/epoch gets an unguessable bearer key; the proxy validates it, buffers the full request body under a bounded size limit and forwards it with an exact `Content-Length` (chunked request framing is never forwarded). A body over the limit gets `413`, and an empty body gets `400`; non-empty bodies are forwarded without validating their JSON syntax. If the client disconnects while the request body or upstream response is in flight, the upstream request is aborted and the proxy replies `499` on a best-effort basis. Upstream keys never appear in child environment variables, spawn arguments, argv, `models.json`, or process metadata. Custom provider `headers` are likewise resolved in the parent from the provider environment (or `extraEnv`) and injected only at forward time; the child-side `models.json` and the one-shot bootstrap projection keep only `name`, `baseUrl`, `api`, `apiKey`, `authHeader`, `compat` and `models`, so custom headers are never copied into files the child reads.

The child receives only the proxy base URL and the placeholder `$PERSONA_PI_PROXY_KEY` reference. Provider environment variable names (for example `$ALPHA_API_KEY`) are collected dynamically from the configured providers (including header references); when proxying is on, the real names are removed from the child environment and `PERSONA_PI_BLOCKED_ENV` is passed to the extension's shell environment cleaner. With the proxy disabled (`useLlmProxy: false`), the gateway-key stripping is off and only the environment names referenced by the selected provider are allowed (`PERSONA_PI_ALLOWED_ENV`); every other provider's names remain blocked, while `PERSONA_PI_BLOCKED_ENV` only hides explicitly blocked or generic secret names and never removes the selected provider's own credential. Because those names and the provider projection are baked into the worker at spawn time, switching a live session (through `session.modes` or a later `session.start`, including a bare model name resolved through the catalog) to a model on another provider in direct mode retires the old worker, revokes its epoch credentials and rebuilds it for the new provider; the atomic store commit and failure rollback follow the same path as an immutable binding change. The proxy key itself is delivered through a per-epoch one-shot bootstrap file that the extension deletes after reading it.

### Launcher health checks

The headless companion advertises `caps.check` so the node sends `launchers.check` over RPC. A runtime-only
launcher needs no matching shell command. Each probe runs a disposable Pi process with the selected model,
normal provider authentication and a private temporary home. It disables tools, context discovery and session
history. Only a completed text answer from the requested model succeeds. The companion stops the process,
revokes its proxy key and removes its temporary files after success, failure, cancellation or a two-minute
deadline. Older runtimes without this capability keep their existing shell check.

### Enforced read-only sandbox

An update that changes only the model or thinking level sends no new permission mode. Pi returns the existing
`plan` mode. The node checks that reply against the launcher's enforced mode and keeps the original permission
binding. Explicit permission changes remain blocked (#49020).

The RPC companion advertises `plan` in its launcher permission modes. For an enforced read-only task the node sends
`permission_mode: "plan"` and `enforce_readonly: true` together on `session.start`, checks the returned mode and
uses `mode: "plan"` on follow-up sends. Pi treats an explicit `default` as writable. A resume uses the existing
session named by `resume` and its stored sandbox binding. An ID-only resume keeps the directory, model and
thinking level. Explicit choices take priority. A model switch keeps a compatible thinking level and falls
back to the selected model's default when necessary. Older rows without saved choices use the usual launch
defaults. A missing session or conflicting `session_id` fails
before worker acquisition. Updating the node fixes new starts and retries with existing companions. Update the
companion too for resumes, as earlier versions could allocate a fresh ID when the node sent only `resume`.

When bubblewrap is available and the runtime advertises `caps.enforce_readonly`, read-only sessions are spawned through the sandbox (`--unshare-all --share-net`, no `--setenv`). The system root is bound read-only (`--ro-bind / /`) with a fresh private tmpfs at `/tmp`; the per-session `sessionDir` and `agentDir` are bound writable so Pi can write its session and agent state, and only a concrete `/tmp/<subdir>` workspace is bound (after `realpath` normalization; `..` traversal and symlinks escaping `/tmp`, or pointing at `/tmp` itself, are rejected). By default (when no explicit boolean `enforceReadonly` override is configured), the capability is derived at startup from a real `bwrap` probe (`PERSONA_PI_BWRAP_BIN`, then `PATH`) and advertised only when the probe succeeds. An explicit boolean `enforceReadonly` in configuration or dependencies takes precedence over the startup probe; when false the SDK omits the capability from the hello message. If enforcement is requested but no working sandbox exists, startup fails closed with `readonly_unsupported` rather than running an unsandboxed process.

Inside a read-only session, only tools annotated as read-only are advertised and calls to write tools are denied by the bridge before they reach the hub; permission-mode escalation (for example `default` or `bypassPermissions`) is rejected as unsupported. Reopening the same session id with read-only enforcement retires the writable worker and starts a fresh sandboxed worker, so no writable process is reused. On POSIX systems (Linux and macOS) each worker is started in its own detached process group; closing the session sends `SIGTERM`/`SIGKILL` to the whole group (`-pid`), so descendants spawned by Pi are reaped too, and it waits for the group to disappear. On Windows the companion degrades to stopping only the direct child process because process-group signals are unavailable.

### Assistant mode and memory

Sessions started with `assistant: true` receive the standing-memory prompt and hidden context through `bridge.state`; ordinary sessions receive an empty memory prompt and no memory directory. Memory note normalization rejects symlinks and paths that resolve outside the allowed memory root, and memory writes are confined to the Assistant memory directory. Every bridge call carries the session id and the Assistant flag so the hub can apply the correct tools, memory boundary and approval policy. Bridge tokens remain session-bound for the lifetime of the epoch; closing or retiring a session revokes them and aborts in-flight bridge requests.

### Tests

- `cd integrations/pi && npm test` runs the full suite, including `integrations/pi/test/rpc-driver.test.js` (atomic commit/rollback, retirement and credential revocation, bridge authorization, tool gates, memory boundaries, proxy behavior and capability derivation with an injected Pi client) and `integrations/pi/test/rpc-integration.test.js` (real IPC server, LLM proxy, store and driver against a loopback OpenAI Responses SSE gateway that emits token usage).
- Integration cases that launch the real Pi CLI run automatically when `resolveDefaultPiCli()` finds one (`PERSONA_PI_CLI` overrides discovery); the read-only cases additionally require a working bubblewrap binary (`PERSONA_PI_BWRAP_BIN`). Without them those cases skip rather than mock the process boundary.

## Validation

- `cd integrations/pi && npm test`: mapping, lists, pagination, sending (steer, images), interrupting, renaming, push continuity and branches, live model catalogs and session model/thinking changes, scoped-model priority, unsupported effort and permission refusals, busy mode changes, the pi-web default-only catalog, the companion's disk listing and pi-web APIs,
  approval (phone / local dialog / block if nobody answers), `ask_user`, pane reporting in herdr, recording the host, `resume_argv`, and “herdr sessions are not handed to pi-web.”
- node: `server/internal/node/pi_test.go` (fake herdr and runtime): one herdr session row, call routing, recognizing sessions from the extension's pane, missing extensions, resuming in herdr, rejecting when herdr is absent, and serving pi models without taking over shell starts.
- End-to-end (`DSH_CHECKOUT` is used only for its fake model service):
  - All three use the SDK's common acceptance tests (`runtime-sdk/testing/conformance.mjs`: text turns, approval, denial with a reason, questions, token-by-token output, interrupting, continuous pushes).
  - `node integrations/pi/e2e/herdr.mjs`: pi TUI in real herdr (a separate named session, configuration in a temporary directory, herdr pi integration installed), real `personad node`, and the companion:
    one herdr session row, extension serving requests, display from the pane, common acceptance tests, phone messages not typed into the pane, disk listing after `/quit`, then another message resuming and receiving an answer in a new tab in the same herdr space. 2026-11-01: 23/23.
  - `node integrations/pi/e2e/run.mjs`: real `pi --mode rpc` with the extension and real `personad node`: listing, common acceptance tests. 2026-11-01: 16/16.
  - `node integrations/pi/e2e/update.mjs`: automatic updates. pi-web and the companion are installed from the package store (the script supervises the companion like launchd); node's package comes from a directory
    (`PERSONA_RUNTIME_PACKAGES`). No package is offered for the same version; after switching to a node carrying a new version, the extension in pi-web switches in place (same pi-web process, same session),
    the companion installs, exits, and returns on the new version, `current` points to the new version, phone messages still receive replies after the switch, and `/persona-reload` never enters the chat. 2026-11-02: 9/9.
    Unit tests: the last five cases in `integrations/pi/test/pi.test.js` (wait until idle before switching; no switch or message without a command; companion exits after installation; restore and stop retrying when returning to the same version; do not install a mismatched hash).
  - `node integrations/pi/e2e/pi-web.mjs`: real pi-web (isolated configuration directory, this package installed through `packages`, idle reclamation set to 6 seconds) + companion:
    launcher visible before any session exists, creation from the phone, sending, disk listing and pagination after reclamation, waking on another message, extension taking ownership again, and listing sessions created in the web client. 2026-11-01: 11/11.

### Assistant conversations

The pi-web path can start an empty Assistant session and apply session-local tool,
live-context and supervision hooks before the first prompt. The ordinary terminal
pi path does not advertise Assistant starts. Assistant custom state stays outside
user message text; closing the execution session revokes its hooks. Tools verify
the actual session context on every call.

The pi-web launcher advertises one default model row. Choosing it sends no model
or effort override, so pi keeps the model selected inside the new session. A live
pi session can change models and thinking levels from Persona; the catalog comes
from the session's scoped models when available, and otherwise from pi's model
registry. Thinking levels are Persona's low, medium, high, xhigh and max; the
last two appear only when that model explicitly supports them. A terminal pi can
provide the live catalog for the `pi` launcher, while new starts still follow the
terminal's shell path.

Permission mode `default` leaves pi's own approval behavior in place. The existing
pi-web Assistant path also accepts `bypassPermissions` for Assistant sessions.
Other permission modes, including `plan`, are unsupported for pi sessions. No
permission upgrade is inferred during a logical conversation switch. Unit
contracts use fake pi extension APIs and a fake web backend, without a provider
call.

Native shell actions still obey Persona command gates in bypassPermissions. The
adapter reads current tool rules for the actual session, rejects matching shell
commands (including nested shell wrappers), and asks the model to use the scoped
Persona action tool. Failed rule reads block shell execution; ordinary coding
Agent sessions retain their existing behavior. Gate parsing is shared with the
OpenCode companion and covered by its existing contracts plus pi-specific fakes.

A Persona message arriving during an active pi Assistant turn returns retryable
`busy` with `delivered: none`, leaving role, permissions and hidden context intact.
The normal durable delivery path waits for idle, so the next `before_agent_start`
can apply the fresh snapshot and policy together. An answer to the current turn's
own question may resolve that question without changing its role or permissions.
Ordinary coding Agent steering is unchanged.

### Visitor sessions

With `guest_dm_full_session` enabled, the `pi-web` launcher can host a full
visitor DM. Visitor Agents can use `pi-web` or the terminal `pi` launcher.
Both require a node announcing `visitor_isolation_v1` and `visitor_pi_start.v1`.
The separate narrow guest mode still requires a guest-isolated runtime.

Pi chooses its own session ID. The disk companion prepares the web session
with `ensure_session`, or the extension reports the ID of the new terminal
pane. The node records the visitor mark and the manager checks the ID against
existing sessions and concurrent starts. Only after saving the actual ID and
binding the full DM's reply target does the manager send the first message.
This also covers tool discovery on a different live Pi connection.
A failed prepare releases no input. Descendants cannot reply as the DM.

A request from a command in a visitor's session is that session's, whatever
session it names. The node tells it by the command's process and its parents
(`visitorIn` in `server/internal/node/guest_peers.go`,
`nodekit/visitor_origin.go`), on its own socket and for a runtime started there.
A terminal's Pi runs one session. pi-web runs many in one process, so a command
there cannot be told apart: while pi-web lists a visitor's session, a command
that does not name that session gets no Persona tools, the owner's commands
included. Once it lists none, they work again. The node records the process a
session runs in as a runtime lists it, before anything else sees the session
(`nodekit/session_processes.go`), and keeps a visitor's (`visitor_process`). So
this holds while Pi or the hub is disconnected, when another connection takes
the runtime's id, and after the node restarts. Any runtime that lists a
visitor's session and does not isolate it counts as one it runs in. The owner's sessions in pi-web ask
through Pi's connection, which names them, and keep their tools. So do the
owner's other sessions, terminals, timers and Agents.

On Linux, Persona starts a visitor's terminal `pi` through `personad visitor-run`
(`server/internal/node/nodekit/visitor_left.go`). It stays the parent of Pi and
of the commands that leave it. So both are a visitor's for as long as they run,
before Pi has told its session and after it has ended, whichever session a
runtime lists there, and get none of the owner's tools. For a session of the
owner's, open Pi in a terminal of your own. Pi's exit code, signals and terminal
are as without it, and it ends once none of those commands is left. A program that a
visitor's command starts first, such as a tmux server, counts as the visitor's
until that program ends; started again by the owner, it is the owner's. An Agent
in a terminal of Persona's engine is told by its terminal.

This decides whose request an ordinary command is. It is not a sandbox. Its
limits:

- A command left running after pi-web stops listing the visitor's session is
  treated as the owner's, like any other command there.

Persona restricts its own tools and omits owner memory, but Pi retains its local
file and shell permissions: a visitor on a launcher without isolation can act as
the owner's system user on that computer. Use a computer and working directory
appropriate for the access you intend to grant.
