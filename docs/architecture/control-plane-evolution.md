# Control-plane evolution

Who this serves: anyone changing the server's control plane — the hub, the manager process and the Assistant business tree — and the Agents that extract code from the large assistant root package. It records the namespace decision for that extraction, the membership test for what must stay in L0 Core, the domain-convergence and frozen-boundary rules, and the rolling-upgrade gates every move must satisfy. It decides direction; it moves no code itself. Tracking: #34788.

This is the server-side companion to [Core and feature modules](core-and-modules.md) and the
[architecture evolution guide](evolution-guide.md). Those documents define Persona Core and a feature module; this one
decides where the manager's in-process control-plane code lives while the assistant root package is shrunk.

## Decision: Plan X+ — slim in place, rename later

The control plane is evolved **in place**: `server/internal/assistant` is formally the Manager's control-plane business
tree, and its root package is reduced by extracting bounded contexts into subpackages of it. A new top-level
control-plane package tree (the proposed `controlplane` directory under `server/internal/`) is **not** created during
the current high-change period.

The reason is mechanical, not cosmetic. A new directory prefix adds no compile-time isolation by itself (that is held by
`depguard` and the binary dependency tests below), while introducing a second business tree would create a long-lived
split track, extra package-admission and guard work, and a permanent `assistant/` versus `controlplane/` duplication
for the hundreds of units still to move. Once the root package is small and the merge flow has quieted, a single
mechanical rename of the tree can be evaluated in one dedicated window, carrying the same guard and ledger updates this
document already requires. The option is kept open; nothing here promises the rename.

## 1. Namespace and plane ownership

The server namespaces keep one job each. A change that mixes these jobs is a layering defect even when it compiles.

| Namespace | Plane | Owns |
| --- | --- | --- |
| `server/internal/hub` and `server/cmd/persona-hub` | Hub | The gateway: authentication and client admission, connections and session index, receipts and delivery state, event fan-out and forwarding to the default manager, and push delivery. The hub is a communication center; it holds no assistant business logic. |
| `server/internal/manager` and `server/cmd/persona-manager` | Manager process shell | Service supervision and lifecycle, install/setup and native service management, and the host that links the module composition root `server/internal/modules/all`. At the baseline of this decision this is a small shell of about 3.2k production Go lines across 23 files; it is not a domain tree and must not be filled with business domains. The CLI surface is `server/internal/managercli`. |
| `server/internal/assistant` | Manager control-plane business tree | The main chat and logical sessions, Agents and supervision, tasks and to-dos, Inbox, approvals and safety decisions, settings, models and orchestration, scheduling and the assistant's bounded contexts. The root package only shrinks; extracted domains live in named subpackages. |
| `server/internal/node` and `server/internal/nodecmd`, `server/cmd/persona-node` | Device boundary | Everything that runs on a computer: local protocol endpoints, engine and session execution, device commands and the node composition root `server/internal/modules/all/node`. The node keeps its own dependency boundary and must not link the hub, the manager or the database. |
| `server/internal/proto`, `server/internal/rpc`, `server/internal/db`, `server/internal/upgrade`, `server/internal/devices`, `server/internal/extmgr` and the top-level `*wire` packages (`server/internal/assistantwire`, `server/internal/buswire`, `server/internal/meetingwire`, …) | Shared contracts and kernel | Wire and protocol types, RPC and database plumbing, the upgrade ledger and provider checks, manager-side device connections, the extension host, and the pure contract packages each plane shares. These stay plane-neutral and depend on nothing business-specific. |

`server/internal/assistant` is therefore **not** renamed into `server/internal/manager/<domain>`: `manager` is already
the lifecycle and composition shell and depends on the assistant tree to assemble it, so nesting business domains there
would invert the ownership and risk import cycles. Plan X+ keeps the process shell and the business tree as two clearly
named things inside the manager program.

### Isolation is enforced by guards, not by the directory name

A directory prefix such as a new `controlplane/` subtree under `server/internal/` does not, on its own, prevent an
import. The real boundary is enforced two ways:

- `server/internal/depguard` owns the allowlists (`HubOwn`, `Shared`, `HubExceptions`) the program tests read.
- The binary dependency tests prove the actual link graph:
  - `server/cmd/persona-hub/main_test.go` fails if `persona-hub` links anything outside `depguard.HubOwn`,
    `depguard.Shared` and `depguard.HubExceptions`, on every platform `depguard.Platforms` lists.
  - `server/cmd/persona-manager/main_test.go` fails if `persona-manager` links a hub-own package.
  - `server/cmd/persona-node/main_test.go` runs `go list -deps` for five target platform pairs and forbids
    `internal/hub`, `internal/assistant`, `internal/manager`, `internal/devices`, `internal/extmgr`, `internal/db` and
    the database drivers among others.

