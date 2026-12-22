# Execution pools

An **execution pool** bundles member computers, one or more ordered `ExecutionSpec` candidates (`runtime`, `channel`,
`model`, `effort`, optional `launcher` alias, `speed`, and `permission_mode`), and an optional concurrency cap behind
one stable pool ID. It builds directly on [Execution spec](execution-spec.md) (`proto.ExecutionSpec`, managed
channels, and `ExecDecl.Judge`).

Server code: `server/internal/proto/execpool.go` (contract), `server/internal/execpoolhost` (seam),
`server/internal/assistant/execpool_layer.go` (core glue), and `server/internal/modules/execution-pools`
(`pools.go` storage and ledger, `resolve.go` cross-machine resolver, reservations, admission cap and `task_plan` hook,
`routes.go` HTTP routes, `topology.go` zones and project routes).

## Off by default: the execution-pools module

Pools are the opt-in built-in module `execution-pools` (`server/internal/modules/execution-pools`,
`modapi.OptInModules`; docs/architecture/core-and-modules.md "The switch"). A new hub runs without it: the model
configuration alone decides what an Agent runs on. The owner turns it on with the `modules` setting
(`{"enabled": ["execution-pools"]}` through `persona_settings`); like every module switch it applies at the next
manager start. A hub that already had saved pools keeps the module on.

While the module is off (`server/internal/assistant/execpool_layer.go`): every route below answers 404, `execution.pool_resolve` and
`execution.pool_reserve` are refused, a `task_plan` step or Agent start naming a `pool` fails with "Execution pools are
off", no pool caps admission, and the hello leaves out `execution_pools` and `execution_pool_reserve`, so the web app
hides the pools card. The saved pools, their state and the ledger stay stored and return when the module is back on.
The entity link routes are the core's and stay.

## Kinds and membership

- `kind: "node"` (default): stateful execution pool running Agent sessions on computers.
  - `member_mode: "auto_matching"` (default when `machines` is empty): dynamically includes every known computer that
    can run at least one non-blocked candidate of the pool.
  - `member_mode: "explicit"`: restricts scheduling to `machines` in declared order.
- `kind: "api"`: stateless direct-API inference pool without machine session affinity.

## Saved pools only

