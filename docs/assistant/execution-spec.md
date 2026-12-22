# Execution spec: runtime, channel, model, effort

What an Agent or a conversation runs on has four dimensions:

| Dimension | What it is | Examples of where it comes from |
|---|---|---|
| **runtime** | the agent program that runs the turn | Claude Code (`claude`), Codex (`codex`), Antigravity (`agy`), `omp`, `pi`, a runtime plugin |
| **channel** | how that runtime reaches a model: credentials, base URL, protocol, device scope, usage source | a runtime's own sign-in on a computer, a managed gateway channel, a computer's own shell launcher |
| **model** | the model id the channel serves | whatever the channel lists |
| **effort** | the thinking level | whatever the model and runtime take |

`proto.ExecutionSpec{runtime, channel, model, effort}` carries them. Each dimension may be empty, which means "inherit"
(`ExecutionSpec.Inherit`): a conversation's pick over the model profile's tier over Settings › Model configuration
over the launcher's own defaults. The platform only declares capabilities: no channel name or model list is built in.

Server code: `server/internal/proto/execspec.go` (contract), `server/internal/assistant/models/execution_spec.go` (the
matrix, pure), `execution_decl.go` (the declarations the hub knows), `execution_channels.go` (managed channels, their
aliases and the ledger), `execution_project.go` (tiers and picks), `execution_lastgood.go`, `execution_routes.go`.

## Channels

A channel has a kind (`proto.ChannelKind`):

