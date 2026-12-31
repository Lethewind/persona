# Model providers and model configuration

## What the three entry points control

- **Settings › Model Providers**: connection method, API protocol, gateway, encrypted credentials, default model, and existing launchers on your computers. The old “Models” page lives here; existing synchronization, hiding, details, and quota features remain.
- **Settings › Model Settings** configures the shared choices for Persona conversations, coding Agents, and background processing. The catalog keeps six editable categories. Each can select a provider, a model, and supported thinking effort. Main chat can have its own choice for the main conversation. Choosing a model within a chat applies to that chat until reset (“A conversation's own model”). [Model profiles](model-profiles.md) switch category bindings and launcher model fields together. `agent_start` and `task_plan` can select a profile tier or an explicit model.
- **Settings › Assistant**: Persona itself: proactive work (scheduled tasks, run history), understanding you (about me, memory), Skills, the machine it runs on, and its working directory. It neither displays nor configures models (#1291): the “Assistant” row on the settings home page has no launcher name, and the page has no “Chat model” entry. This is consistent across iOS, Mac, web, and Android. Switching one chat's model from the chat itself is not configuration either: the pick stays with that chat (“A conversation's own model”).

Launcher-backed purposes support the permission modes their launcher accepts (`default`, `acceptEdits`, `plan`, `auto`,
and `bypassPermissions`). The order is `explicit caller/session override > tier preset > purpose binding > CLI native default`.
The setting normally applies to new starts, with the Inbox AI twin also applying it on resume. Read-only task constraints,
AI twin allowlists, and guest tool sandboxes continue to limit what a conversation can do.

Providers, connections, and uses are the core model configuration and work without execution pools.
Execution pools are a separate opt-in module (`execution-pools`), off by default on new hubs.
Hubs with saved pools keep the module enabled when they upgrade.
See [how to enable execution pools](execution-pools.md#off-by-default-the-execution-pools-module).

The home page has six category rows and separate **AI twin runs** and **Lark /agent** rows, each showing whether it is separately configured or follows its parent (Agents for the AI twin, Conversation defaults for Lark /agent), and the **Meeting minutes** and **In-meeting conversation** rows, each showing whether it is separately configured or follows its category. “Applies To” remains read-only and collapsed by default; those rows open their own editors rather than a category. The manager supplies the catalog and descriptions (forwarded by hub; see “Who owns models” below). Model names take priority; provider details live in the editor. “Unverified” is not repeated across the home page, but real errors and rate limits still appear.

| Category | Configuration ID | Default source | Scope |
| --- | --- | --- | --- |
| Conversation defaults | `assistant` | The assistant's conversation launcher | Persona conversations, Main chat, scheduled tasks, background supervision, In-meeting conversation, and Lark /agent. Each separately configurable purpose can choose its own model |
| Agents | `agent.new` | Claude Code | New Agents and Inbox AI twin execution. The AI twin can choose its own model |
| Information processing | `kb` | The configured background connection or automatic selection | Reply drafting, knowledge organization, session compaction, project organization, action-item extraction, titles, meeting minutes and fallback meeting answers, next-message suggestions, and drafting source subscription recipes. See [meeting and note titles](meeting-minutes.md#titles-8873), [next-message suggestions](assistant.md#next-message-suggestions-4644), and [drafting with a model](../extensions/subscriptions.md#drafting-with-a-model) |
| Information screening | `inbox.triage` | Information processing (`kb`) | Inbox triage and summaries, importance assessment, deciding whether to reply or hand work to an Agent, and automatic Agent session-name refreshes. Screening defaults to `off` when the final binding leaves effort empty. [Automatic session names](agent-work.md#automatic-session-names-4812) |
| Question delegation | `agent.delegate` | Information screening (`inbox.triage`) | Assesses whether to answer an Agent's question on your behalf. On a connection serving Claude over Messages, it selects Opus 5.5 (`claude-opus-5-5`) and clears inherited effort. Other connections keep the screening model and effort |
| Translation | `translate` | Information screening (`inbox.triage`) | Reply, text and mail translation. On a connection serving Claude over Messages, it selects the connection's configured Haiku model or `claude-haiku-5-5`, with effort set to `off`. Other connections keep the screening model and effort |

Meeting minutes and extension purposes can each choose their own model and otherwise follow Information processing.
Owner-words triage can choose its own model and otherwise follows Information screening. See [owner-words triage](owner-utterances.md#triage).

The web settings editor exposes the independent translation row. Native SwiftUI and Compose action bars do not share this React settings view; native model-settings parity remains a separate follow-up.

The background supervisor follows Conversation defaults. It can choose its own launcher, model or effort with a sparse,
revision-checked `PATCH /api/v1/model-config/purposes/assistant.supervise`. Its record is `model_config.assistant.supervise`.
The background conversation uses this default unless the owner has picked a model for that chat.
See [Background supervisor](unified-entry.md#background-supervisor-4927).

Only the independent background conversation and its verified round forks use `assistant.supervise` (#48764). Its own saved conversation pick takes priority. Main, direction leads and other recipients use their own settings for supervision. Changing the model alone leaves task routing unchanged. An incompatible independent binding keeps the message queued until setup is corrected.

The manager checks the selected account and model before dispatch. During a known quota wait, a queued message
keeps its delivery ID and a pending decision stays available for revalidation. Both wait until the reset.
An interrupted turn that the runtime will resume keeps its existing grace period. Unrelated models and accounts
remain eligible. An ordinary rate limit never starts a node-side search through the model catalog.

### The background supervisor in the catalog

Since #5806 the catalog lists `assistant.supervise` once, after the six categories, the AI twin and Lark /agent.
The row matches `GET /api/v1/model-config/purposes/assistant.supervise`. It has `kind: "launcher"`,
`launch: "headless"`, `parent` and `category_id` of `assistant`, and an independent override and revision.
Its group is `group_assistant` and `inherited_from` names Conversation defaults when the override is empty.
The catalog order preserves the positions older clients expect. Profiles keep their six category slots.

Before #5806 the catalog left it out and each client asked for it by its ID with one more request. No client changed with #5806; each of them already draws one row when the catalog lists the purpose:

| Client | Before (hub without the row) | Against a hub that lists it |
| --- | --- | --- |
| Web (`withPurposeAfter`) | Reads the purpose after the catalog and puts it right after Main chat | Builds from before the web's part of #5806 kept the catalog as it is: one row, in the same group (Persona chats · Background process), after Lark /agent and the AI twin instead of right after Main chat, and still sent the request by ID and dropped the answer. Since the web's part of #5806 the page moves the listed row up to right after Main chat and sends no request by ID; the same summary, **Follows Main chat**, description and editor |
| Apple (`ModelConfigurationModel.listing`) | Reads the purpose by its ID once the catalog is in and appends it after the catalog | Keeps the catalog as it is: one row, after the categories, the AI twin and Lark /agent as before (an extension's purpose with fields of its own now comes after it, not before); "Follow Main Chat" and its editor unchanged. Builds with #5806's Apple part send no request by ID (`asksApart`); older builds still send it and drop the answer |
| Android (`ModelCatalogModel.withBackgroundSupervisor`) | Reads the purpose after the catalog and lists it after the last use of its group, else at the end | Does not send the request by ID: one row, under the hub's group name for it, in the same place as before unless an extension has a purpose (its group then comes after this one) |

Builds from before each client asked by ID (web before #5082, Apple before #5083, Android before #5084) draw the listed row with the name and group the hub sends, with no words of their own for it: the web and Android list every catalog purpose by `launch` or `group`; Apple lists a non-category purpose that has `fields` of its own and a `category_id` other than its ID, without the "Follow Main Chat" line, and its editor offers "Restore Default". None of them counts rows or reads the catalog by position, and the editor works from the purpose's `fields`. Done on Apple (#5806's Apple part, `docs/apple/ios.md` "Background supervisor"): no request by ID once the catalog lists the row, each purpose's `description` under its name in the list, and `MOCK_SUPERVISE_LISTED=1` makes `scripts/mock/mock_hub.py` list the row with descriptions (without the flag its catalog leaves it out, the path of a hub before #5806). Android draws `description` since #5802 and never asked by ID for a listed row. Done on the web (#5806's web part, `docs/web/web.md` "Background supervisor"): it moves a listed row up to right after Main chat, asks by ID only when the catalog leaves the row out, and shows every purpose's `description` under its name.

“Triage and summary” currently runs as one call, entirely under information screening; categories do not split it into two calls. persona gets no separate model override. A voice plugin's upstream audio model stays within that plugin's scope, outside the six launcher / text-API categories; text tasks handed from voice to the main chat use the main-chat model. This does not take over external Claude Code Skills or users' existing external sessions.

## Providers and execution methods

| Execution method | Used for | Constraints |
| --- | --- | --- |
| Direct API | Triage, assessment, translation, drafting, knowledge processing, titles | Messages, Responses, or Chat Completions; the manager reads / decrypts credentials and sends requests itself |
| Launcher | Claude Code / Codex chats and Agents | Must exist on the execution machine; the CLI/app-server must actually receive the specific model |
| Plugin model | Integrated voice services | Only models provided by that plugin can be selected; the plugin's own provider and credentials are not changed |

Persona's own model gateway requests use `User-Agent: Persona/<version>` by default; a provider's custom `User-Agent` takes precedence where custom headers are supported. Agent processes send their own headers.

The original `/launchers` API remains. New connections have `kind` of `launcher`, `api`, or `fallback`; omitted on legacy entries, it still means launcher. Messages-protocol API connections (`api` empty or `messages`) can also be selected for the main chat and Agents: node starts claude with their address and key (#2455; see `docs/integrations/claude-integration.md` for environment variables). Responses and Chat Completions connections support only direct calls; `FinishModel` refuses to treat them as launchers. Chat Completions can be configured manually, while extension provider declarations accept only Messages and Responses. Legacy API connections (`ai`, `inbox.*_ai`, `kb.ai`, in the manager's `manager.json` since 2026-11-06, in `hub.json` before) appear as compatibility sources; authentication-file paths and values are not returned to clients.

### Composite fallback providers (`kind: "fallback"`)

A managed provider with `kind: "fallback"` defines a reusable, ordered degradation chain (`fallbacks: [{provider, model?, effort?}, ...]`, 1–8 entries) instead of a gateway address or credentials.

- **Validation and isolation**: fallback providers accept only `name`, `display_name`, and `fallbacks`, reject self-references, reference cycles, and nesting deeper than 4 levels, block deletion of referenced target providers while in use, and are never pushed to nodes in `launchers.catalog` or `launchers.managed`.
- **Direct API purposes**: when an API purpose binds a fallback provider, the manager expands its direct-API targets in order (never silently spawning CLI `model.run`), skips targets that are actively rate-limit paused, in terminal model cooldown, circuit-open, or routed through an offline machine, and degrades sequentially within the same request on degradable failures (rate limits, upstream 5xx/401/402/403/408/529, model-unavailable errors, image-input mismatch, or transient transport errors before streaming text). Usage, circuit health, and terminal cooldowns are attributed to each attempted underlying `(provider, model)`. `review.plan` enforces per-provider repository file allowlists and binds directly to a single concrete direct-API provider.
- **Launcher purposes**: when a launcher purpose binds a fallback provider, launch resolution selects the first compatible, healthy underlying launcher available on the target computer (preferring targets with available quota headroom) and expands remaining launcher targets into `LimitFallbackOrder` for mid-conversation quota handoffs.
- **Testing**: `POST /api/v1/launchers/test` and `POST /api/v1/launchers/{name}/check` probe targets in order, reporting per-target results and succeeding if at least one target passes.

### Ordered candidates on an API purpose

An API purpose with its own record, except `review.plan`, accepts `"candidates": {"mode": "custom", "custom": [{"provider": "launcher.<name>", "model": "<id>"}]}` through the revision-checked PUT / PATCH route. Its effective binding remains the first candidate; the custom list supplies up to eight ordered direct-API fallbacks. `off` or `null` removes the list, and a binding-only save preserves it. Without a custom list, existing single-model behavior is unchanged.

The chain follows a shared purpose's owner record and can combine a purpose's own list with its inherited binding. It skips held, offline, circuit-open, and terminal-cooldown targets, and advances within the same request on model-unavailable and other degradable failures. Existing purpose fallback settings remain later alternatives. Usage, health, terminal cooldowns, and degradation logs name the concrete target that ran or failed.

### Ordered backup model chains on a launcher purpose

An editable `kind: "launcher"` purpose (`assistant`, `agent.new`, `inbox.agent`, `lark.agent`, `larkx.guest`, `larkx.guest.agent`, `meeting.room`, `review.code`, `assistant.main`, `assistant.supervise`, `owner_words.progress`, `schedule.default`, `health.workout`, `task.*`) accepts `"fallbacks": [{"provider": "launcher.<name>", "model": "<id>", "effort": "<level>"}]` through the revision-checked `PUT` / `PATCH /api/v1/model-config/purposes/{id}` route. Up to eight ordered backups may be configured; `null` or `[]` clears the list, and sparse binding saves or profile switches preserve it. When unset, existing single-model behavior is unchanged and the field is omitted on the wire.

- **Defaults for model-less scheduled tasks and the workout analysis** (#38845): `schedule.default` is the model of a scheduled follow-up or routine running in its own conversation that names no tier, launcher, model or effort (follow-ups returning to their origin conversation keep that conversation's model), and `health.workout` is the model of the automatic post-workout analysis (a Health-space task whose id starts with `workout-`). Both are `launcher` purposes that inherit Conversation defaults until they get a binding of their own, so a hub that sets neither resolves exactly as before, and setting one never reads or writes the main chat's record. A task's own record or tier still wins; the task's baseline is `health.workout` for a workout report and `schedule.default` for every other task. They are edited through `PUT` / `PATCH /api/v1/model-config/purposes/{id}` and through `persona_settings` (`model_config.schedule.default`, `model_config.health.workout`), with the same revision, compatibility and provider-delete checks as other launcher overrides. When `health.workout` is set, a workout report whose Health chat runs on a different model or has no matching pick starts in its own Health conversation on `health.workout` rather than falling back to the main chat. They are deliberately not rows of the legacy catalog (`GET /api/v1/model-config`), so older clients see the same list; the inheritance view lists them under Conversation defaults. Code: `server/internal/assistant/models/scheduled_defaults.go`.

- **Validation and visibility**: writes fail closed on unknown, unconfigured, wrong-kind, composite-fallback, hidden, or purpose-incompatible launchers, on duplicate `(provider, model, effort)` entries, on entries matching the primary binding, and on non-empty backup chains when an opt-in purpose has no primary. Hidden launchers are omitted from reads and skipped at runtime unless explicitly authorized in context.
- **Inheritance**: shared read-only `schedule` uses `assistant`'s backup chain. An editable child purpose with its own `fallbacks` uses its own chain; a child that explicitly overrides its primary model binding without setting `fallbacks` stays scoped and does not inherit parent backups; a child with neither a model override nor `fallbacks` inherits its parent's backup chain and filters each backup through the child's own compatibility rules at runtime.
- **Short cooldown failover and half-open recovery**: observed upstream outages (`503 no_account`, `no eligible upstream account`, `529 overloaded`, or repeated consecutive `429 rate_limit` hits) open a bounded per-`(purpose, provider, model)` cooldown (`30s` initial, doubling up to `5m` cap) so an unhealthy model does not poison another healthy model on the same launcher or a backup launcher. While primary is cooling down or unavailable on the target computer, unpicked runs select the first healthy, machine-eligible backup. When cooldown expires, a single bounded half-open probe (`2m` timeout) tests primary while concurrent calls remain on the healthy backup; a healthy reply or check closes the circuit and restores primary traffic, while a probe failure immediately re-opens cooldown with bounded backoff. When every candidate is in cooldown, resolution degrades safely to the eligible candidate whose cooldown expires soonest. Explicit user `model_pick` selections always take precedence and are never overridden by a purpose backup chain. A switched conversation keeps its pick on its segment; when it is one that follows the default, a pick without a model leaves it following ("Recovering an unavailable Assistant launcher").

## Execution form

`ModelPurpose.launch` is a read-only value derived from the purpose's `kind` and ID or parent, not from its provider.
It is returned by the model-configuration list and detail endpoints, never stored in a binding, and rejected in PUT/PATCH.

| Purpose | `kind` | `launch` | Execution |
| --- | --- | --- | --- |
| `assistant`, `schedule`, `schedule.default`, `health.workout`, `task.*`, `assistant.supervise`, `meeting.room`, `inbox.agent`, `lark.agent` | `launcher` | `headless` | Background process, without a terminal panel (`meeting.room`: always Claude Code's CLI, #7980) |
| `agent.new`, `larkx.guest.agent` | `launcher` | `engine` | Interactive Agent in the target computer's terminal host |
| `kb`, `inbox.triage`, `agent.delegate`, `meeting.minutes`, other API purposes, `extension.*` | `api` | omitted | HTTP requests sent directly by the assistant; with a Claude Code, Codex, or Antigravity launcher that has no Messages gateway picked, one isolated headless CLI run (`claude -p`, `codex exec`, or `agy -p`) per request on the main chat's computer (#5823, #12027) |
| `plugin.*` | `plugin` | omitted | The plugin's own model service |

Non-launcher purposes always have an empty launch value, even if their parent is a launcher.
`ApplyModel` overwrites any caller-supplied `launch` in node-call params. `startOn` requires `headless` before
`assistant.send`; a new `AgentStartParams` requires `engine` before `session.start`. Existing launcher, model, effort,
permission and resume choices are unchanged.

The web page groups purposes by `(kind, launch)`: **Persona chats · Background process**, **Agents · Interactive**,
**Background processing · Direct API**, then **Extensions** (only when installed; extensions' own API purposes stay here).
The background-process group includes the AI twin, Lark /agent, and the In-meeting conversation. The AI twin takes
its model from Agents. Lark /agent and the In-meeting conversation take their models from Conversation defaults.
Meeting minutes follows Information processing in the direct-API group. Each editable purpose shows its current
source and can return to following its default. Scheduled tasks use Conversation defaults unless they have their
own model choices.

Each row's neutral execution chip has a fixed form and a backend that follows the effective provider:
`Background process · claude -p`, `Background process · codex app-server`, `Interactive · herdr · claude`, `Direct API · Messages` / `Responses` / `Chat`, or `Direct API · claude -p` / `codex exec` / `agy -p` when a launcher without a Messages gateway is picked for an API purpose (#12027).
The terminal host is a computer setting, not a provider property: only a purpose bound to a known computer shows its
configured default host; `agent.new` says **By machine**. The editor previews backend changes before saving.

The trailing **?** expands an inline explanation on desktop hover, keyboard focus or click (including touch).
Click pins or closes it; Escape or a click outside dismisses it. This stays inside the settings card so long explanations
remain readable on narrow screens and at larger text sizes, without nesting a help button inside the edit button.
The explanation covers environment, configuration directories, compatible providers, typical uses and the current backend:
headless processes use the assistant's working directory and the launcher's environment/configuration;
interactive Agents use the target computer's terminal host environment and launcher configuration;
direct API purposes use provider connections/credentials and no terminal or Claude/Codex profile;
plugins use their own environment, configuration and credentials.
**Unverified** means launcher execution on the target computer has not been confirmed, not that a paid model request succeeded or failed.
The web leaves it out where it says nothing (#20353): on a purpose that calls a model API directly (a direct API connection,
or a managed launcher's Messages gateway rather than a CLI run per request) and on one whose calls already went through.

### Testing background Direct API drafts on the web

The editors for information processing, information screening, and question delegation fetch the selected connection's
model list through `POST /api/v1/launchers/discover`, while retaining manual model-ID entry. Reasoning choices follow the
selected model's metadata; an existing unlisted value remains visible rather than being silently replaced.
For capabilities the hub knows before discovery, the picker offers the connection's supported levels. A saved
unsupported choice stays visible until changed, and calls use the provider's default effort in the meantime.

**Test connection** sends the draft connection name, model, and effort to `POST /api/v1/launchers/test`. The manager resolves
the saved connection's encrypted credentials and network route and issues a small request, with the same effort translation
as real API calls (`off` becomes Chat Completions or Responses `none`, for example). A successful result echoes the tested effort and includes
`ms`, the elapsed provider request/response time in milliseconds. If a Chat Completions gateway rejects the parameter itself,
or either OpenAI-compatible protocol explicitly rejects the Off value before streaming, the hub can make one modified
attempt with the effort omitted. A successful retry returns an empty `effort`; the selected level has not been verified.
Authentication, missing-model/endpoint, timeout, and other failures keep actionable details, with credentials redacted.

Omitting effort (or sending `null`) tests the saved connection's default effort, which real API calls also inherit when
their purpose has no effort override. An explicit string overrides that default; `""` tests clearing it in a provider
draft. The purpose editor sends its resolved inherited effort when one is shown and otherwise omits effort for **Use
default**, while the provider wizard sends its draft value, including an explicit clear. A stored `no_effort` Chat
capability can resolve the requested effort to empty; that empty echo is expected because real calls apply the same
capability. Connection tests never inherit an unrelated purpose's effort.

A test never saves the draft or changes purpose/provider defaults. Verification belongs only to that open draft:
changing the connection, model, or effort invalidates it, including while a request is outstanding. Closing the editor
discards it. Launcher execution health is a separate status; an API probe does not verify a launcher.
The iOS and Android purpose editors do not yet provide this draft test; Android also retains its free-text purpose effort
field. Native parity is tracked in #6887.

### Managed sample diagnostics with `model_probe`

The assistant's `model_probe` MCP tool runs 1–10 caller-supplied samples through one **saved** provider. Unlike the web
editor's draft connection test, its public input has no draft connection fields: a caller can select only the registered
provider name, `messages` or `chat` on that same gateway, and optional model/effort overrides. The manager alone resolves
the sealed key, custom headers, proxy and `via_machine` route. Unknown fields, including `api_key`, `headers` and
`base_url`, are rejected before any request is sent, and neither credentials nor arbitrary connection overrides appear
in the result.

This is configuration-read-only, not side-effect-free: every sample is a real provider inference request and may consume
quota. It does not write settings, profiles, purposes, launchers, conversation state, launcher health, or Chat
compatibility cache entries. Restricted Inbox handling chats do not receive the tool.

Each sample has a required nonempty `user` and optional `system`, `id`, and `label`. Combined system+user input is at most
128 KiB per sample; IDs and labels are at most 128 Unicode code points. Concurrency is 1–4 (default 1), `max_tokens` is
1–8192 (default 256), and each sample's end-to-end timeout is 1–180 seconds (default 30). The raw JSON argument envelope
is capped at 8 MiB, which covers all ten samples at the prompt bound with JSON escaping and the fixed fields. A direct
provider response is read up to 4 MiB. A `via_machine` response is first buffered by the existing `model.http` transport
under its separate 16 MiB cap, then subject to the same 4 MiB probe parsing cap. Returned text is credential-redacted and
UTF-8-safely truncated to 32 KiB; redaction replaces every occurrence of a stored credential/header value, even when it
appears as ordinary answer text. Provider-controlled block types and `Retry-After` are redacted too. A usage entry whose
field name requires redaction is omitted rather than returned under a colliding `***` key; ordinary numeric usage is
unchanged.
Results remain in input order and report `index`,
optional `id`/`label`, `ok`, full sample `ms`, `http_status`, redacted `error`, ordered unique `block_types`, bounded
`text`, separate `text_truncated` (the 32 KiB output cap) and `generation_truncated` (the provider's token limit), optional
numeric `usage`, and the number of compatibility `attempts`. Messages block types include `thinking` and
`text`; Chat reports `reasoning_content` and `text` without returning reasoning as answer text. The top level reports the
resolved provider/API/model/effort and total/succeeded/failed/total_ms.

Messages requests use non-streaming responses; Chat uses the normal SSE stream. `effort:"off"` always puts
`thinking:{"type":"disabled"}` on the Messages wire and `reasoning_effort:"none"` on Chat rather than silently using a
model-specific low-effort fallback. Existing bounded Chat compatibility retries may remove a rejected effort field,
rename `max_tokens` to `max_completion_tokens`, or remove `stream_options` after a 400/422 rejection; the per-sample
`effort` describes the final attempt and becomes empty
when effort was removed, while the top-level `effort` remains the requested/resolved value. A 429 is never retried: its
status and credential-redacted `Retry-After` header are returned (ordinary values are unchanged). HTTP, network, timeout, malformed-response, stream-error,
HTTP-200 provider errors, refusals and empty/unfinished-stream failures remain attached to their sample instead of being
silently counted as successes. A provider token-limit ending remains a successful inference with
`generation_truncated:true` so partial text cannot be mistaken for a complete answer.

## Sending through a computer (#4775)

API purposes are HTTP requests the manager sends from its own machine. When that machine has no route to the provider
(a locked-down server, a home server behind a restrictive network) while one of the user's computers does, an API
connection can name that computer under **Send through** (`via_machine`). Empty is **The hub itself**, the behavior
before this setting.

- **What moves**: only the network hop. The manager still builds every request (prompt, model, parameters, headers)
  and reads every answer (stream parsing, errors, the upstream gate); the request goes to that computer's node as one
  `model.http` call (`docs/protocol/protocol.md`, "hub ↔ node RPC"), and the node sends it with its own network and
  proxy settings. "Test connection" and "Fetch models" go the same way, so a test says what real calls will do.
- **Credentials**: the manager decrypts the key as before and puts it in that one call's headers. The node never stores,
  logs or shows it, never puts it in an error, and zeroes the params once read. No key is configured on the computer.
- **Streaming**: the node reads the streamed answer to its end (at most 16 MB) and returns it whole; the manager parses
  it as it would a direct stream. Calls that only use the final text behave the same.
- **Cancelling**: when the manager stops waiting (a timeout, a stopped conversation) it sends `rpc.cancel` and the node
  ends the request; the call's deadline goes along as `timeout_ms` (capped at 10 minutes on the node).
- **Redirects**: the node never follows one; it returns it, and the manager's client decides as it would without the node.
- **Offline or gone**: an offline computer fails the purpose at once with "<computer> is offline", without falling back
  to the manager's network and without retries; a computer this manager no longer has says so; an older node without
  the `model_http` capability says to update it.
- **Which computers**: only a direct API connection (`kind: "api"`), and only a computer this manager carries (another
  manager's machines are not its to call). Others are 400. Changing it clears the connection's recorded failures.

## Running API purposes on a launcher (#5823, #12027)

Many users have no API key, only Claude Code, Codex, or Antigravity (`agy`) logged in on a computer (a subscription), which is what runs their
main chat and Agents. An API purpose (`kb`, `inbox.triage`, `agent.delegate`, their uses, `extension.*`) may therefore
pick a launcher provider too (with no extra `ModelBinding` field): each request then runs that launcher's CLI headless,
once, on a computer and returns its final text. Nothing reads, copies or re-serves the login (#4220 is a different thing):
only the prompt and the answer travel.

- **Which providers**: a launcher whose CLI is Claude Code (`claude`), Codex (`codex`), or Antigravity (`agy`) — plain
  CLI, `~/.zshrc` / `PATH` launcher, built-in Antigravity companion launcher, or a managed launcher that does not speak
  Messages — on that computer and in its scope. A managed launcher that speaks Messages keeps being called over HTTP with
  its own address and key, as before; direct API connections are unchanged. Other CLIs/runtimes without a verified
  zero-tool contract (such as `omp` or external runtimes) are not offered, except the verified dynamic drivers below. A
  launcher deleted since it was picked fails with "can't call this provider", never a run.
- **A verified dynamic driver**: a connected runtime may advertise the driver SPI with both `uses.model_invocation` and
  `behaviors.model_run`. The node admits it only while a dynamic `ModelInvoker` is registered at the same adapter key,
  marks its launcher `model_run: true`, and sends the run over `driver.invoke`; a non-empty effort must be in that
  descriptor's effort vocabulary. The manager additionally requires the descriptor facts and rejects remote-agent
  launchers. Disconnecting the runtime revokes both registry entries, so later requests fail closed.
- **An external Antigravity companion on the node's own sign-in** (#28936): the node yields to an external `agy`
  companion (`docs/integrations/runtimes.md`, "Antigravity CLI"), and its `agy` launcher is then offered here too when the
  node verified, as the companion said hello, that the run would be the same account: the companion's own process
  connected on the node's `runtime.sock` (not a daemon's link, a named pipe or a relay) as the node's user, it is the
  default `agy` runtime (not a custom runtime id nor a remote-agent instance) on the node's own companion package, and
  the agy directory its hello names (`data_dir`) is the node's. The node then lists the launcher with `model_run: true`
  and answers `model.run` with its own `agy`, as for the built-in companion; nothing runs through the companion. Without
  any one of these the launcher stays refused, so a companion on another agy directory never runs on the node's
  sign-in (#12120). Code: `localAgyAccount` in `server/internal/node/agybridge.go`.
- **Which computer**: the main chat's (Settings › Assistant), which the purpose's `machine_id` in
  `GET /api/v1/model-config` names. With none set, the purpose says so.
- **What is sent**: the manager resolves the purpose as always, then sends one `model.run` call to that computer's node
  (`docs/protocol/protocol.md`, "hub ↔ node RPC") with the launcher, the chosen model and effort (empty: the launcher's
  own), the system prompt and the conversation. A single user turn goes as it is; several are rendered as one transcript
  (`prompts/tools/launcher_run_input.md`). The answer is the run's final text, with the CLI's token counts when it
  reports them.
- **An error line is not an answer** (#18444): a CLI can end its run normally with its own error where the answer would
  be. agy does so for an account error, one line as the whole answer (`⚠ RESOURCE_EXHAUSTED (code 429): Individual quota
  reached. Resets in …`). `proto.CLIErrorKind` reads that line (only as the whole text: an answer that quotes one is an
  answer), and the manager fails the call instead of handing the line on: a used-up quota names the launcher, its
  computer and the CLI's words about the reset, a signed-out account reads like the node's `model_run_logged_out`, and
  any other status goes as the CLI wrote it. Claude Code's and Codex's usage-limit lines, which fail the run on the
  node, read as the same quota failure. The check is the manager's, so a computer whose node still returns the line is
  covered. The connection test (`launchers.check`, Settings › Models' Test, the settings tool's `test`) fails on such
  an answer too, with the line as its error, on the node and again in the manager for an older node; launcher health
  classes the quota line as the account's limit, not something to repair.
- **Counting**: these runs leave no transcript on the computer, so the manager logs one `model_usage` line per
  completed purpose call on any route (`api`, `api_via_node`, `cli`): purpose, operation (Inbox event grouping is
  `inbox_group`), provider, model, result and input / output / cache read / cache write tokens (#10492), and for a
  failed call `error="…"`, its reason on one line (#18444). A failed HTTP answer gives only its status and, when it is
  a short identifier, the gateway's error code or type (`ai: HTTP 429 account_quota_exhausted`), never the response
  body or message, which can echo the request (`ai.LogReason`, #18514; Agent naming's failure logs never show the
  provider's words, #7337). Other failures (a declined text, a launcher's error line) keep their words; never the
  prompt or the answer. A call that never ran (paused, nothing configured) is not logged. Extensions' `model.complete` calls are logged the same way, one
  line per request to the model. Each logged call is also added to the manager's `model_usage` table, one row per UTC
  day, purpose, route, provider and model (calls, failures, the four token sums); a write drops the days older than 60.
  For `inbox.judge`, the manager also keeps `inbox_judge_hourly` for the current UTC day and seven
  complete days, pruned on writes. Only `state = 'counted'` sums to daily calls and failures for
  hours recorded since migration. Group by operation (`done_auto`, `done_manual`, `link_auto`,
  `link_manual`, `dispatch_reuse`, `acceptance`, or `other`). Each concrete fallback attempt follows
  the same counting rules. Excluded calls have their own state. The last effort encoded for HTTP or
  sent to the launcher is observed at the manager. A node may ignore an optional lowering
  (`low_optional`), and `default` leaves the effort to the provider.
  Other states count outcomes separately. A successful call can still fail JSON decoding or
  evidence checks. A negative match without a proposed candidate is a valid decision.
  Immediate, deferred, truncated JSON and recovery retries do not count as final failures.
  Automatic completion records `unjudged` only when saved on the turn, which can still recover later.
  Each row holds only the hour, bounded categories (including elapsed time bands), and counters.
  No prompt, answer, identifier or error text is stored in this breakdown.
  `GET /api/v1/model-config` gives each listed purpose its last 7 UTC days as `usage` (its own calls and those of the
  unlisted uses under it: Information processing's titles, translation and the rest), and the web's Settings › Models
  shows "Last 7 days: N calls · M tokens" under a purpose with calls (#10498), then the failure rate and count when any
  of them failed ("· 12.5% failed (773)", #20353), so a purpose whose every call fails does not read as merely busy. The
  rate sets its tone: plain under 2%, orange up to 10%, red above. Its tokens are input + output + cache
  writes; cache reads are left out of that number, since they cost a fraction and would swamp it, and the line's
  tooltip lists all four. A direct API purpose's `circuit` (its live breaker: the last calls since the hub started)
  tells now from the past: with a clean window the 7-day failures lose their tone and read "· the last 6 went
  through", failures in the window show beside the status ("Recent: 2 of 6 failed"), and a tripped breaker's status
  is red (open) or orange (half open). `circuit.last_failure` is the last failure's one line (`ai.LogReason`) and
  `last_failure_kind` what it ran into, which the hub tells from the error itself, never its text
  (`purposeFailureKindFor`: `timeout`, `truncated`, `rate_limit`, `auth`, `upstream`, `other`). The live window
  excludes caller cancellation, a model refusal, a missing configuration, unsupported image input and a short-budget
  best-effort call's timeout (logged `result=timeout_fallback`, not counted as a failure anywhere). An excluded
  half-open probe only releases its probe generation. The separate 7-day usage accounting still records a completed
  refused call as a failure. The row's **?** and the editor show both, and suggest a lower effort when the purpose runs
  at the highest (`xhigh`, `max`) and ran out of time or output. The Apple and Android apps do not show it yet.
- **How it runs and isolation guarantees**: the node runs the launcher in a fresh `persona-check-*` temporary directory
  that is removed afterwards. Prompts and system instructions are passed through `0600` temp files / stdin (never argv)
  and are never logged. Each supported CLI enforces zero-tool, zero-MCP, zero-hook, and no-session-persistence boundaries
  and **fails closed** (refuses with an update error rather than retrying without isolation) if the installed CLI rejects
  any required isolation flag:
  - **Claude Code (`claude -p`)**: `-p --output-format json --max-turns 1 --no-session-persistence --tools '' --strict-mcp-config`,
    `--system-prompt-file` for the system prompt, `--settings` with `{"disableAllHooks":true}`, and prompt on stdin.
    Any residual Claude project entry for the temp directory is removed on exit.
  - **Codex (`codex exec`)**: `exec --ephemeral --ignore-rules --skip-git-repo-check -s read-only --color never --json`
    runs with an isolated `CODEX_HOME`. The node preserves the launcher login and
    provider, derives a tool-free catalog from `codex debug models --bundled`, and writes the catalog path, disabled
    tools, approval policy, optional system instructions file and effort to the isolated `config.toml`. Native
    `--disable` flags turn off execution, connectors, hooks and memory. The user prompt goes through stdin (`-`).
  - **Antigravity (`agy -p`)**: runs with a workspace-scoped custom agent (`.agents/agents/persona-model-run/agent.md`)
    declaring `tools: []`, `commandExecutionPolicy: off`, `mcpServers: []`, `skills: []`, `plugins: []`, `subagent: false`
    (with the system prompt as its Markdown body), paired with defense-in-depth `--settings` (`agentMode: ""`,
    `toolPermission: "strict"`, `allowNonWorkspaceAccess: false`, `disableSlashCommands: true`, `statusLine`/`title`
    disabled, and `permissions.deny` covering `command(*)`, `read_file(*)`, `write_file(*)`, `read_url(*)`,
    `execute_url(*)`, `mcp(*)`, and `unsandboxed(*)`), `--disable-slash-commands`, and `--input-format stream-json --output-format stream-json`
    so the prompt is fed on stdin as a single NDJSON user turn. Each run gets a fresh agy folder of its own inside the
    temporary directory (deleted afterwards) that links only the sign-in files (`antigravity-oauth-token` and the unified
    pair), `installation_id` and `builtin` (read-only copy fallback on Windows), so global `~/.gemini/config/` hooks,
    MCP servers and skills and `~/.agents/skills` are never loaded and zero session files or SQLite rows are written to
    the user's real `~/.gemini/antigravity-cli/`. agy gets the folder by flag and keeps the user's `HOME`: the hidden
    top-level `--gemini_dir` for `agy -p`, `--gemini-dir` for `agy acp`; shell launchers get it on their command line
    and pass it on, and the login shell, a wrapper's `$HOME` paths and the macOS keychain sign-in resolve as usual. Whether
    an agy takes the flag is asked once per binary (path, mtime, size) or per shell launcher for an hour with
    `agy acp --help` (`server/internal/node/agentexec/agy/agygeminidir`; at most 10 seconds and a quarter of the request's remaining
    time, so a wrapper that hangs cannot use up the run's own time); an agy that does not list it, or refuses it at run time (`flags provided but not defined`, which
    also drops the cached answer), gets the folder as `HOME/.gemini` under a replaced `HOME` (and `USERPROFILE` on
    Windows) with a macOS `Library/Keychains` link, as before. The auto-updater stays off through
    `AGY_CLI_DISABLE_AUTO_UPDATE=true`, so no `last_check.timestamp` is written ahead of time.
    When the installed `agy` advertises native per-session `systemPrompt.append` over `agy acp`, the node reuses
    on-demand isolated warm `agy acp` workers (`--include-default-customizations=false --disable-telemetry`, `mcpServers: []`,
    per-session `session/new._meta.antigravity.systemPrompt.append`, immediate per-session cleanup after `session/close`,
    120s idle eviction, and 50-request rotation), one per process key: the launcher and, for a managed launcher, a SHA-256
    fingerprint of its channel (provider, base URL, key, headers, proxy, environment). Up to three workers of different
    keys live side by side, so launchers used in turn do not restart each other; a new key evicts the least recently used
    idle worker, and goes cold when every worker is busy. The model and effort are set per session (`session/set_model`,
    `session/set_config_option`) and are not part of the key. A managed agy launcher (one without extra arguments) is
    pooled too: its provider (`gemini` when it carries a Gemini key or base URL) goes into the worker's own isolated
    `settings.json` and its key and address into that process's environment only; agy's machine-wide `settings.json`
    `modelProvider` is never read or written, and the agy settings editor no longer offers it. For agy's own sign-in the
    worker is replaced when the stat of `antigravity-oauth-token` or, on macOS, the dates of the login-keychain sign-in
    item change (#17860). Requests transparently fall back to cold `agy -p` on slash-command prompts,
    conflicting model/effort arguments, a busy worker, missing capabilities, or transient startup failures;
    unexpected permission, elicitation, or tool requests fail closed and destroy the worker (any error or abnormal
    `stopReason` such as `cancelled` or unknown also destroys the worker, while normal terminal stops—omitted/empty,
    `end_turn`, `max_tokens`, `max_turn_requests`, or `refusal`—preserve the answer and warm worker, except that an answer which
    is only agy's quota or sign-in error line drops the worker).
- **Concurrency and time**: at most two runs at a time on one computer; others wait for a slot within their own time.
  The call's deadline goes along as `timeout_ms` (2 minutes without one, at most 10); when the manager stops waiting it
  sends `rpc.cancel` and the node kills the run. Each run pays a CLI start (seconds) on top of the answer, so this suits
  background work.
- **To-do titles on a launcher wait longer** (#13443): the title `todo.title` gives a to-do a task opens is asked for
  in the background (`docs/assistant/todos.md`, "To-do titles"), within 15 s on an API connection and 50 s on a
  launcher, inside that naming's one minute: agy runs that answered took 12 to 48 s in the issue's logs, so 15 s cut
  off runs that would have answered. `POST /api/v1/modules/task-workspace/retitle`, which its caller waits for, keeps 15 s.
- **Background dispatch similarity checks on a launcher wait longer** (#34497): the overlap check (`inbox.judge`,
  operation `dispatch_reuse`) resolves once and keeps 18 s on direct API connections and on synchronous foreground
  callers (`task_plan`, `agent_start`, and plan Start) so interactive requests stay within client timeouts; background
  open-plan overlap refreshes wait up to 50 s on a CLI launcher (inside their 2-minute refresh window). CLI launcher
  calls request `DisableThinking` so non-suffixed models lower to optional `low` effort, direct API calls keep their
  configured thinking behavior, and any unavailable check logs the underlying error reason.
  The same question within 10 minutes (the instructions, the proposal, the candidates by task and text, and the models
  it runs on) takes the answer it had, so a plan's check at its start, or `agent_start`'s second one, does not wait for
  the model again (#39847). A task made in between is a new candidate and is asked about. Not kept: a failed call, an
  answer that names no candidate or whose quotes do not hold, and the answer of a fallback standing in for the model.
  A check set to run on a chain (a fallback provider, or the user's own candidates) is asked every time.
- **Purposes that call tools**: no API purpose uses the provider's native tool calling. Inbox event grouping
  (`inbox_group.go`) asks for its tools in its JSON answer and the manager runs them, so it works unchanged, each step
  within its 45 seconds; a step that runs out of time falls back to the rule grouping, as any failed model call does.
- **Errors**: an offline computer fails at once with "<computer> is offline", without a fallback. A CLI that is not
  logged in, a run past its time and a node too old for `model.run` (capability `model_run`) each say so, localized.
  Other failures carry the end of what the CLI printed, without keys, URLs or addresses.
- **What does not change**: the automatic fallback of an unconfigured API purpose still picks only HTTP connections;
  "Send through" (#4775) belongs to HTTP connections and is not involved; the upstream rate-limit gate does not apply
  (the CLI's own subscription limits do).

## Model inheritance catalog

Settings clients can request `GET /api/v1/model-config?view=inheritance` to show where a purpose's model comes from
and what it would use after clearing an override. The selected Assistant Manager computes the response. Version 1
adds `layout_version`, an opaque `overrides_revision` scoped to that Manager, and `counts` to the catalog. The
revision covers the listed purposes, record revisions and the configuration their defaults depend on. Usage,
health and localized text are excluded.

Each listed purpose includes `inheritance`, and `GET /api/v1/model-config/purposes/{id}` includes the same
projection. The `kind` is `root`, `child`, `independent` or `read_only`. `root_id` and `parent_id` describe
the model tree. The legacy `parent` and `category_id` still serve existing clients and profiles. Lark /agent
follows `assistant` for its model and `agent.new` for its permission mode. Information screening follows `kb`.
Question delegation, translation and owner-words triage follow information screening directly.

`model_state` is `overridden` when a purpose saves any of the four `overridden_fields` (`provider`, `model`,
`effort`, `orchestrator`). Other rows report `inherited` when they follow a model parent, `disabled` for an
unconfigured plan reviewer, or `default` when they use their own default. `counts.total` adds up `counts.by_root`
for `assistant`, `agent.new` and `kb`. Each writable child with an explicit model field contributes one, even
when it explicitly selects a value it already inherits. The three roots, independent reviewers, read-only uses,
permission-only changes, extension candidate chains and role text contribute zero. The view includes eligible voice
plugins and existing tasks with model overrides. `counts.plugins` counts voice plugin overrides separately.

A child or voice plugin with a model override carries `reset`. Its `target_kind` and `target_id` name the direct
parent purpose or the plugin's own default. `effective_resolved` previews the actual model after the purpose's
policy runs, such as translation's Haiku and question delegation's Opus on a Claude Messages connection. Compatibility
uses the execution computer's saved capability facts. `compatible` is `true`, `false` or `null` when the facts
cannot confirm it. `reason_code` identifies the reason and `reason` uses the request language (English, Simplified
Chinese or Japanese). The compatibility check makes no node or model probes. It checks guest isolation for meeting
rooms, Inbox support for the AI twin, and background execution for Lark /agent. A desktop default can fall back to
Claude Code, which is shown as the target provider. The preview also identifies the supervision role's speed and
fallback choices that a reset would clear when those choices are saved.

An unqualified catalog GET retains the original six category slots and their order, grouping and field presence.
Older Managers omit `layout_version` even when asked for the inheritance view, so clients can use their legacy
catalog. A detail request with `?view=inheritance` also reads the existing launcher and local default snapshots for
its other fields. The shared types and compatibility samples live in `schema/wire/model-inheritance.schema.json`
and `spec/fixtures/model-inheritance/catalogs.json`.

### Reset and undo model overrides

The inheritance catalog includes `override_writes: true` when both the Hub and the selected Manager support reset
and undo. Settings clients use a full device credential and name the Manager in `X-Persona-Manager` on both writes.

- `POST /api/v1/model-config/overrides/reset` takes `scope`, `expected_revision` from the inheritance catalog, and
  `dry_run`. A scope of `all` covers visible overrides across the three everyday defaults. Use `root` with a root
  `id` for one group, `purpose` with a purpose `id` for one use, or `plugins` for independent voice plugins. The
  everyday default rows and both independent review models stay outside these scopes.
- The Manager evaluates parents first and keeps any override whose replacement is incompatible or unverified. Bulk
  resets also keep overrides whose replacement would require a desktop-to-Claude-Code fallback. The response lists
  `planned`, `applied`, `skipped` and `unchanged` rows. A dry run returns projected counts and an empty `applied`
  list. A committed change returns its new revision and an `undo_receipt`. A dry run or no-op keeps the current
  revision and omits the receipt.
- Reset clears the model override fields, retaining permission mode, configuration directory, execution pool, and
  extension candidate settings. Supervision also clears its saved speed and fallbacks while retaining the role text.
  If a parent change would leave a retained use incompatible, or information screening would stop working for an
  enabled plugin, the Manager returns `422`. An unreadable screening dependency list returns `503`.
- `POST /api/v1/model-config/overrides/restore` takes the same `undo_receipt` within ten minutes. The Manager
  authenticates it, resolves the earlier choices against the current configuration, and returns the new revision,
  restored rows and counts. A changed row, stale catalog revision or reused receipt returns `409`. An expired
  receipt returns `410`. A choice that cannot be restored returns `422`. Both commands write all accepted
  rows in one revision-checked transaction.

### Switch all models

Settings › Models offers one **Switch all models** action when the inheritance catalog includes `switch_all: true`
(both the Hub and the selected Manager support it). On Managers that advertise `background_opt_in: true`, it changes
the **defaults only**: the conversation and Agent defaults (`assistant`, `agent.new`), plus background processing
(`kb`) only when opted in (`include_background`), and on request the explicit overrides under the defaults being
switched, the scheduled tasks' own model fields and the active profile's Agent presets. Background processing (`kb`
and any explicit overrides rooted under it such as `inbox.triage`, `agent.delegate`, `translate`, `meeting.minutes`,
`owner_words.triage` and extension API purposes) stays unchanged by default because its high-frequency calls can trigger
rate limits or risk controls on sign-in subscription launchers. Uses that inherit follow without a write. Voice plugins,
the independent review models and per-conversation picks are never written by the switch itself. The shared types and
samples live in `schema/wire/model-switch-all.schema.json` and
`spec/fixtures/model-switch-all/commands.json`.

- `GET /api/v1/model-config/switch-sources` lists the sources the switch can name, grouped as `launcher` (a launcher
  on your computers), `managed` (a launcher or channel added in Persona) and `api` (a direct API or extension
  connection), with each source's models and thinking levels, sets `balanced: true` when the Manager accepts
  balanced-pool switches (`sources`), and sets `background_opt_in: true` when the Manager keeps background processing
  (`kb`) unchanged by default and accepts `include_background` to opt in. `health` comes from the provider's saved status
  only; nothing is probed. A Manager that omits `background_opt_in` is an older Manager: it may switch `kb` and its
  overrides along with the other defaults even when `include_background` is omitted. All clients disclose this legacy
  behavior and require an explicit confirmation before Apply; they still omit `include_background` so strict older
  Managers accept the request. Confirmation resets when the Manager or page changes or sources are reloaded.
- **Machine runtimes** (#50078): full-access clients that opt in with `runtime_sources=1` can offer a compatible live
  runtime in single-model mode without a managed account. Opening the source menu reads launcher availability, not
  every model list. Selecting such a runtime asks `GET /api/v1/model-config/switch-sources?runtime_sources=1&provider=<id>`
  for the advertised model IDs and thinking levels on the Assistant computer. Without opt-in, the existing source list
  is unchanged. A `single_source_only` row cannot join balanced pools or change Agent presets. To apply a runtime-only
  switch, echo the `runtime_preview` token from the dry run; HTTP 409 means another preview is needed, including when
  the live plan changes with no settings edit. Runtime-only switches reject `follow_defaults: true`; existing
  conversations keep their model choices. This never grants background invocation or changes pinned settings.
- `POST /api/v1/model-config/switch-all` takes `provider`, an optional `model` and `effort`, optional `sources`
  (2–3 distinct `{provider, model?, effort?}` entries with at least two launcher or managed sources for a balanced
  pool), `include_background` (off by default; clients omit it unless the Manager advertises `background_opt_in: true`
  and the user opts in, so older Managers decoding strictly with `RejectUnknownMembers` continue to work during rolling
  upgrades. If that capability is absent, clients warn that the older Manager may switch `kb` and its overrides, and
  require explicit confirmation before applying. Older clients omitting the field on a Manager that supports the
  capability leave `kb` and `kb`-rooted overrides untouched),
  `include_overrides`, `include_tiers`, `tiers_mode`, `follow_defaults`, `clear_routine_overrides`, `dry_run`
  and `expected_revision` from the inheritance catalog. It uses the same full device credential and `X-Persona-Manager`
  header as the override commands. Each target is checked the way a single edit is (the model ID, the final screening
  binding, the connection) and then with the override reset's compatibility evaluator. A target that fails or stays
  excluded by default is listed in `skipped` with a localized reason (`already_matches`, `incompatible`, `read_only`,
  `triage_in_use`, `launcher_required`, `invalid_model`, `no_active_profile`, `balanced_kept`, `background_kept`,
  `keeps_its_agent`, `pinned_direction`, `pinned_conversation`). Even when `include_overrides` is on, explicit overrides
  under `kb` stay skipped as `background_kept` unless `include_background` is also on. A default whose change would leave
  an inheriting use unable to run, or break a plugin that needs information screening, is skipped rather than failing the
  switch. A dry run writes nothing and returns the projected revision.
- **Balanced pool mode (`sources`).** Omitting `sources` keeps the single-source switch unchanged. With 2–3 `sources`,
  each default and override takes the first compatible source in `sources`, and Agent presets (`include_tiers` is always
  included) become cross-family, remaining-quota-paced balanced pools (`ModelTier.Balanced`, `candidate_policy: pace`,
  `after_candidates` and `balanced: true` on each preset change) using the compatible launcher sources and the lossless
  thinking-level ladder. When no model profile is active, a dry run reports `will_create_profile: true` (seeding
  `core`, `dev` and `economy`), and applying atomically creates and activates a unique `balanced` profile (`created_profile: true`, `active_profile_id`)
  in the same revision-checked write. Undo checks both the profile catalog and active-state revisions, deletes the
  auto-created profile, and restores the previous active state alongside the defaults.
- **Thinking levels are kept.** With no `effort`, each target keeps its own level when the new model takes it, else
  gets its rung of a ladder (core deepest, dev medium or high, economy light). core, dev and economy never collapse
  into one level, and every preset level passes the tier check before it is written.
- **Balanced presets** (several candidates paced by quota headroom) are kept as they are unless `tiers_mode` is
  `all`, which replaces them with the single target.
- **One write, one Undo.** The accepted purpose rows and the model profile catalog are written in one
  revision-checked transaction under the model lock. A committed switch returns the same ten-minute
  `undo_receipt` as an override reset; `POST /api/v1/model-config/overrides/restore` puts back every row and
  preset it wrote (`restored_presets` names the presets) if nothing changed them since, else returns `409`.
- **Following the defaults is a separate choice, off by default.** With `follow_defaults`, every conversation that
  runs on a model of its own drops it and follows the defaults from its next turn. A conversation whose defaults
  run another kind of agent (Claude Code and Codex, say) keeps its own agent and is listed as `keeps_its_agent`,
  unless `assistant.follow_defaults_across_agents` is on (below). A conversation whose own model is pinned keeps it and
  is listed as `pinned_conversation` ("Pinning a conversation's model" below); a pinned direction lead as `pinned_direction`.
  Undo does not give conversations their old model back. Without `follow_defaults`, no conversation is touched.
  Each conversation it made follow is marked in `assistant.follow_defaults` (`models_switch_follow_book.go`): without
  the mark an ordinary conversation with no pick would keep the launcher and model it already runs. A marked
  conversation follows Model configuration on every message, as the main conversation does, until a model is picked
  for it again.
- **No model means the source's default.** A request without `model` switches to the source's own default model: a
  row pinned to another model of that source changes whatever its effort, and counts as `already_matches` only when it
  already runs the source's default (or, when the default cannot be told, names no model either).
- `GET /api/v1/model-config/conversation-picks` lists the conversations with a model of their own (`role`
  `main`, `supervisor` or `other`, optional `source` — `app`, `start`, `tier`, `switch`, `chat` or `last_good` —
  recorded at each pick write site and omitted for older picks, `picked_at`, `launcher_change`, `other_engine`) and the
  scheduled tasks with their own model fields, so a client can show what following the defaults would mean before the
  switch.
- **Clients.** The web offers it on the Everyday models card (`web/e2e/switch-all-models.mjs`). Android offers it in
  Settings › Model configuration under what runs now (`ModelSwitchAllPage.kt`, shots in `ModelSwitchAllShotsTest`).
  All three clients show the hub's changes and skipped rows before applying, keep every option off by default, read the catalog again
  after a `409` so the next preview carries the new revision, and say a failed Undo where Undo was, taking Undo away
  when the receipt expired (`410`) or the rows changed since (`409`). An older Hub or Manager hides the entry.
  They also say each source's health (`health_note`) and remaining quota (`quota_left_percent`) where it is chosen,
  offer a Single source / Balanced pool mode switch when `switch-sources` advertises `balanced: true` (picking 2–3
  sources with at least two launchers or managed sources, showing the auto-created profile notice and balanced pool
  candidates in the preview), show the off-by-default "Also switch background processing models" option only when
  `switch-sources` advertises `background_opt_in: true` and omit `include_background` from request JSON whenever it
  is unsupported or not opted in. When the flag is absent, show the legacy-behavior warning and a default-off
  confirmation required before Apply. Reset that confirmation on Manager changes, page close and source reload. The
  web also discards preview/apply responses from an earlier request generation after closing, changing Manager or
  changing the selection, and requires a valid current source and preview before Apply. Offer an off-by-default "Also replace balanced pools" sub-option (`tiers_mode: "all"`,
  otherwise `keep_balanced`) under "Also switch the active profile's Agent presets" in single-source mode (enabled
  only when Agent presets are checked, omitted in Balanced pool mode, and noted in the preview when preset changes
  will replace balanced pools), fold out the preview's `conversations` with their role, model, pick `source` and
  `picked_at` ("Source · Time", falling back to time-only for older picks) and next turn ("New launcher next turn"
  for `launcher_change`, "Hands off next message" for `other_engine`; a pinned conversation stays under the pinned
  skips only), and offer `assistant.follow_defaults_across_agents` as a switch under the options. That switch is a
  setting of its own, saved at once with `PUT /api/v1/assistant` rather than sent with the switch, and drops the
  preview; when `GET /api/v1/assistant/segments` says conversation segments are off, a note says it cannot take
  effect yet ("Handing off to another kind of agent" below). A server without the setting shows no switch
  (`web/e2e/switch-all-gaps.mjs`, `web/e2e/switch-all-balance.mjs`, `web/e2e/switch-all-tiers-mode.mjs`).

### Direction pins

A direction lead can pin the model it runs and the Agents it starts (`server/internal/assistant/models/direction_pins.go`).
Pins live in their own settings key, `assistant.direction_model_pins`, which is empty until someone sets one; without
a pin nothing below runs.

- `PUT /api/v1/model-config/direction-pins/{direction}` with `{"provider", "model"?, "effort"?}` pins a launcher
  (`launcher.<name>`, one the server knows and does not hide). Only a direction lead conversation can be pinned (400
  otherwise); only full credentials can write (403). `DELETE` on the same path returns the direction to the
  defaults; `GET /api/v1/model-config/direction-pins` lists the pins.
- **Agents of the direction.** An Agent the lead starts, or a plan task of its direction (its `direction_id`, else the
  supervisor it counts against when that is a lead), that names no preset, launcher, model, runtime or channel starts on the pin, ahead
  of the space's dispatch defaults, the `agent.new` default and a balanced pool. A start that chose any of them keeps
  its choice.
- **The lead itself.** A message from the lead with no model picked runs on the pin when the conversation has no model
  of its own and the pin runs the same kind of agent it already runs. A pin on another kind of agent, or one that would
  move the lead out of the managed private profile it runs in ("The hub keeps conversations inside a managed private
  profile" below), applies to the Agents it starts only: moving the lead would take a handoff, which pins never do.
- **Switch all models** lists each pinned lead as skipped (`pinned_direction`) and never changes it, and
  `follow_defaults` leaves its own model alone.
- A pin of a conversation that is no longer a lead is kept but not applied.
- `GET` also lists every direction lead in `leads` (`direction_id`, `title`, `pinned`), so a client can offer to pin one
  that has no pin yet. An older server leaves `leads` out.

### Pinning a conversation's model

Any conversation with a model of its own (the main conversation, a direction lead, any other) can pin it, so Switch all
models never makes it follow the defaults, even with `follow_defaults` on
(`server/internal/assistant/models/model_pick_pins.go`, feature `assistant_model_pick_pin`). Nothing is pinned until
someone pins it, so without a pin Switch all models and the pick behave as before.

- `PUT /api/v1/assistant/conversations/{id}/model` takes `"pinned"`: `true` pins, `false` unpins, absent keeps the pin as
  it is (an app that knows no pins changes none). Sent alone (`{"pinned": true, "machine_id"?}`) it pins or unpins the
  pick the conversation has without changing it; a conversation with no pick follows the defaults and has nothing to pin
  (400). The answer's `model_pick` and the conversation's `model_pick` carry `pinned: true` while it is pinned.
- An ordinary conversation's pin is kept in `assistant.model_pick_pins` (session id → machine and time, bounded like the
  picks), apart from the pick itself, so a conversation switched to another agent (its pick is its segment's) pins the
  same way. Picking another model keeps the pin; going back to the default (`DELETE …/model`) takes it away.
- A direction lead's pin is its direction pin (above), not a second book: pinning writes the pick's launcher, model and
  effort as the direction pin, unpinning deletes it, and a model picked while it is pinned moves the pin with it.
  Going back to the default deletes the direction pin only when it is the pick that was dropped, so a pin set through
  `/api/v1/model-config/direction-pins` for another model stays. A conversation pinned before it became a lead keeps
  its mark in `assistant.model_pick_pins`, but while it leads only the direction pin counts, everywhere (the panel, the
  counts and Switch all models alike); once it no longer leads, the mark pins it again.
- **Switch all models** with `follow_defaults` lists a pinned conversation in `skipped` as `pinned_conversation` and never
  drops its pick; without `follow_defaults` no conversation is touched or listed, as before. Undo
  (`POST /api/v1/model-config/overrides/restore`) restores the defaults it wrote and never touches a pick, pinned or not.
- **Clients.** The conversation's model panel offers "Keep this model when switching all" while the conversation has
  a pick and the hub lists the feature. Settings › Models › Switch all models shows how many directions are pinned, lets
  you pin a direction lead to a source and model or return it to the defaults, and says before a switch how many pinned
  directions and conversations it will skip; the preview lists them as skipped.

### Handing off to another kind of agent

A conversation that follows Model configuration on every message (the main conversation, the supervisors, a scheduled
task's conversation, one Switch all models made follow) cannot move by itself when the defaults go to another kind of
agent: Claude Code cannot resume a Codex session. By default it keeps its own agent. The setting
`assistant.follow_defaults_across_agents` (`follow_defaults_across_agents` in `GET/PUT /api/v1/assistant`, off by
default) hands such a conversation off on its next message instead (`server/internal/assistant/follow_handoff.go`):

- The handoff is the conversation switch, begun for the defaults' launcher with `follows_default`; the message waits
  in the switch's queue and goes as the new agent's first turn. The new segment has no model of its own, so it keeps
  following the defaults' model and effort on that launcher.
- It runs only for a message that says something (not one that only asks what it would run on) and that picked no
  model, and only with conversation segments enabled. It never interrupts: a turn under way, a queue or another
  switch leaves it for a later message.
- A handoff that cannot begin, or ends without taking over, is not tried again for the same launcher for 30 minutes;
  the conversation stays on its agent, where its queued messages go. A move of the defaults to another launcher is
  tried at once.
- With the setting on and conversation segments enabled, Switch all models with `follow_defaults` lists a
  conversation on another kind of agent in `conversations` (`other_engine: true`) instead of skipping it, and marks it
  to follow. With segments off no handoff could start, so it stays skipped as `keeps_its_agent`, as with the setting off
  (`Service.followHandoffOn` answers both).
- A conversation already switched by hand (a later segment) keeps the agent it was switched to.

## Editing and inheritance

The web model, profile and scheduled task editors group launcher models when at least two catalog IDs share a base
and end in their advertised default effort. The model picker shows the base name, searches the concrete IDs, and
accepts custom IDs. The effort selector shows the levels the catalog and save path support. Choosing a group starts
at Medium when available, or the first listed level, and keeps an explicit effort choice the group supports.
The saved model ID carries the level. A supported legacy effort takes precedence over the suffix and is cleared on
save once the catalog identifies the group. An effort override on a followed variant pins the matching concrete ID.

Each category shows both “In Effect” and “Model Settings”:

- Empty provider: inherit; empty specific model: use that source's default model.
- Changing providers clears the previous model and thinking effort, preventing fields from different providers being combined.
- “Restore defaults” clears the choices in the edited row when saved. Each dependent purpose keeps its own saved fields.
- The web provider wizard can test all three direct API protocols and discover paginated model lists. Catalog context windows take precedence over server-reported values; a server value fills a missing catalog window. If discovery fails, a valid model ID can be entered. Saving is not a paid-availability test. Chat Completions uses Bearer authentication and supports direct model purposes; the server accepts reasoning effort for Responses, Messages and Chat Completions. The web purpose editor offers the same saved and cleared effort controls for Chat Completions on direct categories and purposes with their own records, using stored model capabilities with discovery as a fallback in the direct editor and the direct-purpose protocol levels when metadata is unknown. `providers[].models` carries the stored capabilities used by Chat requests and named probes; `providers[].model_aliases` resolves legacy Chat tier aliases to those stored model IDs. Current hubs mark Chat providers with `chat_effort: true`; an unmarked hub that already lists `effort` for the effective Chat provider remains supported. When an older hub lists effort only for Messages or Responses, switching to a different Chat provider hides the field and omits it from purpose saves. Voice uses its own real-time provider configuration, independently of these model connections.
- Offline, protocol mismatch, missing provider, and similar states are explicit. An invalid explicit configuration never silently switches providers. Direct-API Messages, Responses and Chat Completions providers carry sealed custom headers on saving, named connection testing/discovery and real calls, including compatible launcher HTTP fallback. Values never return through the read API; `header_names` identifies configured fields without exposing them. Reserved protocol and credential fields are rejected, same-origin redirects retain headers, cross-origin redirects omit them, and probes never follow redirects. The provider's proxy and no_proxy settings likewise apply to direct tests, discovery and inference; `no_proxy: "*"` forces a direct connection past the process-wide HTTP(S) proxy, and an explicit proxy routes through the given HTTP, HTTPS or SOCKS proxy even to loopback addresses when no_proxy is empty. Invalid proxy URLs and ports fail closed. Persisted provider/channel proxy URLs cannot contain userinfo; historical values are masked in settings projections. Launcher updates preserve the stored value when the unchanged proxy field is omitted or the mask is echoed. Channel saves are full replacements: echoing the unchanged mask without `proxy_changed:true`, or omitting `proxy` with `proxy_changed:false`, preserves it, while an explicit empty proxy or a changed proxy is validated and stored as entered. For N-1 Android compatibility, omitting `proxy` from a channel PUT without explicitly sending `proxy_changed:false` also clears it, because installed Android clients omit a blank field when the user clears the proxy. Proxy credentials and their Basic-authorization encodings are redacted from probe and runtime errors. Send Through is the explicit exception: a remote node's `model.http` transport cannot apply manager-side proxy fields, so a nonempty proxy or no_proxy with `via_machine` is rejected rather than ignored. These routing values stay in memory and are not serialized into model configuration. Antigravity and omp outside its documented Anthropic-compatible custom-gateway path cannot launch with arbitrary headers, so their header-dependent checks fail explicitly instead of implying runtime support.
- **The main chat on a computer's own launcher** (#11772): `provider_ids` lists Model providers only, and they leave out a runtime's launchers. A main-chat purpose (`assistant`, `schedule`, `assistant.supervise`, a task's) set to a launcher that its computer's main-chat picker offers (`?purpose=assistant`, "A conversation's own model (#5033)": a runtime that declares the assistant capability, or a hub.json wrapper only that computer names) gets the status any launcher there gets (unverified, computer offline, node outdated), not "Provider missing or incompatible". The check reads the computer's launchers as last seen and asks no node, by the picker's rule: a Persona-managed provider in that computer's scope takes the place of the computer's own launcher by the same name, so the provider's own compatibility decides. It does not ask whether a provider that skips computers with their own service is used there either: an answer missing or out of date counts as no own service, so reading Model settings never waits on a node (the pickers still ask). A launcher gone from that list, or one there that can't run assistant chats (a runtime without the capability), is still reported incompatible. `meeting.room` keeps its own status for a runtime ("Meeting minutes and the in-meeting conversation (#7980)"). Code: `mainChatOffers` in `server/internal/assistant/models/launcher_mainchat.go`.
- Concurrent edits to the same item from two devices use revision checks. Conflicts retain the draft and require reloading before saving again.

For launcher purposes without a bound machine (such as Agents), saving a specific model uses the model picker's online-machine selection among the provider's reported machines. This also applies to effort-only edits with an existing model and to model-profile switches. If every candidate is offline, the binding can still be saved without a live model check; it remains unverified. A purpose bound to a known machine still validates there, and an online node's model-validation error still rejects the save. These checks do not make a paid model request.

With no saved choice or legacy API address for Information processing, the manager automatically chooses the first
eligible direct API connection, then the first eligible managed launcher that speaks Messages. Eligible connections
have an address, a default model, and a key, and are visible in settings. Automatic selection uses the connection's
default and writes no override. Information screening follows the effective Information processing binding, then
provides the connection for Question delegation and Translation. A provider-only selection for Information screening
uses that connection's own default model, with effort `off` unless screening sets its own effort. This holds when the
selected connection is also used by Information processing. Automatic selection can move to the next eligible
connection when a provider is deleted. Deleting a provider still in use returns 409.

For older installations, the Information processing connection falls back to the raw legacy triage connection when
`kb.ai` is absent. An upgrade saves separately configured `inbox.triage_ai` and repairs any saved screening choices
that would otherwise change their calls. The manager applies this repair once, including affected profile and rollback
entries. A global `ai` configuration by itself leaves screening following Information processing. Clearing the screening
override persists across a restart, including when the original file still contains `inbox.triage_ai`.

Responses, Messages and Chat Completions support thinking effort configuration. The caller maps `off` to Chat Completions
or Responses `none` and the model's supported Messages no-thinking mode (`thinking: {"type":"disabled"}`, or `between_tools`
for Sonnet 5.5). Messages models that cannot disable thinking use `output_config.effort: "low"`. Chat sends `reasoning_effort`,
and like Responses it passes accepted levels such as `max` through without a local clamp. Direct-purpose validation rejects
`ultra` for both. For Chat, a provider model entry with `no_effort` suppresses the field, as does a nonempty direct capability
list (`all_efforts` when present, otherwise `efforts`) that excludes the requested level. In `all_efforts`, `off` counts as `none`.
Empty lists leave capabilities unknown, and an `efforts`-only entry keeps `off` as a separate control. A 400 that explicitly
rejects the parameter itself causes one logged retry without it. For an off request, a 400 rejecting `none` also triggers
that retry. Explicit non-off levels, effort ceilings, and other 400 responses leave the call failed.
`X-Should-Retry: false` prevents retry and learning. Whole-field and none-only rejections are cached separately for one hour
by Base URL, credential, route computer, and model, up to 128 connection/model entries process-wide.

Launchers such as “Claude Code default” are only CLIs on computers, without an API address or key, so automatic selection never picks them. Chosen explicitly, they run each request headless on the main chat's computer (“Running API purposes on a launcher”); `off` / `none` effort then leaves the launcher's own.

### Structured output (#25964)

A caller that needs its answer in one exact JSON shape sets `ai.Request.Schema` (`ai.NewSchema(name, schema)`), and the
call sends it as the protocol's strict structured output, which the upstream enforces while the model writes: the
Responses API's `text: {"format": {"type": "json_schema", "name", "schema", "strict": true}}` and Chat Completions'
`response_format: {"type": "json_schema", "json_schema": {"name", "schema", "strict": true}}`. The schema must be in
the strict subset: every object lists all its properties as required and sets `additionalProperties: false`; `enum`,
`anyOf`, `$defs` and local `$ref` are fine, length bounds are not. The Messages and Gemini protocols and a launcher's CLI
are not sent it, so the caller's prompt describes the same shape. A 400 that names `text.format`, `response_format` or
`json_schema` (and carries no recognized machine code) leads to one logged request without the parameter, and the
reply's `Unstructured` says the answer followed the prompt alone; a second refusal is final. An upstream that enforces
the schema may still write an object's properties in its own order (one gateway measured wrote them alphabetically),
so a caller never relies on the order. The owner-words triage is the first caller (`docs/assistant/owner-utterances.md`,
"Triage").

## Background model groups in persona_settings

The assistant can read and change the four independently stored background API categories through `persona_settings`: `model_config.kb`, `model_config.inbox.triage`, `model_config.agent.delegate`, and `model_config.translate`. Uses that merely inherit from one of these categories are not separate settings. `list` exposes all four; `get` returns the category's override, effective provider/model/effort, revision, compatible `purpose.provider_ids`, and credential-free provider metadata.

To choose a provider, set `value` to an ID from `purpose.provider_ids`, as in
`{"action":"set","key":"model_config.kb","value":"launcher.example"}`. A different provider clears the old model, effort,
and permission mode, as in Model Settings. The same four groups also accept a sparse object
`{"provider"?, "model"?, "effort"?}` with only the fields to change (#33251), for example
`{"action":"set","key":"model_config.kb","value":{"provider":"launcher.example","model":"model-id","effort":"low"}}`;
the provider may be omitted to tune model/effort on the current provider, and a named model must be in that provider's
advertised model list while a named effort must be one the model advertises. The refusal lists the valid choices and
creates no card. For `model_config.inbox.triage`, `model_config.agent.delegate`, and
`model_config.translate`, `value: null` clears that row's model override and follows its default again. The phone card
shows the effective model before and after the change. On approval, the manager rechecks the row revision,
compatibility and the effective model the card showed.

`test` takes the same provider ID string, for example `{"action":"test","key":"model_config.kb","value":"launcher.example"}`. It reuses the existing bounded Direct API or computer-launcher connection check and returns its structured result without creating an approval card or changing the model-group record. It is intentionally separate from `set`: Model Settings permits saving an unverified or offline provider, so a successful probe is not a new save requirement. Neither `get` nor `test` returns credentials, sealed credentials, tokens, or secret header values.

## Sorting's operations

Sorting (`inbox.triage`) used to be the one purpose behind many small background calls, so its usage told the owner
nothing about which of them cost what, and none of them could be re-modelled or stopped on its own. Seven of them are
now uses of their own under Sorting, in the catalog's `group_triage` group (`assistantwire.TriageOperations`):

| Purpose | What it does | Can be switched off |
|---|---|---|
| `inbox.triage.item` | Sorts one Inbox item: tier, summary, reason | No |
| `inbox.triage.group` | Relates a conversation's new messages to its events (up to 4 tool calls and one correction a batch) | Yes |
| `inbox.triage.recheck` | Rechecks an open "Needs you" event against what came after it ("Handled elsewhere") | Yes |
| `inbox.triage.promise` | Judges whether the owner's own reply promised a follow-up | Yes |
| `inbox.triage.title` | Names a row merged from several | Yes |
| `inbox.triage.route` | Routes external updates to the Inbox and to the Agents watching them | No |
| `agent.naming` | Names an Agent session from its dialogue | Yes |

They are child purposes rather than an operation column in `model_usage`: the purpose is already the key of every
control that matters (model records and overrides, `assistant.purpose_fallbacks`, the error-rate circuit, the spending
cap's `purpose:<id>` source, the usage the catalog shows), so one id gives each operation counting and control at once,
with no migration of the usage table and nothing new for clients to learn. The free-form `operation` stays in the
`model_usage` log line.

- **Upgrade keeps behaviour.** With nothing saved for it, an operation resolves to exactly Sorting's effective binding
  (provider, model, effort), follows Sorting's fallbacks (they are looked up by the category, `ModelCategoryID`), and
  falls under the same global spending cap and connection holds. The terminal model cooldown stays shared by
  connection and model.
- **One circuit while on Sorting's model** (`models/triage_circuit.go`). Each operation keeps an error-rate window of
  its own, for failures that are its own (an answer cut short, a request the provider refuses as it is). While it runs
  on Sorting's own provider and model it goes by Sorting's circuit first, as Sorting's own calls do:
  - Sorting's circuit open, or its half-open probe already out: the call goes to Sorting's fallbacks, or fails fast or
    passes through as Sorting's do. The fallback route is counted on Sorting's circuit, which the operation's row then
    shows;
  - Sorting's open time over: one call, Sorting's or an operation's, takes Sorting's probe to the primary and the rest
    go to the fallbacks meanwhile. A held connection (a quota or busy pause) or an offline computer puts the probe off
    until the hold ends and sends the call to the fallbacks. The probe's success closes Sorting's circuit, a provider
    failure opens it again, and a failure that is the request's own gives the probe back. A probe that never came back
    is taken again once overdue;
  - Sorting's circuit closed: the operation's own circuit decides, and its calls, its own probes included, count in
    Sorting's window too when they succeed or fail for a reason that says something about the provider (upstream
    errors, timeouts, refused keys, rate limits), so an outage opens the circuit for Sorting and every operation after
    as many failures as before the split.

  An operation the owner gave a model of its own has only its own circuit.
- **Override.** Each operation has its own record, edited like any other purpose
  (`PATCH /api/v1/model-config/purposes/{id}`). One set to a connection of its own with no effort does not think, as
  Sorting does not. Clearing the override follows Sorting again. Single items and routing are what plugins that need
  screening run on, so, as for Sorting, an edit, a reset or an undo that would leave them on a model that can't be called is
  refused with 422 `triage_model_in_use` while such plugins are installed.
- **Switching off.** `{"revision": n, "disabled": true}` switches an operation off, `false` or `null` back on. A request
  that changes nothing else only saves the switch and is not validated, so a connection removed since the operation's
  override was saved does not keep the owner from switching it off. The set is stored in `assistant.purposes_disabled`
  and written in one transaction with the record's next revision, checked against both rows as they were read: a
  failed or conflicting write saves neither. A switched-off operation's calls fail at once as having no model
  (`ai.IsNotConfigured`, `models.IsPurposeDisabled`): nothing is sent, counted or fed to the circuit, and its catalog
  row carries no warnings about how it would run. Each caller stops before the work that only fed the model:
  - grouping goes by the connector's own grouping, and a connector without one has the batch come in as one event,
    as under scoped routing;
  - the "Handled elsewhere" pass does not run, so open events stay open and their conversations are not read;
  - a follow-up only the model would confirm is not raised, and a merged row keeps its title;
  - Agent session naming stops before it reads a dialogue: the background pass and a desktop start leave the ledger as
    it is (no lease, no failure counted), so switched back on, sessions are named as before, and a requested name
    answers 409 `model_switched_off`.

  Translation (`translate`) is a category of its own rather than one of Sorting's operations, and can be switched off
  the same way. It is the master switch: the background pass over new mail does not start (one under way ends before
  its next mail), and `/api/v1/translate`, `/translate/message` (streamed or not) and `/translate/mail` answer 409
  `model_switched_off`. Translations made before are still read: from memory, and the one an Inbox item keeps,
  whichever model made it. `inbox_translate_enabled` keeps its meaning, the background pass alone, and applies only
  while translation is on. Apps read `can_disable` and `disabled` from
  `GET /api/v1/model-config/purposes/translate` to hide their Translate buttons; an app from before shows the 409's
  sentence.

  Sorting one item cannot be switched off: it is what the Inbox is for, and without it a connector's item with no rule
  fallback would wait for a model on every round. Routing cannot either: external updates would wait to be routed and
  never reach the Inbox or the Agents watching them. `disabled: true` on these or any other purpose answers 400;
  `false` or `null` is accepted, as there is nothing to switch back on.
- **Counting.** Each operation's calls are counted under its own id in `model_usage`, the spending cap's per-source
  breakdown and the `model_usage` log line. The inheritance catalog (`?view=inheritance`) lists each operation with its
  own `usage`, so the operations and Sorting's remaining calls can be read apart. The legacy catalog still lists Sorting
  alone and adds its operations' calls to its row, so apps that draw it show the same totals as before. Rows from before
  the upgrade stay under `inbox.triage`.
- **Knowledge base.** The knowledge base's engine used to hold Sorting's model as its default. Its steps run on their
  own purposes (`kb.compress`, `kb.items`, …), and the default is now Information processing's (`kb`), so no knowledge
  base call can be counted as Sorting.

Sorting's other calls (reply policy, folder suggestions, guest research, approval explanations and the rest) stay on
`inbox.triage` itself.

## Lark /agent override (#5921)

`lark.agent` is an editable headless launcher purpose with `parent: "assistant"` and `category_id: "assistant"` since #25834 (older catalogs said `agent.new`), not one of the six profile slots. It supports the provider (including launcher providers), model, effort and permission fields of a background assistant conversation. Nonempty fields override the Conversation defaults binding; choosing a different provider drops the inherited model and effort before applying this purpose's selections. The permission mode is the exception: with none saved on `lark.agent` itself it still follows Agents (`agent.new`), as before #25834 (`models.PermissionParent`). Moving the model to the Conversation defaults did not change what Lark /agent may do without asking: Agents on `plan` starts Lark /agent in `plan`, not in the Conversation defaults' `bypassPermissions`. A provider of its own other than Agents' drops the inherited mode, as it did before, and the row's permission source names Agents. With an empty binding, separately opened `larkx` `/agent` and self-mention conversations inherit Conversation defaults, including subsequent changes there. The main chat's own `assistant.main` override, ordinary new chats, other channels and scheduled tasks do not read this record. An explicit `target: {kind: "main"}` Lark turn stays on the main chat.

The current binding applies to new conversations and to an existing Lark-origin topic conversation on its next input; it does not interrupt a running turn or change its permission mode. A different execution engine uses the durable logical-switch flow: the original input is queued behind the switch and carries its context handoff, rather than silently running on the old model. A launcher of the same engine that would move the conversation out of the managed private profile it runs in is not followed: the conversation keeps its connection, since a Lark conversation has no picker or Clear to recover from a send the node refuses (#33900). An explicit launcher or model on one message still takes precedence (#14750).

GET `/api/v1/model-config/purposes/lark.agent` returns this purpose's own revision, override, effective binding, and writable fields. PUT and the compatibility PATCH endpoint share sparse updates and optimistic locking. To restore following Conversation defaults, send the current revision and explicit `null` for `provider`, `model`, and `effort`; omitting fields leaves them unchanged. `persona_settings` exposes the same record as `model_config.lark.agent`: `get` returns the effective binding and revision, while an approved `set` accepts a provider ID or a sparse `{"provider"?, "model"?, "effort"?}` object; `null` clears the whole override. Stale revisions return 409 without overwriting a draft.

**Dormant settings do not revive:** new user saves use `model_config.overrides.v1.lark.agent`. The retired `model_config.lark.agent` record, its revision, and old extension launcher defaults are neither copied nor consulted. Before the first new save, the independent revision is 0 and the override is empty, even when the old record exists. Reset stores an empty binding at the next revision in the new namespace; it never falls back to the retired record. Category-default/provider assignment does not populate the opt-in record, and provider deletion protects a provider used only by this override.

The web catalog includes the separate row and a reset-to-follow action. Android uses its existing `/agent` model entry and editor. The Apple editor edits a child with writable `fields` in place and redirects a read-only one to its category (#5925, #6029).

## Agents started by private-chat guests

With `guest_dm_full_session=true`, **Agents for private-chat guests** (`larkx.guest.agent`) sets the default for work
delegated from the visitor's DM, including planned tasks and nested Agents. The conversation itself uses `larkx.guest`.
The new use follows **Agents** (`agent.new`) until configured. Leaving it empty preserves existing launch behavior,
including a spawned task following its parent. Explicit launcher, model and role choices still take precedence.
Visitor isolation and read-only checks still apply to the selected launcher and its backups.

In `persona_settings`, set `model_config.larkx.guest.agent` to a launcher provider or a sparse provider, model and
effort object. Approve the change on the confirmation card. Set it to `null` to follow Agents again.

## AI twin override (#4232)

`inbox.agent`, the model the Inbox's AI twin starts its handling chats on (`docs/assistant/inbox.md`, "AI twin: handling chats and suggestions"), is set apart exactly like Lark /agent: an editable launcher purpose with `parent` and `category_id` `agent.new`, the same fields, validation (Agents' launchers only, no effort on Codex) and API, its own revision, and **Follow Agents** to reset. The twin is a high-volume, short-lived background job, so people run it on a cheaper or faster model than the Agents they start themselves; before this, that meant changing every new Agent too.

- **Unset follows Agents for provider, model and effort**: with nothing saved, or after a reset, the next handling chat starts on Agents' binding, including later changes there. Nobody who doesn't open this row sees a change.
- **Permission is the safety exception**: with no `permission_mode` saved on `inbox.agent` itself, a handling chat uses `default`, never an inherited Agents `bypassPermissions`. Only an explicit AI-twin permission choice replaces that default; clearing it restores `default`. A caller-supplied mode cannot elevate Inbox, and Plan or an unsupported mode on the resolved launcher falls back to `default`; the settings API rejects a new Plan choice. The choice applies to new chats and stopped chats when they resume, without restarting a live process. It travels separately as manager-only `inbox_permission_mode`, so an older manager's caller-controlled mode cannot elevate a new node and an older node retains its default clamp. Manager/node origin policy and tool gates remain independent of the launcher mode.
- **Its own namespace**: a save goes only to `model_config.overrides.v1.inbox.agent`. The retired `model_config.inbox.agent` record, its revision and the old `inbox.agent.launcher` are neither read nor copied; before the first save the revision is 0 and the override empty.
- **Exposed in `persona_settings`**: `persona_settings` exposes the same record as `model_config.inbox.agent`: `get` returns the effective binding, override, revision, and compatible providers; an approved `set` accepts a provider ID or a sparse `{"provider"?, "model"?, "effort"?}` object (`null` clears the override to follow Agents again), and `test` runs a bounded read-only connection check.
- **Its machine**: launcher and model checks run on the computer the twin starts on (`inbox.agent.machine` when the hub has it, else the assistant's). That choice, the twin's switch and its rules are Inbox settings and are not part of this purpose.
- **Unchanged elsewhere**: saving changes neither Agents nor Lark /agent, and running handling chats keep the launcher they started on. Provider deletion is refused while only this override uses the provider; category-default assignment never writes it; model profiles switch categories only.

Clients find these rows by data, not by ID: a purpose with `parent: "agent.new"` and writable `fields` is an Agents override (web `agentsOverride`, Android `agentsOverride`, Apple `ModelConfigurationModel.followsAgents`), shown with "Separately configured" / "Follow Agents". An older hub that still sends `inbox.agent` with `fields: []` keeps it a read-only use of Agents.

## Claude's desktop app as Agents' launcher (#13117)

Agents (`agent.new`) can run on **Claude's desktop app** (`launcher.claude-desktop`, `models_desktop.go`): a person's New Agent then opens its session in the app by default (`docs/integrations/claude-integration.md`, "New sessions in the desktop app"). Settings › Model providers does not list it, as it has no command, gateway or test of its own; Model configuration adds it as a provider named "Claude desktop app" with the computers whose launcher list offers it.

- **Agents only:** `provider_ids` holds it for `agent.new` alone. The main chat, scheduled tasks, the background supervisor, the in-meeting conversation and API uses run headless or through `model.run`, which an app cannot; the Inbox AI twin's and Lark /agent's own choices don't offer it either. The Codex App's `codex-app` is not offered anywhere (`docs/integrations/launchers.md`).
- **The AI twin and Lark /agent:** they run headless, so when their inherited provider would open an interactive app they run on Claude Code's default launcher; "Inherited from" says why. The AI twin follows Agents, while Lark /agent's model follows Conversation defaults (its permission mode still follows Agents). Set apart, they keep their own choice.
- **Saving:** a model is saved without a node check (the app has no command to probe; its node checks the ID at the start). The permission mode Plan is refused: the app runs no read-only plan start.
- **Computers without the app:** `GET /api/v1/machines/{mid}/launchers` answers `default` with the launcher a start there gives way to (`LauncherInstead`, "Launcher-picker defaults"), with its own model and effort, so New Agent shows what will run; the start itself falls back the same way, with no error (#2640).
- **Starts Persona makes itself:** a task, `agent_start` and a message resuming an Agent started outside Persona do not open the app from the default. A start in the app brings the app to the front and runs on the app's own settings, which an unattended start should not do. They run on that same fallback launcher, with a model the caller named kept, and the task's why or the tool's answer says so (`assistant-tasks.launcher_desktop_default`, `launcher_desktop_default_model`). Naming `claude-desktop` explicitly still opens the app.

## Meeting minutes and the in-meeting conversation (#7980)

A recorded meeting uses two models: one writes its minutes afterwards, the other is Persona in the meeting, the room
conversation that answers the questions asked there ([meeting-minutes.md](meeting-minutes.md) "The room conversation").
Before #7980 the minutes ran as `kb.compress`, together with translation, titles and knowledge organization, and the room on
the main chat's launcher and model, so moving either one meant moving the rest with it. Each is now a purpose set apart
from its category like Lark /agent and the AI twin: a record and revision of its own, sparse `provider`, `model` and
`effort`, empty = follow the category (including later changes there), and one step back to following it. For
`meeting.room`, when `effort` is left empty, its inherited default effort is `low` (visible in Model settings) whenever
the inherited model supports `low` effort, so live in-meeting answers stay responsive while explicit overrides still win
and models that take no effort keep effort empty.

| | Meeting minutes | In-meeting conversation |
| --- | --- | --- |
| ID | `meeting.minutes` | `meeting.room` |
| `kind`, `launch` | `api`, none | `launcher`, `headless` |
| `parent`, `category_id` | `kb` (Information processing) | `assistant` (Conversation defaults) |
| `group` | Information processing's other uses (`group_processing`) | Other uses of Conversation defaults (`group_assistant`) |
| What it runs | Every model call of a meeting's minutes: the whole transcript in one call, or each part's notes and the merge of a long one, with the summary card in the same answers ("How the hub generates them", "Summary card (#6563)") | The room conversation of every meeting that starts after a save: the questions asked in it, its topics, highlights and photo notes |
| `fields` | `provider`, `model`, `effort` (effort only on a connection that takes one, as for its category) | `provider`, `model`, `effort` |
| Providers | Those of Information processing: direct API connections and the launchers an API purpose may run on ("Running API purposes on a launcher (#5823)") | Claude Code only: a launcher whose CLI is Claude Code on the assistant's computer, or a Messages API connection (Claude Code started with its address and key, as for the main chat). Codex and every other runtime are refused with a localized `err_meeting_room_claude_only` |
| `machine_id` | None of its own: like every API purpose, the main chat's computer, where a Claude Code launcher picked for it runs ("Running API purposes on a launcher (#5823)") | The assistant's computer, where rooms start; launcher and model checks run there |
| Record | `model_config.meeting.minutes` | `model_config.meeting.room` |
| Takes effect | At the next call (a minutes job already running finishes its calls on what it resolved when each call started) | When the next room starts; a room keeps the launcher and model it started with until it is deleted, as every guest conversation does |

- **Unset follows the category.** With nothing saved, or after a reset, each resolves exactly as before #7980: the minutes
  on Information processing's binding (its automatic choice of a connection included), the room on the launcher,
  model, and effort from Conversation defaults. `inherited_from` names the category while the
  override is empty; `uses` is absent (they are uses themselves).
- **The room is always Claude Code's CLI.** Its removal of built-in tools and of the owner's own setup is defined on the CLI
  ([meeting-minutes.md](meeting-minutes.md) "The room conversation"), so a save naming a provider that is not Claude
  Code is refused before anything is stored. With Conversation defaults on Codex or another runtime, the room's
  `status` asks for a Claude Code launcher and the room reports `unavailable` with `runtime_unsupported`.
  Choosing a Claude Code launcher for this purpose lets rooms run with the existing Conversation defaults.
- **`meeting.answer` stays a use of Information processing.** It answers a question from meeting material with no tools
  for a #2981 meeting and for a room that is `unavailable` ([meeting-minutes.md](meeting-minutes.md) "What the hub gives the
  answering model"): it is the fallback for when the room cannot run (its computer offline, a launcher that is not Claude
  Code, a sign-in or model error). Following the In-meeting conversation would make it fail in exactly those cases, and a
  direct call with no tools cannot run on a purpose that takes only Claude Code launchers. It follows `kb` as before.
- **What the categories list.** Information processing's `uses` name **Meeting minutes** (`use_meeting_minutes`) and
  **Meeting answers when the room can't answer** (`use_meeting_answer`). Conversation defaults lists
  **In-meeting conversation** (`use_meeting_room`) and Lark /agent. Agents lists the AI twin.
- **Unchanged elsewhere.** Saving changes neither category, neither the recording summaries and the daily recap (they stay
  `kb.compress`) nor running rooms. Category-default assignment and [model profiles](model-profiles.md) never write the two
  records (profiles switch the six categories only). Deleting a provider either one uses is refused ("Deleting a provider
  in use"), with the room counting Main chat's provider while it follows it, and the minutes Information processing's
  explicit provider while they follow it; an automatic selection is not a use when another provider would be selected
  without this one, as for the category itself.

**In the catalog.** `GET /api/v1/model-config` lists `meeting.room` and then `meeting.minutes` right after the background
supervisor and before the extensions' purposes: the last built-in rows, so the rows installed apps already draw keep their
order (the reason the background supervisor went last, "The background supervisor in the catalog"). `GET`, `PUT` and the
compatible `PATCH` of `/api/v1/model-config/purposes/{id}` work for both as for Lark /agent: own revision, missing fields
unchanged, explicit `null` clears, `409` on a stale revision. A hub before #7980 lists neither and answers `404` for both
IDs; no client asks for them by ID.

**Clients draw them by data** (no client asks for them by ID or needs an update to show and edit them):

| Client | What it shows against a hub with #7980 |
| --- | --- |
| Web | Since #7980's web part: the room row after Main chat and the background supervisor, the minutes row after Information processing, the description, **Follows …** / **Separately configured**, a reset to follow, and for the room a line that it runs on Claude Code only. Builds from before list both by their `kind` and `launch` in catalog order (the room last in the background-process group, the minutes last in the direct-API group), with the description, **Follows** and the parent's name from `inherited_from`, and a generic reset |
| Apple | Lists both after the categories and the other set-apart uses (`independentPurposes`: no `uses`, a `category_id` other than the ID, writable `fields`), with the description and the model in effect; the editor saves and resets them through the purpose's own revision. Builds without an Apple part draw no "Follow …" line under them and use the categories' explanatory sentence in the editor |
| Android | Groups both by `group` in the hub's order, with the description, "Follows <parent>" from `inherited_from`, and the editor's "Use default" to reset; nothing to change |

## Extensions' own purposes (#6102)

An extension granted the `models` scope (docs/extensions/extensions.md "Model calls") gets an API purpose `extension.<extension id>`, named after the extension, in the group "Extensions":
`kind: "api"`, `parent: "kb"`, `category_id: "kb"`, with its own record (`model_config.extension.<id>`), revision and writable `provider` / `model` (`effort` with a Responses, Messages or Chat Completions connection), the same shape as Lark /agent.
With an empty binding it follows "Information processing" (`kb`), including later changes there; a pick here is the extension's alone and does not touch `kb`. Its `model.complete` calls resolve this purpose at the start of each call,
so a change applies from the next call. The extension never chooses the connection and never sees a key. The prefix is not `plugin.`: the apps take `plugin.<id>` for a voice plugin and fetch its own model list for it. No budget and no cap.

**Candidate models (#10398).** A call may name candidate models (`models`, docs/extensions/extensions.md "Model calls"), tried in order. Each candidate runs only on a provider the user configured here that
the manager calls directly and that offers the model: one that lists it, the purpose's own provider for the model the purpose is bound to, or the purpose's own provider when it declares no model
list (#10657: a provider set up with only a default model refused every other model, the user's own pick for the purpose included); the extension names models, never providers or keys.
Listing the models on a provider (Settings › Model providers) makes the choice explicit and lets another provider take a model the purpose's provider does not list. The purpose's `candidates` object shows and keeps the user's control:

- `mode`: `extension` (the default: the lists the extension sends), `off` (ignored: every call runs on the purpose's model, as without candidates) or `custom` (the user's own list, used for every call
  whatever the extension sends).
- `custom`: the user's ordered list, `{model, configured_model?, provider, provider_name, available, problem?}` per entry; `requested`: the lists the extension sent lately (newest first, at most 8, each with `last_used`), each model
  with the provider it resolves to now or `available: false` and why. `modes` and `most` (8) say what the hub takes.
- PUT / PATCH take `"candidates": {"mode": "off"}`, `{"mode": "custom", "custom": [{"provider": "launcher.<name>", "model": "<id>"}]}` (1 to 8 entries; each provider one of the purpose's
  `provider_ids` that can be called directly, the model a model ID or empty for the provider's default), or `null` to go back to the extension's lists, with the purpose's `revision` like its
  other fields. Launcher purposes and `review.plan` refuse it (400). Changing the purpose's provider or model keeps the candidate setting. The record is `model_config.extension.<id>` (`candidates`); the requested lists
  are kept apart in `model_candidates.requested.<id>`, written only when a list is new or was last seen over an hour ago.
- `direct_provider_ids` lists the IDs of managed providers the selected manager can call directly for this purpose. Each eligible connection has a configured URL and key. Offer only its intersection with the purpose's `provider_ids`. An empty array means no eligible connection. Older hubs omit the field. Their editors can narrow the purpose’s provider list to visible, keyed, managed API or directly callable Messages connections; the hub still validates the write.
- `configured_model` is the saved model ID for a custom entry. It can be `""` to follow the provider’s current default, while `model` gives the effective ID for display. Open the editor with `configured_model ?? model` so reordering or changing another entry preserves an explicit provider default. Requested entries have only the resolved `model`.

In Settings › Models, open an extension to see its requested lists, their last-used times, and the provider or unavailability reason for each model in order. These are the models the extension offered; the manager may have finished the call with an earlier candidate. The three modes use the extension’s lists, use only the ordinary purpose model, or use an ordered custom list. The custom editor accepts one to `most` distinct provider/model pairs, supports adding, removing and moving them, and allows a model ID to be entered directly. An unavailable saved entry remains visible for correction or removal. Built-in purposes and extension purposes from hubs without `candidates` use their ordinary editor.

Save candidate changes with the selected manager and the purpose revision. A binding-only save omits `candidates`, a candidate-only save can omit the binding fields, and a change to both can use a single revision-checked request. On a 409 the editor keeps the local draft. Reloading explicitly discards it and opens the current server revision.

`GET /api/v1/model-config` lists these purposes after Lark /agent; the manager tells the assistant which extensions have one (`app.call plugins.models`: enabled, compatible, granted `models` itself; the legacy `hub_api` full access does not count).
A switched-off or uninstalled extension's purpose is gone (404) and its record stays dormant until the extension is back. Each call's usage goes back to the extension in the result and into one log line of the manager; nothing is metered or limited. Chat Completions calls ask the server to stream that usage (`stream_options.include_usage`); a server that rejects the field gets the request once more without it and its usage reads zero.

Deleting a Persona-managed provider used by a current extension purpose returns 409, naming the extension in the same localized "still used" error as categories and Lark /agent. The provider and the extension's binding remain unchanged. Switch the extension to another provider in Model configuration, or clear its binding to follow "Information processing" before deleting; deletion is still refused if that inherited configuration or another current purpose uses the provider. Dormant records for extensions absent from the current catalog do not block deletion.

### Deleting a provider in use

`DELETE /api/v1/launchers/{name}` checks the effective provider of every catalog purpose, including current extension
purposes. A provider still in use returns 409 and names the affected purposes. This includes the background supervisor
while it follows Conversation defaults and the background children while they follow their parents. Automatic selection
can move to another eligible API provider. The same use check applies when an import offers to hide an alias.

## Legacy configuration compatibility and unified application (#697)

The six categories keep their existing `model_config.*` records and revision checks. The manager prepares the screening
inheritance upgrade after it has read its own configuration and merged any legacy Hub settings. It commits the needed
binding changes and completion marker in one Postgres transaction. The upgrade updates revisions where it changes saved
choices and keeps connection credentials in their provider's existing storage.

Retired purpose records, the old Inbox AI twin and Lark launcher settings, and assessment-specific APIs remain for
traceability. The AI twin, Lark /agent, and tasks with their own bindings use their current storage namespaces.

Scheduled tasks follow Conversation defaults on the execution computer. They run as Assistant conversations with
the assistant's working directory, instructions, memory, and tools. A task can choose its own launcher, model or effort
with a sparse, revision-checked `PATCH /api/v1/model-config/purposes/task.<task id>` or through the corresponding
`schedule_routine` and `schedule_followup` arguments. The manager validates the selection on the computer that starts
the task and saves it under `model_config.overrides.v1.task.<id>`. Deleting the task clears this record. The override
applies to the task's own conversation. A follow-up that continues its source conversation uses that conversation's
choice. Set `new_conversation: true` to give the task its own conversation. A task that supplies only a model or effort
pins the launcher it currently uses, so a change to Conversation defaults cannot pair its model with another runtime.

## Tier candidates are not a silent change

An Agent preset (a model profile's tier) may list several ordered candidates (`docs/assistant/model-profiles.md` "Candidates and aliases"). Choosing a later one at dispatch, by quota headroom or past results, is not a silent model change: the user listed every candidate and ordered them, nothing outside the list is ever chosen, and each dispatch says on the plan card which candidate ran and why (`dispatch.reason`: `score`, `quota`, `unavailable`, `over_pace`, `kept`, `switched`). The default `candidate_policy: "pace"` uses the existing linear weekly/short-window pace and scoring. An opt-in `candidate_policy: "ordered"` skips scoring and keeps the first usable declared candidate until an applicable window reaches its 15 % short-window or 10 % weekly reserve; the non-default policy appears as `dispatch.args.policy` and `model_routing.detail.policy`. A tier with one candidate, and every configuration outside presets, still never switches providers on its own.

## Who owns models (2026-11-05)

Model configuration belongs to the **manager** (the assistant process `personad assistant`, `docs/assistant/assistant.md`, “Boundary with hub”). hub neither uses models nor stores model configuration:

- The manager owns the model bindings and upgrade marker, providers added in Persona and their sealed keys
  (`launchers.managed`), which of them were deleted (`launchers.removed`), hidden launchers (`launchers.hidden`), each computer's last launcher report
  (`launchers.zshrc`), presets, and rate-limit pauses. The code is in `server/internal/assistant/models/`.
- Routes: CRUD for `/api/v1/model-config…`, `/api/v1/launchers`, and `…/check`, `…/restore`, `/api/v1/launchers/presets`, `…/quota`, `…/test`, `…/discover`, `…/import`, plus the new-Agent picker
  `GET /api/v1/machines/{mid}/launchers…`, belong to the manager (`assistantwire.Routes`). hub forwards them unchanged: paths, fields, and errors stay the same; no app changes needed.
- Every model consumer calls the manager's own configuration directly: triage, assessment, drafting, translation, knowledge, titles, Agent label names and triage, new Agents (`ApplyModel`), and Agents opened from Lark cards.
- The manager names Persona-added launchers to the computers in each one's device scope (after changes, when it connects, or when a node connection is new, `launchers.catalog`; `launchers.managed` for old nodes), and a node fetches a provider's key when it needs it (`launchers.pull`, `docs/integrations/launchers.md` "Device scope and on-demand delivery"). Keys pass through the manager's connection to the node; hub neither stores nor decrypts them. A launcher purpose bound to a computer (the main chat's) cannot pick a provider out of that computer's scope, and its status says why when one picked before the scope changed is still set.
- The legacy baseline is the manager's own: `ai`, `kb.ai`, `inbox.triage_ai` / `judge_ai` and `inbox.agent.machine` come from its `manager.json` (`docs/operations/config.md` ("manager.json")). hub supplies only the facts it knows: each computer's `machines[].launchers` from hub.json
  arrive with the handshake (`models.launchers` in `manager.hello`'s answer, `manager.updated` on changes). The manager queries plugin provider presets, voice-plugin models, and which enabled plugins need “Information screening”
  through `app.call plugins.presets` / `plugins.voice` / `plugins.quota` / `plugins.need_triage` (these three are removed after the plugin system moves into the manager).
  `api_key_file` is a path read by the manager on its own machine: the default child process runs on the same computer as hub, as the same user, so it can still read it.
- The manager answers the two questions hub plugins need: whether “Information screening” is currently callable (`models.usable`, governing whether dependent plugins can be enabled), and requests that quota plugins or plugin launcher panels need to send with a key
  (`models.launcher_http`: the manager sends with keys for Persona-added providers; for ~/.zshrc providers, the computer's node sends, and the key never leaves that computer). The quota route `…/launchers/{name}/quota` and its one-minute cache also belong to the manager: it selects the gateway and machine, asks hub's quota plugin to read (`app.call plugins.quota`), and requests the plugin needs to send return to the manager through `models.launcher_http`.

**Key encryption**: `server/internal/secretkey`. The built-in manager uses its own `secret.key` (`~/.persona/managers/assistant/secret.key`, copied once from `~/.persona/secret.key`, the file the hub sealed the keys with before they were the manager's, so existing keys remain decryptable; [managers.md](managers.md) ("The built-in manager's own files"))
to seal and decrypt provider keys. It creates the file if missing (even if both processes create it simultaneously, only one writes successfully). hub's own secrets (Lark bots, connectors, plugins, linked-hub credentials) still use the same file and package, but hub does not touch provider keys.
If the manager runs elsewhere (`assistant.external`), copy the hub machine's `~/.persona/managers/assistant/secret.key` to the same place on that computer (0600) before the manager first starts there: once it has started it has a key of its own, which a copy put in `~/.persona` afterwards does not replace. Otherwise old keys cannot be decrypted; status says “Provider key decryption failed,” and the user can re-enter the key in Settings › Model Providers.

**When the manager is unavailable** (restarting, or the `assistant.external` computer disconnects): the routes above return `503 assistant_offline` and resume normally when it returns. Configuration lives in Postgres and survives both hub and manager restarts.
Quota returns `503 assistant_offline`; plugins needing “Information screening” cannot be enabled (same error), and such plugins configured in the manager's manager.json do not receive items yet. Model-powered features already live in the manager and stop with it.

## Who resolves the Agents category (2026-11-04)

Choosing the launcher and model for a new Agent is part of Agents and belongs to the **manager** (assistant process, `docs/assistant/agent-work.md`, “Responsibilities”). Before `POST /api/v1/sessions`, hub asks it for
`agents.start_params`; before sending to a stopped session whose launcher is unknown, hub asks for `agents.resume_params`. Agents dispatched by the assistant itself (`agents_start`, tasks) already live there.
It resolves from its own model configuration (`ApplyModel agent.new`: category choices, overlaid by the launcher / model / thinking effort selected for this run, and the execution fingerprint). The app's effective result, saving, and inheritance remain unchanged.
Agents is the one launcher purpose with no computer, so the result is then held to what the target computer has (#2640, `docs/server/launcher-health.md`, "A launcher the computer doesn't have"): a default it lacks gives way to `claude` (or its first launcher), a launcher picked for this run that it lacks is refused (400) with the ones it has.
Label names (purpose `agent.title`) and session triage (`agent.triage`) also call models there.

When the manager is disconnected, hub waits only if it has just started and the manager has never connected (at most until 60 seconds after startup). Once it has connected and is now absent, hub does not wait: the manager connects computers (`docs/server/machines.md`, “Who connects to computers”),
so creating or resuming sessions is impossible without it and returns `503 assistant_offline` (previously hub could apply “Model Settings › Agents” itself and still start them). AI twin execution opens on the assistant side through `assistant.start`, so resolution already happens there; Agents opened from Lark bot cards also live on the assistant side (it owns channels).

## How the main chat runs (#9799)

Every assistant conversation on a Claude Code launcher runs on Claude Code's CLI (`claude -p` with stream-json,
`docs/integrations/claude-integration.md` "Headless assistant (Chat tab)"): the main chat, side chats, scheduled tasks, guest
conversations and meeting rooms. How it runs is not a setting. A hub before #9799 could also run the main chat on the
Agent SDK; what older data, clients and nodes get:

- **Stored bindings**: a binding an older hub saved with `runtime` (`"agentsdk"` or `"cli"`), in `model_config` or a
  model profile, reads as the CLI without an error. The key is ignored on read and is gone after the next save.
- **Older clients' saves**: `runtime` in a `PUT` / `PATCH` body, on any purpose and with any value (`null` included), is
  accepted and ignored: the save succeeds and stores no runtime.
- **What clients read**: the `assistant` purpose has no `runtimes`, and no purpose lists `runtime` in `fields`. The
  clients show a runtime picker only when `runtimes` is present, so it is hidden here and kept for an older hub that still
  sends it (one device, several hubs).
- **What the node gets**: the manager never puts `runtime` in the params of `assistant.send` / `assistant.warm` and
  deletes one a caller left there (`FinishModel`, `sendParamsOwn`), so `model_fingerprint` does not depend on it and an
  older node starts the CLI. A conversation an older node ran on the Agent SDK continues on the CLI with `--resume`, keeping its
  id and history (`docs/protocol/rolling-upgrade-compatibility.md`, "Assistant conversations on the CLI only (#9799)").

For an ordinary assistant chat that retains its running model, the next turn uses the model ID recorded when the node started its process, not the name echoed by the gateway in the transcript. A gateway may rewrite that display name without changing the requested model. An explicit launcher default stays the default. Older nodes without this metadata retain the previous transcript-based behavior. If the recorded model really disappears from a readable launcher list, the existing localized launcher notice explains that the message uses its default model. Conversation picks and chats that follow Model Settings keep their existing precedence.

A binding without a model means the launcher's default, on a resume too (#2487). Claude Code resumes a session on the model it last ran on unless `--model` or a model variable (`ANTHROPIC_MODEL`, `ANTHROPIC_DEFAULT_*_MODEL`) names one; a `model` in its settings does not. So when node resumes a conversation the hub resolved with no model, it passes what a new session of that launcher would use: the `model` from Claude Code's settings, else `default`. It passes nothing when the launcher names a model itself or when its start cannot be seen (a managed launcher, a wrapper script); see `node/assistant_resume_model.go`.

## Recovering an unavailable Assistant launcher (#11491)

A resolved launcher missing from one discovery snapshot does not immediately change the conversation to another account. The manager waits up to 30 seconds by default, asking for fresh `launchers.list` discovery immediately and then polling rather than accepting the node's ordinary one-minute cache. The whole wait is bounded (at most 120 seconds when configured), includes discovery time and ends on request cancellation. A failed refresh, or a forced response containing only managed/built-in entries, is not evidence that the requested shell launcher recovered and does not release the message early. Node output without discovery's begin marker does not publish a Claude-only catalog or replace the previous cache. An ordinary picker read may retain that last good list, and independently usable runtime or app overlays remain available if its shell read fails; a forced recovery read returns the error instead, and its overlays preserve that error. The last fresh result and its catalog are reused at the deadline—there is no additional discovery outside the budget—so a launcher found by the final in-budget read runs with the original model. Receipt and Processing feedback start before this wait, as before.

Advanced per-machine `machines[].launcher_recovery` in `hub.json` configures the wait and, independently, the only permitted substitutes (`docs/operations/config.md`, "hub runtime config (hub.json)"). `fallbacks` maps the resolved launcher to an ordered list. Candidates must currently run Assistant on that computer, have the same Agent kind and pass the existing health check. When the original launcher has disappeared and neither its managed configuration, its last successful shell snapshot nor the conversation's own session identifies that kind, no substitute is eligible, including an explicitly listed `claude`: the manager does not guess that an unknown custom launcher was Claude. The built-in `claude` is otherwise eligible only when explicitly listed; it has no priority and is never selected implicitly. A present but Assistant-incompatible launcher skips the discovery wait and uses the same explicit-substitute rule. An inherited task baseline on another computer first gives its original launcher the same bounded fresh recovery, then follows that same allowlist instead of choosing an arbitrary available local launcher. On the assistant's computer, a task that passed the readiness checks and runs in its own chat without a task model override or tier applies the same policy at dispatch. If the original launcher recovers it keeps Main chat's model and effort. A substitute runs with its own model and effort and cannot use the task's saved start grant for that round. With no usable configured substitute, the launcher stays selected and normal validation reports the failure. Main chat substitutions keep the existing model-preservation and localized `launcher_note` behavior.

**Side conversations and switched conversations** (#41867) follow the same rule: a launcher that is only missing from the list is not a deleted one, and the default may be another account that nobody chose for the conversation.

- A conversation that does not follow the default hands its own launcher to the rule above (`InheritSendModel`). Its session says which agent it runs when nothing else does, so a deleted launcher's substitutes are eligible too.
- A conversation that switched launchers (its second segment on) applies the rule to the segment's launcher (`models/segment_recovery.go`). A substitute must also run the segment's engine, be no runtime adapter's launcher and stay in the segment's managed private profile. The segment keeps its own launcher, and the conversation goes back once the computer lists it again. Until then only the first message waits, when the conversation then runs on another launcher; one that is refused waits again next time. A model named on such a message applies to that message.
- A launcher that is there but can't run the assistant, or a managed one that can't run on that computer, gives way to a substitute without a wait. Without one the send is refused in its own words; the default never takes its place.
- The queue asks again when it delivers a message of a switched conversation (the first one after a switch goes through it), without the wait. A message that then goes to another launcher than when it was sent has no new `launcher_note`; the hub logs it.
- While a switch to another launcher is on its way, a message waits for it in the queue instead of being refused for the launcher the conversation leaves. Should the switch fail, a conversation that never switched sends it to that launcher after all, and the computer says what is wrong; a switched one asks again as above.
- A direction lead's pin comes first: a pinned managed launcher that can't run on the computer is refused in its own words, without a substitute.
- A switched conversation follows the default when it is the main chat, a direction lead without a pin, the background supervisor, a task's or one Switch all models made follow, and its segment has no model of its own. A follow-up of a task with a model or tier of its own does not. While the default itself is what can't run there (not listed, over its limit, or a composite's failing member), a message goes to the default's backup, role fallback or other member, as in a conversation that never switched. When the segment runs another launcher, which the owner may have picked, that one's wait and substitutes come first, and the default takes the message only when there are none (with a `launcher_note`). Either way for that message only.
- Clearing the pick of such a conversation writes the default as it is set (a composite as the member it runs now, an execution pool as its candidate), never the backup of the moment. When that can't take the conversation right now, its launcher stays.
- Deleting a managed launcher or a channel (#42076) records its launchers (`launchers.removed`, written with the deletion: name, time, and what could resume the private profile their conversations live in; the newest 200, for a year). With a record the default may take the conversation's messages, without the wait, on the same terms whether the deletion moves a switched conversation or a later message asks (`models/launcher_removed.go`, `defaultFor`). Two limits: while the default is over its limit, one that asks later goes to its backup, but one that was moved stays when the default is a gateway with a private profile, or the message a follow-up that keeps its task's model. And a switched conversation that the deletion did not move (its computer was offline, the default could not take it then, or its launcher has substitutes) is not moved later: each message finds its launcher as described here, also one that is relayed to the conversation (supervision, notices, another conversation's message; `models/relay.go`, `Relay`, #42355). Where the owner's message would be refused, or would hand the conversation over to another agent, a relayed one that is queued waits with the growing gap of any setup problem. The owner is told once until one is delivered there, and so is each conversation that sent one.
  - A conversation that follows the default (here also one with a model of its own or a pin, which the deletion clears, and a follow-up that keeps its task's model) goes to a default of the same engine, or to what stands in for it now, before any substitute. Only a private profile that holds a sign-in keeps it: the computer resumes that on nothing else. A visitor's conversation never goes to the default; it is refused unless a substitute takes it.
  - Any other goes to the substitutes the owner configured for the launcher, and to the default only without any. Its private profile counts as if the launcher were still there: from a gateway on an API key only to another one on a key.
  - When only the private profile is against it, the message is refused and names the conversation's model panel. A pick the owner makes there may leave the profile; out of one that holds a sign-in it asks for a switch, as it does while the gateway is there.
- There is no record, and the message is refused as for a launcher that is only missing, when an older version deleted the launcher, the record was dropped, or it can't be read. A launcher of the same name that is managed again counts over the record, and the next report of a computer drops the record then, as it does when any computer has one of its own. Two gaps remain after going back to an older version and up again: a launcher of a computer's own that came and went in between is not seen, and a gateway that was added again and deleted there keeps the earlier record's profile.
- Switching a discovered launcher off moves its switched conversations in the same way, but leaves no record.
- While the managed launchers can't be read, none of them counts as gone (`StoredLaunchersKnown`), and clearing a pick writes no other launcher.

The policy is deliberately an advanced machine configuration for people operating Agent launchers, not another everyday model or account choice in Assistant. Removing the recovery section does not restore the old implicit-default behavior; a full rollback restores the previous hub, manager and node binaries together.

## Main chat's profile for new conversations (#4633)

“Main Chat” adds “New chats' Claude profile”. It decides which Claude config directory a conversation the user starts gets when the start names none (`docs/assistant/assistant.md`, “New conversations”). The choices:

- `private` (the default, stored as none): Persona's own profile, `<PERSONA_HOME>/profiles/<launcher>`.
- `legacy`: this computer's existing Claude Code setup, resolved once per conversation the way an explicit `config_dir: "legacy"` is. That is the setup the node's service environment, a login shell's `CLAUDE_CONFIG_DIR`, a launcher's own profile or the machine's `claude_start_dir` names, else `~/.claude`.

It is the Settings side of #4633's decision: reusing an existing profile means choosing it, and nothing is copied between profiles. A machine whose only sign-in is a gateway and token in `~/.claude/settings.json`'s `env`, or an OAuth login in `~/.claude`, picks `legacy` here, and its new main chats start signed in.

- **Where it applies**: only `assistant` offers it, as `config_dirs: ["private", "legacy"]` with `config_dir` in its `fields`. Agents, API purposes and a task's own purpose do not accept it, and PATCH returns 400 `err_config_dir_assistant_only`. A value other than `private` / `legacy` returns 400 `err_config_dir_invalid`. The main chat's other uses inherit it through the binding; a provider change keeps it.
- **What reads it**: `startOn` (`WithNewConversationProfile`) puts it in `assistant.send` when the start names no `config_dir`, is not a guest's, and runs on Claude Code. It is read from the main chat whatever purpose the conversation starts under, so one an extension opens for the user under its own purpose (Lark `/agent`'s `lark.agent`, whose model follows the Conversation defaults and whose permission mode follows Agents) starts there too, rather than in Persona's own profile, which may not be signed in (#10859). The Inbox AI twin (`inbox.agent`) is left out on purpose: it acts on what other people sent, so it stays in Persona's own profile, where the user's allow rules, hooks and MCP servers do not reach it. A launcher known to run another agent gets none, the same rule as #6467. The warm spare for the next new conversation (`assistant.warm`) gets it too, also when it is warmed on a pick carried over `/clear`, since a spare is adopted only in the same profile: node compares the profile each Claude start resolves to, Persona's own included, with the spare's, so a spare warmed before the choice changed, either way, or before a start that names `legacy` itself, is left and the conversation starts in its own (`node/assistant_spare.go`).
- **What it leaves alone**: a start that names its own profile (the hub's own conversations' `legacy`, a meeting room's, an API caller's) and existing conversations, which keep the profile they were started in. Messages never carry it, and it is not in `model_fingerprint`, so choosing it restarts no running process. Model profiles leave it alone: a switch and its rollback keep the choice, and a model profile that sets it is refused (`err_config_dir`). One stored holding it anyway is read without it (`ReadModelProfiles`), so it shows no change it cannot make, can still be switched to and edited, and the next write stores it clean.
- **Older nodes, unknown agents**: one too old to be told a profile (`node_outdated`) gets the start, or the warm-up, again without it, and the conversation starts where it always has. So does a launcher whose agent the hub cannot tell (the machine's launcher list did not come): it is asked for in the profile, and the node, which alone has profiles for Claude Code, refuses it for another agent before starting anything (`profileRefused`, #6884).
- **Clients**: the web edits it in the Main chat editor, for a Claude Code provider only, and shows it under what runs now (`web/e2e/main-chat-profile.mjs`). The Apple and Android editors do not show it yet. They send sparse PATCHes, so they leave a saved choice as it is. Without an editor it is set through `PATCH /api/v1/model-config/purposes/assistant` (`{"revision": <n>, "config_dir": "legacy"}`).

## Model names (#26534)

Who it serves: everyone who picks a model in a Persona chat, and the Agents people who need the real upstream name. A
model is chosen and scanned by a name for people; the name a gateway or runtime reports is kept, exactly, one step away.

- **One formatter**: `server/internal/modelname` (`Display`, `ContextSize`, `Same`) and its web twin
  `web/src/lib/model-display.ts`, both pinned by `spec/fixtures/model-names/names.json`. A name leaves out where the model
  runs (a gateway's route `vendor/model`, Bedrock's region and vendor, Vertex's `@date`, a snapshot's 8-digit `-YYYYMMDD`
  or valid 6-digit `-YYMMDD` date stamp, each with optional `-N` build counter) and its
  context-window marker (`[1m]`, said as "1M context" on the picker row instead): `seed-ultrafast[1m]` is "Seed
  Ultrafast", `claude-opus-5-5` "Opus 5.5", `gpt-6.2-sol` "GPT-6.2 Sol". Six-digit stamps require a non-empty model
  prefix plus valid month (`01`..`12`) and day (`01`..`31`), leaving non-date 6-digit suffixes untouched. A name a list gives that is not its id stays as
  the list wrote it. Requests always carry the raw id; a name never flows back. A model written as a name rather than
  an id (Claude Code's "Set model to `Opus 5.5` and saved as your default for new sessions", a stored "`seed Lite`") is
  read without its Markdown, quotes, terminal styling and that tail (`Clean`), and its lower-case words as a name's
  ("Seed Lite"); a name's "(1M context)" is a context window, like `[1m]`.
- **What the pick shows is the pick**: the composer's button, the picker, the conversation list and share pages name the
  model the user picked (`model_pick`, else `requested_model`), never the gateway's echo (`Session.model`), which can be
  a deployment's name. An older node without `requested_model` falls back to the echo, by its name. An Agent's pill
  does the same (`requested_model`, which the node reports as the model last picked in the app since the start, else
  the start's); the launcher's name stays beside it.
- **What answered is on the reply**: every finished reply has a quiet label naming the model that wrote it
  (`Item.model`); a click or tap shows the name exactly as reported, with a copy button. On the web a reply with a
  cost card names it there instead, with the id and its copy button (#28697). When that model is not the one
  picked for the reply (`Same` is false: a fallback, a gateway re-route, a swap) the reply says so plainly in the
  warning colour, "Answered by X (you picked Y)". A dedicated supervision request travels with its input source and
  is projected as `turn_model` on that turn's assistant items. It takes precedence for that reply alone. Without it,
  the pick is known after a switch (its
  notice) and, for the replies since the model last changed, from `requested_model` (never `model_pick`, the next
  message's); before a change nothing explains, nothing is compared. `Same` compares what the two name, never their
  text: in any case and with any separators, by id or by the name an id reads as ("seed Lite" and `seed-lite`, "Opus
  5.5" and `claude-opus-5-5` are the same model), a tier alias and its model, a gateway's longer spelling.
- **A switch is no message**: a newer Claude Code writes a switch of the model, Persona's own live switch included, as a
  `/model` system line and its "Set model to …" output. The node turns that into one notice with `model_switch`
  (`server/internal/transcript/user_text.go`); the apps draw it as "Switched to …" on the next reply. An older Claude
  Code's user-line `/model` stays a message: its `/rewind` list counts it (`transcript/rewindlist.go`); its
  confirmation's notice still names the id the command passed. A switch picked in Claude Code's own menu (no id) names
  the model as Claude Code confirms it, without its Markdown and "saved as your default" tail. The thinking
  effort goes along with a switch where the new model takes it; where it doesn't, the picker says so.
- **Session info** has the whole chain: the model picked (name and id), the launcher and channel, the model that
  answered exactly as reported, the effort and the context window.
- **A tier alias is described by what it runs**: Claude Code describes a tier alias a launcher points at another model
  by its tier ("Custom Opus model (1M context)" for a gateway's model in the Opus tier). On a managed non-Anthropic
  gateway launcher, the manager replaces that generic boilerplate (and generic "From gateway" placeholders) with the
  launcher's display name (`assistant/models` `gatewayTierDescriptions`) so tier-bound models match sibling rows from
  the same gateway, and backfills a model's configured display name when Claude Code reported only a raw ID
  (`withProviderModels`). Elsewhere (native Anthropic / official `claude` and unmanaged shell launchers), the manager
  rewrites that description by the model's own family where it is a Claude model ("Custom Sonnet model (…)"), else
  without a family ("Custom model (…)"), before the rows fold (`assistant/models` `tierDescriptions`), so the picker
  never calls a model Opus that is not.
- **Public share pages** name only the picked model by its name (`devices/sharing.go` `sessionShareModel`); a routed
  name a transcript reported, or a share stored before names were kept, is never shown to visitors.

## A conversation's own model (#5033)

The model panel of a Persona chat switches that conversation to another launcher, model or reasoning effort, and the choice stays with the conversation: its next messages run on it, on every device, until the user switches again or goes back to the default (the user's ask on 2026-11-12). Model configuration › Main chat stays the default: a conversation without a pick follows it (the main chat, a scheduled task's own conversation, a leader conversation and the background supervisor) or keeps what it runs (the others), as before.

- **Private-profile launcher switches** (#10453): a Claude conversation whose newest transcript is still in another catalogued managed connection's private assistant profile cannot resume on the selected launcher there. The node refuses before replacing its existing process or delivering input, including a model ID from the previous provider. It does not copy sign-in credentials, move transcripts or silently substitute a model. Choose the previous connection to continue, or start a new conversation with the desired connection and one of its models. The hub's saved pick remains visible and can be changed back. Continuing on the same launcher, legacy shell-launcher profiles, and resuming a transcript already moved to the user's profile retain the existing rules. The guard needs the managed catalog; it does not infer ownership of an unknown connection, or of a removed one beyond what its record says (#42076).
- **The hub keeps conversations inside a managed private profile** (#33900): it applies the node's rule above before
  anything reaches the node (`models.LeavesPrivateProfile`, from the transcript's managed connection to another Claude Code
  connection that can't resume it, such as native `claude` or a signed-in managed profile; API-key connections resume
  each other). An in-place pick and a launcher named on one message are refused with `explicit_switch_required`, which
  asks for a switch with a handoff, whether or not the conversation switched segments; nothing is saved or sent. A
  default the conversation follows (main chat, direction lead, task, Lark /agent) and a direction pin keep the current
  connection instead. A pick saved before this check is refused before the node, naming the connection to pick again.
  When such a pick left a segment on a connection whose new-conversation profile is signed out, Clear starts the new
  segment on the connection the conversation last ran on, says so in the conversation, and moves a direction pin on the
  signed-out connection there too.
- **Shell launchers' private and external profiles** (#11694): a conversation whose newest transcript is in another, non-managed shell launcher's private profile (`<PERSONA_HOME>/profiles/<launcher>`) or in an external `CLAUDE_CONFIG_DIR` owned by another non-managed shell launcher (a PATH wrapper script, alias, or shell function such as `~/.claude-gpt`) resumes on a selected launcher that sets no profile of its own only where that launcher is signed in. When `claude auth status`, run as the start runs it, says the launcher is signed out of that profile, the node copies the transcript and its directory (subagents, tool results) into the first profile where it says signed in, Persona's own profile of the launcher, then the user's own setup (`claude_start_dir`, the service's or login shell's `CLAUDE_CONFIG_DIR`, else `~/.claude`), and resumes there. The original copy stays, so picking the previous launcher again resumes the newest copy as any switch does. The user's own setup (`~/.claude`, `claude_start_dir`, service or login-shell `CLAUDE_CONFIG_DIR`), managed connections (both private profiles and custom `CLAUDE_CONFIG_DIR` entries), arbitrary non-launcher `config_dir` paths, scoped nodes, a state Claude Code can't tell, no signed-in profile, or a live process holding the conversation (including release compaction or a running subagent) keep the resume where it is. Answers are kept per launcher and profile (10 minutes signed in, otherwise a minute). Code: `server/internal/node/assistant_resume_signin.go`.
- **Which conversations** (#9248): every assistant conversation may have a pick: the main one, a leader, the background supervisor, a scheduled task's and a one-off conversation (#6911 had limited it to the main one so that a pick nobody saw could not lock a leader onto a small model; the pick is now published as `model_pick` on its conversation, so what the apps show is what runs). A conversation that is no assistant conversation (an Agent, an unknown id) is refused (`err_not_assistant`). A pick an older build had stored for a side conversation applies again, and shows. The web draws the picker on all of them. Without a pick it shows what the next message runs on: Model configuration › Main chat for the main conversation, a leader and every conversation a scheduled task started (origin `task`; the hub follows Main chat for all of them, also once the task moved on to a new one, `startedByTask`); the background supervisor's own purpose (`assistant.supervise`, read with `?purpose=assistant.supervise`) for the supervisor, which the hub uses for a message typed to it as for the ones it relays; what it started with for the others. Ordinary notices and messages from other conversations use the saved pick (`RelayOnPick`) and can keep the previous process if a legacy pick fails. Automatic supervision follows the stricter binding and delivery rules above. iOS and Android still draw it on the main chat only (not yet changed).
- **Kept on the hub side** (`assistant/models/model_pick.go`): `PUT /api/v1/assistant/conversations/{id}/model` `{launcher, model?, effort?}` keeps the pick in the manager's settings `assistant.model_picks` (Postgres, by session id with its computer; at most 512, the oldest go first but never the main conversation's; a change is computed under the book's lock and written outside it, so reading the picks never waits on the database); `DELETE` on the same path goes back to the default. Assistant conversations are never deleted (they archive, and `DELETE /api/v1/sessions/{mid}/{sid}` refuses them), so an archived one keeps its pick for when it comes back. Every device sees it as `model_pick` on the conversation (absent: it follows the default), so a client can tell "the default" from "picked for this chat" and offer a reset. Feature `assistant_model_pick`; an older hub keeps nothing, and the apps send the pick with each message there as before. API details: `docs/protocol/protocol.md`, "REST (App → hub)".
- **Picked when the conversation starts**: `POST /api/v1/assistant/conversations` takes `launcher`, `model` and `effort` for the first message, checked like a message's pick (a model ID, typed ones kept; refused for a launcher that sets its own model or takes none, before anything starts), and keeps what was named as the new conversation's pick when it named a launcher, a model or a runtime and channel, under a purpose too (#26324: an extension's `lark.agent` conversation keeps the model it opened with; under a purpose an effort alone counts as well). A guest conversation and a scheduled task's run keep none, and so does a start that names nothing (the inbox's own `inbox.agent` conversations, for example). Exception: when a scheduled task starts a **new** conversation and the task itself pins launcher / model / effort (its `task.<id>` model record) or runs a tier, the hub seeds that conversation's pick with the binding the start actually settled on, so the composer shows the task's model and a manual reply in the chat keeps it; the task's own scheduled rounds still send the explicit `task.<id>` binding and are not changed by the pick. A task without its own binding keeps following Main chat as above, and an existing pick (an owner choice or a reconciled start) is never overwritten. A task's source conversation (one that continues the conversation it was created from) is not seeded. A bare `effort` does not override model configuration or create a pick: older iOS builds send their saved effort without a launcher or model, and the hub cannot tell that apart from an intentional override. The Apple starter keeps effort only for the current draft. A launcher that isn't on the computer follows the bounded recovery rule above: it can run again after fresh discovery, use an explicitly configured substitute, or fail; it never silently falls back to built-in `claude`, and no pick is kept when the start fails. An older app that sends only `launcher` now gets that launcher kept for the conversation too. The apps name nothing when nothing was picked: the web's new-conversation panel and, since #11472, the iOS starter's model menu (a model picked under a launcher goes as `launcher` + `model`, its Default entry as `launcher` alone).
- **Applied to every message that picks nothing** (`sendModel`, `sendOnPick`, `ApplyPick`): the pick's launcher, model and effort, checked and fingerprinted like a message's pick (`ApplyPickedModel`); an effort sent with the message wins over the pick's. A pick without a model runs what its start ran: Model configuration › Main chat's model when the launcher is the one configured there (and that model's later changes), else the launcher's own default (`ApplyModel`). An effort the apps set later through `POST …/modes` (#2416) becomes the pick's effort (the manager sees the hub's `session.modes` call go through, `NodeCallDone`), so the next message doesn't put the old one back. A launcher or model sent with the message (an older app, an extension) wins for that message. It also becomes the conversation's pick from then on when the conversation already has one, is an extension's `lark.agent` conversation (#26324, #26454) or was switched to another engine (its active part keeps it); otherwise it is for that message only, so the main conversation and a scheduled task's follow Main chat again on the next one. A scheduled task's follow-up into the conversation and a rich view's message run on the pick too, and `POST /api/v1/assistant/warm` with no launcher warms the main conversation's pick, on the main conversation's machine.
- **Clearing and new main chats**: `/clear` ("Clear context", #5095) starts the main conversation over under a new session id; its pick goes with it (`mainHandoff.pick`, kept when `/clear` comes again before a new main conversation started): the next main conversation starts on it and keeps it, unless that start names its own launcher, model or execution route. The carried pick supplies the first turn's effort too; it does not turn a bare `effort` from the client into a pick. That start is held to what a message on the pick is held to: a pick that can't run there any more refuses it once with the same codes (409 `launcher_out_of_scope` / `launcher_own_service` / `launcher_missing`, 400 when the launcher can't run assistant chats or its model can't reach the agent) and is dropped, so the next start runs on the default; it never falls back silently. `POST /api/v1/assistant/warm` with no launcher warms the carried pick until then. "New main chat" (`POST /api/v1/assistant/main/new`) is a fresh start: the new main conversation follows Model configuration › Main chat, the old one keeps its pick in the archive, and after `/clear` it drops the carried pick.
- **An existing main chat on the other agent kind** (#4662, web): changing Model configuration › Main chat does not migrate its transcript. With no conversation pick, the launcher list loaded, both the configured and actual launchers known, and their agent kinds different, the main chat's model pill and setup name the session's actual launcher, model and effort rather than presenting the new default as already running. A notice above the composer explains that a new main chat uses the configured launcher and opens the existing **New main chat…** dialog; the Main chat editor shows the same explanation and updates it as the provider draft changes. Another launcher of the same kind, an unloaded list, an unknown default and a conversation's own pick keep their existing behavior and show no mismatch notice.
- **Limits**: picks are this manager's, for its own conversations on its own computers; a conversation on a computer another manager carries keeps none here. A start keeps its pick right after its first message was handed to the computer, so a second message sent in that moment runs as if there were none.
- **Never replaced**: when the default's launcher can't run here, the hub follows the bounded recovery and explicit-substitute rule above (`FinishMainChatModel`). So does a conversation that switched launchers, whose pick is its segment's launcher. Any other pick is the user's choice, so a message on one that can't run any more is refused with why, and the pick stays until the user changes it: a provider out of the computer's device scope or skipping a computer with its own sign-in (409 `launcher_out_of_scope` / `launcher_own_service`, the scope's words), a launcher gone from the computer (409 `launcher_missing`, worded by the hub with the "connect a model" action), or one that can't run assistant chats (400). A launcher of the other agent kind than the conversation's (Claude Code can't resume a Codex thread, nor Codex a Claude transcript) is refused with 409 `launcher_other_kind`, as a message's own pick is (`launcher_kind.go`). The PUT refuses the same before keeping anything. With the computer's launcher list unreadable nothing is refused on a guess (`MainChatFit`).
- **What a pick can be**: a launcher the computer's main-chat picker lists (`GET /api/v1/machines/{mid}/launchers?purpose=assistant`: its rc-file aliases and PATH wrappers, plain `claude`, and the Model providers that can run the main chat, launchers and Messages-protocol direct APIs, within the computer's device scope); a model that is a model ID (`proto.ValidModelID`), refused for a launcher that sets its own (`locked`) or whose agent takes none, and kept when the launcher's list lacks it (a typed one, "Typing a model ID"); an effort that is `auto`, one of Claude Code's levels or one of Codex's.
  The same response carries the main chat's default. See [Launcher-picker defaults](#launcher-picker-defaults).
- **What can't, and why**: `?purpose=assistant` also answers `unavailable`, so the panel shows these disabled with the reason rather than hiding them: the computer's launchers that can't run assistant chats (`not_main_chat`: a Paseo provider, a runtime without the assistant capability), then the Model providers that can't run here: Responses / Chat Completions direct APIs (`api_protocol`), an agent that can't (`not_main_chat`), out of the computer's device scope (`launcher_out_of_scope`) or skipping it for its own sign-in (`launcher_own_service`). Reasons come in the request's language; hidden launchers stay out entirely. A launcher that an assistant runtime on the same computer declares it runs the assistant for (`assistant_for`, [runtimes.md](../integrations/runtimes.md) "Assistant") also has `instead`, that runtime's launcher, and its reason names it ("For assistant chats, choose Grok"); a pick or a message on it is refused with the same pointer. Only that declaration counts, never a likeness of names or agents, and nothing ever runs on one in the other's place: the user chooses it.
- **Typed IDs**: the hub remembers a typed model (`models.used`, "Typing a model ID") when a message carried it. A pick's model is not sent with the messages, so a typed model kept only as a pick is not offered again under "Typed before" until a message carries it.

## Importing providers from shell aliases (#2455, #5024)

`GET /api/v1/launchers/import?machine=` previews; `POST` confirms (see `docs/protocol/protocol.md`, “Model providers and per-purpose configuration” for the API). The manager calls that machine's node `launchers.zshrc` (`assistant/models/models_import.go`), which reads `~/.zshrc` (`$ZDOTDIR` first), `~/.bashrc` and `~/.bash_aliases` in the login shell's order (zsh: `~/.zshrc`, `~/.bashrc`, `~/.bash_aliases`; bash: `~/.bashrc`, `~/.bash_aliases`, `~/.zshrc`). Each alias says which file it came from; a name defined in two files is read from the first of them in that order (inside one file the last definition counts, as in the shell). The manager then merges them with the pure function `MergeZshrcAliases` (same file):

- One `ANTHROPIC_BASE_URL + key` group (`ANTHROPIC_AUTH_TOKEN` first, using bearer; otherwise `ANTHROPIC_API_KEY`) is one provider. Name and other settings come from the first alias; every alias's `ANTHROPIC_MODEL` is merged into `models`. Entries without a gateway address (ordinary Claude Code) are skipped.
- **Aliases that differ.** A group of two or more aliases also carries `variants` (each alias as a provider of its own: its name, settings, its model) and `differs`, what the aliases set differently apart from the model (`tiers`, `effort`, `args`, `limits`, `proxy`, `headers`, `env`, `auth`, `custom_model`; `importSettings`). `POST` with `split` imports such a group as its variants; without it the group is merged and only the first alias's settings are kept. A merged provider stands in for every alias of the group, so when the user picks “One provider” for aliases that differ (the dialog says the others keep only their model), the others are checked and hidden like the first. A variant lands in a stored provider only when that provider has the same `base_url + key` and was imported from the same alias (`source` `zshrc:<alias>@<any computer>`); a merged group lands in any stored provider with the same `base_url + key` (`existing`), which gets only the new models; its other settings in Persona take precedence.
- Model names ending in `[1m]` lose the suffix and record a context window of 1000000 (node adds the suffix back at startup according to the window). `ANTHROPIC_CUSTOM_MODEL_OPTION`, `_NAME` and `_DESCRIPTION` fill the provider's custom model fields.
- **Environment** (`models_import_env.go`). Variables with a field fill it and never go into `env`: the base URL, key and token, `ANTHROPIC_CUSTOM_HEADERS`, the model and tier models, `CLAUDE_CODE_SUBAGENT_MODEL_FORCE`, `CLAUDE_CODE_EFFORT_LEVEL`, `CLAUDE_CODE_AUTO_COMPACT_WINDOW`, `CLAUDE_CODE_MAX_CONTEXT_TOKENS`, `API_TIMEOUT_MS`, the custom model option and every spelling of `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` (`proxy` is the first of `HTTPS_PROXY`, `https_proxy`, `HTTP_PROXY`, `http_proxy` that is set; `no_proxy` is `NO_PROXY`, else `no_proxy`). The others go into the new provider's sealed `env` as `NAME=value` lines sorted by name, quoted with `"…"` when the value has a blank, `#` or a quote and with `'…'` when it has a `"`, so the node's `envLine` reads back exactly the value. Left out, each named in the preview's `skipped_env` with its reason:
  - `credential`: a name with an underscore-separated word (any case) KEY, KEYS, APIKEY, TOKEN, SECRET, SECRETS, PASSWORD, PASSWD, CREDENTIAL, CREDENTIALS, COOKIE or COOKIES (`CLAUDE_CODE_MAX_OUTPUT_TOKENS` is kept), or a value with a user in it: its authority (after an optional `scheme://` or a leading `//`, up to the first `/`, `?` or `#`) has an `@`, or it does not parse as a URL and has an `@` anywhere. That catches what Go's URL parser refuses but Claude Code takes (`http://user:Ab^9{x@proxy.example:8080`), `user:pass@host:8080` without a scheme and `//user:pass@host`; an e-mail address is left out too, on the safe side. A proxy with a user, in any of the four spellings, is left out this way and leaves `proxy` empty: the proxy is stored and shown in the clear.
  - `shell`: a value with `$` or a backquote, or starting with `~` (Persona stores text, not what the shell would expand), or one no env line holds (a line break, NUL, both kinds of quote).
  - `computer`: `PATH`, `HOME`, `PWD`, `OLDPWD`, `SHELL`, `USER`, `LOGNAME`, `TMPDIR`, `CLAUDE_CONFIG_DIR`: the provider runs on every computer in its scope.
  - `limit`: beyond the 50 lines an env takes (`CheckEnv`).
- Preview includes neither keys, request headers nor env values, only `has_key` / `has_headers` / `has_env` and the names (`env_names`, `skipped_env`). On confirmation, the manager rereads them; keys, request headers and env pass only through the manager and are encrypted at rest like manually added entries.
- A created provider is named after its alias (a group: its first alias), but never with a name Persona already lists: the alias itself (listed from the rc file), a launcher of another computer or a stored provider; it gets `-2`, `-3`… The preview's `create_as` says that name. One rule names both (`ImportNames`): groups in the preview's order, a group and its variants each against what earlier groups may take (merged or split is the user's choice), and every name a group may take taken for the groups after it. `POST` works the names out again under the configuration lock and saves under them, so they differ from the preview only when something changed in between; `name` stays the group's identifier for `POST`.
- A created provider is `own_service: use`: the alias makes its computer count as having a Claude service of its own, so `skip` would keep the provider off the computer it came from. Its share and delivery are a new provider's defaults (every computer, on demand).
- **Hiding the imported aliases** (`models_import_hide.go`). After an import the alias and the provider made of it would both be listed, so `POST` with `hide_aliases` adds each imported alias whose check is `ok` to `launchers.hidden` (Settings › Model providers › Hidden restores it; the shell files are never touched). The preview's `sources[].hide` and the import ask the same question, `AliasHide`, against the provider the alias lands in (created, a variant's, or `existing`); the import asks again under the configuration lock, against the provider list it is about to save, and changes no purpose, task, profile or Agent preset. The preview reads what the check needs only when Persona lists one of the aliases, and never fails over it: when the tasks, profiles or model records cannot be read, every alias is `none` (logged). The import with `hide_aliases` refuses instead, writing nothing. It reads `launchers.hidden` again under the lock and writes it with the providers in one transaction (hiding and restoring an rc-file launcher take the same lock); with a store that writes one setting at a time, the providers go first and a failed hide answers 500 saying they were imported but the aliases were not hidden:
  - `none`: Persona does not list that name (no computer's rc-file list has it the way Settings › Model providers lists one), it is already hidden, or it is `claude` / a reserved name.
  - `in_use` (stays, `uses` says what in words): a current purpose names it (`ProviderModelUses`, extensions' purposes included), a scheduled task's own record does, a saved model profile's purposes do (in use or not), or a profile's Agent preset runs on it. Hiding it would move a start to another launcher (#4661).
  - `elsewhere` (stays, `elsewhere` names the computers): a computer that lists the alias would not get the provider in its place with the same account: out of the provider's scope (`ScopeReason`); every computer when the provider is `own_service: skip` (the alias stays in the file, so the computer keeps counting as having its own service); a computer for which the provider has a key of its own (`machine_keys`) other than the alias's key; or another computer whose own alias of that name does not reach the same base URL (after `proto.MessagesBaseURL`) with the same key (`ANTHROPIC_AUTH_TOKEN` without `Bearer `, else `ANTHROPIC_API_KEY`). The manager asks each such computer's node for its aliases (`launchers.zshrc`, once a request, at most 5 seconds) only for an alias nothing uses; the import asks before it takes the configuration lock, and its check under the lock reads only those answers (a computer not asked then counts as `elsewhere`); offline, a node too old to answer, an error, no alias of that name there (a shell function, say) or another address or key all count as `elsewhere`. The keys are compared in the manager and never logged or returned.
  - `ok` otherwise.
- A body without `split` and `hide_aliases` (iOS, Android, older web clients) merges every group and hides nothing; the env passthrough and `own_service: use` apply to every import.
- **One alias** (#5193, feature `launcher_import_parse`): `GET …/import?machine=&alias=` and `POST` with `alias` read only that alias of the computer, so the groups are that alias's alone; an alias the computer does not have previews nothing. “Found on your computers” on the web and iPhone opens the import this way.

The assistant exposes the same engine as the managed MCP tool `launcher_import` (`assistant/launcher_import_tool.go`). `{action:"preview", machine, names?}` is read-only; a preview provider name selects its whole group, while a raw alias or variant name selects that alias, and omitting `names` previews all groups. Its explicit response DTO contains only `name`, `aliases`, `base_url`, `models`, `has_key`, `has_headers`, `has_env`, `env_names`, `existing`, `create_as`, `differs` and `variants`. `{action:"commit", machine, names, split?, hide_originals?}` requires a nonempty selection and produces one ordinary owner-confirmation card. Approval recomputes discovery, grouping, landing and collision names; a different proposal is stale and writes nothing. The approved operation uses the existing `ImportLaunchers` sealing, model merge and hiding path, then returns only created/updated/hidden names and safe stored-provider readback (`id`, `name`, `base_url`, `models` and credential-presence booleans). The strict JSON decoder rejects every unknown field, including `api_key`, `headers`, `env` and `base_url`; neither preview nor commit accepts connection overrides. Model-facing errors use fixed redacted messages rather than node/store error text. Restricted Inbox conversations cannot call this tool.

## Starting a provider from a pasted configuration (#5193)

`POST /api/v1/launchers/import/parse` `{text}` reads what a user already has into drafts for the web and iPhone wizards (API in `docs/protocol/protocol.md`, “Model providers and per-purpose configuration”). It is read-only: it reads no computer, saves nothing and keeps nothing; the wizard is filled with a draft and the user saves it as any provider. The readers are pure functions in the manager (`assistant/models/models_import_formats.go`), so import links call the same ones on their decoded payload. What it reads (`format`):

- **`shell`**: `alias x='K=V … claude …'` lines (the node's alias rules, shared through `internal/shellcmd`), a bare `K=V … claude …` command, `export K=V` lines and plain `K=V` lines (`.env`). Exported and plain assignments collect an environment in order; each claude command makes a draft from it plus its own variables (its own win), and with no claude command the assignments alone make one. Aliases group as the alias import does (one draft per Base URL and key, models combined), except that aliases differing in more than the model are drafts of their own. Comments and blank lines are skipped.
- **`settings`**: Claude Code's `settings.json`: its `env` (string values), and `model` as `ANTHROPIC_MODEL` when `env` has none. Without a key in `env`, an `apiKeyHelper` (it runs a command for the key) is named (`key_helper`, in place of `no_key`) and the key is typed.
- **`curl`**: one request to the gateway. `…/v1/messages` (or `…/messages`) is a Claude Code gateway on what comes before it; `…/chat/completions` and `…/responses` are a direct API (`chat`, `responses`) on what comes before them, its `/v1` (or `/v1beta/openai`, or no version at all) kept; `…/v1/models` a gateway on what comes before `/v1`; any other path is used whole and named (`curl_path`). `x-api-key` gives an `api_key` key, `Authorization: Bearer` a `bearer` one; the JSON body's `model` is the model; `-x` / `--proxy` (without a user) and `--noproxy` fill the proxy fields. Options that only shape this one request (`-X`, `-s`, `-i`, `-L`…) are ignored; any other is named (`curl_option`).
- **`cindy`**: a provider in the cindy v1 import format (`kind: custom`, one object or `{providers:[…]}`, at most 50): its Anthropic Messages endpoint as a Claude Code gateway, else its first OpenAI Responses or Chat Completions endpoint as a direct API; every other endpoint is named (`cindy_endpoint`). The endpoint's key, else the provider's; `name` as the display name; no sign-in method for a Messages endpoint (v1 does not name the header; the wizard's check finds it, #5329, #5420); models from the endpoint, else the provider, with their context window and thinking levels (only levels Persona knows). `preset` and `builtin` kinds name catalog entries of another app (`cindy_kind`); `oauth` sign-in is not supported and `none` leaves the key to type (`cindy_auth`); an endpoint's own `requestPath` is named (`cindy_request_path`): Persona calls the usual path.
- **`link`** (#5420, feature `launcher_import_link`): a provider import link, cindy's `cindy://provider/import?v=1&data=…` or the web's `…#import=…`. It is checked as strictly as cindy checks one (`docs/integrations/launchers.md`, “Import links”): a refused link gives one note (`link_invalid`, `link_version`, `link_too_long`, `link_field`) and no draft; one that passes is read as `cindy` (a batch `{providers}` is refused: links carry one provider).

What a draft carries and leaves out:

- The provider's fields as the alias import maps them (“Importing providers from shell aliases” above: the key, tiers, `[1m]`, limits, proxy, custom model, `env` with its `credential` / `shell` / `computer` / `limit` skips), and for an alias a suggested startup ID named the way the import names one (the alias, `-2` while taken). Unlike the alias import, the draft goes back to the client, so it carries the key the user pasted and nothing else that may be a secret. On top of the import's rules it leaves out:
  - **Variables** whose name holds a secret's word (any case, `_` aside: `KEY`, `TOKEN` but not a word `TOKENS` (`CLAUDE_CODE_MAX_OUTPUT_TOKENS` stays), `AUTH`, `SECRET`, `PASS`, `COOKIE`, `SESSION`, `BEARER`, `CREDENTIAL`, `JWT`, `SIGNATURE`), has a word `PAT` or `PWD` or ends in `_HEADERS` (`GITHUB_PAT`, `OPENAIKEY`, `SESSIONID`, `OTEL_EXPORTER_OTLP_HEADERS`), or whose value looks like a secret (it holds `Bearer `, any case, or starts like a common service's key: `sk-`, `ghp_`, `gho_`, `ghs_`, `github_pat_`, `xox`, `AKIA`, `AIza`, `glpat-`), and a proxy with a query or fragment: named in `skipped_env` (`credential`).
  - **Headers** (`skipped_headers`): a name holding one of those words, however written (`XApiKey`, `X-AccessToken`, `Authorisation`), or with a word `PWD`, `HMAC`, `SIG`, `SIGNATURE`, `OTP`, `SID`, `ACCESS` or `API` (words split at `-`, `_`, `.`, blanks and camelCase), or a value that looks like a secret as above (`credential`); a request's own protocol headers (`protocol`: `anthropic-version`, `content-type`…); a value with a control character, a backslash or a `$` (`unsafe`: a line break would start another header); any header on a direct API, which takes none, nor a proxy (`unsupported`; a `curl` proxy there is named as an option). A name that is no plain token (`[A-Za-z0-9_-]`, up to 64) may be a value run into it: it is not named at all (`header_unreadable`).
  - **Arguments**, all of them (`args_left_out`), when an option is named for a secret, by its words (`KEY`, `APIKEY`, `TOKEN`, `AUTH`, `SECRET`, `PASSWORD`, `PASS`, `PASSWD`, `PWD`, `COOKIE`, `BEARER`, `CREDENTIAL`, `CREDENTIALS`, `JWT`: `--api-key …`, `--apiKey …`), since its value may be the secret; or when a value (an argument, or an option's after its `=`) holds a `{` or an `=` (`--settings '{…}'`) or looks like a secret. `--permission-mode bypassPermissions`, `--fork-session` and `--allowedTools "Bash(git:*)"` stay.
  - **A key** with a blank or a control character in it (`no_key`).
  - **The draft itself** when its address carries a user name or password (`url_user`) or a query or fragment (`url_query`; a `curl` request URL loses its query instead).
- `matches`: every stored provider calling the draft's API on the same Base URL (as stored: a Messages URL without its trailing `/v1`), with `same_key` when its key is the pasted one. A Messages draft meets Claude Code and omp providers and direct Messages APIs; a Responses or Chat draft only a direct API of that protocol, never a Codex provider (its models are what Codex is offered). Keys are compared in the manager, and only those providers' keys are opened, only for a draft with a key; a key that is a provider extension's reference never matches. The web and iPhone offer adding the draft's models to a provider with the same key, or replacing only the key of one with another key, through that provider's edit wizard.
- `notes`, top-level and per draft: everything the reader did not use, as a code with a line number or a name and never a value (`unrecognized`, `invalid_json`, `line_unused`, `not_claude`, `no_gateway`, `url_shell`, `url_user`, `url_query`, `key_shell`, `no_key`, `key_helper`, `args_left_out`, `header_unreadable`, `curl_option`, `curl_path`, `cindy_kind`, `cindy_auth`, `cindy_endpoint`, `cindy_request_path`, `link_invalid`, `link_version`, `link_too_long`, `link_field`, `too_many`). A key or address the shell would expand (`$KEY`) is left out: Persona stores text. A `curl` option is named without its value (`--user=…` as `--user`); a cindy kind, protocol or sign-in method only when cindy defines it.

On iPhone, **Settings → Model Providers → Add** offers **Paste a configuration** and, when the list contains an unimported gateway alias, **Found on your computers**. Both require the hub’s `launcher_import_parse` feature. Picking an alias previews just that alias on its displayed computer. The owner confirms the import in the preview. Pasted configurations open an editable draft, and changing or canceling that draft leaves the saved providers alone.

The text is never logged. At most 256 KiB is read, and the answer stays small: at most 50 drafts are returned (`too_many` past them); shell lines are read up to 500 claude aliases and commands and 500 variables, and cindy providers until one past 50 drafts (the rest not read, `too_many`), so every line of an rc file below its aliases still counts (sixty aliases on one gateway that differ only in the model are one draft with sixty models); at most 200 notes in all and 100 `skipped_env` and 100 `skipped_headers` per draft.

## Launcher-picker defaults

`GET /api/v1/machines/{mid}/launchers` includes `default: {provider, model, effort}`, the effective value for the corresponding purpose in “Model Settings” (`?purpose=`, default `agent.new`; the main-chat picker sends `assistant`). For `agent.new` on a computer without Claude's desktop app while Agents runs on it, `default` is the launcher the start runs there instead ("Claude's desktop app as Agents' launcher (#13117)"). An older hub adds `runtime` for `assistant`, which current clients do not need. Clients use it to show “Default: …” without separately querying model configuration. For `assistant`, `model_source: "launcher"` marks a `model` filled in from the launcher because the purpose names none: the main chat's pill then names a session running on that launcher, started with its default (`requested_model` empty) or with that very model, by the model its transcript says answered, so a gateway that answers the launcher's default with another model shows that model, not the configured name (`assistantSetup` in `web/src/lib/assistant-models.ts`).

Only `?purpose=assistant` also includes `main_default`. Its value matches `default` from a separate `?purpose=assistant.main` request, including JSON `null` when there is no launcher default. The field is always present for `?purpose=assistant`, so clients can detect older managers by checking whether the key is missing.

## Choosing a model for a new Agent (#794)

After choosing a launcher for a new Agent, select this run's model from the “Model” list. It is the same list shown by `/model` in the terminal when that launcher runs Claude Code / Codex on this computer.

- **Start host**: New Agent requests the catalog for the selected host and keeps separate lists for each host on the same computer. Without an explicit selection, the catalog and the start both use the machine's default host. Changing the host, including by selecting or clearing a workspace, clears Antigravity's selected model, effort, and preset. An explicit Antigravity pick uses the launcher's native effort unless the user picks an effort for this start.
- **Ask the CLI, not configuration files**: settings.json, config.toml, and launcher environment variables contain only defaults and gateway addresses. The CLI combines its own aliases with the gateway's `/models` response; parsing configuration yourself misses variables set by ~/.zshrc launchers and alias mappings. node starts the CLI once using the launcher as-is (`node/launcher_models.go` keeps the list; each CLI's source under `node/agentexec` asks for it): Claude Code receives an `initialize` control request in headless streaming-JSON mode; the response's `models` is the `/model` menu (default / opus / sonnet / haiku resolve to actual models under this launcher's settings, plus every gateway model). Codex uses `model/list` from `codex app-server` (paginated, excluding `hidden`). Kill the entire process group once the list arrives; no messages are sent and no model is called. This Claude run uses `disableAllHooks` (merged with the launcher's own `--settings`), so neither Persona nor user hooks mistake it for a session start.
- **In the user's shell**: a shell launcher runs in the shell the node runs every launcher in (`interactiveShell`; `docs/integrations/launchers.md`, "Which shell"). On a Mac that is the account's own bash or zsh as a login shell (`-lic`), so a `claude` that nvm puts on PATH only from `~/.bash_profile`, or Homebrew from `~/.zprofile`, is found as in Terminal; before #16217 the launchd node ran `zsh -ic` and the list failed with `command not found: claude` while sessions, typed into a login tab, started.
- **A managed provider's gateway models, read by the node** (#8417): with `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY` on, Claude Code adds the gateway's `/v1/models` entries to `/model`. Its cache is per config directory and discovery runs in the background, so `initialize` can reflect an earlier run. A managed custom gateway with no explicit `CLAUDE_CONFIG_DIR` uses a temporary profile for probes, keeping the user's model settings and cache out of the result.
  The node also asks that gateway directly while the CLI starts. The discovery switch and proxy still follow the launcher, user settings, and process environment in that order. Credentials come from the launcher. For a custom gateway without an explicit profile, custom headers for this request also come from the launcher. An explicitly selected profile retains its header inheritance. The node adds missing chat models after the CLI's results, matching IDs and resolved aliases with or without `[1m]`. When discovery is off, the launcher has no credential, or the request fails, the CLI's answer stands alone.
  A regular session still loads the user's profile. For a managed custom gateway using the default profile, per-session settings mask inherited model defaults, model routing and capability variables, and custom picker options unless the launcher supplies them.
- **One row per model** (#10365): Claude Code lists each tier alias as a row of its own, and on a gateway provider whose tiers all name one model (Persona fills a tier left empty with the provider's model) they all read the same: such a provider's live list showed `opus`, `fable`, `sonnet` and `haiku` as four "Opus 5.5" rows, and the gateway's entry for another route of that model (`kiro/claude-opus-5-5`) as a fifth. The manager folds the list once, after the provider's and its preset's models are added (`foldModels` in `assistant/models/models_launchers_fold.go`), so every picker on every client gets it (`purpose=assistant`, New Agent, Model configuration, Lark's `/model`): within one launcher, the rows that run the same model (what an alias resolves to, else the ID) with the same context window become one row, at the first one's place. The window is the one the provider declares for that model (a model over 200K runs as `<id>[1m]` with it, so both spellings count it), else 1M for a `[1m]` name, else Claude Code's own: `x` and `x[1m]` stay two rows unless the provider declares `x` over 200K. The Default row never folds (it sends no model and follows the launcher's configuration), nor `opusplan` (outside plan mode it runs another model), nor an ID typed before. On a Persona-managed provider (a launcher, or a Messages API provider, which is started as Claude Code too) whose effective Base URL (its env's `ANTHROPIC_BASE_URL` over its own) is not Anthropic's API, the row's ID is the concrete model (a member that runs as itself, else what the aliases resolve to), so a pick sends an ID the gateway serves; elsewhere it is the first member's, which Claude Code resolves. Its name is the first member's own name, its efforts and speeds the first member's that lists any. The other spellings are the row's `aliases` and stay the launcher's: a kept pick, a Model configuration model or an Agent preset naming `opus` keeps working (`ListsModel`, `LauncherModelSet` and the alias map readiness reads), is not remembered as a typed ID, and selects the row in the web. Nothing folds across launchers, routes or windows: `kiro/claude-opus-5-5` may reach another upstream service than `claude-opus-5-5`. Rows of one launcher that still read the same with different IDs get the route before the ID's `/` after the name, "Opus 5.5 (kiro)" (`assistant-models.model_route_name`), and the one without a route keeps the plain name. The node's own list, whose order the assistant's fallback follows, is not folded. Apple and Android match a saved pick by exact row ID first, then against `aliases`, so the existing folded row is selected without a duplicate typed row or a redundant write: Apple in its conversation, starter, running-model and New Agent pickers, Android (which decodes `proto.AgentModel.aliases`) in the Persona, running-Agent and New Agent panels.
- **One row per model, dated snapshots and tier names** (#21237): a gateway can list a model both undated and as its dated snapshot (`claude-haiku-4-5` and `claude-haiku-4-5-20251001`), which showed one model as two rows. When a list has the undated id and exactly one dated snapshot of it (what a row runs: what an alias resolves to, else its ID, without `[1m]`), `foldModels` counts the snapshot as that model (`datedTwins`): where the row would carry the snapshot and the undated ID is one of its rows' own IDs, the row takes the undated ID, and the snapshot is one of its `aliases`, so a pick saved under either ID still selects it. With two or more snapshots the undated ID runs only one of them, and none folds; nothing pairs across routes or windows. The window is the one declared for the row's own spelling (the node looks a snapshot up by its own ID), so a window the provider declares only for the undated ID does not count for its snapshot. Before folding, the rows of a Claude Code list whose name says only their tier ("Opus", "Opus (1M context)") are named by the model they run (`tierNames`): "Opus 5.5", "Fable 5.2 (1M context)" (`assistant-models.model_1m_name`), from the built-in catalog's name, else read from a `claude-<family>-<major>[-<minor>]` ID. Only when that model is of the row's own tier: an alias the provider points at another kind of model, the Default row, `opusplan` (named "Opus Plan Mode") and a typed ID keep their names; a provider's model named only by its tier (in Settings › Models) is named by its model the same way. Other agents' lists are left as they are.
- **One row per model, effort ids too**: a gateway that takes a model's effort as an id suffix lists `gemini-4-neon-low`, `-high`, `-xhigh` beside (or instead of) `gemini-4-neon`. When the provider's declared ids name one model at several levels (its base is declared too, or at least two levels of it are), the manager folds them into the base's one row after `foldModels` (`foldEffortVariants`, the same rule as the hub's `effortVariants` in `assistant/models/execution_spec.go`): the levels join its `efforts`, each id is in its `aliases` and in `effort_models` by level, and a base only its variants name gets a row named without the level, at `high` (else its strongest) when nothing is picked. One level-like id alone stays a model of its own. A pick sends the base id and the effort; the hub sends the suffixed id and no effort of the runtime's own (`WithExecTurn`, `WithBindingTurn`). Antigravity is left out: its node picks its variants itself. The web pill draws a session running a suffixed id as the base model's name at the id's level (`effortOfModel` in `web/src/lib/launcher-model-reads.ts`), not a stale effort beside it, and the model panel opens on the base row at that level, so a new level in the effort picker picks the base id with that level.
- **Cache**: node caches by “launcher + managed-launcher settings” for 10 minutes, sharing one CLI invocation across simultaneous requests. After that, a list up to 24 hours old is still answered at once while the CLI is asked again in the background, so the picker does not wait for it every ten minutes (#1501). `?refresh=1` (pull to refresh or retry after an error in the app) asks again and waits. Measured: about 4 seconds for Claude Code, under 1 second for Codex.
- **Configured model for main and supervisors**: main and leader/background supervisor conversations keep their configured model. A quota reset waits for the existing usage-limit continuation; ordinary 429/service errors use the durable retry scheduler. Their continuation resolves the configured choice again, and a pre-upgrade fallback hold cannot override it. No automatic node model switch is allowed for these conversations. Worker Agent recovery and internal/extension candidate calls are unchanged.
- **Ordered worker fallback**: for the bounded transient recovery in [claude-integration.md](../integrations/claude-integration.md) ("Headless assistant"), this list's order is also the order in which node tries later models after the current model's one same-model retry: the entries after the current model, then from the top; where the launcher declares context windows (Codex's catalog), a model whose window cannot hold the conversation is skipped and those with at least the asked-for model's window come first (#10277). Effort follows the fallback model: an unsupported level resets to the launcher's default, as in the picker. This list is not a new routing configuration and is unrelated to ModelProfile.Tiers' named Agent presets. An unavailable list or a `locked` launcher means no model switch; it never turns `default` into a second request or silently picks a different launcher.
- **Assistant routing**: model discovery with `purpose=assistant` asks the shell launcher or assistant-capable runtime that runs the conversation, even when the Agent engine offers a different provider with the same name. Model IDs, resolved aliases and defaults share the same purpose-specific cache. Assistant follow-ups, fallback validation and readiness checks use this route too. `POST /api/v1/launchers/{name}/check?purpose=assistant` explicitly tests that route; a generic Test without the parameter keeps the Agent engine route. Web catalogs also retain the requesting manager and credential scope; changing assistants cannot reuse another manager's defaults or redirect an in-flight request. Forgetting a shared custom model updates both purpose lists and overlapping reads only within that manager.
- **Launcher defaults**: when an inspectable Claude launcher supplies its own `--settings` model, an unambiguous matching catalog entry is marked as the default for starts without a model override; native aliases and resolutions are preserved. A different command-line or effective environment model leaves the native catalog unchanged. Effort follows the effective environment, then `--effort`, then a supported settings default (`low` through `xhigh`); settings `max` and `auto` are ignored. Without an environment or command-line effort, a nonempty or unreadable `modelSettings` map keeps the native effort because its model matching can take precedence over the top-level setting. Unknown, unreadable, or conflicting inputs keep the native values. The launcher's profile settings env is included, and its explicit `--settings` env takes precedence.
- **Can the selection take effect?** `launcherModelCheck` (`model_probe.go`) also checks whether the launcher forwards `--model` unchanged to the CLI. Launchers hardcoding `--model` return `locked`; the app locks the model row, explains why, and omits the model (node rejects startup if one is sent anyway).
- **This run only**: the selected model travels in `model` on `POST /api/v1/sessions`, overriding “Model Settings › Agents” (`ApplyModel`). The node adds `--model` when starting Claude Code, Codex or the native omp launcher in herdr or Orca. It does not change global defaults (Claude Code and Codex offer previously typed IDs in the list, see “Typing a model ID”); changing machine or launcher resets to “Default model.” “Default” means no model is sent: use the launcher's own default, or the configured model when the launcher is the one in “Model Settings” (the app's second line says “Model configuration: …”). Choosing the native `omp` launcher and leaving the model blank uses omp's own configured default. Choosing Model Settings or an Agent preset uses the model selected there.
- **A tier alias as the model** (#26169): the list's alias rows (`opus`, `sonnet`, `haiku`, `fable`, with `[1m]` or not) are what the apps send for those rows, and New Agent restores the row last started. The hub resolves an alias to the model it stands for on that computer and launcher (the list's `resolved`, a Persona-managed provider's tier field) and sends that ID. An alias nothing there resolves goes to Claude Code as it is on a launcher that takes any model ID, since the CLI resolves it on its computer; a provider that lists its models takes only a model it lists or a tier it names one for, and refuses the rest. The launch resolver gets both as facts (`tierAliasesOn` in `assistant/models/execution_model_identity.go`: the offers' aliases, and the pair's runtime aliases), the same evidence a saved pick is judged by.
- **A picked model and the default launcher** (#26169): a start that keeps the default launcher moves to another agent only when that agent's own list on the computer has the picked model (a Codex model typed while Model Settings names Claude Code). A list that merely passes any ID on, or one nobody read yet, is no reason to move: the default launcher runs the model, or the start is refused there naming the models the name fits.
- **Thinking effort follows the model**: each Claude model includes its supported levels (only low…max understood by node are retained). The app lists only these; if the current choice is unsupported, reset to “Follow launcher.” Models without levels cannot select thinking effort (the control is disabled or marked unsupported). With no model selected, use the model that will run: the “Model Settings” model (if its ID is absent from the list, treat support as unknown and list all levels), otherwise the default model. New Codex sessions do not send thinking effort (“When changes take effect” above).
- **Without a list**: an internal Codex fork and runtime launchers (DSH…) return `models: []`; the app hides the model row. Old hubs return 404 and also hide it; if hub is new but this computer's node is old, hub returns 404 too (`code: node_outdated`), avoiding a retry that will always fail. If listing fails (CLI missing, not logged in, timeout), the model row shows the reason and retry, while “Default model” can still start.

## Choosing a model in model configuration (#943)

When a Claude Code / Codex launcher provider is selected in “Model Settings,” “Specific model” also selects from that launcher's `/model` list, using the same list and picker as new-Agent creation (web `ui/ModelPicker.tsx`, Android design-system `JModelSheet`).

**Conversation defaults and Main chat** also offer compatible runtime launchers from the Assistant's online computer (#49394). For example, a connected DSH runtime can be selected without registering another model account. Its models are read from that computer, not from a different computer with a launcher of the same name. Opening the editor does not select a runtime or change what Main chat inherits.

**Connections and Agent defaults** (#50078) use the machine runtime inventory too. Connections shows the computer and which operations are available there: Assistant conversations, Agent starts, and single model calls. A runtime that can start an Agent can be selected for the coding default when the launcher identity is unambiguous. This does not make its session API a background model service: lightweight processing still requires a compatible direct API or a verified single-call driver. Opening or refreshing Connections never changes a default.

- **Which computer is asked**: Model configuration belongs to the manager, not a computer. `GET /api/v1/model-config/providers/{id}/models` chooses an online computer with this launcher and asks node's `launchers.models`: the one specified by `?machine=`, the assistant's computer, the local hub computer, then the others, in that order (`pickMachine` in `assistant/models/models_launchers_routes.go`). ~/.zshrc launchers exist only on the computer defining them; Persona-managed launchers (`personad launch`) run on every computer in their device scope, and “Claude Code default” on every computer. The response includes `machine`, and the page identifies the source computer.
- **“Default” means empty**: Empty here means inherit. If neither provider nor model was selected, the “Default” row shows the inherited model (the one under “In Effect”); with a selected provider, it shows that provider's default model (the list's default entry).
- **IDs outside the list still work**: The list may be incomplete (new gateway models, different settings on other computers). If the ID entered in search has no exact match, add a “Use ‘…’” row. Already-configured models outside the list still appear, marked “Not in list.” Saving remains separate from paid-availability testing.
- **Tier aliases on a direct call (#9165)**: the `/model` list includes Claude Code's tier aliases (`opus`, `sonnet`, `haiku`, `fable`, `best`, `opusplan`, `[1m]` or not), which a launcher's CLI resolves on its computer. When a purpose runs on a Persona-managed provider as a direct API call instead, `apiConfig` (`assistant/models/models_tier_alias.go`) sends the model the provider's tier field names (`sonnet_model` for `sonnet`; `opus_model` for `opus`, `best` and `opusplan`; `haiku_model`, else `small_model`, for `haiku`, as on a computer), never the alias itself, which no gateway serves. A provider with no model for that tier (or another alias in it) refuses the call with `assistant-models.err_tier_alias_unresolved`, so the use shows as not usable instead of failing at the gateway. A purpose that runs a launcher's CLI on a computer still passes the alias to the CLI.
- **Logical family aliases (#36631)**: a managed provider's default, small, subagent, custom, or tier model fields, or a purpose binding can use `family:<name>` instead of pinning a concrete minor version. Optional `:min-context.<tokens>` and `:effort.<level>` constraints require the corresponding catalog capability; an effort-suffixed model ID satisfies the effort constraint only when the catalog reports no effort metadata. When `AllEfforts` is present, it alone is projected through the provider's runtime vocabulary; the lossy Claude-projected `Efforts` list is not consulted separately. Thus a Codex-only level such as `ultra` counts only where the provider supports it. Before a provider is published to or pulled by a node, every launcher model field is resolved in that delivered copy. A catalog refresh that changes any resolved field changes the delivered `Rev` and publishes the new configuration; a refresh with the same result leaves `Rev` and pulled node entries unchanged. An invalid field unused by a direct API binding does not block that binding, while node delivery still refuses the unresolved provider. Resolution reads only the last complete saved gateway catalog, never refreshes it as part of model selection, and never rewrites the stored alias. Numbered generations sort numerically, then by their eight-digit date suffix, with stable ID tie-breaks independent of catalog order. A missing catalog or no matching listed model returns `assistant-models.err_family_alias_unresolved`; malformed constraints return `assistant-models.err_family_alias_invalid`. Every value outside the explicit `family:` namespace remains an unchanged concrete model ID.
- **Without a list**: Plugins use their own lists (as before); API providers have no list. Old hubs, outdated nodes (404), or listing failures fall back to the original text field, with the failure reason and “Retry” below.
- Thinking effort: the web client lists only levels supported by the selected model; Android still uses free-form input.

## Typing a model ID (#1644)

The `/model` list is not every model a launcher can run: a gateway behind a `~/.zshrc` launcher serves its own models while Claude Code lists only its tier aliases, and a new model can be newer than the list. Claude Code's `--model` / `/model` and Codex's `--model` take any string, so New Agent, a running session's model switch and the Persona chat's model chip also take a typed model ID (the apps' entry is the clients' part of #1644; this section is the hub's). A new Agent using the native omp launcher in herdr or Orca also accepts a typed model ID, even when its list is empty. To reuse an omp model across starts, save it in an Agent preset. See [omp](../integrations/omp.md).

- **One rule everywhere**: `proto.ValidModelID` (`server/internal/proto/modelid.go`): a letter or digit first (or `~` and then one), then only letters, digits and `. _ - / : @ [ ]`, at most 256 bytes. That covers aliases (`opus`), variants (`opus[1m]`), a gateway's `vendor/model` and its "latest" aliases (`~vendor/model-latest`, `~vendor/model-latest[1m]`), tags (`qwen3:32b`), dated IDs (`claude-x@20250101`) and ARNs, and keeps out whitespace, control characters, quotes, `$`, backticks, `;`, `|`, `&`, globs and a leading `-`. Checked by the node before anything runs (every start's `modelExecution.check`, the launcher check, the `/model` line typed into a running Claude Code, all answering `invalid model`), by the manager for New Agent's pick and every launcher binding (`ApplyModel` / `FinishModel`), Model configuration's launcher purposes (400), a Persona chat message's pick (`sendModel`, 400), and the assistant's `agent_start` / `task_plan` and a plan card's edit (400) before anything is asked or started. Refusals are said in the App's language: the hub passes the request's language to the manager (`lang` on `agents.start_params` / `assistant.send_params`).
- **Configured before the rule**: a launcher purpose saved with a model that breaks the rule (the old check only refused line breaks, NUL and over 512 bytes) is not passed on: its runs take the launcher's default and the manager logs it, so the main chat, `assistant.warm` and the other purposes keep working. Editing that purpose is refused naming the model until it is cleared or replaced (the node's model check would refuse it anyway).
- **Quoted on every command line anyway**: herdr's start command (`shellQuote`), the resume command herdr runs after a restart (`dquote` inside `eval`; `shellQuote` inside base64 for a Windows PowerShell pane), the launcher probe (`shellQuote`), so a leading `~` is never expanded to a home directory; the assistant CLI gets it as a separate argument (`"$@"`), Codex and managed launchers by exec. `node/model_inject_test.go` runs those command lines in a real shell with hostile strings and checks the agent gets exactly one argument after `--model` and nothing else runs.
- **The Persona chat keeps a typed pick**: a model picked with the message is no longer dropped because the launcher's list doesn't have it. Only a model carried over from what the conversation ran is still held to the list (or to the IDs typed for that launcher before), so a model the gateway dropped doesn't fail every later turn; a carried-over value that isn't a model ID (Claude's `<synthetic>`) is not carried.
- **Remembered per computer and launcher, for every device**: once a start (`POST /api/v1/sessions` with `model`), a running session's switch (`POST …/modes` with `model`) or a Persona chat message with a picked model went through, the hub tells the manager (`models.used {machine_id, launcher, model}`, best effort). A start the node answers before it runs (`async`, what the apps' New Agent sends) counts only once the session is listed as started (no longer `starting`, no `start_error`; the hub watches its list for up to 10 minutes, `modelUsedOnceStarted`), since the launcher's model check and the agent coming up happen after the answer; a synchronous start counts when it returns. The manager keeps it in the settings key `launchers.custom_models` (Postgres) unless the launcher's own list has it (an ID or what an alias resolves to) or the launcher takes no typed model (`locked`, or an agent other than Claude Code / Codex); with the list unknown it is kept. Most recent first, at most 8 per computer and launcher, 256 in all. A start that failed, a refused request, or a model the assistant chose itself (`agent_start`, `task_plan`) is not remembered. "Went through" means the agent took the ID, not that the model answered: Claude Code takes any `--model` / `/model` string and only fails on the first API call, so a mistyped ID that started is remembered until the user forgets it (below).
- **Offered in the lists**: `GET /api/v1/machines/{mid}/launchers/{name}/models` (and Model configuration's `…/providers/{id}/models` for the computer it asked) appends them after the CLI's own entries as `custom: true` with a short description and no `efforts` (unknown: the apps offer every level or leave it to the model). A list of a launcher that takes no typed model (another agent's empty list, which tells the apps to hide the model row; a `locked` launcher) gets none. They count for the carried-over check above. Older apps just see more rows.
- **Forget**: `DELETE /api/v1/machines/{mid}/launchers/{name}/models/custom?model=<id>` drops one (idempotent). Forgetting doesn't stop a running session or change any configuration.
- Launchers that hard-code their own `--model` stay `locked`: a typed ID is refused like a listed one. Switching the model of a running Codex session is still not supported.

**In the apps** (iOS / Mac / visionOS and the web; Android later):

- **Same rule, said as it is typed**: `apple/Packages/PersonaWire/Sources/PersonaWire/ModelID.swift` and `web/src/lib/model-id.ts` mirror `proto.ValidModelID` (tested on the server's cases) and name the first thing wrong (empty, how it starts, a space, a control character, the character that isn't allowed, over 256 bytes) under the field; "Use" stays off until the hub would take it. The spaces and line break around a pasted ID are dropped.
- **New Agent**: "Other model…" at the end of the model list (iOS: a sheet with the field, `TypedModelSheet`; web: the field in the list, `ModelIdField`), and the search takes a typed ID too ("Use “…”", or why not). When the list is empty or couldn't be read (Claude Code / Codex only), the row is "Enter model ID…" beside the error and Retry; on iOS a pick typed there has a clear button back to the default. A typed pick stays when the list loads again (it isn't in it) and goes in the start's `model` (`LauncherModelChoice.sent`, web `startPicks`); another computer or launcher still starts over from Default. Its efforts aren't known, so every level is offered. Locked launchers keep the locked row (an empty list too) and send no model.
- **IDs typed before**: listed under the launcher's own models ("Typed before", drawn monospaced as typed; the heading says what they are, so the hub's description isn't repeated on each), with Forget (iOS: swipe or the context menu; web: × beside the row) calling the DELETE route: the row goes at once and comes back, with the hub's reason, when it refuses (`LauncherModelsModel.forget`, web `withoutCustom`; the web popover keeps its pick by ID, so a refused Forget doesn't move it).
- **A running Claude Code session**: "Other model…" in the model menu (the shell composer's, the old layout's thinking chip, BeautifulUI's prompt bar) opens the field with the session launcher's typed IDs; a pick goes through `POST …/modes {model}` (the node's guards), never as a `/model` message (`PromptItems.modelPick`). A session running a model the menu has no alias for (a typed ID) ticks no alias: the menu lists that model by its ID as a row of its own, ticked (`PromptItems.runningModels`), the field starts with it, and Default switches back (`PromptItems.runningModelID`; it used to read as Default and picking Default did nothing). The web popover has the row in its model list: a good ID is staged as it is typed, so its Apply (or Enter) is the one confirm; the list shows what was read last at once and is read again behind it. Codex sessions still have no model switch.
- **The Persona chat's launcher menu**: each Claude Code / Codex launcher's submenu lists its typed IDs after its models and ends with "Other model…" (iOS: the sheet, which also lists and forgets the typed IDs; web: an input row in the menu, plus "Forget a typed model"); the pick is the next messages' model like a listed one. "Other model…" is offered only when the hub lists the `typed_models` feature: an older hub's `sendModel` dropped an unlisted pick without a word while the app said it was in use. A locked launcher says why instead (web; the iOS sheet shows it and keeps Use off).

## When changes take effect

- API purposes resolve configuration at the start of the next call; knowledge uses injectable per-purpose models rather than freezing the old object at hub startup.
- The specific primary model for chats and Agents is passed through CLI arguments or the Codex app-server model field, not just environment variables that a launcher may clear.
- Prewarming / process reuse carries an execution fingerprint, so a launcher with the same name but changed model or credentials does not reuse a stale instance.
- Saving does not kill the current turn or background tasks. If a process switch is needed while still busy, reject the switch and retry at a safe boundary; do not claim lossless Claude/Codex continuation across executors.
- Historical triage is not rerun, and existing knowledge is not rewritten. Translation caches distinguish model configurations so the next translation cannot reuse a cache from the old configuration.
- New Agents default to “Follow model configuration”; a manually chosen launcher overrides only this run. The client's last-selected launcher no longer automatically overrides global configuration. Claude Code and Codex retain their own creation paths; Codex requires a first message, explicitly overrides the model with `--model`, and keeps thinking effort under its own launcher rather than mixing in Claude's permission/thinking arguments.
- Voice models are read only when the next voice session starts/restarts. A legacy hub 404 permits reading old client defaults for compatibility; a read failure on a new hub must not be treated as missing configuration and trigger fallback.
- Model changes neither change permission mode nor authorize automatic message sending.

## Upstream rate limits

Direct-API purposes (knowledge processing, Inbox triage / assessment / drafting, translation, titles) all run in the manager and share the client in `server/internal/ai`. Each normalized model on a connection (address + key) has its own gate across purposes. Explicit account-wide holds still apply to all models using that credential.

Operators can optionally set `agents.triage.channel_429.model_limits` in `manager.json`. For example, this array allows two simultaneous calls and up to twelve starts in any rolling minute for one provider and model.

```json
[{"provider":"launcher.relay","model":"example-small","max_concurrent":2,"rpm":12}]
```

The first matching entry wins. Use the concrete provider ID and resolved model ID (model case and surrounding spaces are ignored). Omit an entry to remove its limits. A missing or non-positive number leaves that dimension unlimited. The list defaults to empty and `channel_429.mode` set to `disabled` bypasses it.

Limits are shared in one manager process across purposes and routes, including requests sent through a node. Each HTTP attempt counts, including compatibility retries. A headless launcher call counts once, regardless of requests inside the CLI. Calls made independently by interactive runtimes are outside this gate. The slot lasts through the stream or launcher call. Excess requests return the existing busy pause immediately, with the next available time for a full minute window. A refusal spends no start and leaves upstream recovery unchanged.

Upstream responses still control the adaptive gate (`ai/limit.go`).

| Upstream response | Interpreted as | Pause behavior |
| --- | --- | --- |
| HTTP 402, or an explicit budget / quota code such as `budget_exhausted`, `weekly_budget_exhausted`, `api_key_model_limit_exhausted` or `quota_exhausted` | Quota or budget exhausted | Pause for 30 minutes; honor `Retry-After` if present |
| HTTP 429, body mentions quota / usage limit / exhausted, etc. (relay `account_quota_exhausted`) | Quota exhausted | Pause for 30 minutes; honor `Retry-After` if present |
| HTTP 429 with `X-Should-Retry: false` and a positive, valid `Retry-After` | A limit that cannot succeed before its reset | Pause as quota until the requested reset, not busy backoff; do not add a concurrency cap. Zero, malformed or absent `Retry-After` is not this exception: ordinary 429 / 503 / 529 responses keep their existing busy gate |
| HTTP 429 / 503 mentioning concurrency (`account_concurrency_full`), explicit `rpm_limit` / `tpm_limit` / `concurrency_limit`, or other 429, 503, 529 | Concurrency full | Exponential backoff (starting at 5 seconds, doubling on each consecutive occurrence, up to 5 minutes); use `Retry-After` if longer, and add a concurrency cap for this connection |

- **Explicit retry and failure semantics**: `X-Should-Retry: false` makes the original HTTP failure non-transient, but does not disable the gate's upstream protection or a bounded compatibility request with a rejected field changed (`max_tokens` renamed, `stream_options`, `reasoning_effort` or a structured output's `text.format` / `response_format` removed). Error `code` is read as a string or number from top-level or nested OpenAI- and Anthropic-shaped envelopes, independently of other fields, so a malformed field cannot erase a valid message or type. A recognized code takes priority over message wording, while an unknown code keeps the previous wording-based behavior. `model_not_found` (including a 400 or 404 whose body identifies an unavailable model, or an Anthropic 404 `not_found_error` whose message starts `model:`) and `context_length_exceeded` have separate typed classifications for manager reporting. Overload wording such as `model service unavailable` is not a missing model. These failures never select another model or provider and do not add a same-request retry; refusals and `PausedError` keep their existing behavior.

- **Every call streams**: Messages, Responses and Chat Completions requests all ask for a stream (`"stream": true`), so a gateway's cap on a non-streamed request's total time (often 120 seconds) does not fail an answer a slow model needs longer for (#4245). A Messages server that ignores the flag and answers one JSON message is read as before. A stream that ends before its end event (Messages: `message_stop`, or at least a stop reason; Responses: its terminal event; Chat Completions: the finish reason) was cut: it is a failed connection, retried like one, not a short reply.
- **Limits reported inside a stream**: A Messages `error` event whose type is `overloaded_error` or `rate_limit_error` counts as concurrency full (the HTTP 529 / 429 it stands for; a `rate_limit_error` whose message speaks of quota or credit as quota exhausted). A Responses `response.failed` or `error` event after the 200 whose code is `rate_limit_exceeded`, `slow_down` or `server_is_overloaded` counts as concurrency full, and one whose code is `insufficient_quota`, `credit_balance_exhausted`, `organization_spend_limit_exceeded` or `project_spend_limit_exceeded` as quota exhausted, with the wait in a "try again in ..." of its message (`1.5s`, `250ms`, `20 seconds`, `6m0s`, `1m30s`) used like `Retry-After`. Chat Completions error events use the same explicit-code quota / concurrency mapping and gate behavior. Any other in-stream failure is an ordinary error.
- **No requests during a pause**: Calls immediately receive `ai.PausedError` (`ai.IsPaused`), with the same text displayed in the app: “Quota exhausted; retry in 23 minutes.” Callers treat it as deferred: knowledge-processing loops stop immediately (sessions remain pending compaction, projects pending rewrite, entries untagged); Inbox triage does not mark entries as triaged (new entries go into rule-based groups first and are triaged again after recovery); assessment and translation wait for the next round. None logs it.
- **Only the gate logs**: One line on entry (address, upstream code and message, pause end time, with its day when the pause runs past today), one on exit (pause duration, number of deferred requests). Requests deferred for want of a turn (no slot under the cap, or the probe unanswered when their own deadline came) get a line as well, at most one every 10 minutes: how many were deferred, how many requests are out, the cap, and how long the longest has been out. No request stays out past its caller's deadline (minutes), so a time far beyond that is a slot that was lost, not an upstream at its limit (#6698).
- **Release one request after the pause**: The first request probes recovery; the others wait for its answer (until their own deadline, a background call at most 30 seconds, then deferred) instead of being deferred at once, so a round of Inbox triage right after a pause sorts all its items rather than one (#6698). The gate opens as soon as the upstream answers the probe 200, not when its stream has been read to the end: a long answer no longer keeps everything else deferred while it lasts (the probe still holds its slot under the concurrency cap). Another rejection starts a new pause (without another log) and defers the ones waiting; a limit the probe's stream reports after its 200 holds the connection again with the backoff continued. A probe that fails another way (404, a 5xx no limit stands behind, a dropped connection, its deadline) leaves the gate held, and the next request probes in its place. Matching responses from requests already in flight before the pause do not count and do not compound the backoff.
- **Concurrency cap**: On the first concurrency-full response, set it to half the current in-flight count (at least 1); halve it again on another full response. Then increase by 1 after every 10 successes; stop limiting once it exceeds 8. Requests above the cap queue for a slot until their own deadline; reaching it also counts as deferred. The knowledge base loop's calls are marked background (`ai.Background`): they queue for at most 30 seconds, or until their own deadline if sooner, and are then deferred without being sent, so they give their turn back instead of spending their whole deadline (minutes) in the queue, while a call someone waits for on the same connection keeps waiting (#4246).
- **A turn always goes back**: A request gives back its slot, and as the probe its place, however it ends, a panic that unwinds through it included. The knowledge base loop and its job pool recover from a panic and carry on, so a request left counted as out would keep the cap full, or the probe unanswered, for as long as the process ran: every later request on the connection deferred as busy with nothing sent (#6698).
- **Visible in the app**: In the model-configuration API, purposes whose connection is paused carry `limit` (`reason`: `quota` / `busy`, `until`), and `status` is the text above (apps, web, and Android versions that do not understand `limit` still show it).
  The app displays a warning in purpose rows and details under “Settings › Model Settings” (a `Theme.caution` symbol + `cautionText` text), counting down from `until` while the page is open. Screenshots use mock `MOCK_MODEL_LIMIT=1`.

## Models for each role (#5086)

Persona names no model in code and preselects none (`docs/design/PRINCIPLES.md` 5): every role below is bound by the owner, as a purpose in Model Settings (an empty binding inherits, see "Editing and inheritance") or per task. This table is guidance for those bindings and for the main chat's choice of a task's model; it changes no binding and no default. It follows Anthropic's two guides, [Which Claude model should you build with](https://claude.dev/blog/which-claude-model-should-you-build-with/) and [Choosing the right model](https://platform.claude.com/docs/en/about-claude/models/choosing-a-model), and the reasoning behind each row is in `docs/design/proposals/main-chat-availability.md` section 9. A tier is a step in what a provider offers, from its smallest model to its strongest; the Claude names in brackets are examples of a tier, and with another provider the model of the same tier takes their place. The **daily driver** is the tier the owner has agents use day to day.

| Role | Bound by | What it does | Start with | Move when |
| --- | --- | --- | --- | --- |
| Conversation defaults | `assistant` | Talks with the owner, splits and hands out work, reads outcomes from its snapshot | The daily-driver tier (Opus 5.5) at `medium` | Reply wait on idle days is over its threshold: lower the effort, then try one tier down (Sonnet 5.5) at `low` or `medium`. Plans come out wrong or directions get confused: raise the effort, then the tier |
| Background supervisor | `assistant.supervise` | Reads signals, checks evidence, nudges, reviews | Follows Conversation defaults. Guidance: one tier below the daily driver (Sonnet 5.5) at `medium` | Accepted tasks are reopened, or `needs_user` decisions come back as `undecidable` or `owner_cannot_answer`: raise the effort, then move to the main chat's tier |
| Leader conversation | its conversation's | Supervises one direction over days | The main chat's tier | As the background supervisor; a direction whose tasks are routine can go a tier down |
| Task leader | the task's | Splits one large task, reviews its workers | The top tier (Fable 5.2) at `medium` for a migration or a major refactor; else the worker's tier | Worker rework rounds stay high after the criteria were fixed |
| Worker, well-scoped | the task's (`agent.new`) | A bug fix, a feature against a spec, a read-only investigation | One tier below the daily driver (Sonnet 5.5) at `medium` | A second rework round: raise to `high`, then to the daily-driver tier (Opus 5.5) at `medium` |
| Worker, open-ended | the task's (`agent.new`) | Debugging without a known cause, work across several PRs, computer use | The daily-driver tier (Opus 5.5) at `medium` | Still short at `high`: the top tier (Fable 5.2) at `medium` |
| Independent reviewer | `agents.review` in `manager.json` | Reads a finished change cold and reports findings | The tier of the agent that wrote the change, never below it | Findings miss what the supervisor then catches |
| Triage, routing, done judge, titles, question delegation | The categories `inbox.triage` (Inbox sorting, and with it the read-only `agent.triage`, `inbox.judge`, `info.tag`, `capture.sort` and `timeline.importance`), `kb` (titles, and with it the read-only `assistant.route`), `agent.delegate` | Classify, extract, name, decide who answers | The smallest tier (Haiku 5.5) at its default | A measured error rate that costs more than the tier saves; the delegate first, since a wrong answer there reaches an agent |

- **The main chat's tier is not lowered to make it fast.** What makes it slow is background work in its conversation, which the background supervisor and the owner-first queue remove (`docs/assistant/assistant.md` "Messages from the system wait for the owner", `docs/assistant/unified-entry.md` "Background supervisor"). Only when its reply wait fails on idle days is the model the cause.
- **One model per conversation.** A prompt cache belongs to the model that wrote it, so a changed binding costs a cache write on the whole conversation at its next message. A different model for supervision is free only because the background supervisor is a conversation of its own.
- **Effort before tier.** Each purpose has an effort next to its model; rework rounds and reply wait are answered with effort first.
- **The main chat's rule for a task's model.** With the Collaboration roles trial on, the main chat chooses a role handle in `tier` from the task and the role descriptions in its snapshot. With no tier or explicit execution target from the caller or space, the dispatch uses the effective default role. A task's explicit model or effort takes precedence. With the trial off, the active model profile provides tiers and a dispatch without execution choices uses the configured Agents binding. See [Collaboration roles](model-profiles.md#collaboration-roles) for defaults and profile switching.
- **Web model settings.** The Collaboration roles card shows the default for interactive dispatch when the trial is enabled. The role editor filters model sources by Agent for the primary and fallback bindings. The Agents purpose remains available for manual starts and for the legacy dispatch path when the trial is off.
- **Agent presets.** A role's execution settings are also available in the New Agent picker on computers that have a matching launcher. Applying a model profile selects its saved role definitions. Without an active profile the picker reads the standalone roles.

What each purpose is for, in one sentence, comes with the purpose from the manager (`description`, see "API"), in English, Simplified Chinese and Japanese (`assistant-models` `desc_<id>`). It is wording only: it names no model and moves no binding.

## API

`GET /api/v1/model-config` returns the six ordered categories, separately editable purposes, and `providers`.
Extensions can supply their own purposes (`extension.<id>`, see "Extensions' own purposes").
`GET /api/v1/model-config/purposes/{id}` returns one purpose with its available providers, including read-only uses.

### Redacted extension catalog

An extension explicitly granted `models.catalog.read` can call `GET /api/v1/model-config/catalog` and
`GET /api/v1/model-config/providers/{id}/models`. The scope is never inherited through legacy `hub_api` or an
every-scope token. These routes do not open the full configuration or any write to the extension.

The catalog response has `purposes`, `tiers`, and `providers`. It includes the built-in purposes and only the calling
extension's own purpose; other extensions' purposes are omitted. A purpose has `id`, `provider`, and `model`, using its
effective binding. A tier has `id` and `candidates`; each candidate has `provider` and `model`. A provider has `id`,
`kind`, `model` (its default), `managed`, optional `hidden`, `models`, and optional `model_sync`. Gateway `model_sync`
has `state`, optional `synced_at`, and `unlisted_models`. Saved models have `id` and only capability metadata:
`context_window`, `max_output_tokens`, `efforts`, `all_efforts`, `default_effort`, `no_effort`, `image_input`, and
`tool_calls`.

The provider-models response has only `models`. Each online row has `id`, optional `context_window`, `efforts`,
`default_effort`, and `default`; custom rows and display names are omitted. The existing `refresh=1` query still asks
the provider for a fresh read. An extension's `machine` query is ignored: the manager picks the default online reader,
and no machine or cache location is returned. Provider failures use a generic error because an upstream error can
contain an address or credential.

Both projections use allowlist types. They never return API keys, tokens, authentication headers, `base_url`, proxy or
environment settings, machine identities or names, local paths, display names, descriptions, profile prose or history,
usage, prices, provenance, or raw configuration maps. Model configuration and profile writes remain full-credentials
only; granting write access would require a separate security evaluation.

`Purpose` includes `id`, `name`, `group`, `kind` and the localized `description` for built-in purposes.
`fields` and `provider_ids` constrain the editor. `override` and `revision` describe the saved choice.
`effective`, `effective_resolved`, and `inherited_from` describe what the next call will use and where that choice comes from.
`status` and `limit` describe availability (see “Upstream rate limits”). `can_disable` marks a purpose the owner may
switch off on its own and `disabled` one that is (“Sorting's operations”); the inheritance view reports such a purpose's
`model_state` as `disabled`. Responses contain no secrets.

Each category has its own `category_id` and a `uses` list. For compatibility, Information screening, Question delegation,
and Translation omit `parent` and use their own IDs as `category_id`. The existing source jump under `effective_resolved`
points to the model parent when the row inherits its connection. The translation preview shows the Haiku model that will
run when that policy applies. Separate purposes have their own overrides and revisions. `parent` and `category_id` identify
Agents for the AI twin, Conversation defaults for Lark /agent, background supervision, Main chat, In-meeting conversation
and scheduled tasks, and Information processing for Meeting minutes. Use `fields` to determine whether a row is editable.
Read-only uses have empty `fields` and report the owning category's effective model and revision. Task purposes are available
by ID, and voice plugins have independent `plugin.<plugin id>` model settings.

Saving one item:

```json
{
  "revision": 0,
  "provider": "launcher.<provider name>",
  "model": "<specific model ID>",
  "effort": null
}
```

`disabled` (`true`, `false` or `null`) switches a purpose that has `can_disable` off or back on; `disabled: true` on
any other purpose answers 400. A request that changes nothing but the switch is not validated. Only `assistant` may write `config_dir` (`"private"` or `"legacy"`, see “Main chat's profile for new conversations”). A `runtime` an older client sends is accepted and ignored on every purpose (“How the main chat runs (#9799)”).

Plugins using Inbox screening without a fallback require a callable Information screening model. Edits to Information
processing or screening and Model Profile apply or rollback check the screening binding that would take effect, as do
edits and resets of Sorting's single-item and routing operations (“Sorting's operations”).
If it would be uncallable and a dependent plugin is enabled, the write returns HTTP 422 `triage_model_in_use` with
plugin names in `plugins[]`. An unavailable plugin inventory returns HTTP 503 when the manager needs it to decide.
An Information processing edit can proceed when screening has a separate binding that the edit leaves intact.
See [General rules for the Inbox](../extensions/extensions.md#general-rules-for-the-inbox-1730).

Send to `PUT /api/v1/model-config/purposes/{id}` or the compatible `PATCH` endpoint. Both take sparse updates for editable
purposes. Missing fields keep their saved values, and `null` clears a field. Success returns the single-purpose GET view.
A read-only purpose returns 400, a revision mismatch returns 409, and an unknown purpose returns 404.

## Validation

- Server tests use real Postgres to verify persistence, concurrent category updates, the six-category catalog (`ModelCategoryIDs`: `assistant`, `agent.new`, `kb`, `inbox.triage`, `agent.delegate`, `translate`; the last four are direct-API categories), unified resolution for all purposes, old overrides excluded but not deleted, three task execution paths (returning to a source chat does not change its launcher), unchanged permissions, caches, and executor parameters.
- Apple uses `FakeHub` to test category and read-only-scope decoding, old-purpose navigation to the owning category, old-hub update prompts, PATCH null semantics, and drafts/conflicts. UI `ModelConfigurationTests` verifies only the four category rows and the background supervisor's use (#5083, the mock hub answers for `assistant.supervise` by its ID and leaves it out of its catalog, as a hub before #5806 does), no search, scope collapsed by default and read-only, and real category saves. DEBUG uses `-openModelConfiguration YES [-openModelPurpose <category or legacy purpose id>]`.
- Web and Android have pure-logic tests for the same protocol; the manager's catalog has the six `ModelCategoryIDs` above, four of them direct-API.
- `python3 -I scripts/mock/test_model_config_mock.py` starts an independent mock covering the four-category catalog, the two meeting purposes with `MOCK_MEETING_MODELS=1` (listed, edited, reset and refused with a stale revision; without the flag the mock is a hub before #7980), read-only purpose inheritance and write rejection, saving, conflicts, restoring defaults, and unknown purposes; no real model is called.

## Main conversation settings (#11936)

The `assistant` category is **Conversation defaults**. It remains the default for new side conversations, schedules and other Assistant uses. **Main chat** is the independent `assistant.main` purpose, with its own launcher provider, model and effort. Changing this purpose does not write the `assistant` category, a scheduled task, a background supervisor, or another conversation's pick.

The manager stores its revision-checked binding in `model_config.assistant.main`, using the existing model-configuration API and Postgres settings table. No backfill changes existing records: an absent or empty binding inherits `assistant`, preserving the previous behavior. Sparse updates retain omitted fields; reset clears the main override and restores inheritance. Older clients cannot clear it by omitting new fields from a shared-default update. Category model-profile changes leave this independent record intact.

An explicit conversation or message pick takes precedence over the main default. A carried pick survives clearing the main chat as before. Without a pick, main creation, subsequent sends, warm preparation and readiness probes resolve `assistant.main`. New side starts still resolve `assistant`. The web's empty main starter and running main pill read the separate effective binding; an ordinary new-conversation page continues to read the shared default.

A launcher of another engine still requires the explicit logical-conversation switch operation; saving a model setting is not permission to reinterpret the existing engine's transcript. A switched conversation's explicit segment choice remains ahead of inherited defaults. Resetting the main default does not undo an explicit segment switch or discard its history.

Rollback to a build without main-only settings ignores the extra record and uses `assistant`; the stored main binding is retained for re-enable. A conversation already switched between engines still requires a segment-aware manager for rollback. No deployment or production acceptance is implied by this setting.


## Gateway source accounting

`PERSONA_MODEL_SOURCE_HOSTS` optionally enables role and task/session ID headers only for matching gateway hosts.
It is empty by default. Configuration, launcher support limits and gateway-log verification are documented in
[Model request attribution](../integrations/launchers.md#model-request-attribution).

## Resolved defaults, scheme overview, and Antigravity Orchestrator (#18754, #18755, #18756)

Server-side resolution populates additive `effective_resolved` (`ResolvedModelBinding`) on `GET /api/v1/model-config`, `GET /api/v1/model-config/purposes/{id}`, `PUT`/`PATCH /api/v1/model-config/purposes/{id}`, and `purposes_resolved` / `tiers_resolved` on `GET /api/v1/model-profiles`, while launcher model endpoints (`GET /api/v1/machines/{mid}/launchers/{name}/models` and `GET /api/v1/model-config/providers/{id}/models`) return `local_default`:

- **Resolved metadata (`effective_resolved`)**: reports the effective `provider`, `provider_name`, `model`, `model_name`, `effort`, `origin_kind`, `origin_label`, `origin_file`, `jump_target`, optional `warning` / `warning_target` / `ignored_model` / `suggested_model`, `model_efforts`, and `orchestrator`. Clients render concrete inherited defaults, local CLI origins (such as `~/.codex/config.toml`), jump buttons to launcher settings, and broken local config warnings without duplicating resolution logic (`docs/architecture/server-first-logic.md`).
- **Model Settings UX structure**: Web, Apple, and Android surface a five-slot effective overview (**Main chat**, **Scheduled tasks**, **New Agents**, **Background tasks**, **Presets**), collapse secondary provider management into an Advanced section, and provide single-action reset for separately configured child overrides. Model Profile editors summarize each purpose and tier with its effective resolved target.
- **Antigravity Orchestrator (`orchestrator`)**: when an `agy` launcher purpose, profile binding, or preset tier selects an Orchestrator model, top-level `effort` is cleared and rejected, and `orchestrator: {planner?, executor?}` specifies the thinking and execution sub-model variants (or leaves them empty to follow partial overrides -> local `agy` `settings.json` `local_default.orchestrator` -> catalog `default_planner` / `default_executor`). Recursive Orchestrator IDs, non-Orchestrator explicit models, and non-`agy` providers are rejected on save/apply; `PATCH /api/v1/model-config/purposes/{id}` clears stored overrides only when `"orchestrator": null` is sent explicitly or when switching to a non-Orchestrator model. Empty `orchestrator` objects are omitted on the wire for rolling-upgrade compatibility.

## Claude API account-risk notices

API purposes and provider connection previews show an account-risk notice when the model name contains `claude`
(case-insensitive) or the endpoint is the official Anthropic API. The manager computes the notice; Web previews
it before automatic connection checks, and model-group settings include it in approval text and set/test receipts.
No upstream-source setting is required. A local or remote gateway key can mask subscription OAuth; a successful
probe cannot verify upstream credentials. Renamed models on unknown gateways can evade this heuristic. Ordinary
Claude Code client execution is excluded. Use a formal API credential or a provider supported in the user's region;
a proxy does not remove regional restrictions.

Idle prompt-cache keepalive is off by default. An explicit existing opt-in remains enabled. Keepalive may replay
the original request authentication outside Claude Code; its settings explain this risk before enabling it.