Pools are only the ones the owner saves in `execution.pools` (#18707). None is derived from `model_profiles` tiers,
`model_config.*` purposes or default slots, and pools never write model settings, so model configuration stays the
simple default and pools are an opt-in layer on top of it.

- A pool an older hub saved from a generated one keeps its `legacy_ref` as provenance; a client cannot set it.
- A generated pool nobody saved, and the `execution.pools.slots` record, are no longer read. The `model_config.*`
  records an older hub's slots wrote stay as ordinary model settings.
- A start or plan that names a pool ID or alias no saved pool has fails with "no such pool".
- **Undoable ledger**: every save, delete, or rollback records a rollback point (up to 10) in `execution.pools.ledger`
  and never stops running sessions.

## Resolution and sticky affinity

`POST /api/v1/execution/pools/resolve` evaluates `(machine, candidate)` pairs across eligible machines using
`ExecDecl.Resolve` and `CandidateHeadroomAt`, ranking viable (non-blocked) options deterministically:

1. Online computers ahead of offline ones.
2. Healthy or unknown quota headroom ahead of known exhausted (`H <= 0`) candidates.
3. `sticky_machine` hit when online, allowed, non-blocked, and not quota-exhausted (for retries and continuations).
4. Combination verdict quality (`allowed` before `notice`, native before bridged).
5. Declared candidate order. Within a candidate, known headroom ranks ahead of unknown headroom, higher values rank first, and machine ID breaks ties.

A candidate that names a `launcher` starts under that launcher and no other: the runtime and channel it leaves out
are the launcher's, and one it names must be the launcher's own. A save refuses a candidate that disagrees with its
launcher, and a launcher that no longer exists, or no longer agrees, blocks the candidate (the pool's next one is
tried). A project route that names a zone
or computers holds while nothing is there: the project then resolves to no computer, never to the rest of the pool.

`PlanTask.Pool` (`task_plan`) and `agent_start.pool` optionally name a pool ID or alias. When set, Persona resolves
the target computer and launch defaults from the pool, while explicit `launcher`, `model`, `effort`, `speed`, and
`permission` on the task still win. A `machine` the task names is where it runs: the pool chooses what runs there and
refuses a computer that is not one of its own; without one, the previous todo's machine (`continues`) is the
`sticky_machine` preference. A pool's task stays on the computer the pool chose (`machine_policy` is `fixed`): the load
and health detours choose among every computer, so a full computer queues the task instead. A candidate's
`permission_mode` becomes the mode the start asks for, the one the plan card shows; a continuation does not replace
it with its predecessor's. `agent_start` follows the same rules: the pool sees the start's directory (a project route
matches it) and the start stays on the pool's computer when its launcher fails the health check there. Pools with
`max_concurrent_tasks > 0` also enforce their concurrency cap through the admission gate (`withPoolLimit`), queueing
saturated plan tasks until a slot frees up. Explicit pools (`member_mode: "explicit"`) count concurrency only on their
member computers (matching `GET /api/v1/execution/pools`), whereas `auto_matching` pools count across all computers.
A pool's cap counts the work that pool started, never work another pool started on the same launcher
(`pool_owners.go`): a plan task or `agent_start` admitted through a pool owns its to-do (rebuilt from the plan task's
saved `pool` after a manager restart), and an HTTP start owns its session once the hub names it in
`execution.pool_release`. The admission group, autopull and the module's `active_tasks` all leave out work another pool
owns; work no pool started still counts against every pool whose launchers and computers it matches, so a forgotten
owner only makes a pool more careful. Global launcher groups count every owner, as before.
Pool caps stack alongside any global `assistant.admission.launcher_groups` entry rather than being shadowed by it, and
assistant starts claim both counters atomically. The launcher a pool chose is never swapped for another of the same kind
(`require_launcher`, also sent to the node): a computer without it refuses the start. The assistant's pool starts hold a
launcher the caller named the same way; `POST /api/v1/sessions` keeps its older rule for one the caller names (a missing
default-kind launcher gives way to one of the same kind there).
`POST /api/v1/sessions` with `pool` atomically resolves and reserves a slot through `execution.pool_reserve`
(gated on manager capability `execution_pool_reserve`), sharing the pool's `admission.groupClaims` counter with
assistant starts so concurrent HTTP and assistant starts cannot oversubscribe `max_concurrent_tasks`; full pools answer
`409 pool_saturated`. The hub releases the reservation via `execution.pool_release` on any early error, when the session
is linked/listed (or once an async start leaves `Starting`), and the manager automatically reclaims unreturned
reservations after their TTL (4 minutes) if the hub is lost. Older managers without `execution_pool_reserve` keep the
previous check-only `execution.pool_resolve` behaviour. Tasks that omit `pool` behave unchanged.

## Network device topology and extensions

- **Device Topology (`GET / PUT /api/v1/execution/topology`)** models pure infrastructure: network zones/groups
  (`zones`, e.g., `corp-lan`, `personal-mac`) and their member physical machines (which each expose machine-local L1
  runtimes and native logins).
- **Per-machine directory resolution & `POST /api/v1/sessions` routing**:
  - `POST /api/v1/execution/pools/resolve` accepts optional `allowed_machines` and `machine_dirs` (`map[machine]dir`)
    so callers and workspace extensions can resolve the selected machine's local working directory (`resolved_cwd`)
    without Core storing project or board concepts.
  - `POST /api/v1/sessions` natively accepts `pool` (allowing `machine_id` to be omitted), `allowed_machines`,
    `machine_dirs`, `sticky_machine`, and optional initial `parent` and `links[]`. The pool is the request's
    manager's (the one it names, an extension's own, else the default). Core resolves the target machine, launcher,
    model, effort, speed, permission mode, and `cwd` before launching on the node; `machine_id` is a hard constraint
    and `sticky_machine` a preference.
  - `parent` and `links[]` only add links, each under an id the manager mints, so a start never replaces a link.
    They take the role the graph's own writes take (a full device or an extension) and are kept together or not at
    all. The session runs either way: when they could not be kept, the answer carries `links_error` and the caller
    attaches them again through `/api/v1/entities/links`.