- `native`: a runtime's own sign-in on a computer (a subscription login). Named `native:<runtime>`; a computer has it
  when its launcher list shows the runtime's own launcher, or for Claude Code (`native:claude`) whenever the computer
  reports `claude_version` (matching #4660, because a node omits plain `claude` from its launcher list when the shell
  defines another Claude launcher). A launcher named as its runtime whose own wrapper sets a Base URL (a shell function
  or a script on `PATH`) is still what the computer runs by default: it keeps its `shell:<launcher>` channel and alias,
  and the computer also serves `native:<runtime>` through it, unless a Persona-managed launcher owns the name (#37596).
- `managed`: a gateway or API connection Persona keeps: one key, one set of headers, one proxy and one device scope,
  shared by every runtime that speaks one of its protocols. Kept in `execution.channels` (key and headers sealed,
  re-sealed by the key rotation). Every Persona-managed launcher of its own (not folded into a channel yet) is also
  read as a managed channel of the same name and of that launcher's one runtime. When it lists models, that channel
  also lists the ones the launcher names itself and the list leaves out (its default, small, subagent and custom
  models and its tier slots, without case or a `[1m]` marker; not a Claude Code alias such as `opus`): the launcher
  runs them and the pickers offer them, so a start that names one is not refused (#30337).
- `external_shell`: a launcher a computer's own rc file defines. Named `shell:<launcher>`.

Native sign-ins and gateway channels coexist on one computer; usage is pooled per (channel, sign-in), so a gateway
channel never borrows a computer's subscription and the other way round.

A managed channel declares:

- `endpoints`: the protocols it serves (`anthropic_messages`, `openai_responses`, `openai_chat`, `gemini_native`,
  `acp_native`), each `{protocol, base_url?, api?}`: `base_url` when the gateway serves that protocol at an address of
  its own, `api` when the manager's direct API calls may use it too. A bare protocol name (how channels were saved
  before endpoints had fields) reads as `{protocol}`.
- `models`: `canonical` id, efforts, context window, an optional `quota_pool` name, `family` (else read from the id:
  `claude…`, `gpt…`/`o<digit>…`, `gemini…`), `caps` (`tools`, `thinking`, `thinking_text`, `images`), `effort_wire`
  (`via`: `param`, `model_suffix` or `none`, and for `model_suffix` an optional level → wire id `map`, else
  `<model>-<level>`), and per protocol an edge: `native`, `bridged_stable` or `bridged_experimental`, with an optional
  wire model id, effort transport and warnings.
- `model_policy`: `fixed` runs only the listed models; `passthrough` runs any id and the list is a recommendation;
  `discover` (a path, protocol, refresh, an optional include / exclude filter and default thinking levels) reads the gateway list on request, on save or hourly. A channel with no
  policy is `passthrough` when it lists no models and `fixed` when it lists some, as before the field existed.
- its usage source (`quota`: a gateway source and the `claude` or `codex` provider).

Nothing binds a runtime to a channel: every managed runtime that speaks one of a channel's protocols runs on it.

### Launchers are aliases

For the older iOS and Web clients, older computers, the model configuration and `personad launch <alias>`, the hub
makes a launcher alias of every runtime that runs on a channel, and of every endpoint marked `api` (a direct API
launcher): `WithChannelAliases` makes each a managed launcher on every read of `launchers.managed`, so the delivery to
the computers (catalog, pull, scope, per-computer keys) keeps working unchanged. An alias is named
`<channel>-<runtime>` (`<channel>-api-<messages|responses|chat>`), unless the channel keeps a name for it
(`alias_names`): the names of an older save's bindings and of the launchers folded into it stay. Settings shows them
read-only as the channel's `aliases`. Aliases are never stored as launchers (`persistedLaunchers`), and the launcher
routes refuse to edit or delete one on its own (`err_alias_read_only`): it is changed through its channel. A managed
launcher carries `channel` when it is an alias, both as computers read it (`proto.ManagedLauncher`) and in every
launcher view Settings reads (`GET /api/v1/launchers`, `GET /api/v1/launchers/{name}`, the answers of the launcher
writes): Settings › Models shows an alias row read-only, with no Edit or Delete, and its note opens the channel's
editor, where the alias's own settings are ("Runtime settings").

In the pickers that list launchers one row each (`GET /api/v1/machines/{mid}/launchers`: the iPhone's native picker, the
web's provider rows), an alias's `display_name` is `<runtime> · <channel>` (`Codex · Team Gateway`), the channel's display
name or else its name; a direct API alias shows the channel's. Its `name` stays what selection, presets and defaults use
(`ChannelAliasTitle`).

A save may fold existing launchers into the channel (`replace_launchers`): each must be a launcher of its own whose
runtime speaks one of the channel's protocols (or a direct API the channel serves), at most one per runtime or API.
Its name becomes that runtime's alias name, its Base URL that protocol's endpoint address when it differs from the
channel's, and its key, headers, scope and proxy seed the channel's when the save gives none. So several launchers of
one gateway (say a Claude Code, a Codex, an Antigravity and a direct Messages launcher) fold into one channel of
three protocols in one save, and every name they had keeps working. Each folded launcher's launch tuning (its
`small_model`, `compact_window` and `args`, such as Codex's extra flags) stays on its alias name and goes out on the
alias every computer reads, so an older computer starts the runtime exactly as before; a later save whose name for
the slot carries no tuning (an older client's binding) keeps it. The tuning never decides which runtimes run. A save that leaves no runtime and no direct API
on the channel is refused (`err_channel_runs_nothing`).

### Runtime settings

Audience: people who run Claude Code or another Agent through a gateway they added as a channel (Settings › Models ›
Connections, advanced). Each runtime and direct API a channel runs keeps its own launch settings on its alias name
(`ChannelAliasName`), and its alias carries them to every computer as a launcher's own fields would
(`StoredChannel.Alias`): the default `model` and `effort`, `small_model`, `subagent_model` and `subagent_force`, the
model of each Claude Code tier (`opus_model`, `sonnet_model`, `haiku_model`, `fable_model`), `compact_window`,
`max_context`, `disable_one_million_suffix` and `args`. A channel's view lists them as `runtime_settings`, one entry per
runtime or direct API that runs on it (`{runtime | api, alias, …}`, naming only the fields that are set).

A save may send `runtime_settings` to change them. Each entry names one slot the channel runs, once
(`err_channel_runtime_unknown` for a runtime it does not run), and changes only the fields it names: a field left out
keeps what is stored, and `""`, `0`, `false` or `[]` clears it. A save that sends no `runtime_settings` (every older
client) changes none. A value that changes is checked as a launcher's own is, with the same words: model ids, a
thinking level the runtime takes, windows of 0 or more, at most 32 arguments that each start with `-`, and no launch
arguments, small or subagent model on a direct API. A value sent back as stored is never refused. Settings sends only
the fields the owner changed (`web/src/lib/channel-runtime.ts`). The settings named by a save win over those of a
launcher the same save folds in. Like every channel change they stop nothing that runs: a new session, and each running
one's next start, use them (the alias's `proc_rev` moves on).

An older client may still send `bindings`; a channel stored with them is read the same way: each binding's alias
becomes the alias name of its runtime or API, its Base URL its protocol's endpoint address, a direct API binding marks
its endpoint `api`. The bindings are never written again (`proto.LegacyChannelBinding`,
`docs/protocol/rolling-upgrade-compatibility.md`).

### Channel credentials

A managed channel's key belongs to the channel (`execution_channel_credentials.go`). It is sealed with the manager's
`secret.key` in the channel's `key_sealed`, as the value itself, and its `credential` records where it came from
(`source`: `manual` or `reference`, the provider extension of a reference), a fingerprint (`fp`: an HMAC-SHA256 of
the value under a key derived from `secret.key`, cut to 16 hex digits; it tells keys apart and changes when
`secret.key` is rotated) and when it was entered (`rotated_at`). Settings shows these as `key_source`,
`key_provider`, `key_fp_short` and `key_rotated_at`, never the key or the reference.

- `api_key` takes the key itself. A secret reference there (`op://…`, any scheme a provider could claim, or a value
  already marked as a stored reference) is refused with `err_channel_key_is_reference`: sealed as given, it would
  reach the computers as though it were the key.
- `api_key_reference` takes a reference. It is read **once**, from the provider that claims its scheme, while the owner
  saves (so the provider may ask them); the value goes into `key_sealed` and the reference, sealed, into
  `key_reference_sealed`. Pulls, the manager's own calls and saves that leave the key alone never ask the provider
  again. A key and a reference in one save are refused.
- A save that gives neither keeps the key there and its record. A launcher folded in brings its Hub-held key as it
  is, recorded as `manual`. A channel saved before the record existed says where its key came from by opening it.
- A launcher folded in whose key is a reference brings the value read for it while the owner saves (what the
  provider extension kept for that launcher, else the provider now), recorded as `reference` with the reference kept
  for rotation. When it cannot be read then, the channel keeps the reference as a channel folded in earlier did.
- **Every daily use takes the channel's key as it is**: a computer's `launchers.pull` for any alias, and the
  manager's own calls (main chat and API purposes, the connection test, quota, balance) open `key_sealed` through
  `OpenManagedKey`, with no computer, alias or provider in it; a computer with no secret provider at all gets the
  same key. A channel still holding a reference (above) is answered once **per channel** (the provider's kept value
  for the channel itself, machine-free), never per alias or computer.
- `POST /api/v1/execution/channels/{name}/rotate-key` is the only later use of the source: it reads the reference
  again (the owner asked, so the provider may ask them) and replaces the value, fingerprint and `rotated_at`. The
  revision moves on, and the computers pull again, only when the value is another (`changed`). A failure changes
  nothing and the kept value goes on working: `code: launcher_key_unresolved`, `secret_code`, `kept: true`, `409` for
  `not_found` / `refused`, `503` for a failure that may pass. A key typed in has no source: 400
  `err_rotate_manual`. Each rotation is a rollback point (`action: rotate`).

Both sealed fields are listed in `db.SealedSettings` (for the catalog and the ledger), so the key rotation re-seals
them; the `credential` object holds nothing secret. None of this is a database migration: `execution.channels` is a
JSON setting.

### New Agent start boundary

`POST /api/v1/sessions` accepts top-level `runtime` and `channel` alongside `model` and `effort`. The Hub relays them;
the manager validates and projects the spec before applying Agent defaults. An explicit spec wins over an optional
legacy launcher. The client never needs the alias catalog to submit the selection. The manager supplies the alias
for older nodes and carries the canonical identity in `exec`; the old SDK `runtime` hint does not reach the node.
Unknown explicit channels or runtimes are refused rather than silently using a previous launcher.

`POST /assistant/conversations` and the typed `assistant.start` bus request also accept `runtime` and `channel`.
Persona and Space fresh drafts resolve their explicit route before applying defaults, refuse an unavailable route,
and keep its canonical spec for later turns. An explicit route supersedes a cleared main conversation's carried pick;
launcher-only starts retain their existing compatibility behavior.

### Model discovery

Audience: people configuring a connection in Settings › Models › Connections. The model selector keeps recommended
models and, for a passthrough channel, accepts any model ID. Fixed channels still accept only their configured list.
The saved channel's Refresh models action performs one Hub request; it never runs while sending a conversation turn.
An unlisted UI `default` placeholder inherits the target route's model. Codex terminal arguments and shared-daemon
`thread/start` parameters also discard this placeholder, while preserving a concrete launcher model.

`model_policy.discover` selects a `path` (normally `/v1/models`) and optional endpoint
`protocol`; `refresh: "save"` also fetches on an explicit channel save, while omitted or `"manual"` fetches only on
request. Choose `"hourly"` to fetch on save and have the manager refresh in the background every hour.
The manager checks for stale lists on startup. It skips live extension channels. Only hourly mode retires unedited
discovered rows missing from a successful list. Manual rows, edits and exclusions are preserved. A failed or empty
read in hourly mode leaves the last good list in place. An unchanged background read creates no new revision or rollback
point. The discovery timestamp records the last saved result. A gateway's optional `owned_by` appears as the model
source in the web picker. It describes the listing and does not affect routing or guarantee which server handles a turn.

Other refresh values are rejected. The standard model path retains the endpoint's API prefix without doubling `/v1`; other explicit paths are
origin-relative. The Hub uses that endpoint's address, the channel's decrypted stored key,
headers and proxy; it never resolves a secret-provider reference for discovery. Redirects are refused. A fetch has a
15-second total timeout, 16-page limit, 4 MiB total response limit and a 2,048 unique-model read limit (8 × the
channel's 256-model limit). Requests send `limit=100` and the preceding page's `last_id` as `after_id`; a missing,
repeated or cycling cursor fails the whole refresh.

**Filtering and the model limit.** A gateway often lists one id per serving channel or region (`vendor/model`,
`model-region`), more than anyone picks from. `discover.include` keeps only ids that match one of its patterns and
`discover.exclude` then skips matching ids (at most 32 patterns each, 128 bytes a pattern; `*` is any run of
characters, `?` one character; matched case-insensitively against the whole id, vendor prefix included). A filter
added later also removes the models an earlier refresh brought in that it now skips, unless the owner edited them;
models the owner added by hand are never filtered. When more than 256 models remain, the refresh keeps 256 instead of
failing: models the owner added or edited first, then the ones the upstream lists in its order, and models that only
the previous snapshot had are dropped first. The response's `discovery` and the channel's read-only
`model_policy.last_discovery` (`{listed, filtered, kept, over_limit, limit, filled}`) say what was kept, so Settings can
say how many models were left out and point to the filter.

**Thinking levels for models that declare none.** A listed model without `effort` levels (and not `via: "none"`) takes
the built-in catalog's levels (`models_catalog.go`): its id is looked up as `CatalogModel` does (vendor prefix, date,
`[1m]`, an unlisted newer generation), then with up to three trailing `-segments` removed one at a time, where a
segment that starts with a digit (a version, a size, a date) is never removed, so `vendor/claude-opus-5-5-region`
finds `claude-opus-5-5`. No vendor or channel name is hard-coded; the catalog decides. A model the catalog does not know
takes the channel's `discover.efforts` / `discover.default_effort` (known levels, each once; the default is one of them),
and with none set it stays without levels. The filled values are part of the upstream snapshot, so the levels the owner
ticks or clears by hand afterwards stay theirs on every refresh.

Standard `{data: [{id}]}` lists work without additional metadata. Optional `display_name`, `family`, `protocols`,
`max_input_tokens`, `max_tokens`, `capabilities` and `effort` enrich the existing channel `models` list. Unknown fields
are ignored; missing capabilities and edges remain unknown and use the channel/runtime defaults. Effort metadata
is capped at 16 distinct levels and model-ID-sized suffix templates, so expanding optional metadata cannot bypass
the response-size bound. `bridged` protocols
are experimental bridges. Effort suffixes expand `{id}` and `{level}`. Models remain in `ChannelConfig.models` and
`ChannelSupply.models`; `ModelPolicy` describes how this one list is used, rather than duplicating the list.

A successful complete fetch merges into `models` and records `model_policy.discovered_at`. Existing configured fields
are manual overrides; later edits remain owned by the user even if they once matched discovery. Settings edits the list
itself (tick or remove a model, add an ID, set a model's context window, thinking levels and default level); a save
checks a model it adds or changes as a discovery bounds it (a context window and output limit of 0 or more, at most 16
levels of at most 32 bytes, each once and none empty), and a model sent back as stored passes as it is. A discovered model
the owner removes stays out on later refreshes, and an extension's syncs, while the upstream lists it: the channel's
read-only `removed_models` lists it for Settings to offer back, and a save that lists it again brings it back. One the
upstream stops listing is forgotten. Capability objects,
edges and effort mappings are whole-field overrides because their wire representation has no per-value presence bits.
Unlisted manual models remain available. The previous upstream snapshot and field ownership stay private to the
stored channel and rollback ledger. Failures leave the saved list, timestamp and revision unchanged. Concurrent saves
win over a stale in-flight refresh (409). A successful refresh moves the catalog revision, while the process revision
and credential fingerprint stay unchanged, so no running process restarts.

### Changes never stop a running session

Saving, deleting or rolling back a channel only updates the records and their revision and tells the computers, as a
launcher's save does. No running session is stopped: new sessions, and each running one's next turn, use what was
saved.

### Ledger and rollback

Every change adds a rollback point (at most 10): the catalog as it was and the launchers the change folded in.
`POST /api/v1/execution/channels/rollback` restores one (none given: the newest). Restoring is itself a point, so it
can be undone the same way. Restored channels get a new revision, so a computer drops what it pulled of the version
they replace. The ledger is kept in `execution.channels.ledger` and `execution.channels.ledger_launchers` (sealed
fields re-sealed by the key rotation).

## Runtime declarations

Each runtime declares the protocols it speaks (preferred first), how it takes an effort (`cli_flag`, `env`,
`acp_config`, `model_suffix`, `none`), the efforts it takes, `live_switch` (the dimensions a running session changes
without a restart), `resume_across_channel` (a restart on another channel of a protocol it speaks resumes the same
session id), `start_only` (settings given only at start: base URL, key, headers, proxy), `families` (the model
families it was made for) and whether a managed launcher runs it (only those run on managed channels). The built-in
adapters' declarations are in `BuiltinRuntimeCaps`; the `assistant.execution` setting adds or replaces them by runtime
name (a runtime plugin's, or a correction). The built-in list contains only the managed adapters Persona ships
(`claude`, `codex`, `agy`, `omp`). External runtimes such as `pi` are not statically declared there: launcher
discovery reports the runtimes a computer has (a discovered runtime keeps its name and its native channel), and a
deployment that binds an external runtime to a managed or gateway channel declares its protocols and capabilities
through `assistant.execution.runtimes`.

`live_switch` is what each adapter was measured to do; a declaration that disagrees with a measurement is corrected,
never worked around where it is read. Claude Code (measured with 2.1.325 over stream-json): `control_request`
`set_model` switches the model for the next turn in the same process (it first sends one probe request to the new
model and answers `check_rejected`, keeping the old model, when the probe fails); there is no `set_effort`
(`unsupported_request`), and `apply_flag_settings` with `effortLevel` switches the effort the next request carries.
So Claude Code declares `["model", "effort"]`; an effort a channel takes as a model id suffix switches as the model.

## Computer readiness

What a computer has is what the hub last saw there, without asking the node: the runtimes and channels of its
launcher list, built-in `claude` (`native:claude`) whenever the computer reports `claude_version` (and no managed
launcher took the name `claude`), and the managed channels whose device scope includes it. A computer that has not
synced its launcher list yet is `known: false`, though combinations already established from `claude_version` (such as
`native:claude`) still validate without a `readiness_unknown` notice.

## ValidateCombination

`ExecDecl.Judge(spec, machine)` intersects the runtime's protocols, the channel's supply for the model, its model
policy and the computer's readiness; no launcher is consulted. A model whose family is not one of the runtime's,
over an edge the channel did not declare for that model, runs as `bridged_experimental` (Claude Code on a gateway that
serves Gemini over Messages, say). A verdict (`proto.CombinationVerdict`) has a level:

- `allowed`: a native or stably bridged combination with nothing to say; runs silently.
- `notice`: runs, with a gentle note: `bridged_experimental` (labelled "compatibility bridge (experimental)" and never
  `recommended`), a bridge warning, an effort clamped to one the model takes or ignored by the runtime, a model the
  channel does not list, a computer offline or not synced yet.
- `blocked`: does not run. `reasons` say why in plain words (in the request's language), `alternatives` list up to
  three combinations that run the same model and effort.

Blocking reasons: `runtime_unknown`, `channel_unknown`, `no_common_protocol`, `runtime_unmanaged` (a runtime no
managed launcher runs, on a managed channel), `model_not_offered` (a `fixed` channel), `machine_unknown`,
`runtime_not_ready`, `channel_not_ready`, `channel_out_of_scope`. The verdict also says the protocol, the wire model
and effort the runtime will send and, for the clients that still name launchers, the launcher alias that runs it.
An effort taken as a model id suffix (`effort_wire.via: model_suffix`, or efforts listed as `<model>-<effort>` ids
beside `<model>`) is the wire model's suffix and no effort of the runtime's own (`wire_effort` empty).

`ExecDecl.Resolve` first fills an empty runtime or channel with the best runnable pair of runtimes × channels
(silent before noticed, then by edge tier, then by name); `alternatives` walk the same pairs.

## Execution identity

The spec is what a record runs: a conversation's pick, a model profile's tier and each of its candidates, a
`conversations_switch` target, a logical switch request (`logicalSwitchRequest`) and a logical segment
(`conversation_segments.runtime` / `channel`, beside `model` and `effort`) keep the four dimensions, the model
**canonical**. A launcher is only the alias that runs a (runtime, channel) pair on a computer.

- **Coming in** (`ProjectSpec`): a record that names a runtime or a channel is that spec, its empty dimensions filled
  as the hub would run it, and its launcher is the alias that runs them; given with a launcher too, the dimensions win.
  A combination that can't run is refused with the blocking reason, and a pair no alias runs with
  `err_no_alias`. A record that names only a launcher (an older client, `personad launch`, a record from before) is
  read once, there, as the spec its alias stands for. A launcher no declaration stands for (an external adapter, a
  computer's own) is kept as it is.
- **Going out** (`ExecTurnOf`): a turn on a spec is sent to its computer with `exec` (`proto.ExecTurn {spec,
  wire_model, wire_effort}`) and, beside it, the alias as `launcher`, the upstream's id as `model` (a suffixed effort
  folded in) and the runtime's `effort` (none when folded), which is all an older computer reads. The node runs the
  wire model and keeps the spec (`modelExecution.Exec`); `exec` is not part of the execution fingerprint. The same goes
  for a switch's target segment (`assistant.segment.prepare` / `receipt`) and every input that segment runs.
- At dispatch, a candidate that keeps a runtime and channel runs on the alias that runs them now
  (`ReprojectCandidates`), whatever launcher it was saved with.
- Clients never fall back to the launcher a chat ran before: the Web sends the spec with the catalog's alias for it,
  or none (`pickOfSpec`); a form that starts by launcher takes no spec without an alias.

## Switch levels

Changing what a conversation runs on is classified once, on the hub, by `ClassifySwitch` (`assistant/models/switch_level.go`)
from the dimensions that change; clients only show the result (`switch_level` on `POST /api/v1/execution/validate`
given `from`):

| Level | When | What happens |
|---|---|---|
| `live` (L0) | same computer, runtime and channel, and every dimension that changes is in the runtime's `live_switch` (an effort carried as a model id suffix counts as the model) | the running process takes it for the next turn: no restart, no compaction, no summary, no new segment. Claude Code gets `set_model` (a refused probe falls back to a restart) and `apply_flag_settings {effortLevel}`; Codex takes both with each `turn/start` (`node/assistant_live_switch.go`) |
| `resume` (L1) | same computer and runtime, and another channel of a protocol it speaks with `resume_across_channel`, or a change it does not switch live | the process restarts with `--resume` on the **same** session id: no `ConversationSwitch` segment, no `preparing` stage, no summary, the epoch kept |
| `handoff` (L2) | another computer or runtime, a runtime that can't resume on the new channel, an external adapter, another permission mode, or an execution the declarations can't say | the only path that makes a summary and a new segment (`beginLogicalSwitch`) |

`conversations_switch`, the usage-limit fallback and its return go through the classifier: a `live` or `resume` item
is applied as the conversation's pick (`runConversationSwitchInPlace`) and records its `level`, so the epoch it
leaves is the one it ran on (`EpochAfter`); only a `handoff` begins the next epoch. The fences that guard a switch
compare executions as the declarations read them (`SameExecutionNow`): a session row's wire model (`g-xhigh`) and a
kept canonical target (`g` at `xhigh`) are the same execution.

A forward `conversations_switch` item with `fresh_segment: true` explicitly overrides that unchanged-execution result
to `handoff`: the caller wants a clean new segment, not a model pick. Fresh items refuse non-idle conversations with
`code: "busy"` instead of waiting in the ordinary queue. The intent stays on the durable item, so restoring that batch
also starts a real segment toward the before-image. The default classification of every request without the flag is
unchanged.

A computer keys its processes by what they were started with. The hub sends each managed launcher a `proc_rev`
beside its `rev`: everything `rev` follows except the model list (`storedLauncher.procRev`), so editing a channel's
models restarts nothing, while a rotated key or another address restarts only the processes on it. A node keeps a
process's `ProcFingerprint` apart from the model fingerprint and restarts only when the former changes; an older hub
without `proc_rev` keeps the whole-entry key, as before.

After a handoff (epoch 2 or later, the active segment not the first), every turn of the new segment carries the
segment's choice finished like a pick (`fingerprintSegmentTurn` → `FinishModel`): its preparation, its queued inputs and
each direct send (`logicalSendModel`). A node honors the effort it is sent only with a `model_fingerprint` (`UseEffort`),
so before this a model or effort changed on the segment after the handoff was saved but not run. Because the preparation
carries the same fingerprints, the first input runs in the process the switch prepared.

## Usage source

A launcher's usage pool (`gatewayPool`) is its admission group's `quota_pool` when it has one (the highest-priority
override), else the `quota` of the channel it is an alias of. Candidate headroom then counts only that source's
accounts, and the model under the channel's `quota_pool` name for it when it declares one.

## Last known good

When a turn ends without an error on a launcher, the conversation's execution is kept as its last known good
(`assistant.last_good_specs`, at most 512, the same one rewritten at most hourly): the spec its launcher alias stands
for, the model canonical, and no launcher. A turn on a launcher no declaration stands for keeps nothing, and a record
kept before specs (no runtime or channel) cannot be restored. `POST …/model/restore` makes it the
conversation's pick with every check a pick gets: like any pick, it stops nothing that runs and the next message runs
on it.

## Routes

| Route | Body / answer |
|---|---|
| `GET /api/v1/execution/channels` | `ChannelCatalogView {revision, channels: [ChannelConfig], rollbacks: [ChannelRevision]}`, never a key or headers (`has_key`, `has_headers`) |
| `PUT /api/v1/execution/channels/{name}` | `ChannelConfig` plus optional `revision` (409 when the catalog moved on); `{ok, channel, revision}`. `api_key` is the key itself, `api_key_reference` a reference read once ("Channel credentials"); `runtime_settings` changes only the slots and fields it names ("Runtime settings"). Full role. |
| `DELETE /api/v1/execution/channels/{name}?revision=` | `{ok, revision}`; 404 for an unknown channel. Full role. |
| `POST /api/v1/execution/channels/rollback` | `{revision?}`; `{ok, revision}`; 404 with no such point. Full role. |
| `POST /api/v1/execution/channels/{name}/refresh-models` | `{revision?}`; `{ok, revision, discovery}` (`discovery`: what the refresh kept, "Model discovery"). Full role; 404 if absent, 409 if stale, 400 on discovery failure with the old list kept. More models than the channel's limit is not a failure. |
| `POST /api/v1/execution/channels/{name}/rotate-key` | `{revision?}`; `{ok, channel, revision, changed}`; 400 for a key typed in, 404 for an unknown channel, 409 / 503 `launcher_key_unresolved` when the provider does not answer ("Channel credentials"). Full role. |
| `GET /api/v1/execution/catalog?machine=` | `ExecutionCatalog {runtimes, channels, machines, aliases, verdicts?}`; `aliases` read-only; with `machine`, every runtime × channel pair's verdict there, per listed model and effort (a Claude model listed without levels, or a launcher's own on a channel that lists none, at each level the built-in model catalog knows for it, #19494) |
| `POST /api/v1/execution/validate` | `ExecutionValidateRequest {spec, machine?}` → `CombinationVerdict` |
| `PUT /api/v1/assistant/conversations/{id}/model` | takes `runtime` and `channel` (the launcher optional, the dimensions win); `model_pick` carries the spec and its alias back ("Execution identity") |
| `GET /api/v1/assistant/conversations/{id}/model/last-good` | `{last_good: LastGoodSpec \| null}` |
| `POST /api/v1/assistant/conversations/{id}/model/restore` | `{ok, model_pick, last_good}`; 404 when none is kept. Full role. |

`PUT /api/v1/model-profiles/{id}` takes `runtime` and `channel` on a tier and on each candidate.

## Web

The Web reads these routes as described in `docs/web/web.md` "Four dimensions in the Web (#17524)": the main chat's
panel offers model and effort from the recommended combinations, the route folds out, Settings › Models has the Engines
and Channels cards, and New Agent and presets show each combination's verdict.