So moving a package under a different prefix changes where readers look; it does not change what the binary may link.
Any proposal that relies on a prefix for isolation must first add the matching guard and a negative test.

## 2. L0 Core membership test and pseudo-core exit

The membership question is one end-to-end test, not a filename or a package count:

> With every optional module disabled, the path **main conversation → Agents → task and approval → device and extension
> host → data reading and the permission baseline** must still run as a complete product.

This refines the product membership test in [Core and feature modules](core-and-modules.md) ("What Persona Core is") and
the authoritative classification in `schema/module-classification.txt`. It decides server-side extraction priority. A
capability is L0 when the owner cannot remove it without breaking that chain; everything else is a candidate to leave
the core boundary.

### What stays in L0

These are core because the chain cannot complete without them:

- The main conversation and its logical sessions: history, segmentation and the delete mutual exclusion.
- Agents: lifecycle and execution, receipts, the follow-up scheduler and supervision, plan/tool approvals and the
  safety and permission decisions.
- Core tasks and to-dos and the task board, including the frozen task domain described in section 4.
- Devices and connections (`server/internal/devices` and the node graph), and the extension host
  (`server/internal/extmgr`).
- The knowledge-base files and search, the `kb_*` read and search tools, settings submission and validation, the
  scheduling kernel and credentials.
- The **Inbox shell**: the ledger, visibility, read state, draft versions, send mutual exclusion and leases.
- The base conversation message cards and the approval/question cards that the core interaction path renders and acts
  on.
- The `feedwindow` read path and its cursors (the read projection many callers share).

### Pseudo-core candidates to extract and demote

The following live in the assistant tree today but are not required for the L0 chain. They move out of the root package
first into clear bounded-context packages, then behind ports and the module contract, and eventually to a built-in
module or a standalone/official extension where the extension-first policy applies. The migration grade is:

- **L1** — a bounded-context package behind a port, still compiled into the manager;
- **L2** — a built-in feature module behind `modapi` and the module switch (a `persona_without_<id>` build or the
  `modules` settings row);
- **L3** — outside the core build as a bundled standard extension or an official extension package over the public SDK.

Candidates, with their current homes on the baseline:

- The **Inbox AI value-add layer** — triage, suggestion, translation, automatic-agent and offer features — distinct
  from the Inbox shell that stays L0.
- **Collaboration groups** in `server/internal/collab` with `server/internal/collabwire`: already a top-level context
  with its own contract, a clean extraction candidate; the frozen organization/OKR graph is separate and stays put.
- **`views` pages and dashboards** under `server/internal/assistant/views`: the page and dashboard projections are
  pseudo-core, while the `views.Host` task-query surface is part of the frozen closure in section 4 and is not moved
  with the pages.
- **Topics and conversation topics** in `server/internal/assistant/topics` and
  `server/internal/assistant/conversationtopics`.
- **Dream and lab memory** in `server/internal/assistant/memorydream` and `server/internal/assistant/memorylab`,
  distinct from the knowledge-base core itself.
