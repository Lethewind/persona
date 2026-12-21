# Proposal: one WorkItem model for everything a conversation runs in the background

- **Status:** proposed 2026-12-19 (#35577). Document first; the decisions in section 9 are open.
- **Builds on:** the unified conversation-work counts of #29846 (`Session.Work`), the work-state model in `docs/assistant/agent-work.md`, the task dock in `docs/assistant/unified-entry.md`, and the server-first rule in `docs/architecture/server-first-logic.md`.
- **Covers:** the hub/manager projection and wire contract, the web reference client, iOS and Android parity. No runtime collection changes.

## Summary

A conversation's background work is currently described by four overlapping collections (`Background`, `Subagents`, `Workflows`, child sessions), and the same execution unit appears in several of them. Clients therefore count it differently and can show different numbers in the header chip, the activity panel and the session list. The owner cannot tell what "N background tasks running" refers to: a shell command, a Monitor, a workflow, or a subagent conversation.

This proposal adds one server-projected **WorkItem** model: a closed kind enum (`agent` / `command` / `monitor` / `workflow`), a separate carrier attribute, and one state vocabulary. The hub already aggregates these sources into four counts (`running` / `needs_you` / `failed` / `done_recent`) in `server/internal/assistant/convwork/`; the change extends that aggregation from counts to items, performs identity dedup once, and derives every count from the same item set. Clients render one total chip and one grouped panel, while the existing subagent strip and folded child cards remain reading navigation over the same items.

## 1. Problem

### 1.1 Four collections, one concept

`proto.Session` carries the following in `server/internal/proto/session.go`:

| Collection | Shape | What it holds |
| --- | --- | --- |
| `Background []BackgroundTask` | `server/internal/proto/workflow.go` | Live background tasks; `Kind` is `shell` / `agent` / `monitor` / `workflow`; includes `Daemon` services and `RunID` for workflow rows |
| `Subagents []Subagent` | `server/internal/proto/workflow.go` | Agent/Task-tool children with their own transcript `<parent>@<id>` |
| `Workflows []Workflow` | `server/internal/proto/workflow.go` | Workflow runs with phases, agent counts and status |
| Child sessions | session rows with `is_subagent` / `parent_session_id` / `folded_under` | Runtime child threads (Codex, Paseo, …), independent rows folded into the parent chat |

Retained outcomes add a fifth source: `background_ended []BackgroundTask` on `Session.Hierarchy` (`server/internal/proto/session_hierarchy.go`; finished shell/Monitor outcomes from the last day, bounded per runtime: Antigravity rows keep up to `agy.BackgroundEndedLimit` (20), so no client may assume a fixed bound).

### 1.2 The same unit is counted several times

- A native background subagent is both a `Background` row with `kind: "agent"` and a `Subagents` row.
- A workflow run is both a `Background` row with `kind: "workflow"` (when the hub lists it there; its `ID` equals the `Workflow.TaskID`) and a `Workflow` row sharing the same `RunID`.
- A runtime child thread is both a child session row and, depending on the runtime, a background task or subagent projection.
- `Background` also contains `Daemon` services that outlive the turn and do not block it; `Session.BlockingBackground()` filters them out.

The web client already papers over some of this. `otherBackground` in `web/src/lib/workflow-reads.ts` drops workflow rows from `Background` when `Workflows` is present, and `backgroundCount` uses the `background_count` scalar on hubs that advertise the `waiting` flag and otherwise recomputes `otherBackground(s).length + runningWorkflows(s).length`. `web/src/views/chat/BackgroundPanel.tsx` merges loops, workflows, background tasks and ended outcomes into sections at render time. The scalar contract in `web/src/lib/types.ts` carries four overlapping counts (`background_count`, `running_subagents`, `running_workflows`, `background_tasks_count`) with comments explaining which one excludes what.

The current `backgroundWork` helper in `web/src/lib/background-work.ts` still merges native agents and runtime child sessions with `Math.max(own, runningChildren(session))` (its comment says a Paseo parent may list the same units as background agents, so the larger count stands rather than their sum). None of these rules is authoritative in one place, so the chip, the panel and the fleet list can disagree.

The hub's own dedup is coarse too. `backgroundBucket` in `server/internal/assistant/convwork/convworkapply/apply.go` drops **every** `Background` row of kind `agent` as soon as **any** `Subagent` is running, and every `workflow` row as soon as any `Workflow` is running. It matches by presence, not by identity, so two background agents with one listed subagent count as one. Per-unit identity (section 4) replaces this rule.

### 1.3 The wording collapses three axes

"Background task" mixes:

1. **What it is** — a command, a monitor, a workflow, or an agent with a conversation.
2. **How it is reached** — an output file, a transcript, or a session row.
3. **What state it is in** — running, waiting, needing the owner, failed, finished recently.

"Background" describes how the work was started (`run_in_background`), not what kind of thing it is. Using it as the category name is the source of the confusion.

## 2. Goals and non-goals

**Goals**

- One identity and one row per execution unit, across all runtimes.
- One closed taxonomy the clients render from; clients never derive counts by merging collections.
- The chip, the panel and the session list show the same numbers with the same state words.
- The owner can tell at a glance whether a running unit has a conversation to read or only output to inspect, and can reach it in one tap.
- Additive wire change with rolling-upgrade compatibility; old hubs and old clients keep working.
- Server-first per `docs/architecture/server-first-logic.md`: identity, dedup, counts and state buckets are core product truth.

**Non-goals**

- No change to the todo / task-dock / task-board model in `docs/assistant/unified-entry.md` and `docs/assistant/todos.md`. Todos stay their own lifecycle; they already participate in the `convwork` totals.
- No change to runtime collection or transcript parsing. The node keeps reporting the facts it reports today.
- No visual redesign. Every surface uses the existing design systems and localization resources.
- No new stop/cancel capability in this proposal; it only surfaces controls that already exist (stop a task / subagent / workflow).

## 3. The model: three axes, not one category

### 3.1 Kind (closed enum)

```
WorkItemKind = "agent" | "command" | "monitor" | "workflow"
```

| Kind | Meaning | Has its own conversation | Typical open action |
| --- | --- | --- | --- |
| `agent` | A subagent the conversation launched (Agent/Task tool, Codex child thread, Paseo agent, an agent inside a workflow) | Yes | Open its transcript / folded card |
| `command` | A background shell command | No | Open output / command detail |
| `monitor` | A Monitor with an event stream and optional expiry | No | Open events / output |
| `workflow` | A workflow run; an orchestration layer over child agents | The run has detail; its agents do | Open run detail (phases, agents) |

The wire already uses the same four strings as `BackgroundTaskKind` (`shell` is the legacy spelling for a command). The proposal keeps `shell` on the wire for `BackgroundTask` and introduces `command` only on `WorkItem`; the adapter maps `shell → command`. An unknown kind stays a raw string on JSON round-trip, matching the existing `WorkPhase` convention, so a newer kind does not break an older client.

**Why `workflow` is its own kind.** A workflow has two layers the other kinds do not: run-level progress (phases, `AgentsStarted/Done/Failed/Running`) and the child agents it fans out to. Collapsing it into `agent` would lose the run row and force the panel to invent grouping. The run is one item; its agents are `agent` items linked to it by `parent_item_id`.

### 3.2 Carrier (an attribute, not a kind)

`carrier` says how the item is opened:

- `transcript` — a readable agent transcript (`<parent>@<agent id>`).
- `session` — an independent session row (runtime child session, possibly on another machine).
- `output` — a command/Monitor output file or bounded output.
- `run` — a workflow run detail view.

A child session is therefore **not** a kind: it is the `session` carrier of an `agent` item. This removes the current "background session vs subagent session" ambiguity — every child session that does work for the parent is an `agent` WorkItem whose carrier is `session`.

### 3.3 State (one vocabulary)

Reuse the `convwork` buckets and `WorkState` semantics:

```
WorkItemState = "running" | "waiting" | "needs_you" | "failed" | "done"
```

- `running` — active (including a workflow with running agents).
- `waiting` — alive but blocked on something external or idle (the existing `BackgroundWaiting` distinction).
- `needs_you` — a question, plan or permission card is pending.
- `failed` — exited non-zero or reported failure.
- `done` — finished within the retention window (the `done_recent` bucket).

The mapping from today's facts is deterministic and lives in the adapter: task `status` / `exit_code`, `Subagent.Running`, `Workflow.Status`, the node's background-wait flag, and the interaction/card ledger for `needs_you`.

Item states and the four `convwork` buckets (`server/internal/assistant/convwork/bucket.go`) are one vocabulary with one extra split. `waiting` is shown separately but counted as `running`:

| `WorkItemState` | `convwork` bucket | `Work` field |
| --- | --- | --- |
| `running` | `BucketRunning` | `running` |
| `waiting` | `BucketRunning` | `running` |
| `needs_you` | `BucketNeedsYou` | `needs_you` |
| `failed` | `BucketFailed` | `failed` |
| `done` | `BucketDoneRecent` | `done_recent` |

## 4. Identity and deduplication

Each WorkItem carries one stable `id` scoped to the conversation plus the native references needed to open it:

```json
{
  "id": "agent:a1b2…",
  "kind": "agent",
  "state": "running",
  "title": "Inventory export declarations",
  "started_at": "…",
  "updated_at": "…",
  "ended_at": null,
  "carrier": "transcript",
  "refs": {
    "task_id": "b85polnoj",
    "agent_id": "a1b2…",
    "session_id": "<parent>@a1b2…",
    "child_session_id": "…",
    "run_id": null
  },
  "parent_item_id": null,
  "actions": ["open", "stop"]
}
```

The `refs` object is the dedup key material. The hub resolves one item per unit using the correlation already present in the wire:

- shell/monitor: `BackgroundTask.ID` (`task_id`).
- native agent: `BackgroundTask` id ↔ `Subagent.ID` / agent id ↔ `Subagent.SessionID` (`<parent>@<id>`).
- workflow: `BackgroundTask.ID` and `BackgroundTask.RunID` ↔ `Workflow.TaskID` and `Workflow.RunID` (the background row's `ID` is the workflow's `TaskID`; `BackgroundTask` has no `TaskID` field).
- runtime child session: child session row `parent_session_id` (+ `parent_machine_id`) ↔ the matching `Subagent.SessionID` or background agent reference.
- workflow child agents: linked by the workflow journal's agent ids and `parent_item_id`. `Workflow.Agents` keeps at most `WorkflowAgentsMax` (the latest), so child items can be a subset; the run item's `AgentsStarted/Done/Failed/Running` stay the complete counts.
- todo-dispatched child session: a child session whose origin todo belongs to the same parent is already counted by that todo. Today `fleetinventory.Fold.TodoLinked()` subtracts these from the child counts before `convworkapply.DecorateAt` adds them. The item set keeps the `agent` item (it is still a conversation to read) but marks it todo-linked, and the totals skip it (section 5).

The dedup rule is **merge by strongest reference, never count twice**: when two sources describe the same unit, the item keeps the union of refs and the richest state (e.g. a `needs_you` card wins over plain `running`). Unresolved references stay separate items rather than being guessed; the adapter logs a defect-class metric for correlation misses so the key set can be tightened from real corpora.

`id` is derived from the canonical native key (for example `agent:<agent_id>` or `task:<task_id>`), not a random value, so the same unit keeps its id across pushes and clients can reconcile rows without re-keying.

`carrier` and `refs` are not independent: each carrier needs a specific reference (`transcript` needs `session_id`, `session` needs `child_session_id`, `output` needs `task_id`, `run` needs `run_id`). On the wire `refs` stays one flat object, so old clients ignore fields they do not know. In the domain slice, the carrier is a closed sum type and each case holds exactly the references it needs, so an item that says `run` without a `run_id` cannot be constructed.

## 5. Where the projection lives

The `convwork` package in `server/internal/assistant/convwork/` already owns the closed bucket set and the four totals, with the adapter in `server/internal/assistant/convwork/convworkadapt/work.go` converting to `proto.WorkState`. Per the server domain rules in `server/internal/CLAUDE.md`, the item set belongs in the same core slice:

- a domain value for a work item (unexported fields, parse/new/restore constructors, `Accept(visitor)` / `Wire()` only);
- the closed kind/state sets;
- a collector that takes the session facts and the manager's card/todo facts and yields items plus totals;
- the adapter that emits the wire DTO.

The totals become a **derivation of the item set** (plus todo units, which remain outside the item list in v1). Each item is counted through the bucket mapping in section 3.3, under two rules:

- **Top-level items only.** An item with a `parent_item_id` (a workflow's child agent) does not add to the totals; its run does. A workflow with three running agents counts once.
- **Todo-linked items are skipped.** Their todo already counts them (section 4), which keeps today's `TodoLinked` dedup.

There is **one counting path**. The fleet list rows that carry `Session.Work` run the same collector as the `/work` endpoint and keep only its totals; they do not encode items. `Totals.Add(Bucket)` stays the accumulator inside that collector, and todos enter it as bucketed units the way they do today. No second path computes counts from the raw arrays. This is what guarantees the chip and the panel cannot disagree.

The hub-only communication boundary and the manager split in `docs/server/architecture.md` are respected: collection stays where session facts are assembled (node builders report; the manager/hub decorates fleet rows), and correlation is a pure function over those facts, unit-tested with real-shaped fixtures.

## 6. Wire contract

### 6.1 List payloads: counts only, unchanged shape

`Session.Work` already carries the four counts and `Session` has a documented allocation size-class budget (see the comment near `BackgroundWorking` in `server/internal/proto/session.go`). No item arrays are added to `Session`. The existing scalars (`background_count`, `running_subagents`, `running_workflows`, `background_tasks_count`) remain for rolling upgrade; new clients prefer `Work` counts and the item endpoint.

### 6.2 Item endpoint

Add a read endpoint for one conversation:

```
GET /api/v1/sessions/{mid}/{sid}/work
```

Response:

```json
{
  "items": [ /* WorkItem, ordered as below */ ],
  "generated_at": "…",
  "revision": "…"
}
```

`items` are ordered by `started_at`, oldest first, with ties broken by `id`; a workflow's child items follow their run. Sections and in-section order are client presentation (section 7.1). `revision` is an opaque fingerprint of the item set, not a counter: equal values mean the lists are the same, so a client can skip re-rendering. The projection is stateless, so a fingerprint needs no stored sequence.

The endpoint is a projection over the same session snapshot the chat already has; it proxies to the node when the hub lacks the detail and overlays manager facts (cards, todos, child sessions) exactly as `GET /api/v1/sessions/{mid}/{sid}/info` does. It is fetched when the panel opens and refetched while the panel stays open whenever that conversation's session row changes.

Alternative considered: embed `work_items` in the session detail/info response. Rejected for v1 because detail payloads are already large and the panel is the only consumer; a separate endpoint keeps list pushes small and lets the panel load lazily. This is decision D3 in section 9.

### 6.3 Compatibility

Per `docs/protocol/rolling-upgrade-compatibility.md`:

- additive endpoint and additive fields only; older hubs return 404 and clients fall back to today's merged arrays;
- older clients ignore the new endpoint and unknown `WorkItem` fields;
- the old `Background` / `Subagents` / `Workflows` fields are not removed in this proposal; retirement follows the `internal/upgrade` ledger after all supported clients consume the projection;
- generated wire models and the session size-class baseline are regenerated/updated; the schema consistency and wire tests must pass.

## 7. Client surface

### 7.1 One chip, one panel

- The chat header shows **one** activity chip for runtime work: a total of active items (running + waiting + needs-you), with a small kind composition only if space allows (decision D1). The loop chip stays separate because a `/loop` is a schedule, not a work item.
- Tapping opens one panel with sections: **Needs you** first, then **Running** grouped by kind (`Subagents` / `Commands & monitors` / `Workflows`), then **Finished recently**. Each row shows the kind mark, title, state word, elapsed/duration, and the action the carrier supports: open conversation, open output, or open run detail; where a stop control already exists, it is offered on the row.
- The web reference is `web/src/views/chat/BackgroundPanel.tsx`, which already has the right section skeleton; it switches from client-side merging of three arrays to consuming the endpoint (with the old merge as the fallback for old hubs). The pure section/order logic stays in `web/src/lib/` with unit tests.

### 7.2 Navigation strips stay, but share identity

The reading-navigation surfaces are **not** the inventory panel and keep their place:

- Apple: ordinary unhosted chats on iPhone, iPad and Mac show the one-line `HeaderStatusLine` (defined in `apple/Persona/Views/Session/SessionPanes.swift`, wired as `statusLine` in `apple/Persona/Views/Chat/ChatView.swift`). The chip row `AgentStrip`, also defined in `SessionPanes.swift`, is used only in hosted headers (`ChatView.hostedAgentStrip`, `host != nil`, e.g. a task's sheet) and its chips switch which transcript is on screen.
- Web: there is no `AgentStrip` component; subagent transcripts open in `web/src/views/chat/SubagentPanel.tsx` (the side panel driven by `web/src/lib/subagent-link.ts`), and inline `SubagentCard` / `ChildSessionCard` cards in the chat are the inline reading surface.

Their rows are the `agent` items of the same projection, keyed by `WorkItem.id` / refs. (`apple/Persona/Views/Chat/BackgroundActivitySheet.swift` is a different surface: the sheet of a conversation's completed silent rounds, not the subagent strip.) The folded child-session cards in the chat remain the inline reading surface; the panel is the inventory. This separates "what is running and what do I do about it" (panel) from "which conversation am I reading" (strip/panel/cards).

### 7.3 Session list and state language

Fleet rows keep using `Session.Work` counts and the unified agent state in `docs/protocol/agent-states.md`. The list shows the same needs-you / working / failed language the panel uses; tapping a row opens the conversation and the panel if work is active. No new list columns.

### 7.4 Wording and localization

"Background" remains the mechanism word in tool-level badges ("background · running") and in technical contexts. The category names are user-facing strings shipped through the localization resources in `docs/protocol/i18n.md` (`en`, `zh-Hans`, `ja` together):

- `agent` → "Subagent" / "子 Agent" / "サブエージェント" <!-- i18n-ignore: localization target strings -->
- `command` → "Background command" / "后台命令" / "バックグラウンドコマンド" <!-- i18n-ignore: localization target strings -->
- `monitor` → "Monitor" / "监控" / "モニター" <!-- i18n-ignore: localization target strings -->
- `workflow` → "Workflow" / "工作流" / "ワークフロー" <!-- i18n-ignore: localization target strings -->

The chip label is a count ("3 running"), never the ambiguous "background tasks" as a category name.

## 8. Rollout and verification

**Phasing**

- **P0 (this PR):** RFC, taxonomy, identity rules, decisions closed. No code.
- **P1 server:** `workitems` domain slice under `convwork` (or a sibling core slice), collector + dedup, `GET …/work`, item-derived totals, wire generation, tests with real-shaped fixtures for every source and correlation case. The route is registered in `server/internal/hub/session_routes.go` and pinned in `server/internal/hub/testdata/hub_routes_allowed.txt`; `server/internal/hub/testdata/route_scopes.txt` (checked by `TestRouteScopes`) records the access decision for it. The PR makes two access decisions explicitly:
  - **Read-only role.** If the read-only role may call it, as it may call `…/info`, the pattern joins `readOnlyRoutes` in `server/internal/hub/httpauth/scopes.go`.
  - **Extensions.** A route with no scope entry is for full credentials only and needs nothing more. To open it to extensions, give it a scope from its domain's own file `server/internal/extwire/<domain>_scopes.go` through `addRouteScopes`. The `RouteScopes` literal in `server/internal/extwire/scopes.go` and its golden `server/internal/archguard/testdata/central_lists/extwire_route_scopes.txt` are frozen and take no new key (`docs/server/architecture.md`, "Registering a domain's entries"). Also wrap the handler in `extensionReadable` and add its entry in `server/internal/hub/extension_reach_test.go` (`TestEveryExtensionRouteIsBounded`).

  The `server/internal/assistant` tree (including `convwork`) is classified `core` in `schema/module-classification.txt` under the `classified core go server` rule in `schema/core-paths.txt`; module-owned directories such as `server/extensions/<id>` are the exception and stay outside the core-change gate. The implementation PR therefore carries the `core-change` label and answers the three extension-first questions per `CLAUDE.md`.
- **P2 web:** panel consumes the endpoint with the legacy fallback; chip and strip keyed by item id; unit tests for ordering/grouping/counts; light/dark screenshots.
- **P3 iOS / Android:** parity sheet and chip; iOS simulator screenshots light/dark (including watch if the chip appears there), Android shots via the standard script.

**Acceptance criteria**

1. A session with one native background subagent, one shell command, one Monitor and one workflow shows exactly four items and the chip says 4; the workflow's child agents are linked, not counted as separate top-level runs.
2. The same subagent present in `Background` and `Subagents` produces one item; a Codex child thread present as a session row produces one `agent` item with carrier `session`.
3. `Work.Running` (and the other counts) equal the item-derived counts plus the documented todo contribution; no client computes a merge.
   - A workflow with three running child agents adds 1, not 4.
   - A child session dispatched by a todo of the same parent counts once (through the todo), while still listed as an `agent` item.
   - Two background agents with only one listed `Subagent` count as two (regression for today's presence-based `backgroundBucket`).
   - A fleet list row and the `/work` endpoint for the same snapshot report equal totals.
4. A failed task and a needs-you card surface in the correct section and list state.
5. Old-hub fallback: against a hub without `/work`, the web panel renders via today's arrays and tests cover the fallback.
6. `scripts/test/test_doc_paths.py`, `test_doc_sections.py`, `test_doc_wire.py`, privacy scan, server domain tests and web tests pass; UI changes have light/dark screenshot evidence in the PR.

## 9. Decisions to close

- **D1 — Chip composition.** Recommend: total active count only; kind composition appears in the panel and as a tooltip/accessibility label. Alternative: small per-kind icons in the chip.
- **D2 — Workflow as its own kind.** Recommend yes (section 3.1). Alternative: fold into `agent` with a parent grouping.
- **D3 — Wire shape.** Recommend dedicated `GET …/work` endpoint (section 6.2). Alternative: embed items in session info/detail.
- **D4 — Todos in the item list.** Recommend no in v1: todos stay in the task dock; they remain in the aggregate totals. Alternative: include them as a fifth `todo` kind with an open-task action.
- **D5 — Retention window.** Recommend reusing the `done_recent` 24-hour manager window for the Finished section, with the node's `background_ended` retention as the source for shell/Monitor outcomes. That retention is bounded per runtime (section 1.1), so the section can show fewer finished commands than ran in the window; the panel says so rather than implying the list is complete.

## 10. Related

- #29846 — backend unified conversation-work counts (merged).
- #35577 — this proposal's issue.
- #5044 — stop one running subagent from a session.
- #5045 — draw subagents as web-style task cards on iOS/Android.
- #5047 — keep a running subagent/workflow card outside the folded summary.
- `docs/assistant/agent-work.md` — work phase and triage model.
- `docs/assistant/unified-entry.md` — task dock and the three-layer conversation structure.
