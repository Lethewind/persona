# Persona Core and feature modules

Who this serves: people who change Persona's code, on any platform. Nothing here is visible to someone using Persona:
with every module on (the default) the product is what it was.

Persona is split into **Persona Core**, the parts everything else stands on, and **feature modules**, optional features
that reach the core only through one declared contract. The core never imports a module, so a module can be left out of
a build, switched off without one, or tested on its own. Decisions and stages: #13430 (tracking #13411); the server
half: #13408.

## What Persona Core is

"Persona Core" is a product-layer term. It holds (#13430 section 1):

- the Assistant main chat, with its memory (the knowledge-base files and search, the `kb_*` tools) and composer dictation;
- Agents: handing work to coding Agents, supervision with its follow-up scheduler, and `claudeplugin`;
- To-dos and the task board;
- Computers: machines, Link, the node with Claude Code, Codex and herdr;
- Inputs: the connector and channel framework, and the Inbox shell;
- hub plumbing (transport, auth, push, pairing), the extension host, and the shell mechanics (navigation, the settings
  shell, the design system);
- the north-star metrics, the yardstick of the core flow.

The membership test: if the owner can say "I never use this" and the assistant, Agents, to-dos, computers and connectors
still work, it is a module. The first set (voice, recording, lark, mail, health, briefing, ...) is in #13430 section 2.

No code is renamed for the term. The names that already say "core" mean something else:

| Name | What it is |
| --- | --- |
| `apple/Packages/PersonaCore` | The Apple binding of the shared Rust client library; it keeps its name. The Apple layer for Persona Core is `PersonaHostApp` |
| `native/app-core` | The shared Rust client logic every Persona Core client depends on; module-specific domains never go into it |
| `android/core/*` | Android's infrastructure Gradle modules |
| `server/internal/herdrcore` | An engine library |

## The module contract

One manifest concept, with the same field names on every platform: `schema/module.schema.json`. A module's manifest says
who it is (`id`, `api`, `origin`: `builtin` or `extension`, `default`: `on` or `off`, omitted means `on`, `title`), what
it depends on (`needs`: must be loaded; `wants`: used when loaded), and one list per kind of slot it adds to: `feature`
(a wire feature flag), `hub_routes`, `mcp_tools`, `prompt_sections`, `settings`, `shell_places`, `chat_card_kinds`,
`composer_actions`, `chat_accessories`, `background_jobs`, `schedules`, `db_migrations`, `i18n_namespaces`,
`node_programs`, `channel_kinds`, `frame_handlers` and `push_categories`. A module adds nothing it does not declare, and
a host refuses a contribution the manifest does not name. Where an extension point exists or is filed, the slot uses its
name (#13400 to #13403), so built-in modules and extensions share one registry shape and a module can later become an
extension.

**A disabled or excluded module contributes nothing.** Its routes, tools, feature flags and loops are withdrawn. Its
settings and tables stay. Core can continue to serve retained data through its own routes and finish work the manager
already accepted. The core without modules is a tested product.

What the server enforces today is only the slots it serves (see "Slots" below): a module's settings are hidden but
stay stored, its routine facts are gone (the routine opens with none), and its tables stay, since no module owns one
yet. A module that declares a slot the host does not serve is not loaded.

## Classification

`schema/module-classification.txt` (#13843) is the one list of what is Persona Core and what belongs to a module. It
classifies every unit as `core` or a module id: each Go package directory under `server/` and `sdk/go/`, each Apple
directory `apple/<name>`, `apple/Persona/<name>` and `apple/Packages/<name>`, each Gradle project
`android/settings.gradle.kts` includes, and each directory under `web/src` or `harmony/entry/src/main/ets`. A unit that is a
module's future home gets the module id even while it still lives in a core path (`server/internal/lark` is `lark`), so
the list shows how far each module is from its own directory.

One line per unit, `<kind> <unit> <core|module id>`, with `module <id>` lines declaring the ids (#13430 section 2 plus
the modules already built). The most specific line wins. `<dir>/... <id>` gives a whole subtree to a module, and the
module roots (`server/internal/modules/*/...`, `web/src/modules/*/...`, `:module:*`) give each directory below them the
module its name says. Core is never inherited: each core unit has its own line, so nothing becomes core without
someone writing it down. A line may also name a directory deeper than the units (`apple/Persona/Views/Mail mail`).

`scripts/test/test_module_classification.py` (run by `scripts/ci/scripts.sh`) fails on a unit no line classifies and on
a line that matches nothing. To add a package, directory or Gradle project, add its line; to move one into a module
root, delete its old line (the root's line classifies the new place); `--print` lists every unit with its class. The
Apple module ratchet (`scripts/test/test_apple_module_refs.py`) takes the directories of the modules it guards from the
file; the server, web and Android guards still key on their module roots.

## Server

| Piece | Where | What it is |
| --- | --- | --- |
| Module API | `server/internal/modapi` | Pure types: `Info` (the manifest), `Module` (`Info()` + `Register(Host)`), `Host` (everything a module may use of the core) and the contribution types. A contract package (`server/internal/archguard/testdata/contracts.txt`) |
| Modules | `server/internal/modules/<id>` | One package per module, with its `module.json` (embedded: `Info()` reads it). No nested Go modules |
| Composition root | `server/internal/modules/all` | The one list of built-in modules, one file per module with its build constraint. `internal/manager`, `internal/managercli` and the binaries `cmd/personad` and `cmd/persona-manager` link it |
| Provider seams | `server/internal/builtinext` | What the core needs of a module that runs as a built-in extension program, declared by the core and provided by the composition root (see "Provider seams") |
| Host | `server/internal/assistant/kernel` | Loads the modules compiled in and switched on, serves `modapi.Host` to each, and answers the core's questions about what they added |

The core reads the manager's module runtime snapshot (`server/internal/assistant/modruntime`), which contains the
kernel's index of active contributions. A module may later keep its own prompts in its own tree, under the same rules as `server/internal/prompts/`
(#13430, decision 5); none does yet.

### Loading

The manager first loads modules in `assistant.New`. Core route bindings reserve the core namespace. A module's
successful registration and its ports live for the manager's lifetime. When a hot choice changes, the manager
builds a single `http.ServeMux` from the recorded Core bindings and the admitted module handlers. It publishes the
router, relay patterns and contribution index in one snapshot. Background jobs start under `Service.Run`.
The kernel leaves out a module that is switched off, is written for another `api`, is not `builtin`,
has a `default` other than omitted/`on`/`off`, declares a slot the host does not serve yet, has a feature
that is not exactly `module.<its own id>`, has a route or tool that conflicts with the core or an already accepted
module, needs a module that does not load (wherever it stands in the list; a cycle of needs loads none of them), or whose
`Register` fails. A module registers after the modules it needs and after those it wants that load; otherwise list order
holds. `wants` never keeps a module from loading. An id listed again is ignored after its first entry. A module left out
adds nothing, including what it added before failing; why is kept (`Kernel.Skipped`) and logged.

### Slots

`modapi.Info` declares every slot of the contract so manifests can be written against the whole of it. The server
serves only what the pilot needs so far; a module that fills any other slot is not loaded, so nothing it expects goes
missing quietly.

| Slot | Served | How |
| --- | --- | --- |
| `settings` | Yes | `Host.AddSetting(modapi.Setting)`: the module says what a value means (`Value`, `Check`, `Describe`); the core keeps it stored, lists it in `persona_settings` and asks the owner to approve a change |
| `feature` | Yes | The manifest value is `module.<id>`. While the module is loaded it joins the manager hello's `features`; the hub forwards it while that default manager is connected. Every built-in module declares it, and the manager announces the client-only modules' flags itself (below) |
| `hub_routes` | Yes | `Host.AddHubRoute(pattern, handler)`: the assistant serves the declared `METHOD /api/v1/…` route only while the module is loaded |
| `mcp_tools` | Yes | `Host.AddMCPTool(modapi.MCPTool)`: the assistant lists and dispatches the declared tool only while the module is loaded ("Assistant tools" below). The history import retains its existing host commands through `knowledgeuihost.Tools` |
| `background_jobs` | Yes | `Host.AddBackgroundJob(name, run)`: all jobs of one module share a child context of `Service.Run`. When a module is unloaded, the manager withdraws its contributions, cancels the jobs, and waits for them to exit before it can start that owner again |
| `schedules`: `facts` | No | The daily briefing is a standard extension. The existing scheduler supplies occurrences, not a module registration. |
| `schedules` (others), `prompt_sections`, `db_migrations`, `i18n_namespaces`, `node_programs`, `channel_kinds`, `frame_handlers`, `push_categories`, `shell_places`, `chat_card_kinds`, `composer_actions`, `chat_accessories` | Not yet | Declared but not served: each gets a `Host` method when its first module moves (#13408 remaining work, #13400 to #13403) |

Extensions get the same-purpose capabilities as extension points rather than module slots: an extension declares `schedules` jobs (armed and paused with the extension by the extension manager, #13402) and `notification_categories` alert kinds (#13402), while the `schedules` and `push_categories` module slots in the table stay unserved for built-in modules.

Route validation uses the real `http.ServeMux` conflict rules, including equivalent wildcard patterns, against the core
and previously accepted modules. The reserved tool names include conditional core tools and compatibility aliases. A
conflict rejects the module's complete contribution before the live mux changes; core tool dispatch remains authoritative.

**Assistant tools.** A module's tool is a `modapi.MCPTool` (`server/internal/modapi/tool.go`): the name its manifest
lists in `mcp_tools`, the description and input schema the model is shown, and a handler. Build it with `modapi.Tool`
and an argument struct, so the contract decodes the model's arguments once and strictly before the handler runs:

```go
type remindArgs struct {
	Text string `json:"text"`
}

err := h.AddMCPTool(modapi.Tool("module_remind", "Remind the owner of something.", modapi.ToolSchema(remindSchema),
	func(ctx context.Context, call modapi.ToolCall, a remindArgs) (modapi.ToolResult, error) {
		return modapi.ToolText("Reminder saved for " + call.Machine.String() + "."), nil
	}))
```

- `ToolCall` says who called: `Machine` (`wireids.MachineID`) and `Session` (`wireids.SessionID`, the calling Agent
  session on that machine: an assistant conversation's session or another Agent's that was offered the tool; empty
  when the core calls the tool with no session behind it), and `Args`, the model's arguments as sent.
- An argument the struct does not declare, a value of the wrong type or anything after the object fails the call with
  `invalid arguments: …` before the handler runs; a call with no arguments decodes an empty object. Keep the struct's
  `json` tags and the schema's properties the same. Never decode into a map.
- `ToolResult.Text` reaches the model as it is; a failure is the handler's error, whose text the model sees as the
  tool's error. `TestModuleToolWireIsPinned` (`server/internal/assistant/modules_tool_wire_test.go`) pins the
  definition, the output and the error as the model receives them.
- Raw JSON crosses this slot in two named types only: `ToolSchema` (the JSON Schema text shown to the model, which the
  core never reads) and `ToolArgs` (the model's arguments on their way to the tool's decoder). A tool that must read
  its arguments itself fills `MCPTool.Run` and reads `call.Args`.
- `AddMCPTool` refuses a tool the manifest does not name, a tool without a handler and a tool added twice.

A manager that publishes module flags also announces the reserved `modules` marker, including when every module is off
or built out. Clients treat a module with a `feature` as off only when the hello has `modules` and lacks that feature;
no hello, or no `modules` marker from an older hub, leaves it on. This keeps the default behavior on older hubs. The
marker and the module flags disappear from the hub hello when their default manager disconnects. Extension reports cannot
publish `modules` or anything in the `module.` namespace.

Because a missing flag means off, every flag a client gates on has to be announced by a publishing manager:

- **Every built-in module declares `feature`** (`module.<id>`), also one that registers nothing with the kernel
  (`voice`, `volc`, `mail`): `TestEveryBuiltinModuleAnnouncesItsFlag` in `server/internal/modules/all`. Built out or
  switched off, its flag is gone and the clients hide their half.
- **Client-only modules** (`modapi.ClientModules`: `glasses`, `knowledge-ui`)
  have no server half, so the manager announces their flags itself. The `modules` settings row switches one off the
  same way (`{"disabled": ["health"]}`), which is how the owner turns a client module off from the hub without a new
  build. An id leaves the list in the PR that gives the module a server half (`TestNoBuiltinModuleIsListedAsClientOnly`),
  and joins it when its server half moves to a module of another id: `knowledge-ui`, the knowledge pages Android
  gates, whose history import became `knowledge-history` (#16266; "Knowledge history import" below). Persona Core alone
  does not announce the few in `modapi.FullEditionClientModules` (`knowledge-ui`), as it never did before the split.
  A client that starts gating a new module adds its id here in the same PR, or the module disappears on current hubs.
  `scripts/test/test_module_flags.py` (run by `scripts/ci/scripts.sh`) reads the ids the web, Android and Apple modules
  gate and fails on one no hub announces.

### The switch

- **At build time**: the build tag `persona_without_<id>` leaves one module out (a `-` in the id is `_` in the tag, which
  Go's build constraints need: `persona_without_screen_share`), `persona_core_only` leaves every module
  out. `go build -tags persona_core_only ./...` must pass. `scripts/ci/server.sh build` builds both and runs, with each
  tag, the module and kernel tests and a `-run` subset of `internal/assistant` (Brief, Module, Setting, Routine, Facts,
  ScheduledConfiguration, NorthStar, Accept, Later, Golden): the assistant's tests of the briefing itself skip
  (`needsBriefingModule`), and `TestBuildWithoutBriefingLoadsNone` checks the core without it. Every server package
  passes with `persona_core_only` too: the `core-node`, `core-managers` and `core-other` lanes run the whole suite
  with it ("How to build and run the core alone" below).
- **At run time**: the settings row `modules` (the `settings` table, as every other setting; no state file) holds
  `{"disabled": ["<id>", …], "enabled": ["<id>", …]}`. `persona_settings` lists and reads this row as the `modules` key. A set rejects unknown
  or duplicate ids (known are the compiled-in modules, the client-only ones of `modapi.ClientModules`, the opt-in ones
  of `modapi.OptInModules` and the ones installed extensions may supply, `modapi.ExtensionModules`, on any build) before
  showing the existing owner approval card; `null` or empty lists restore the default. Every module is on until
  `disabled` names it, except an **opt-in** module (whose manifest declares `"default": "off"`, kept in sync with
  `modapi.OptInModules`: `execution-pools` so core-only builds know the opt-in ids too — checked by
  `TestManifestDefaultMatchesOptInModules` in `server/internal/modules/all` and `scripts/test/test_module_schema.py`),
  which is off until `enabled` names it; `enabled` takes only opt-in ids (from `modapi.OptInModules` or any module
  handed to the kernel with `"default": "off"`), and an id in both lists is refused. A hub that saved execution pools
  before the module became opt-in (#18707) gets `execution-pools` written into `enabled` at its next start, unless
  `disabled` names it. The manager reads the row once where it starts (`server/internal/assistant/main.go`,
  `ReadModuleSwitch`) and hands it to `assistant.New` as `Options.ModulesOff`. The kernel and provider seams start with
  the same choices. For built-ins that declare `"hot_reload": true`, the settings coordinator applies subsequent
  choices in commit order after the database releases the row lock. It refreshes MCP discovery and the manager's
  advertised capabilities after publication. Second opinion, briefing, web publishing, personal to-dos,
  Task Workspace, and GitHub accept live changes. Second opinion retains its per-manager quota, briefing finishes
  admitted runs with the same runner, and publishing confirms work through the same port. Core owns the single to-do
  reminder job. Task Workspace cancels and joins its jobs on disable. Cold choices apply at the next manager start.
  Cache Monitor is now a standard built-in extension. The manager imports the old opt-in once and retires the old
  producer in the same transaction. The legacy switch reads and changes the installation, not the kernel. A missing
  computer selection grants no access. See [Local model usage](../extensions/extensions.md#local-model-usage).
  A built-in module switched off withdraws its contributions. Core still serves retained data and settles admitted work.
  A client-only module loses its hub flag, so the clients hide it. An id in
  `modapi.ImpliedOff` switches off the modules it names with it (`disabled: ["knowledge-ui"]` is the history import
  too, `knowledge-history`), evaluated when the row is read (`ModuleSwitch.Off`/`ModuleSwitch.off`, shared by the
  startup read and the modules HTTP view) and again in `assistant.New`; the stored row keeps what the owner wrote, so
  an older manager reads it as before.
- With `tasks_kernel` on by default, the first manager start evaluates saved usage for `personal-todos` and `task-workspace`.
  The personal module inherits saved checklist items, Reminders imports and personal schedules. The workspace inherits
  directions, task hierarchy and saved attention preferences. Repository bindings and single-task workspace naming are
  Core capabilities. An explicit choice in either module list takes precedence. The manager records the completed
  evaluation in `modules.tasks_kernel_seeded`. On an empty database both modules stay off and only the marker is written.
  When modules are inherited, the manager saves the switch and the marker in one transaction. A read failure keeps the
  affected modules available for that start and leaves the evaluation pending for the next start.
- `GET /api/v1/assistant/modules` lets an owner read the saved `enabled` and `disabled` lists, the known opt-in
  IDs in `opt_in`, the loaded built-in IDs in `loaded`, and the compiled hot-reloadable IDs in `hot_reload` when
  present. The selected Assistant Manager computes
  `restart_required` by comparing the saved switch with its loaded cold built-ins and the startup choices for
  client-only and extension-supplied modules.
  `PUT /api/v1/assistant/modules` takes `{"module":"<id>","state":"enabled"}` and returns the
  same view. `state` accepts `enabled` or `disabled`. The request sets one override atomically and preserves the other
  switches. When the manager cannot verify an installation, the HTTP view and the settings tool include
  an optional `unavailable` map from module ID to capability reason code. The ID is absent from the switch,
  opt-in, loaded and hot-reload lists. Its saved choice stays untouched. Other switches still work. A full
  replacement requires every installation on the approval card to be readable through commit.
  Name the target explicitly with `X-Persona-Manager` for a write. Reads can also use the roster default.
- On the web, **Settings › Integrations** shows each assistant's built-in capabilities and their settings. The catalog
  chooses the real resource for a built-in module that shares its address with a service, extension or connector.
  Its detail shows whether a saved change applies live or needs an assistant restart. Older Managers with the switch
  endpoint provide their module list there through `GET /api/v1/assistant/modules`.
- **One predicate for the seams** (#14405): `server/internal/moduleswitch`. A module that reaches the core through a
  provider seam (a port its file in a composition root fills in `init`, "Provider seams" below) is switched off by that
  port: the port is a `moduleswitch.Port`, which keeps the provider under the module's id and hands it out (`Get`)
  only to a caller whose `moduleswitch.Set` has the module on (`Set.On`). Each extension host reads its manager's
  effective set, initialized through `extmgr.Options.Modules` and replaced when the runtime publishes hot choices.
  One process can run several managers (`internal/manager`). A node
  has no settings row; it reads the switch from the hub's features it gets in `node.configure` (`hub_features`), by
  the clients' rule (`moduleswitch.FromFeatures`: with the `modules` marker, a module whose `module.<id>` flag is
  missing is off), and keeps it for the process (a node serves one hub). Before its first `node.configure`, or from a
  hub without the marker, every module is on.
- **Tested for every module**: `TestEverySeamFollowsTheSwitch` in `server/internal/modules/all` and in
  `server/internal/modules/all/node` runs `server/internal/moduleswitch/switchtest` over the root: every seam each
  module of the build recorded must hand out its provider with the module on and nothing with it switched off, and every
  call the root's `init` makes must be such a seam. The only calls allowed otherwise are the root's own
  (`kernel.Provide`; `builtinext.RegisterBuiltinProgramModule`, the program → module ownership every build registers
  so a trimmed one still gates the program off) and the binary-only ones below; an entry no longer called fails.
- **Checked on a running hub**: `python3 scripts/ci/core-only-smoke.py --switched-off <ids>` builds by default, starts
  a hub on a disposable Postgres, checks every module but the opt-in ones is on, writes the row (enabling the opt-in
  modules the ids leave out), restarts and checks the ids are gone (the manager's loaded modules, their flags,
  programs' extensions, connectors, routes) while every other module stays, then writes a row that switches nothing
  off, restarts and checks they return.

What switched off means, by seam (each port follows `Set.On`; a build without the module provides nothing at all):

| Seam | Module | While switched off |
| --- | --- | --- |
| Kernel slots (`settings`, `feature`, `hub_routes`, `mcp_tools`, `background_jobs`, schedule facts) | every module | Not loaded: no setting, route, tool or job, and its `module.<id>` flag is gone from the hello |
| `server/internal/builtinext` (`RegisterStandard`, `ProvideVoice`) | `volc`, `voice` | The built-in extension is not registered or started; no meeting transcribes with it |
| `server/internal/builtinext` (`AddProgram`) | `volc`, `voice` | The extension host starts no `personad volc` / `personad voice`, a `hub.json` entry's included (`ProgramOff`: it fails as the unknown subcommand would). The subcommand stays in the binary |
| `server/internal/builtinext` (`RegisterBuiltinProgramModulePresent`) | `computer-use` | The extension manager withdraws the programs the module owns (`ego`, `cua`): their tools and surfaces go, as in a build without the module, where the tag-free ownership finds no provider present |
| `server/internal/botport` | `lark` | No bot client is made: the bot cannot be bound, registered or started |
| `server/internal/botport` (`MeetingService.MeetingProvider`, the core's `meetingwire.Provider` seam) | `lark` | No meeting provider: the meetings routes (`/api/v1/meetings/`) answer `meetings_off`, `meetings_join` is gone from the hello, and the kept bookings stay untouched until the module returns |
| `server/internal/cliport` | `lark` | `lark.cli` is not read (logged at start), the extension host's lark-cli integration is off and the knowledge base's Lark import (`kb.lark_minutes`) logs that and skips its runs |
| `server/internal/larkhost` | `lark` | The outbound channel port is `larkhost.None`, as without the module; the core's pushes to the chat return `nil` without a log or a retry, and `notify_user`'s copy report records the Feishu copy as `skipped` (told nowhere in its answer) |
| `server/internal/knowledgeuihost` | `knowledge-history` | No layer: no `kb_history_*` tool or import, the selection page's chat list answers as a source without history; the core-owned `kb.import_checkpoint` still reads host-held consent state, while `kb.sent_markers` is refused without the importer seam; days keep their sent marks (the core's) |
| `server/internal/healthhost` | `health` | No layer: the intake and items routes answer 404, no `health_intake` tool, no `health_intake` or `health_items` capability, no water reminders |
| `server/internal/recordinghost` | `recording` | No layer: the recording routes answer 404, no audio socket, room tools, final passes or meeting capabilities |
| `server/internal/captureshost` | `captures` | No layer: `POST /api/v1/assistant/captures` is unbound and answers 405 and the sort/file loop does not start; the Core read plane (`GET /api/v1/assistant/captures`, `BriefLines`, sensitivity redaction) keeps serving existing rows |
| `server/internal/execpoolhost` | `execution-pools` | Off by default (opt-in). No layer: the pool and topology routes answer 404, the pool bus methods and a task's `pool` are refused, no pool caps admission and the hello leaves out `execution_pools` and `execution_pool_reserve`; the saved pools stay stored |
| `server/internal/node/engineport` | `engines-extra` | `node.info` reports Tern and Rex with `available: false` without invoking external binaries; selecting Tern/Rex returns an error; codex takeover falls back cleanly; core engines keep working |
| `server/internal/node/imessageport` | `imessage` | The node's built-in Messages reader follows `module.imessage` (the approved package decides the flag once it takes the id): with the module off the node answers as a computer without Messages, the manager sends it no `connector.*` call and drops `imessage` from the node's built-in programs. On a node announcing `builtin_handoffs: ["imessage"]` a running official package reader answers `plugin.node.call {id: imessage}` instead of the built-in |
| `server/internal/node/iphoneport` | `phone-extra` | The node lists no `iphone` program and has none of its methods; the manager drops `iphone` from the node's built-in programs, so it offers and calls no phone control |
| `server/internal/node/screenport` | `screen-share` | The node offers no screen session: a live screen is the plain relayed stream; the clients hide screen sharing (flag gone) |
| `server/internal/nodecmd/commandport` (`AddCommand`) | `office`, `phone-extra` | **Binary-only**. The local commands stay until a build omits the module. The built-in `persona-office` script requires the Office command. The official skill supplies its own program on either build. |

A node learns the switch at its next `node.configure` (on every connection): its first `node.info` is answered before
that, which is why the manager filters the node's built-in programs itself. Client-only modules (`modapi.ClientModules`)
have no seam; their flag goes and the clients hide them.

### A module that is off keeps what the user has

Switching a module off, at run time or by leaving it out of the build, **must not hide or change data the user already
has** (the owner's rule for every module move, #13430). "Absent" above is about the module's routes, tools, jobs and
entries, never about what it wrote earlier:

- **Reading existing data is Core.** Listing, opening and searching what is on disk or in the database keeps working
  with the module off, and the search index keeps indexing those files. The read path never goes through a module's
  provider.
- **The write side is the module's.** Creating, uploading, transcribing, summarising, the background rounds and the
  entry points go with the module: with it off they do nothing, and no stored file is touched.
- **Off never deletes and never rewrites.** Deleting stays the user's explicit action, and the retention the user
  configured stays the user's setting: neither is a side effect of the switch. State that was in flight when the
  module went is shown as stored and marked in the response only (below), so the module takes it up from the same
  stored fields when it is back.
- **A reviewer checks the off case for "old data still there, unchanged"**, not only "entry gone":
  `scripts/ci/core-only-smoke.py` and `scripts/ci/module-e2e.py` start their hubs on a knowledge base that already
  holds recordings and check exactly that ("Recording" below).

Recordings are the first application ("Recording" below, `docs/plans/plan-kb-recording-port.md`).

### How to build and run the core alone

Persona Core is a product on its own: a hub built without any module starts, serves and passes the core's tests.

- **Build**: `cd server && go build -tags persona_core_only -o ../bin/ ./cmd/personad ./cmd/persona-hub ./cmd/persona-manager`.
  One module left out: `-tags persona_without_<id>`.
- **Run**: the core-only `persona-hub run` (or `personad hub run`) with a `hub.json` as for any hub (docs/operations/config.md);
  keep `persona-manager` beside `persona-hub` and the hub starts it. The manager's log says `modules: loaded none`
  (a default build: `modules: loaded task-workspace, voice, volc`, …).
- **Install**: a release has the core alone as install packages beside the full ones (the core edition:
  `core-latest.json`, `core-personad-<os>-<arch>.gz`, …), `install.sh --core` installs them, and an install keeps its
  edition through every update. [core-install.md](../operations/core-install.md) is the document;
  `python3 scripts/ci/core-install.py` follows it in a clean container, from the packages alone.
- **Smoke test**: `python3 scripts/ci/core-only-smoke.py` builds the three programs with `persona_core_only`, starts a
  disposable `postgres:18-alpine` container on a private port, writes a `hub.json` in a temporary home and runs
  `persona-hub run` with a clean environment (no `PERSONA_HOME` of the machine's own hub). It checks health, an
  authenticated request, the manager's `modules: loaded none`, that every module's program (`builtinext.AddProgram` in
  `internal/modules/all`) is an unknown subcommand of `personad` and `persona-manager`, that its extension is not in
  `/api/v1/extensions` and `/api/v1/extensions/<id>/-/assistant-data` answers 404, and a clean SIGTERM shutdown, then
  prints one PASS / FAIL / TIMEOUT line. `--full` runs the same on a default build and expects the opposite. `DOCKER`
  names another Docker client.
- **End-to-end gate**: `python3 scripts/ci/module-e2e.py --modules <ids>` switches the modules off and on at run time
  (the `modules` row) on a test hub started the same way, with a default build and the real web app in headless
  Chrome: flags, the manager's list, the module's routes, extensions and connectors, its web entry and chunks, and the
  core's pages in every phase, plus the mock hub as an older hub. Off, a module's entry points are gone, and data the
  user already has is asserted the other way: a stored recording is still listed and opens read-only in the web app,
  with none of the module's controls and none of its chunks. A module move merges only after it passes on its
  branch (docs/operations/testing.md "Module e2e gate", #14417).
- **Tests**: `GOFLAGS="-trimpath -tags=persona_core_only" python3 scripts/ci/server-shards.py <node|managers|other>
  --database-file <file with database_url>` runs a shard's every package without modules; a test of a module's own
  behaviour skips without it (`needsBriefingModule`, `needsVoiceModule`, `needsVolcModule`). Locally the `other` shard
  needs Bun 1.4.2 on `PATH`, as in CI.
- **CI** (`scripts/ci/server.sh`): the `core-other` lane runs 'Core-only install from packages'; the `build` lane runs 'Core-only hub smoke' and 'Builds without each module' (each
  `server/internal/modules/<id>/module.json`: `go build -tags persona_without_<id> ./...` and the module list tests, so
  a module that moves is covered with no edit; then the guard tests once, untagged, since no tag changes what they
  check, #30089); the `core-node`, `core-managers` and `core-other` lanes (and
  `all`) run 'Server <shard> tests with Postgres, core only'. Measured on the hub machine (64 cores, shared): node
  about 5.5 minutes, managers about 6, other about 3.5.
  The per-module steps ('Builds without the … module(s)', 'Core-only and module-less builds') run in the `node`,
  `managers`, `core-node` and `core-other` lanes, one or two each, not in `build`: together they outgrow a hosted job's
  20 minutes. Each runs only its own `persona_without_<id>` tests (#14412): the module's `go build ./...` and the module
  list tests are 'Builds without each module' (with the guard tests once), and every package's tests with `persona_core_only` are the
  core lanes' (the node step keeps the one `persona_core_only` build, Windows' node included). Where a module section
  below names `persona_core_only` among a step's tags, the core lanes run those tests.
- **Size**: `python3 scripts/diag/core_size.py [--no-build] [--json] <ref> …` prints the core's non-test Go lines (every
  `*.go` under `server/` that is not `_test.go`, `server/internal/modules/` left out), each module's lines, and the
  stripped sizes of `personad`, `persona-hub` and `persona-manager` built by default and with `persona_core_only`
  (`go build -trimpath -ldflags '-s -w'`, the same for both). Read from `git archive`, so no checkout changes.

| Ref | Core non-test lines | Module lines | personad default / core-only | persona-hub | persona-manager default / core-only |
| --- | --- | --- | --- | --- | --- |
| `9fa299334` (before modules moved) | 842,284 | briefing 173 | 118,911,239 / 118,898,951 B | 40,755,463 B | 100,917,511 / 100,909,319 B |
| `2da914f99` (voice and volc moved) | 825,432 | briefing 173, voice 15,132, volc 3,259 | 119,030,023 / 117,809,415 B | 40,792,327 B | 101,007,623 / 99,791,111 B |

`persona-hub` has no module in it, so both of its builds are the same size.

### Provider seams

For a legacy module moving to the public extension protocol, call `builtinext.RegisterStandard` once from its
build-tagged file in `server/internal/modules/all`. Keep the program itself on the Go standard library and `sdk/go`
only. Pass a `builtinext.StandardExtension` literal with `Subcommand`, `Summary` and `Run` for the program entry
point. Set `Manifest` to the `manifest.json` bytes (including configuration schema and UI contributions) and
optionally set `Locales` to embedded translation files keyed by language tag. The host replaces only the process
launch command with `personad <subcommand>`; the package command takes no extra arguments. No per-extension host
code is needed. New features go directly to the marketplace.

Set `Module` to the switch ID, or omit it for an unconditional build. A switched-off module leaves even a
marketplace successor dormant at startup. `EnabledByDefault` defaults to false and applies only before the owner
has made a choice. Official handoff is allowed unless `DisableBuiltinHandoff` is true. A verified official package with the same
ID can take over the installation and roll back without changing its settings, storage key or installation time.

The extension host launches `personad volc` and `personad voice` as separate programs. The composition root in
`server/internal/modules/all` registers each under its build constraint. `volc` uses `builtinext.RegisterStandard`:
the same manifest, translations and program run as a built-in and as an independent package. The module declaration
keeps the default-on feature and its Settings target, not a second copy of the provider. The extension itself starts off.
`voice` still supplies its program and settings adapter through `builtinext.AddProgram` and `builtinext.ProvideVoice`.

With a module left out, its subcommand is unknown and the host registers no such built-in
(`TestNoVolcWithoutItsModule`, `TestNoVoiceWithoutItsModule`). `scripts/ci/server.sh build` checks the reduced builds.

Mail users keep the same accounts, Inbox choices, subscriptions and approval cards across upgrades (#31852).
The tagged composition root in `server/internal/modules/all/mail.go` registers the original Settings target and
`module.mail` feature alongside the standard program from `server/extensions/mail/program`. The built-in runs as
`personad mail`. The verified official package runs the same program over stdio. Only the active installation
opens IMAP connections. The Manager drains it before starting its replacement.

The Manager forwards authenticated `/api/v1/mail/` requests through `server/internal/extmgr/mailhost`.
It owns the account table and master key, the archive checkpoint, owner confirmations and delivery receipts.
Without an active installation, Mail routes return 404 and the Manager offers neither `mail_*` tools nor the
`mail.accounts` setting. The `persona_without_mail` and `persona_core_only` command graphs exclude the program.
See [Mail](../extensions/mail.md) for handoff and credential storage.

People who already use GitHub keep the same account, subscriptions, Inbox threads and archived conversations
when they update the connector (#31852). The build-tagged composition root in `server/internal/modules/all/github.go`
registers the standard program from `server/extensions/github`. The built-in runs as `personad github`.
The standalone executable in `server/extensions/github/cmd/github` serves the same program over stdio.
The Manager checks computer logins for the owner page without forwarding unselected credentials to the
program. The existing auth route forwards the selected source and the Inbox adapter accepts older mute options.

The manager admits a replacement only from the signed official market. It checks the connector contract and
existing grants before handing over the installation. Both versions use the same connector ID, sealed login,
account epoch and Inbox checkpoints. The knowledge base keeps its cursor under that ID. The manager still owns
the selected computer, approval decisions and sent ledger. It reads PR checks through `github_ci_snapshot_v1`.
The module switch, upgrade and rollback all drain the previous worker before another can start. The manager
restores the selected source and saved preferences before the first poll. A disabled or retained installation
stays stopped until the owner enables it.

A build with `persona_without_github` or `persona_core_only` omits the GitHub program from its command
dependency graph. Without a provider it exposes no GitHub connector or tools, and the existing auth route
returns 404 (`TestManagerWithoutGitHub`). The host keeps the shared types in `server/internal/githubwire` for
settings, computer login diagnostics and PR check snapshots.

The extension has its own Go module. Run `GOWORK=off GOPROXY=off go test -race -count=1 ./...` from its directory.
`TestStandardExtensionsArePortable` checks standalone modules that the server's `./...` pattern skips.

For people reading Messages on one selected Mac, the built-in and the verified official package use
the same read-only Manager program and Darwin reader in `server/extensions/imessage`. The tagged composition
roots register the standard program and its local handler. The Manager uses the connector protocol and
`server/internal/imessagewire` for owner pages. It never imports the reader. The host preserves the
`module.imessage` flag, the settings target and the original consent for the built-in. Only the package
requires installation of a leased program and approval of its added permissions.

The host checks provenance and the exact reader contract before a package can take the reserved slot.
It resolves the selected Mac and migrates the old `imessage.machine` setting once. On a change of Mac or
provider it revokes the old generation, joins outstanding reads and withdraws the lease before the next
reader starts. A stopped connector stays in the registry until its replacement is ready for an atomic
swap. The archive fence rejects retired replies and keeps each Mac's cursor separate. Turning off sharing
or hiding the Inbox source stops content reads without changing the owner's saved connector switch or
taking away their Messages view. See `docs/extensions/extensions.md` ("Programs running on computers").

Older Managers can call either `connector.*` or `plugin.node.call`. The node routes both to the live lease
when present. Otherwise `server/internal/node/imessageport` forwards to `imessage.ServeLocal` and preserves
the RPC error codes. With `persona_without_imessage` or `persona_core_only`, neither command graph links
the extension. The node can accept an official handoff but advertises no built-in Messages reader.
Without an active installation the Manager exposes no connector and returns 404 on `/api/v1/imessage`.

The `lark` module (#13404) runs in the manager process under the extension host. The core declares what it needs of the Feishu / Lark bot's client in `server/internal/botport` (the client's REST calls,
the long connection, the device-code registration, as interfaces over the pure types of `server/internal/botcard`, a
leaf library the core's cards are built with), and `server/internal/modules/all/lark.go` provides it from
`server/internal/modules/lark/feishubot`. The lark-cli adapter and its connector (`server/internal/modules/lark/larkcli`,
`server/internal/modules/lark/connector/larkcli`) are reached the same way through `server/internal/cliport`, with their
values in the contract `server/internal/cliwire`; the connector builds on the connector SPI (`connectorwire`). Without the
module `botport.Available()` and `cliport.Available()` are false: the bot cannot be bound, registered or started (the
setting answers that it is not part of this build), `lark.cli` is not read (a warning at start), the knowledge base's
Lark import (`server/internal/assistant/kblark`, through the same runner) skips its runs, and the extension host's and
the import's tests of them skip (`needsLarkModule`, `needsLarkCLI`). `scripts/ci/server.sh build` builds and tests with `persona_core_only` and with
`persona_without_lark`. The assistant's own Feishu layer reaches the module through `server/internal/larkhost` ("Lark" below).

### The node's modules

Some modules run only on the computers: their code is part of the node (`persona-node`, and `personad` or
`persona-manager` running a node or its device commands). The manager's list (`internal/modules/all`) cannot hold
that code, since `persona-node` must not link the manager's modules (its `TestPersonaNodeDoesNotLinkTheHubOrTheManager`
refuses `internal/modules/all`), so it goes into the node's composition root, `server/internal/modules/all/node`, which
`server/internal/nodecmd` links (see the iMessage connector above). Each module adds a file there under its build
constraint (`!persona_without_<id> && !persona_core_only`) that fills the node's ports, each declaring what the node
needs in its own terms:

- a device command: `server/internal/nodecmd/commandport` (`AddCommand`, `LookupCommand`). `nodecmd` runs a command
  it does not know itself if a module provides it, and its usage lists the provided commands (`CommandUsage`).
- a live screen's sessions (#6398): `server/internal/node/screenport` (`Provide`, `New`, the `Links` and `Session`
  interfaces). Without them the node offers no session, and a live screen is the plain relayed stream the phone gets
  when it asks for none.
- the built-in program `iphone` (phone control): `server/internal/node/iphoneport` (`Provide`, `Get`, the `Bridge`
  interface of its methods over `proto` types). Without it `node.info` lists no `iphone` program, so the hub offers no
  phone control on that computer, and the program's methods are unknown.
- optional terminal engines (Tern, Rex) use [in-process drivers](../integrations/engines.md#optional-terminal-drivers).
  The standalone Go module in `server/extensions/engines-extra` contains the two portable CLI clients.
  Their trusted host adapters stay in `server/internal/modules/engines-extra`. The node composition root
  (`server/internal/modules/all/node/enginesextra.go`) registers both through `server/internal/node/engineport`.
  With `persona_without_engines_extra` or `persona_core_only`, no server command depends on either directory.
  Herdr and Orca belong to Core in every build.

The hub relays the default manager's effective extra-engine switch to connected computers through `node.configure`.
Each computer's own manager delivers the call. A computer that reconnects gets the same policy in its handoff.
Turning the module off removes the Tern and Rex views, watchers and terminal streams while preserving the saved
engine choice and the other live hosts. Turning it back on restores the selected extra hosts and refreshes the
engine picker through the existing `engines.changed` event.

Such a module keeps its manager side small: the module's root package (`internal/modules/<id>`) holds only its
manifest and a `modapi.Module` that registers nothing, and `internal/modules/all` lists it, so a hub announces its flag
(`module.<id>`) when the manager has it. The node half lives in a sub-package (`internal/modules/<id>/<pkg>`) that only
the node's root imports, so the manager does not link it. With the module left out nothing is provided: the command is
unknown and missing from the usage (`TestOfficeFollowsTheBuildTags` in the node's root), and
`scripts/ci/core-only-smoke.py` builds `persona-node` as well and checks that a core-only `personad` and `persona-node`
lack every command the node's root provides. `scripts/ci/server.sh build` runs "Builds without the node modules" with
each such module's tag and `persona_core_only`, Windows' node included. Switched off in the `modules` row, the node's
ports hand out nothing once the node has the hub's features, and the manager drops the module's built-in programs
from the node's info; a device command stays in the binary ("The switch").

The modules of this kind:

- `office` (`server/internal/modules/office`, #14258): `personad office …`, the Office files generator
  (`docs/assistant/office.md`), shares its implementation in `server/extensions/office` with the official skill.
  The module keeps the legacy flag and catalog metadata.
- `screen-share` (`server/internal/modules/screen-share`, #14258): the node's screen sessions
  (`internal/modules/screen-share/screenlink`, the relays and direct routes of `docs/extensions/computer-use.md`) and
  the measuring tool `vncbench`. Its manifest's flag `module.screen-share` replaces the id's place in
  `modapi.ClientModules`, so a hub whose manager lacks the module turns the clients' screen sharing off. The node's
  `internal/screen` is not part of it: it reads Agents' terminal panes (dialogs, the input box, rewind) and is core.
- `phone-extra` (`server/internal/modules/phone-extra`, #14258): phone control of this computer's paired iPhones
  (`docs/extensions/iphone.md`): the built-in program `iphone` (`phone-extra/nodeiphone`), the device bridge's client
  and pairing store (`phone-extra/iphone`), the look-and-do core (`phone-extra/iphonectl`), and `personad iphone …`.
  It uses two small helpers of the node that are leaf libraries (`internal/clitext`, `internal/node/nodekit`).

### Guards

**Controlling changes to the core (#14916).** Persona Core has no UI: it is the hub API and data model for Agents, sessions,
tasks and to-dos, with the clients' headless code and the foundation interfaces. The clients' interface code is the default
panel built on Core. `schema/core-paths.txt` has two tiers: `core` (strict review, owner review, no module
references; the label is recommended, not required since #17195) and `panel` (only no module references); modules are free. The guards below keep modules and core apart; three
more pieces control changes to tier core itself, in this order of strength. The merge check: `scripts/hooks/core-change-check.py`, run by
`scripts/hooks/merge-pr.sh`, is advisory (#17195): it reports which tier-core paths of `schema/core-paths.txt` a PR changes (read by `scripts/test/core_paths.py`:
the server units this file's classification calls `core`, the clients' headless directories and the foundation interfaces
and guards named one by one; panel files and tests-only changes do not count) and whether a `core-change` label and a `## Why this must change the core` section are present, but no longer refuses the merge — Core changes get strict review instead of a required label. CODEOWNERS:
the core block of `.github/CODEOWNERS` is generated from tier core of the same list (`scripts/hooks/codeowners.py --write`) and requests
the owners' review; whether the review is required is a branch ruleset the administrator sets. The reference guard:
`scripts/test/test_core_references_no_module.py` needs no toolchain and checks on every platform that the four guards'
baselines stay empty and that no core or panel Go, web or Kotlin file imports a module (the Apple ratchet is called as it is). A PR
that edits the list, the check or the guards is itself a core change. The contributor steps are in `CONTRIBUTING.md`,
"Changing Persona Core".

`server/internal/archguard` keeps the boundary. Both module guards read the import lines of every `.go` file under
`server/` (testdata left out), whatever its build constraint or GOOS, so a file only a `persona_core_only` build or one
platform compiles cannot hide a violation (`TestModuleGuardsSeeEveryBuild` proves it on a fixture).

- **`TestStandardExtensionImports`**: standard built-in extensions under server/extensions/ use only the Go standard
  library and the public Go SDK, including in tests. They must also work outside the server repository.
- **`TestExtensionGlueOnlyShrinks`**: remove retired `modapi.Host` methods and `builtinext` package exports from the
  corresponding lists in `server/internal/archguard/testdata` in the same change. Only the generic `Program` API and
  `StandardExtension`, `RegisterStandard` and `StandardExtensions` are exempt. Use these instead of a module-specific port.
- **`TestRootPackageSizeOnlyShrinks`**: the hub and node root packages each have separate limits for source files,
  test files, source lines and test lines. Subpackages do not count. Move code into its component and run
  `python3 scripts/ci/lower_baselines.py --only hub-root,node-root` to lower the limits.
- **`TestCoreImportsNoModule`**: no package outside `internal/modules` imports `internal/modules/…`, except the composition
  roots listed in `testdata/module_roots.txt`, which import only a list: `internal/modules/all` (the manager's) or
  `internal/modules/all/node` (the node's, imported by `internal/nodecmd`). A core package's tests may
  import `internal/modules/all` to run as the manager does (`internal/assistant/modules_link_test.go`), and a module's
  stand-in, `internal/modules/<id>/<id>test`, a fake of the outside service the module's program talks to; nothing else of `internal/modules`. Known violations would go into `testdata/module_imports_baseline.txt`, which only shrinks
  (a stale line fails); it is empty.
- **`TestModulesUseOnlyTheSPI`**: every file of a module, tests included, imports only the standard library, third-party
  packages, `modapi` and the other contract packages (pure, so nothing more comes with them), the leaf libraries, its
  own packages (including `server/extensions/<id>` under the same ID), and the modules its `module.json` needs.
  A module it only wants may be left out of the build (`persona_without_<id>`), so it is reached
  through the kernel, never imported. Each module directory has a `module.json` whose id is the directory's name.
  Known exceptions are debt in `testdata/module_services.txt`, which only shrinks (a stale line fails): `<module id>
  <core package>` for any of the module's files, `<module id> (test) <core package>` for its tests only, no wildcards.
  The list is empty. The assistant, hub and extension host are never listed.
- **`TestLibrariesAreLeaves`**: the leaf libraries (`testdata/libraries.txt`) are the core's packages a module may use
  that hold no state and own no feature (localization, the extension SDK, small helpers). Each depends only on the
  standard library, third-party packages, the contracts and the other libraries, so a module that uses one reaches no
  manager, hub, node, store or module. A library is added only when a module needs it and it passes this test.
- **`TestStandInsHoldNoModuleCode`**: a stand-in imports only what a library may, never its module, so the core tests
  that use it reach none of the module's code.
- **`TestContractsArePure`** covers `modapi` like every contract package, and the hub's
  `TestHubDoesNotImportTheManager` (`server/internal/hub/architecture_guard_test.go`) forbids `internal/modules`, and
  `persona-node`'s `TestPersonaNodeDoesNotLinkTheHubOrTheManager` forbids the manager's list, `internal/modules/all`.
- `scripts/test/test_module_schema.py` checks every `module.json` against `schema/module.schema.json`, refuses invalid
  manifests, and keeps `modapi.Info`'s fields and the schema's in step.

### The briefing pilot

The daily briefing is a default-on standard extension (#30994). `server/extensions/briefing` and
`server/cmd/briefing` ship the same manifest and program. The legacy switch selects the active installation,
including an official market replacement. The old module is not registered alongside it.

- **Facts.** `server/internal/assistant/briefingadapt` reads the existing bounded sources once per run. The program
  receives only counts, timestamps and flags, never conversation text, task identifiers, credentials or a hub grant.
  It selects the summary sections and model row limits, decides whether a quiet skip is possible and returns a
  digest checkpoint decision. An incomplete read cannot silently advance the digest. Cards, prompts and pushes
  render the same retained snapshot, including the owner's private rows and localized text.
- **Trigger and delivery.** The original routine still owns the schedule, manual runs, leases, retries and targets.
  There is no second timer. Feed writes, card and push claims and failure notifications keep the routine ID and
  UTC due instant as their identity. Disabling the extension stops new work without dropping an admitted delivery.
- **Settings and history.** `assistant.briefing_waits` keeps its stored value, validation and approval flow. When the
  extension is absent or off, the setting is hidden, facts runs have no briefing, reports keep their north star lines
  and acceptance reminders do not wait. Stored brief items and the actions on historical cards remain available.

### Volcengine speech

The [Volcengine speech extension](../extensions/volcengine-speech.md) owns its manifest, form, voices, models, status
page and service client in `server/extensions/volc`. `server/cmd/volc` runs that same program independently. The host
binds the standard speech provider's meeting switch to Recording settings. Only the setup offer (`hub-volc_extension.setup_*`)
stays in the hub's catalogs. Voice remains a separate extension. `volc` is also the first id of `modapi.ExtensionModules` ("Modules from extensions" below): once the
official market's `volc` package is installed (handed off from the built-in, or on a build without the module), that
package decides `module.volc`, on while it is enabled with both `transcription/volc` and `speech/volc` on; until
then the built-in module's flag stands as before.

### Modules from extensions

For owners using an existing settings switch on a build without its built-in, `modapi.ExtensionAliases`
keeps the required contributions and runtime available as a contract. The manager checks the installed
package against that contract and the signed official catalog. The switch follows the installation,
and the module flag still waits for its runtime. A fresh provider has its own grants and storage.
Only a verified handoff carries built-in identity, and restoring built-in code requires a local predecessor.

An installed extension may supply a module's flag (#16254), so a module can move out of the binary into an
extension package without its clients noticing. Only the host decides which: `modapi.ExtensionModules`
(`server/internal/modapi/modapi.go`) lists the module ids an extension may supply and the contributions
(`<point>/<id>`) each needs. A package never names the module it claims.

- `volc` needs both `transcription/volc` and `speech/volc`.
- `voice` needs only `voice/voice`, so switching meeting transcription off keeps calls available (#16264).
- `imessage` needs `connectors/imessage` when the official package takes over the built-in Messages connector.
  The node's built-in reader follows the flag (#16271).
- `office` needs `skills/persona-office` with the program the host grants to Assistant and Agents (#31852).

- **Who is a provider** (`server/internal/extmgr/module_providers.go`): the registry's record of the listed id, a
  package installed on the hub's machine (`source: installed`, not a remote plugin installed from `remote:` without a
  package; an installed package whose program is attached, `Record.AttachedPackage`, still counts), from a market whose spec is the
  official one (`extension.IsOfficialMarket`), verified with the official signing key or a retired one
  (`extension.Official.PreviousSigningKeys`). A local upload, a private market's package and another id are not
  providers. A private market cannot hold an official key, current or retired (`extension.NormalizeMarketKeys`).
- **Its flag** is on while the extension is enabled, every contribution the module needs is on and the `modules`
  row leaves the id on. Whether its program is running, or has a problem, does not count.
- **The channel**: the manager reports each provider with its flag in `extensions.report` (`modules: [{id, on}]`,
  `extwire.Report.Modules`, [protocol.md](../protocol/protocol.md) "Extensions, connectors and bots (extensions.*, 2026-11-05)"), again on every
  registry change, when its extensions are loaded and on every reconnection. The hub
  (`server/internal/hub/extensions_link.go`, `reportedModules`) reads it from the default manager only, while that
  manager is connected and its hello carries the `modules` marker, beside the built-in modules' flags of the same
  hello. An installed provider decides its module's flag: one that is on adds `module.<id>`, one that is off removes the
  built-in module's flag of that id. The hub keeps the report while the manager is away (the flags go with the
  connection, as the hello's do) and, for the assistant, across a restart. An older manager reports no providers and
  an older hub ignores them, so both keep today's flags.
- **Reserved features**: the marker `modules` and any `module.<id>` are never an extension's own feature. The manifest
  schema cannot declare `module.<id>`, the manager drops both from the `api.features` it reports (logged once), and the
  hub drops them from every report's features.
- **Rows nothing may serve** (#16263, `server/internal/extension/dormant.go`): before it loads the registry the manager
  names every listed id with whether the `modules` row switched it off (`Registry.HoldModule`). Load then sets aside,
  in a private dormant table, the rows of a listed id that nothing may serve: a built-in's row on a build without that
  built-in (an orphan, such as `volc` on a `persona_without_volc` or core-only build), and any row of a module the
  `modules` row switched off, installed packages included. A dormant row is not listed, nothing runs it, it supplies no
  flag, and nothing in it changes: its settings, switches, sealed secrets and files stay as they were. Load never fails
  because of one. Switching the module back on and restarting reads the row again as it was.
- **Adopting an orphan**: the catalog offers the official package of an orphan's id as an install. The registry's
  commit (`validatePlan`, which every install entry point goes through: the catalog, a bundle, an upload, the command
  line) takes the orphan's row over in place only for a package from the official market verified with its current
  signing key that provides every contribution the built-in's stored manifest names, and only while the module is on.
  The installed row keeps the owner's settings, switch, switched-off contributions and installation time, and is the
  built-in's verified successor (`BuiltinPredecessor`, `PreviousOrigin: builtin:<id>`), so its storage key, sealed
  secrets, data and the transcription pinned to the built-in stay; the write is pinned to the row as Load read it, so a
  row that changed meanwhile is refused. Anything else over an orphan (a local upload, a private market, a missing
  contribution, a module switched off) is refused with the identity error and writes nothing. Once adopted it is an
  ordinary installed package: it can be upgraded, rolled back to the built-in on a build that has it, or uninstalled.
- **Handing a built-in off** (`server/internal/extmgr/builtin_market_upgrade.go`): the catalog offers the official
  package as the built-in's upgrade only when the built-in registered for it (`Registry.AllowBuiltinHandoff`) and the
  package provides every contribution the built-in's own manifest names, under the same ids; a point the package adds
  (voice's `events` subscription) is its own and shown in the preview to agree to. The hard shape requirement is
  per id (`builtinHandoffShape`): every other id keeps the historical hub HTTP-runtime rule (so volc and voice are
  unchanged), while `imessage` (#16271, T16271-8) requires a non-deno RPC hub runtime, a darwin-only node reader
  without node HTTP whose `node.machines` field is the `machines` configuration property and whose configuration
  declares no other property. The built-in `voice` registers only in its form's shape (hub.json's takeover keeps its
  id and upstreams), and is not offered while it has what the package cannot take: a quota gateway's upstream, or a
  computer to archive calls on (`archive_machine`; the package's first version writes no archive, so such a hub keeps
  the built-in). The iMessage hand-off is likewise withheld whenever the built-in's effective reader Mac still comes
  from manager.json's `imessage.machine` (`imessageStaysBuiltin`, derived from the same resolution as
  `imessageMachine`): the row has no picked Mac, or the row is switched off even though a Mac is saved (the row's own
  Mac is used only while it is enabled). The package carries only the extension's `machines` config and inherits the
  row's enabled switch, so it has no manager.json fallback and could drop that reader. Once the row is enabled with a
  picked Mac the same row, Mac, enabled switch, `installed_at`, `imessage.ai` and the migration marker carry over, and
  rollback returns to the built-in with the same config.
- **Rollback across builds**: a package rolled back to its first version on a build without the built-in has no
  built-in to name as its previous version. On a build with the built-in again, rollback still returns to it
  (`Registry.Rollback`), with the owner's settings, switches and secrets. On a build without it, rolling back to the
  built-in is refused and nothing changes.
- **The stream contract in the SDK**: the transcription point's job wire (`TranscriptionInfo`, `TranscriptionFrame`,
  the frame and code names, `F`) and the `X-Persona-Role` and `X-Persona-Lang` header names are in the Go SDK
  (`sdk/go/wire/transcription.go`, hand-written, not generated from the schemas) so a package outside personad speaks
  them; `server/internal/extwire` keeps its names as aliases of these.

### Voice

`voice` (`server/internal/modules/voice`, #13431) is full-duplex voice: the program `personad voice`, which also serves
the built-in meeting transcription contribution (`gpt-live`), and its stand-in upstream `voicetest`
(docs/assistant/voice.md). The core keeps the generic seam: the extension host's `transcription` point, which any
extension may contribute to, and the meeting transcription the assistant chooses; the built-in default is whatever the
voice module provides (`builtinext.Voice`), and without the module there is none, so a meeting transcribes with a
chosen extension or on the phone. The apps' composer dictation is core; the extension's GPT-Live dictation mode
(docs/assistant/voice.md 4.18) goes with the module, and apps use it only while the extension advertises its
`dictation` feature. Still in the core and named by string, to move as the host serves their slots: the channel kind
(`channel.KindVoice`), `assistantwire.PluginsVoice`, the `voice` and `speech` extension points, the extension host's
glue (`internal/extmgr/voice_extension.go`) and the `hub-voice_extension.*` strings. The official `voice` package
(#16264) takes the built-in's row over as volc's does ("Modules from extensions"); the host keeps one guarantee for it
on any build (`isVoiceProvider`): the default meeting transcription (`""`) follows the built-in's verified successor,
never a package installed fresh. Its keys stay when its addresses change, as the built-in's do (#28946). A gateway change restarts only the built-in. The developer tool
`server/scripts/transcribelive` measures live transcription and reads the knowledge base.

### Recording

`recording` (`server/internal/modules/recording`, #13407) is meeting recording on the manager: the `/api/v1/recordings`
routes and the phone's audio socket, meetings attended and transcribed on the hub (live jobs, final passes, the
fallback), the meeting asks, photos, live view, rooms, Just me and follow-ups, and the push of minutes and day recaps
with the to-dos made of their action items (docs/assistant/meeting-minutes.md, docs/assistant/day-recap.md). Its
manifest declares `feature: module.recording`, which the kernel announces while it is loaded.

- **The seam**: the core reaches it through `server/internal/recordinghost`, in the core's own terms (`Layer`: what
  the core asks of it; `Host`: what it asks of the core). `server/internal/modules/all/recording.go` provides it under
  `!persona_without_recording && !persona_core_only`; the assistant makes one layer per manager before it registers
  the knowledge base's routes (`internal/assistant/recording.go`, `loadRecording`), unless the `modules` row switches
  it off. The routes, room tools and loops stay on this seam rather than the kernel's `hub_routes`, `mcp_tools` and
  `background_jobs` slots: the routes are registered with the knowledge base's route guard, the room tools are guest
  tools (not assistant tools) and the loops run on the knowledge base's own schedule, so each moves when the kernel
  can carry those.
- **The host is the surface to shrink**: about 75 methods (`recordinghost.Host`: settings rows, conversations and
  their origins, guests, the computers, pushes and channels, to-dos, models, the transcription choice, tracks). Each
  group becomes a narrower port as the core serves one.
- **Shared with the core**: the knowledge base (through `recordingwire` interfaces), the transcription job's socket
  (`server/internal/transcribejob`, a leaf library the core's transcription for extensions uses too) and the meeting
  transcription choice, which stays in the core (`meeting_transcription_settings.go`, the extension host's
  `transcription` point).
- **Wave B seams landed (#34719)**: the read side now crosses domain-neutral contracts rather than recording-shaped
  Core methods. `sdk/go/kbdoc` holds the pure DTOs and strong identifiers; Core's `kb.KBDoc` use cases
  (`server/internal/kb/kbdoc_usecases.go`: `CommitDomain`, `UpdateBook`, `PutAsset`, `GetAsset`, `ReadSnapshot`,
  `ReadPart`, `ReadBook`, `List`) back `server/internal/kb/kbdocadapt`, which satisfies the eight-method
  `kbport.Store`. `server/internal/meetingsession` is the hot-path authority for meeting sessions, read in process with
  no RPC, and `meetingsessionapp.PortAdapter` binds it to the extension's `sessionport.Port`. The standalone
  `server/extensions/recording` module (its own Go module, 60 production files) imports only the public SDK and the
  standard library — never `server/internal` — and carries `kbport`, `sessionport` and the pure `echo`, `livealgo`,
  `materialalgo`, `minutesalgo` and `recapalgo` rule packages; the module's writers call the same `kbport.Store` through
  `core.KBDoc()`. The extension stays bundled but off by default. The heavy runtime cutover — writers and write path,
  the HTTP routes and the audio WebSocket moving behind these ports, and retiring `internal/modules/recording` — is
  tracked separately as Wave C; until then the recordinghost seam and the module above stay the active path and the
  Core read routes keep recordings readable with the module off.
- **Times as configuration**: the module's times (its `timings.go`, pinned by `TestDefaultTimings`) and the
  attending feeder's clock and timer come through `Host.Timings` and `Host.FeedClock` from
  `assistant.Options.RecordingTimings`, `RecordingTimingLists`, `RecordingFeedNow` and `RecordingFeedAfter`: a test and
  tuning knob of the code that builds the manager, never a user setting, read from no settings, `hub.json` or route.
  `Layer.Wait` ends the live hub runs and waits for the module's background work; the manager calls it when it stops
  (`kbEnd`).
- **Tests**: the module's own tests use a fake core (`fakecore_test.go`), a fake hub (`fakehub_test.go`) and an
  in-memory knowledge base (`memory_kb_test.go`). Storage integration tests use the real knowledge base in
  `internal/modules/all`. The core's tests of how the module meets the
  rest of the manager (day-recap pushes over the channels, the evening facts, `kb_get`, the fleet's attendee facts,
  meeting turns against tool calls, hub transcription end to end) stay in `internal/assistant` and skip without the
  module (`needsRecordingModule`).
- **With the module absent** (`persona_without_recording`, `persona_core_only`, or switched off) the recording routes
  answer 404, the audio socket is unknown (so are the photo upload and delete routes; the list stays readable below), the hello names none of the nine meeting and recording capabilities (so
  the hub announces none of their feature flags), no room tool is offered and no final pass or attending feeder runs
  (`TestRecordingFollowsItsModule`). The recordings already stored stay in the knowledge base, **listed, readable
  and searchable, byte for byte unchanged** ("A module that is off keeps what the user has" above):

  | With the module off | What happens |
  | --- | --- |
  | The knowledge list (`GET /api/v1/kb/recordings`, `kb_list`) | Works: every stored recording, as before |
  | A recording's detail (`GET /api/v1/kb/recordings/{id}`, `kb_get`): transcript, minutes, day recap, photo texts | Works, the same response as with the module |
  | Search (`GET /api/v1/kb-search`, `kb_search`) and the search index | Works: transcripts, minutes, recaps and photo texts stay indexed |
  | Tags, pinned facts and projects of a recording (`PUT /api/v1/kb/recordings/{id}`, `kb_update`) | Works: the knowledge base's generic edit |
  | Delete (`DELETE /api/v1/kb/recordings/{id}`) | Works: the knowledge base's own route, always there |
  | Retention (`recording_days`, `minutes_days`) | Runs as configured (`kb.RetentionWithoutRecordingModule`, the one decision point) |
  | Crash recovery of an interrupted upload | Runs when the store opens, as ever |
  | New recordings, uploads, appends, the audio socket, photo upload and deletion, rename, the minutes and recap routes | Gone: the module's routes answer 404 |
  | The minutes, titles and recap lanes, summaries, the sweep of hub transcripts after a prune | Run and do nothing: no model call, no file written |
  | Stored photos (`GET /api/v1/recordings/{id}/photos` and `GET …/photos/{n}`) | Work: Core's own read-only routes (`assistant/knowledge/kb_recording_media.go`), the same paths and responses with the module on or off; adding and deleting photos stay the module's |
  | Stored audio | No route has ever served it (the chunks are the final pass's input, deleted after it); the chunk files of a recording in flight stay on disk untouched and the module resumes from them |

- **Reader, kept writes and writers** (`docs/plans/plan-kb-recording-port.md`, PR 2): in `server/internal/kb` every
  recording file is split by what its code is. `<file>_read.go` is the read path (list, get, the transcript of
  record, minutes and recap readers, the search view with the undo-journal overlay) and `<file>_keep.go` the writes
  that exist without the module (delete, retention with the trim, the undo-journal commit and the recovery in
  `NewStore`, the `meeting.json` update primitive, the photo book the trim needs): both are Core. No `<file>.go` of
  writers is left there but one: `recordings_summary.go`, the summary round, which is the knowledge base's own
  summarise, tag and link-to-projects of an entry applied to a recording and still runs only with the module (below).
  Reads, delete, retention and recovery call no writer.
- **Every recording writer but the summary round is in the module** (PRs 3, 4 and 5):
  `server/internal/modules/recording/writers` holds `minutes.go`, `minutes_overview.go`, `minutes_timeout.go`,
  `day_recap.go` and `day_recap_write.go` (PR 3), `recording_title.go`, `recording_photos.go`,
  `recording_audio.go`, `transcription.go` and `hub_segments.go` (PR 4), and `recordings.go` (the upload),
  `recording_day.go` (a day's appends), `live.go` (the live log), `meeting.go` and `meeting_material.go`
  (meeting.json and the material of an answer), `recording_upload_rest.go` and `echo.go` (PR 5), moved from
  `internal/kb` with their bodies unchanged. They reach the store through the **storage port**, `recordingwire.Core`,
  which the knowledge base implements (`kb.RecordingCore`, `server/internal/kb/recording_core.go`) and hands to the
  module in its hook (`recordinghost.Layer.Hook`). The port has two groups, `Reader` and `Writer`. `Reader` is the
  knowledge base's own read path, the functions every other reader calls, with the photo book as stored, the hub's
  transcript, the tombstones, one committed file of a recording, and the three settings the upload reads (the
  retention days, whether the hub can transcribe, whether an answer may hold earlier meetings). `Writer` is the
  write primitives (`CommitRecording`, the upload's commit under the undo journal; `PutMeta`, `PutSummary`,
  `WriteFile`, `WriteDurable`,
  `RecoverRecording`, `PutPhotoBook`, `PutArtifactBook`, `UpdateMeetingLocked`), the change feed, the
  index and its purge, the engine's clock, log, models and output language, and `Locks`: the store's locks the
  writers take themselves (recordings, then meeting, then files, then meta, and the files lock's read side for an
  audio append; the order is the store's and did not change). **The live log's lock and the audio writers' state
  are the module's**: `liveMu` and the per-recording audio mutex with the map of them (`storeState` in `shim.go`)
  left `kb.Store` with their writers; nothing in Core took either. The six locks in their order, which did not
  change: `recMu` (Core: delete, retention and a hand edit take it too), `meetMu` (Core: the trim takes it),
  `liveMu` (the module), the audio mutex (the module), `recFilesMu` and `metaMu` (Core: readers, the commit, the
  recovery, every entry's meta.json). The state is
  one per store: a second engine over the same store gets writers that share the first ones' state
  (`Writer.Provider`), so a delete, the trim and retention reach the audio an open socket writes through
  (`AudioDropped`, `AudioClosed`), and with no module there is no state and both are no-ops. An audio append is a
  plain call: no goroutine, and the files lock's read side through one interface call. The echo rule
  (`server/internal/modules/recording/writers/echo.go`) moved with the upload's cleaner: Core's track recordings,
  which run that cleaner on an upload the module's route hands them, take it from the route as a
  `recordingwire.UploadCleaner` (`recordinghost.Host.PutSpaceRecordingRoute`) instead of calling it in `internal/kb`.
  The port is wider than the plan's first
  sketch because the writers read and write the store in many places; the alternative was to leave them in Core. The
  package has its own `engine` and `store` over the port (`shim.go`), so that a writer's body reads as it did. The
  rules of a recording's stored state that both sides apply (`PlanMinutes`, `PlanRecap`, `RecordingEnd`, the hub
  transcription checks) are pure functions in `recordingwire` (`rules.go`). **The port is strongly typed**: a
  recording's id is `recordingwire.ID`, its files `recordingwire.File`, and what was a string with a few meanings is
  a closed set (`Change`, `MeetingPart`, `CalendarKind`, `Purpose`, each with `Known`); derived values (the output
  language, the owner's name for the model, a file's path, whether a recording was deleted, whether a model error
  puts the work off) are computed by Core and handed out. The stored JSON and
  the knowledge base's own call sites keep their text.
- **The write side is a provider** (`recordingwire.Provider`): the four background rounds (`WriteMinutes`,
  `TitleRecordings`, `WriteDayRecaps`, `SummarizeRecordings`), `AfterPrune` (the module's part of the retention round)
  and the audio writers' two touch points with delete and retention (`AudioDropped`, `AudioClosed`). The module's
  provider is `writers.Writers`: all of them are its own code but the summary round, which it carries to the
  knowledge base's own (`recordingwire.WritersInCore`, `kb.RecordingWriters`, `server/internal/kb/recordings_summary.go`):
  that round names the retry book, the tag and project machinery and a project's log, none of them about recordings,
  so it stays in Core and runs only with the module. The audio touch points take a `recordingwire.ID`.
  On a writable open, `kb.Engine.HookRecording` passes the storage port, summary round and a reader for the day's
  other recaps to `recordinghost.Layer.Hook`. The host installs the returned provider on the engine and store,
  then sets `MeetingChanged` and `DayRecordingName` before publishing the engine. Read-only opens and opens
  without the module skip this step. Their engines return `recordingwire.NoProvider`, whose methods do nothing. The
  assistant's lanes and its retention tick call the rounds through `kb.Engine.RecordingProvider()`
  (`internal/assistant/knowledge/kb_lanes.go`, `kb.go`). Before this split the lanes ran whether or not the module was loaded;
  they now stop with it.
- **In flight when the module goes**: an upload not complete, minutes or a day recap still `pending`, a hub
  transcription `live` or `finishing` stay as stored. The knowledge base's responses carry a derived
  `paused: "module_off"` for such a recording (`Detail.Paused`, `Entry.Paused`; `kb.Engine.recordingPaused`), computed
  when read and never written, so the files do not change and the module resumes from the stored state.
- **Checked** by `TestRecordingsStayReadableWithoutTheModule`, `TestRecordingInFlightIsPausedWithoutTheModule` and
  `TestRecordingDeleteAndRetentionWithoutTheModule` (`internal/kb`, black-box over the stored files with no
  provider), `TestMinutesResumeWhenTheModuleIsBack` (`internal/modules/all`),
  `TestStoredRecordingsOutliveTheirModule` (`internal/assistant`, in every build), and on running hubs by the two gates above, which compare every file under
  `recordings/` before and after the module is off.

### Health

`health` (`server/internal/modules/health`, #14406) is the manager's Health intake (docs/assistant/health.md "Water
and protein"): the `/api/v1/assistant/health/intake…`, `…/items` and `…/water/reminder` routes, the water reminders, the intake
page, the legacy water extension's import and the `health_intake` tool. Its manifest declares `feature: module.health`,
which the kernel announces while it is loaded (it left `modapi.ClientModules` with this move).

- **The seam**: `server/internal/healthhost`, in recording's shape: `Layer` (core -> module: `Routes`, `Tool`,
  `ReminderLoop`, `Items`, `CardAction`, `WorkoutReceived`, `WorkoutReport`) and `Host` (module -> core: the settings rows, the intake store, the water extension's migration, the
  apps' events, the language and time zone, standby and quiet push, the push with its card, and the extension page's
  fitting). The module declares its own `Host` with the same methods and types (`server/internal/modules/health/host.go`),
  so it imports no core service; `server/internal/modules/all/health.go` provides its layer under
  `!persona_without_health && !persona_core_only`; its port is a `moduleswitch.Port`, so the `modules` row switches it
  off as the other seams. The assistant makes the layer where it registered the routes before
  (`server/internal/assistant/health_layer.go`), so routes, the tool's place in the list and the hello stay as they were.
- **Shared with the core**: the entry's type is a contract (`assistantwire.HealthIntakeRow`, which `db.HealthIntakeRow`
  aliases); the `health_intake` table and its SQL stay in `internal/db`; the tool's description stays in
  `server/internal/prompts/mcp/health`. The Health *space* (its conversations' directory, policies and outbound
  confirmation, `server/internal/assistant/health.go`) is core: every core tool's space check reads it.
  Tell Health (#14714, `server/internal/assistant/healthtell`) also belongs to the core, alongside workout uploads:
  it stores receipts and controls Health conversations, their delivery and their training-chat pointer. Its route
  and `health_tell` capability remain available when the Health data module is absent or switched off.
- **Tests**: the module's tests run on a fake core (`fakecore_test.go`). The composition root in
  `server/internal/modules/all` tests the registered Health layer against PostgreSQL for archive uploads, strength
  training, item settings and water imports. Both suites run the same water import and unknown item checks from
  `server/internal/modules/health/intaketest`. The core's tests of how the module meets the rest of
  the manager (the tool's space guard, the intake page fitted for older apps, the push outbox, the module's absence)
  stay in `server/internal/assistant/health_module_test.go` and skip without the module (`needsHealthModule`).
- **With the module absent** (`persona_without_health`, `persona_core_only`, or switched off in the `modules` row) the
  nine routes (including health items GET/PUT) answer 404, the hello names neither `health_items` nor `health_intake`
  (so the hub announces neither feature), the `health_intake` tool is not listed and refuses, and no
  water reminder runs (`TestHealthFollowsItsModule`). The entries already stored stay in the database. The Web keeps
  the core Health space's stored conversations, reports and memory on its existing `/health…` and
  `/tracks/health…` addresses through a read-only default-panel archive; it does not call the absent intake routes.
  Health chat retains phone-data guidance but omits intake-item instructions. The `Items` seam reads the ordered
  `health.items` setting (or computed defaults); item saves, tool logging and reminder planning share the module lock.
  Strength training (#14713) adds `StrengthStore`, `CardShown`, `CardChanged` and `PageLink` to Host. Its contract types
  live in `assistantwire`; the four strength tables and atomic draft/card changes remain in `internal/db`. The module
  owns `health_strength`, its managed `health-strength-` cards and `strength.*` states under `-health-intake`.
  The core dispatches reserved card actions before its generic outbox, persists strength workout windows through
  `WorkoutReceived` before upload acknowledgment, and asks `WorkoutReport` for current inputs inside `runTask`.
  `WorkoutReport` returns `assistantwire.StrengthReportPrompt` (the prompt and workout start time) so a successful
  strength report can continue the training chat for the workout's local start day. Without the module, Tell Health
  still opens Health conversations, but reports do not select training chats and instructions omit strength guidance.
  No module, no added strength item, an unknown window or assembly errors keep the stored task prompt; other workouts
  remain byte-identical. Module absence also removes `health_strength` from hello and refuses its card buttons, while
  retaining all stored strength data. No additional page route or hub business logic is introduced.

### Knowledge history import

People can bring earlier conversations into the knowledge base and stop the import without losing the
conversations they already have. History collection stays off until configured and approved. The standard
extension and its host binding share the ID `knowledge-history` (#31852).

- **One installation.** `server/internal/modules/all/knowledge_history.go` registers the program from
  `server/extensions/knowledge-history` and its trusted driver binding. The standalone command in
  `server/extensions/knowledge-history/cmd/knowledge-history` runs the same program. The first bootstrap
  honors the old module choice and records a disabled entry for older managers. Later switches resolve
  the verified installation. The legacy `knowledge-ui` switch still turns both off. The independent
  `module.knowledge-ui` flag keeps the Knowledge browser available when just the import is off.
- **Scheduling.** The manager wakes on the existing timer or an approval. The active program receives
  anonymous source states, including deferred retries and changes in read mode. It returns source positions
  for this round. The host rejects duplicate and out-of-range positions and rechecks consent and progress
  after backup. The process receives no file paths, names, messages, credentials or KB permissions.
  A verified official package can replace the program in its slot. Work is cancelled when its process ends,
  including on replacement, disable and uninstall. Restoring a built-in after uninstall requires enabling it.
- **Archive.** One driver from the same Go module runs inside the manager against
  `server/internal/knowledgeuihost/historyadapt`. It shares one call lock across the four existing
  `kb_history_*` tools, selection requests and import rounds. The adapter backs up the open archive.
  The host checks selection, retention, revocation and widening through `server/internal/kb/historyconsent`
  and revalidates each write in `server/internal/kb/history_assets.go`. Day files, attachments, plans,
  STOP, cursors, anchor snapshots and journal, pacing and staged media stay in place. No extension
  storage operation can erase them.
- **When off or omitted.** `persona_without_knowledge_history`, the older `persona_without_knowledge_ui`
  and `persona_core_only` omit the binding. Without the importer the tools disappear, selection candidates
  return 404 and the ordinary knowledge base keeps working. The host still answers `kb.import_checkpoint`
  for a bound, approved import. `kb.sent_markers` requires the active importer and an approved binding.
  The sent ledger and day annotations remain readable independently through `server/internal/assistant/kbsent`.
  `TestKnowledgeUIFollowsItsModule`, `TestHistoryHandoffPostgres` and
  `TestScheduledHistoryResumesExistingAssets` exercise these boundaries.

### Lark

The assistant's Feishu / Lark layer (`server/internal/assistant/feishu*.go`: the chat's turns, cards, commands,
workbench, topics and pushes, about 10k lines) is moving into the `lark` module (#13404), in the shape of recording's.

- **The seam**: `server/internal/larkhost`. Its `Outbound` is the **outbound channel port**, the one way core code
  (acceptance, briefing, reports, conclusions, decisions, owner actions, to-dos and their sources, concerns) reaches
  the owner's chat: `Status` and `Features` (what the channel supports now), `Post` (a card, with a text fallback and
  an idempotency key), `Note` and `Reply` (a line under a message), `UpdateCard` and `ThreadPost` (a line for a to-do's
  chat thread; the core writes the text). Its values are the contract's (`assistantwire.ChannelTarget`,
  `assistantwire.ThreadEvent`) and `internal/botcard`'s. `Layer` (core -> module) embeds the port and grows with each
  move; `Host` (module -> core) is what the moved code reads of the assistant. The module declares its own `Host`
  with the same methods (`server/internal/modules/lark/layer.go`), so it imports no core service, and
  `server/internal/modules/all/lark.go` provides its layer under `!persona_without_lark && !persona_core_only`.
- **The core asks the port**, `s.chat()` (`server/internal/assistant/lark.go`), never a `feishu*.go` function: a
  core file that posts to the chat calls the port. The transport that posts and edits cards (`feishu_transport.go`) still
  lives in the core, because the cards, pushes, board and workbench pin that call it are still the core's, and it is
  served to the module through the host under the port's names (the reply, reaction and message reads moved into the
  module); each move takes code into the module and drops the host methods it no longer needs.
- **The Feishu turns are the module's** (`server/internal/modules/lark/turn.go`, `cot.go`, `cot_worker.go`,
  `stream.go`): a Feishu run's progress card and CardKit entity, its agent message and the worker that writes it, and
  its answer. The channels' pipeline (the runs, their lock, finishing, folding and dropping them) stays in the core,
  which reaches the turns through `larkhost.Turns` (the core's `feishuSink` forwards to it). The module keeps its own
  state of each live run in the core's `chanLive.sink` (`Host.RunState`), which the core asks to `Abort` when it drops
  the run and to forget a held run's turn (`NextTurn`). What the turns read of the core is the host's second group of
  methods: the channels' runs and their values under their lock, the hub's `feishu.*` transport, and the run's live
  notes (`Host.RunProgress`, `assistantwire.RunProgress`). The progress card, the folded process panel, the pieces note
  and the answer's cards are the module's (`progress.go`, `answer.go`); the core's pushes and mirrors ask the layer for
  the answer's cards and the note (`larkhost.Cards`: none without the module). The module's times (`timings.go`) come through
  `Host.Timings` from `assistant.Options.LarkTimings` and `LarkTimingLists`, a test and tuning knob as recording's;
  `Layer.Wait` waits for the agent messages' workers (the service waits for them when its connection ends).
- **The workbench is the module's** (`server/internal/modules/lark/workbench.go`): `/home`, `/today` and `/inbox`,
  their buttons and the home card, reached through `larkhost.Workbench`. The core gives it what it shows, in the
  contract's terms (`assistantwire.WorkbenchItem`, `WorkbenchCounts`, `WorkbenchAgent`, `WorkbenchBoardRow`,
  `WorkbenchCompanion`, `WorkbenchMeeting`; the Today card's JSON as stored), and does what its buttons ask (file or
  mute an Inbox item, draft and send a reply, switch the chat's target, the other cards). The Inbox item a button names
  is read by the Inbox core (`server/internal/assistant/inbox_workbench.go`); the counts by
  `server/internal/assistant/workbench_view.go`.
- **A to-do's topic lines are the module's** (`server/internal/modules/lark/thread_posts.go`): the queue (a line a
  minute at most, what came meanwhile joined), the wording and the post under the topic's latest message. The module
  implements the port's `ThreadPost`, so the host no longer serves it. It reads the to-do's Feishu thread, the bot's
  status, the topic anchors (kept with the chat's state, `server/internal/modules/lark/chat_state.go`),
  the to-do's link, and the core's clock and timer (`PostNow`, `PostLater`, which a to-do's source report waits on
  too).
- **The chat is the module's** (`server/internal/modules/lark/chat_state.go`, `message.go`, `commands.go`,
  `card_actions.go`, `text_answer.go`, `read.go`, `models.go`, `elsewhere.go`, `thread.go`, `thread_open.go`,
  `nudge.go`): its state (the settings row `bots.feishu.state`, read and written through the host's `Setting` and
  `PutSetting`, with unchanged bytes: the values both sides name are `assistantwire.ChatTarget`, `ChatCard`,
  `ChatCardRef`, `ChatBoardRef` and `CompanionBot`), the owner's messages and presses, the commands, the nudges, the
  topics' messages and the to-dos they open. The core reaches it through `larkhost.Chat`: the hub's events
  (`Message`, `Action`, `Owner`, `Recalled`, `View`, which the Service's `Feishu*` methods pass on), what the core asks
  (`StatusKept`, `Route`, `SetTarget`, `RememberThread`, `Send`, `CardsWaiting`, `CardNudged`, `TopicAnchor`,
  `LegacyRuns`, `NudgeTick`, which the core's nudge sweep runs once a minute) and `Book`, which runs a function on the
  chat's records under its lock for the core's cards (`owner_action_reply.go`, `reports.go`; it goes when they move).
  What the chat asks of the core is the host's chat group: where a target is and the run a message starts
  (`feishu_route.go`, which other channels use too), an interaction answered or closed, an acceptance pressed, the
  main conversation's model, and the to-do, decision and question ledgers of a topic (`TodoOfThread`,
  `ThreadRouteCandidates`, `TopicDecision`, `OpenTodo`), which stay in the core. The chat's times are module
  timings (`turn_wait`, `topic_lookup_wait`, `card_answer_wait`, `start_card_window`, `form_window`), its clock
  the core's per-instance knob; `Layer.Wait` also waits for the chat's messages being handled and the agents and
  forms a press starts.
- **The agents' cards are the module's** (`server/internal/modules/lark/asks.go`, `ask_cards.go`): the card of a
  question, a permission, a plan or a terminal dialog, where it goes, the card it becomes once over, and the cards
  closed while their node is away. The core tells the chat through the interaction port, `larkhost.Asks`
  (`AskAnnounced`, `AskPost`, `AskWanted`, `AskEnded`, `AskDetached`, `AskBack`, `AsksCatchUp`: nothing, and no card
  wanted, without the module), next to the generic channels' own fan-out (`channelInteraction`). What a card says of
  the core crosses as data, one value per question: `Host.AskView` (`assistantwire.AskView`: who asks, the task and
  its direction, the conversation's page, the core's wording of the interaction; built in
  `server/internal/assistant/ask_view.go`), `Host.AskRoute` (`assistantwire.AskRoute`: the runs of the chat on the
  conversation, from the channels' runs), `Host.AskSensitive` (the exit policy of its words, asked only for a card the
  chat does not drive with "all cards" on, since it may wait for the text to be tagged) and `Host.AskState` (the
  core's live record: ended, still up). The module reads nothing else of the core for a card.
- **The standing board, the pinned workbench and the companion bots are the module's**
  (`server/internal/modules/lark/board.go`, `workbench_pin.go`, `companions.go`): when the "waiting for you" card is
  edited (the settle timer and its lock), how it is sent and replaced, the workbench's pin, its loop and the button
  every card carries, and the notices a notifications companion long-polls. The core tells them through
  `larkhost.Board` (`BoardChanged`, `WorkbenchOn`, `WorkbenchStamp`, `DivertNotices`: nothing, the card unchanged and
  `false` without the module). `DivertNotices` takes `assistantwire.NoticeKind`, with `report`, `push` and `task` as
  its JSON values. An unknown kind raises a defect even when no companion is available.
  The rows (what waits and for how long, `board_rows.go`) and the waiting list as a card stay the core's, since the
  briefing and the acceptance rounds read them too. The module asks for the card as of a time (`Host.BoardCard`) and
  for whether the pending cards are read (`Host.FleetReady`). The four routes the companions use (`PUT
  …/feishu/companions`, `GET …/feishu/notices`, `POST …/feishu/notices/action`, `POST …/feishu/workbench`) are the
  module's `hub_routes`, served through the kernel only while it is on. With the module off or built out they answer
  404 (before, an off bot answered from the core). The request tells the module which manager's layer it is for
  (`larkhost.WithLayer`, put on it where the core registers a module's routes). The stored chat state
  (`bots.feishu.state`: the board's message, the companions) is only ever written by the module's code; switching it
  off neither rewrites nor deletes it, and it is read again when the module comes back. Locks, the same before and after the move: the board's `run` (one send or edit at a time) is the outermost; under it
  the board reads the chat's records (the chat's lock, through `Book`) and, through `Host.WorkbenchBoard` or
  `Host.BoardCard`, the core's pending cards, ended set, acceptance book (`loadAcceptLocked`) and to-dos, each taken and
  released in turn, none held across the next, so the core's locks are never taken inside the board's own. The board's
  `mu` and the companions' `mu` and the workbench's flag are leaves, never held across a call out. A core caller of
  `BoardChanged` may hold its own lock (`channels_handler.go`, `todos.go`): the call takes only the chat's lock and the
  board's `mu`, as `boardChanged` did, and never waits for `run`. The acceptance rounds cross as data
  (`Host.WorkbenchBoard`'s rows).
- **The user sync is the module's** (`server/internal/modules/lark/larksync/service.go` and `service_*.go`):
  settings and sealed-token management, OAuth v3 user authorization and refresh, sync-only bot device-code
  registration, HTTP routes (`/api/v1/bots/feishu/sync*`), scheduler loop, and the `larksync` outbox connector
  (`Changes`, `Items`, `Status`). Core (`server/internal/extmgr/larksync_host.go`) holds only the minimal adapter
  implementing `botport.SyncHost` (`server/internal/botport/botport.go`) and delegates the five external call sites
  through `botport.SyncService`, while `server/internal/larksyncwire/types.go` holds the shared settings keys, sealed
  field lists, outbox row structs, and `larksyncwire.Store` contract implemented by `internal/db`. With the `lark`
  module off or built out, the routes answer 404, the `larksync` connector is absent, the loop is a no-op, primary
  registration falls back to `docs_standard`, and stored `bots.feishu.sync*` settings remain untouched
  (`server/internal/extmgr/larksync_module_test.go`).
- **Tests**: the turns' own tests run in the module on a fake core (`server/internal/modules/lark/service_test.go`:
  the channels' runs, their finishing, folding and dropping, and the hub's transport; `chat_fake_test.go`: the chat's
  host methods as the core answers the plain case); the assistant's tests of the turns through the channels' pipeline
  stay in `internal/assistant` and skip without the module (`needsLarkLayer`), and its tests of the chat hand it the
  owner's messages and presses as the hub does (`server/internal/assistant/lark_test.go`); its tests of the
  agents' cards drive the interaction port with the real core behind it
  (`server/internal/assistant/lark_asks_test.go`).
- **With the module absent** (`persona_without_lark`, `persona_core_only`) the port is `larkhost.None`, a bot switched
  off: its status reads without an error as neither on nor ready (so an acceptance ask is card-less and a briefing
  goes out by push, as with the bot off), it supports nothing, a post or a reply answers `larkhost.ErrNoChannel`, and
  notes and thread lines are dropped; the chat takes nothing, nothing waits in it, and its records are empty.
  Switched off in the `modules` row it is the same: `larkhost`, `botport` and `cliport` all follow the switch ("The
  switch").

### Weekly review

The [weekly review](../assistant/weekly-review.md) runs as a standard extension
(`server/extensions/weekly-review`, #30447). It owns preparation, scheduling, the meeting clock and settings. It
uses the public contracts for activity, storage and appointments. The kernel registers no jobs for it.

The manager imports previous records before activation. Its N-1 bridge (#30273) presents the installation's live
state as `module.weekly-review`. Disabling stops the program but keeps the archive readable; re-enabling resumes
the same installation. A build without the built-in can run a verified official package. The manager still
serves the two archive reads after uninstall when the owner keeps the data. Only an explicit restore makes
that history available to the next installation.

### How to add a module

These steps move a feature of this repository into an in-tree module, and step 3 changes Core paths (the
registration in `server/internal/modules/all`, a `module <id>` line in `schema/module-classification.txt`). To add a
feature to a core-only install without changing Core code, write an extension instead:
`docs/extensions/core-only-features.md`, with the sample `sdk/examples/quicknotes`.

1. Pick the id from #13430 section 2 and check its manifest needs only slots the kernel serves; if it needs another,
   add the `Host` method and the kernel's support first, in their own PR, and update "Slots" above.
2. Create `server/internal/modules/<id>/` with `module.json` (validated by `schema/module.schema.json`), a `Module` whose
   `Info()` reads it and whose `Register` adds what it declares. Import only `modapi`, contract packages and the modules
   it needs (never one it only wants).
3. Add `server/internal/modules/all/<id>.go` with `//go:build !persona_without_<id> && !persona_core_only`, and
   `want_<id>_test.go` there under the same constraint, adding the id to `wantModules`. A module that runs as a
   built-in extension program provides what the core needs of it there too ("Provider seams").
4. In the core, replace each direct call with a question to the kernel (`s.modules`), and define what happens when the
   module is absent; test both.
5. Run the archguard tests, the tagged builds and `scripts/test/test_module_schema.py`.

## Clients

Each client documents its side in its own platform doc; these are pointers only. Across both Core and feature
modules, shared domain logic lives in the Go server while clients stay thin (`docs/architecture/server-first-logic.md`).

- **Apple** (#13432): `PersonaHostApp` with `PersonaModuleAPI` and `PersonaModule<Name>` packages. See `docs/apple/` (written with #13432).
  A module the hub may turn off declares `feature` = `module.<id>`; the app follows the rule agreed on #13844 (off only
  when the hello has the marker `modules` and lacks the flag; remembered per hub before the hello). See
  `docs/apple/ios.md`, "Modules" (#13849).
- **Android** (#13433): `:core:moduleapi` and `:module:<id>`. See `docs/android/` (written with #13433).
- **Web** (#13434, #13846): the module host `web/src/core/module-host.ts` and `web/src/modules/<id>/` serve routes,
  sidebar entries, chat slots, integration settings and card renderers. **Hide interface in this browser** lives in the
  detail for each registered Web module. The browser stores hidden module IDs in `persona.modules.off`. A core-only Web
  build can manage the server's built-ins and has no module display preferences. See `docs/web/web.md` ("Modules").

Web Labs admits temporary trials or a choice between stable and new implementations of one capability. A trial keeps
the stable default and a lossless rollback, and links a tracking issue with a plan to graduate or remove it. Put
permanent browser and advanced preferences in their owning Settings category. Keep irreversible changes, internal
debug controls and placeholder demos out of Labs. See `docs/web/web.md` ("Labs").

**Hub flags.** Every client switches modules on the hub's hello the same way (agreed on #13844): a module's `feature`
is `module.<id>`; a hub that publishes module flags also announces the marker `modules`; a module with a `feature` is
off only when the hello has `modules` and lacks the module's flag. No hello yet, or an older hub without `modules`,
leaves it on. An approved installed extension supplies its module's flag the same way ("Modules from extensions"
above): the clients see only `module.<id>`.

Every client reads the same manifest fields from `schema/module.schema.json`.