- **Captures** — the Core read plane in `server/internal/assistant/captures`; the write route and sort/file loop
  reached L2 as the optional built-in module `server/internal/modules/captures` behind `server/internal/captureshost`
  (tracking #35361).
- The **`space*` business flows** (for example `server/internal/assistant/spaceorder`,
  `server/internal/assistant/spacework` and `server/internal/assistant/spacestore`), which are workflows on top of the
  core space and permission primitives.
- **Subscription processing and UI** in `server/internal/subscriptions` and
  `server/internal/subscriptionsui`, on the extension-manager side of the event subscription model.
- **Meetings as an independent track** in `server/internal/meetings` and `server/internal/meetingsession`, reached through
  the `server/internal/meetingwire` provider seam and evolved on its own cadence.

Low-ROI reads may stay where they are for now; demotion is a direction, not a forced one-PR list.

### A move or a switch-off never takes data with it

When a candidate leaves L0, or its module is switched off or omitted from a build, the owner's existing data keeps the
guarantee in [Core and feature modules](core-and-modules.md) ("A module that is off keeps what the user has"): stored
items remain **listable, searchable and readable, byte for byte unchanged, with the same permissions**. What withdraws is
the module's routes, tools, cards, jobs and its new writes; the core read path never routes through the module's
provider. Off never deletes or rewrites, and retention stays the owner's setting.

## 3. Domain-convergence guardrails

Extraction is meant to reduce the root package's coupling, not to scatter it into more small packages.

- **Converge on bounded contexts.** Pulled-out logic and state go into a clear bounded-context domain package named for
  the ubiquitous language (approval/question cards, the Inbox shell, sessions and relay, scheduling, settings, models
  and orchestration, and so on). Do not create one-off flat micro-packages for a single helper or a single route. New
  direct child packages under `server/internal/`, `server/internal/assistant/` or `server/internal/node/` must be
  registered in `server/internal/archguard/testdata/internal_packages.txt` as `refactor-split` (naming the root package
  they split from) or `core-capability` (with owner approval cited as an issue or PR); the domain layer rules in
  `server/internal/CLAUDE.md` apply from the first line.
- **Order the work by dependency, not by file count.** For each domain:
  1. sink the port and contract first, so callers depend on an interface the root can satisfy;
  2. move pure logic and read-only projections next, with the package's own tests;
  3. only then take over writes per shared-state group, one writer at a time.
  Moving a shared state book and its locks before the port and read projection exist is the order that collides.
- **Serialize root-package changes per domain.** Different domains may proceed in parallel, but for one domain at most one
  pull request may modify the assistant root package at a time. The root `Service` is a large shared receiver with wide
  call edges, so two root-touching slices in the same domain merge into a compile-clean-but-wrong result more often than
  a textual conflict.
- **Mechanical ceilings that only shrink.** The prose rules above are enforced by `server/internal/archguard`
  (tracking #34788; Wave 10 #33387). Each long-growing root subtree has a static ceiling on its *admitted direct child
  production packages* — a child counts only when it directly contains a non-test `.go` file, so grouping dirs and nested
  `integration/` packages do not — plus a merge-base net-zero gate, so a PR cannot add a net new flat child even if
  it also edits the ceiling. The ceilings are the measured counts on `main` when the guards landed:
  `internal/assistant` 344 and `internal/hub` 31. Wave 10 re-based the `internal/node` guard from raw direct children
  (the W8-0 line of 49) to **canonical device domain groups**: the same group is recognized at its legacy top-level
  root (`internal/agentexec`, `internal/sessionexec`, `internal/hooks`, `internal/machineops`) and at its new
  `internal/node/<group>` home (for example `internal/node/execpolicy` and `internal/node/larkgate`), so the
  W10-1/W10-2 hybrid relocation counts once
  (ceiling 55 at W10-1a0). A coarse
  domain package is allowed only when it folds at least as many fragmented children; a convergence that lowers the
  count is what lowers the ceiling.
- **Boundaries follow cohesion and ownership, not a size cap.** Split a subpackage only when it forms a clear bounded
  context with high internal cohesion, low coupling to the root and a single business owner; do not split merely to
  bring a file or line count under a number. There is deliberately no mechanical per-package limit on files or lines
  and no grandfather list: a large, coherent package may stay together, while the flat-child ceilings and the
  one-helper micro-package rule still refuse fragmentation. Size is a signal to inspect coupling and ownership, not
  a threshold that forces a move. The retired 25-file / 6,000-line cap was removed by #35805 and reconfirmed by the
  Wave 10 decision (#33387, user-approved) so whole device domains can sink under `internal/node/<domain>`.
- **Carry violation baselines with the move.** A move that changes a package's recorded rule counts must not leave the
  baselines stale. Run `python3 scripts/test/name_freezes.py moves` to rewrite the source and target package lists along
  the packages moved since the merge base, and add a row to
  `server/internal/archguard/split_clusters_test.go` for each moved cluster so the moved parts cannot flow back into the
  root. Numeric size and violation baselines only go down; lower them in dedicated, coordinated baseline changes
  rather than silently in unrelated feature PRs, and never raise a baseline.

## 4. Frozen boundaries by call closure

A boundary is frozen by the **real call edges and the write closure**, not by a filename prefix or a directory name. A
file that looks unrelated by name can be inside a shared state closure; moving it anyway rewrites behavior and triggers
the upgrade ledger. The following closures are avoided during the migration unless a dedicated change follows the rules
below.

- **Task / to-do / oversight domain.** This closure includes, at minimum:
  - `server/internal/assistant/inbox_handle.go`, which handles Inbox events and hands work into `task/taskapp`;
  - `server/internal/assistant/directions.go`, the director/direction read path the task domain consumes;
  - `server/internal/assistant/views/host.go`, where `views.Host` exposes task queries and runs such as
    `RunTaskNow` and `OpenTaskPlansForSession`;
  - `server/internal/assistant/ask_todo.go`, `server/internal/assistant/ask_todo_choices.go` and
    `server/internal/assistant/acceptance_ask.go`;
  - `server/internal/assistant/task/taskapp` and the references its `inbox.go`, `handoff.go` and
    `task_terminal.go` make to `server/internal/assistant/inboxview` and
    `server/internal/assistant/inboxfollow`.

  Because `task/taskapp` depends on the `inboxview` and `inboxfollow` paths, those paths stay put for the duration of
  the freeze even though the rest of Inbox is extractable.
- **The upgrade freeze and its path ledger.** `server/internal/upgrade/testdata/retirements.json` anchors source files by
  exact path: across its `keep` and `items` providers there are **53 distinct Go file anchors** at the baseline of this
  decision, checked by `checkProviders` in `server/internal/upgrade/retirement_test.go`. These files are not moved
  during routine extraction. If one genuinely must move, do it in a separate pull request that is a Git rename with the
  content carried and high similarity, updates the ledger anchors in the same change, and requests upgrade review. Never
  bundle a ledger-anchored move into a domain extraction or an unrelated refactor.
- **Node and channel-externalization active areas.** The node engine, session and start paths in
  `server/internal/node` and `server/internal/nodecmd` are actively changing and keep their own composition root; the
  channel and meeting tracks already moving behind provider seams (for example the messaging and meeting channels) are
  likewise avoided as incidental move targets. Do not re-cut a package that another lane is actively externalizing.

The frozen closures are a sequencing constraint on extraction, not a claim that the code is permanent; they become
unfrozen through the same issue and review process as the task-domain work.

## 5. Seamless rolling-upgrade invariants (U1–U6)

Every extraction and every write-takeover release must keep the rolling-upgrade contract in the
[evolution guide](evolution-guide.md) and [rolling-upgrade compatibility](../protocol/rolling-upgrade-compatibility.md).
The invariants are hard gates for migration PRs:

- **U1 — Zero behavior and contract change in a move.** A relocation PR changes no wire shape, route, database schema,
  settings key, MCP tool name, prompt, i18n key or unit test expectation. It is not combined with a client-protocol
  floor raise or a database cutover in the same release.
- **U2 — Align to the source-measured compatibility window.** The values below are read from current code; the code and
  policy files are the source of truth, and this section must be updated if they move:
  - `server/internal/proto/features_protocol.go`: `Protocol = 1`, `MinClientProtocol = 2`;
  - `server/internal/upgrade/testdata/release-policy.json`: Hub database read/write window `[1, 2]`, Manager database
    window `[1, 1]`, `recommended_bridge` `v0.20.0`;
  - `server/internal/upgrade/hub-preflight.json`: `format: 1`.

  Old documents that still quote a protocol floor of 0 are stale and must not be used.
- **U3 — Move first, keep similarity high.** Prefer a pure `git mv`/rename-first change whose diff is the move, so rename
  detection and the retirement-ledger rename carrying work. Do not mix a rewrite, a signature change or a reformat into
  the move; those belong in a follow-up after the move is green.
- **U4 — Compatibility entries stay permanent.** The `personad assistant` subcommand remains the supported way to run
  the built-in manager (it is the `assistant` case in `server/cmd/personad/main.go`), the native systemd units and
  launchd labels keep their installed names, and `PERSONA_SPLIT_PROGRAMS=0` keeps the services on the combined
  `personad` program. See [server modes](../server/server.md) ("Programs") and
  [the upgrade guide](../operations/upgrade.md).
- **U5 — One writer, no dual writes, rollback by binary swap.** At any time a piece of shared state has exactly one
  production writer; a takeover never runs two writers that both persist. A code-only move rolls back by restoring the
  previous `.prev` binary beside the installed program, with no data rollback, because the move changed no schema or
  wire contract. The split-program update and `.prev` handling live under `server/internal/update`.
- **U6 — Rehearse the write takeover before release.** Every release that changes which component writes shared state
  runs the five-end N-1 bidirectional matrix, mixed Hub/Manager/Node versions, and an upgrade/rollback rehearsal on a
  desensitized copy of a real database: old version writes, upgrade, new version writes, roll back to the old binary,
  old version writes again, including the native systemd and launchd upgrade-and-rollback path. The N-1 gate and migration
  rules are in [N-1 compatibility](../operations/n1-compatibility.md) and the upgrade guide.

## Non-goals and revisiting the name

This decision does not rename `server/internal/assistant`, does not create the proposed `controlplane` subtree, does
not move any of the 53 ledger-anchored files, and does not change the module contract or the protocol window. The
mechanical rename to a control-plane tree is revisited only after the assistant root package is substantially smaller and the
change rate is stable; it would be one deliberate, well-tested rename PR with the guard, classification and retirement
ledger updates performed together.