- **Peer Entity Graph (`GET/PUT/DELETE /api/v1/entities/resources` and `/api/v1/entities/links`)**:
  - Live `session:<machine>/<session>` nodes, peer `resource:<id>` nodes (`pr`, `issue`, `doc`, `branch`, `commit`,
    `link`, `note`), and extension-owned `ext:<namespace>/<id>` nodes are equal-class peers linked freely via typed
    edges (`parent`, `produced`, `references`, `fixes`, `continues`, `relates`) with cycle protection on `parent`.
  - Feature flags `execution_pools` and `entity_links` announce both capabilities, and extension tokens with
    `assistant.start_defaults` / `machines.read` / `agents.read` / `agents.control` scopes can read pools, resolve
    targets, and manage peer links.
  - The graph names sessions by id and carries notes about them, so its reads follow the session lists' rule
    (`docs/extensions/extensions.md`, "Never shown to extensions"): a token that is not a full device's is not shown a
    link with an end in a session hidden from it (a conversation by its own categories, another session by its
    space, one its computer does not list always), nor, in either list, a resource only such links name. Resources and links carry no owner: any token that may write the graph may replace or delete
    any of them.
- On managed gateway channels, per-model `edges` restrict which runtimes may execute a given model even when a pool
  route leaves `runtime` empty for late per-machine selection.

## Routes

| Route | Purpose |
| --- | --- |
| `GET /api/v1/execution/pools` | Saved pools with readiness, active tasks, slots, and rollback points |
| `GET /api/v1/execution/pools/{id}` | One pool by ID or alias |
| `PUT /api/v1/execution/pools/{id}` | Create or update a pool (full role, optional `revision` check returning 409 on conflict); `slots`, `rollback` and `resolve` are no pool's ID |
| `DELETE /api/v1/execution/pools/{id}?revision=` | Delete a saved pool (full role, 409 on stale revision) |
| `POST /api/v1/execution/pools/rollback` | Restore a rollback point (`{revision?}`, newest if omitted; full role) |
| `POST /api/v1/execution/pools/resolve` | Resolve a pool request (`pool`, `project?`, `sticky_machine?`, `allowed_machines?`, `machine_dirs?`, `spec_override?`) with `resolved_cwd` and diagnostics |
| `GET /api/v1/execution/topology` | Read network topology zones and legacy project routes |
| `PUT /api/v1/execution/topology` | Update network topology zones (full role, 409 on stale revision) |
| `GET /api/v1/entities/resources` | List peer resource entities (`?kind=`, `?uri=`, `?q=`) |
| `PUT / DELETE /api/v1/entities/resources/{id}` | Upsert or delete a peer resource entity (deleting removes dangling links); `status` is empty or one of `open`, `draft`, `merged`, `closed`, `done`, anything else is a 400 |
| `GET /api/v1/entities/links` | Query peer entity links (`?node=`, `?from=`, `?to=`, `?relation=`) with referenced resources inline |
| `PUT / DELETE /api/v1/entities/links/{id}` | Create, update, or delete a typed link between any two peer entities (`parent` enforces acyclicity) |

## Command line

`personad pool` is a thin client over the pool routes above (`server/internal/hubcli/pool.go`), for scripts, Agents
and owners on a terminal. It sends nothing the routes don't already take and changes no server behavior:

| Command | Route |
| --- | --- |
| `personad pool list [--kind node\|api\|all] [--json]` | `GET /api/v1/execution/pools`, node pools unless `--kind` says otherwise |
| `personad pool show <id> [--json]` | `GET /api/v1/execution/pools/{id}` |
| `personad pool resolve <id> [--model] [--effort] [--project] [--machine] [--json]` | `POST /api/v1/execution/pools/resolve`; `--machine` sets both `sticky_machine` and `allowed_machines` |
| `personad pool save <id> --file <path\|-> [--revision <n>] [--json]` | `PUT /api/v1/execution/pools/{id}`; the file is an `ExecutionPoolConfig`, an unknown field is refused before the hub is contacted |
| `personad pool delete <id> [--revision <n>] [--json]` | `DELETE /api/v1/execution/pools/{id}?revision=` |
| `personad pool rollback [--revision <n>] [--json]` | `POST /api/v1/execution/pools/rollback` |

It talks to the local hub (`hub.json`'s address and token, `PERSONA_LISTEN` first) unless `--hub <url>` and
`--token-file <path>` are given together; the local owner token is never sent to a URL from the command line. With the
module off the routes answer 404, and so does the command.
