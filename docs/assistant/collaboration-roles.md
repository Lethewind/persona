# Collaboration roles and turn checkpoints

Two Labs trials extend a task and a session without changing the defaults: **Collaboration roles** gives a task an
ordered, durable multi-role stage pipeline and an in-task role hot-swap; **Workspace checkpoint rewind** restores a
turn's working tree from its hidden Git ref after the conversation was rewound. Both are off until the owner turns them
on in Settings › Labs, and while off they make no request and change no screen or menu.

## Collaboration roles (Labs `collaboration_roles`)

### The document

One `todo_role_pipelines` row per to-do (`server/internal/db/migrations/manager`), a JSON document served by the
manager:

```json
{
  "todo_id": "todo_…",
  "stages": [
    {"id": "investigate", "kind": "investigate", "role": "@codeinsight", "readonly": true, "contract": {"artifact": true}},
    {"id": "implement", "kind": "implement", "role": "@dev", "worktree": true, "contract": {"commit": true}},
    {"id": "review", "kind": "review", "role": "@review", "contract": {"commit": true, "verdict": true}}
  ],
  "max_rework_rounds": 2,
  "state": "running",
  "current": 1,
  "rework_rounds": 0,
  "attempts": [],
  "reworks": [],
  "hot_swaps": []
}
```

The catalog (`GET /api/v1/assistant/collaboration-roles`) is a read-only projection of the live worker roles of
`GET /api/v1/model-roles` (Settings › Models › Collaboration roles). Those roles are the one source: each entry's
`@handle`, display name, description, delegation mode, read-only constraint, real launcher/runtime/channel/model/
effort and ordered candidate chain all come from it, and the system `@supervise` role is left out because it cannot
be dispatched. Nothing is hardcoded per handle. A stage's defaults follow its kind: investigate is read-only and
hands on an artifact; implement isolates the worktree and hands on a commit; verify hands on a verdict; review names
the exact commit and a `pass` or `changes` verdict.

A worker role may carry optional stage defaults of its own (all omitted by older clients, and omitted means "follow
the handle and kind"):

| Field | Meaning |
| --- | --- |
| `pipeline_kind` | The stage kind this role takes in a pipeline: investigate, design, implement, verify, review or custom. |
| `pipeline_worktree` | Run the stage in its own worktree. An implement stage takes one unless the role sets this to false; the server writes false when the role is read-only or the kind is review/verify. |
| `pipeline_contract` | The default contract: `artifact`, `commit`, `verdict` and/or `summary`. Empty follows the kind. |

Without them, a handle names its defaults: `codeinsight` investigates, `review` reviews, `qa`/`verify` verify,
`architect`/`design` design, another read-only role investigates, and another writable role implements in a worktree.
These defaults apply to the pipeline projection only; the role's stored `readonly` remains its hard dispatch
constraint everywhere.

The retired `PUT /api/v1/assistant/collaboration-roles` and the `collaboration_role_catalog` settings field stay for
N-1 clients. The PUT accepts the old body and answers the projection without storing a second catalog; the settings
field decodes and is written back untouched but is never read as a role source.

### Where it appears

A task with a pipeline shows one quiet stage line at the top of its chat (TaskPanel, the standalone Agent page and the
task detail). A task without a pipeline draws nothing at all: no banner, no empty state and, when the task list
already says it has none, no loading strip and no pipeline request. The plan card keeps the "single Agent / role
pipeline" choice, and `task_plan.role_pipeline` can start one directly.

When the current stage's Agent of an active pipeline stops without a receipt (cut off by an error, held by a usage
limit, or never started), the stage line, the compact rail and the direction card say the task's own status in the
task's word and tone, as the task's row and header do, and mark that stage stopped. The document itself stays
`running`: nothing is inferred from an Agent stopping, and the pipeline's own word returns when the Agent continues.

Upgrading an open single-Agent task by hand is a low-frequency secondary action: with the Labs switch on, its `⋯`
menu offers **Run as a role pipeline…**, which opens a dialog with the stage composer. If the task already has a
running Agent, the dialog explains that Stage 1 goes to that same Agent by default unless an Ensemble Agent is
selected. There is no permanent button in the chat header.

### Personal Agents in a pipeline

In the Web stage composer, choose a role, then reopen its menu and pick a new or existing writable
conversation under **Ensemble**. A paired owner can search longer lists by name. Choosing the same role
again restores its configured runtime without resetting the contract. The optional
`personal_agent` field identifies the account by `account_id` and optionally a `session_key`. It changes the
executor, not the role or its evidence requirements. Stages requiring an isolated local worktree, including
implementation, stay on terminal Agents. A read-only instruction in a personal conversation is not a local
filesystem sandbox. Only share material the chosen service should see.

The composer reads `GET /api/v1/assistant/collaboration-roles?personal_agents=1` separately so discovery cannot
hold up ordinary role selection. The manager checks availability against the live connector again before sending.
A paired owner's direct start can initiate the first turn. Later stages and plan starts wait for **Send to Agent**
unless the existing session has a background follow lease. This action posts the displayed `expected_revision`
to `POST /api/v1/todos/{id}/pipeline/dispatch`. The connector still makes the final authorization and confirmation
decision. Neither a saved device ID nor a fallback terminal can authorize a later turn.

Each turn hands over the task title, bounded notes, stage instructions and relevant previous evidence. The manager
stores the dispatch before sending, polls the chosen session and accepts only a complete assistant JSON receipt
with the matching turn ID. A normal chat reply, a stale turn or an idle status cannot pass a stage. The same
contract, commit check, rework budget and supervisor review apply. A role switch keeps the conversation but retires
the old turn; a cancellation stops tracking without deleting the conversation. If delivery is uncertain, check the
conversation before retrying. No receipt within 24 hours moves the pipeline to Needs you.

### Receipts and progression

An agent reports a stage with `report_to_supervisor`: `head` (a full 40- or 64-character commit SHA) for implement and
review, `artifact_ref` for investigate, and `verdict` (`pass` or `changes`) for review. A review must name the exact
commit the implementing stage reported. A receipt is accepted only when the stage's contract holds; an accepted
non-final stage advances the pipeline and the next stage's prompt is sent to the agent already working the task. The
final review's `pass` moves the pipeline to `pending_review`; nothing is inferred from an agent merely stopping.

A review's `changes` sends the work back to the previous stage, at most `max_rework_rounds` times, carrying the review's
findings, the commit and the summary. At the cap, or on a blocked report, the pipeline moves to `needs_user`.

The same transitions are available over REST for apps and tests:

| Route | Meaning |
| --- | --- |
| `GET /api/v1/todos/{id}/pipeline` | the document, 404 when none |
| `POST /api/v1/todos/{id}/pipeline` | create it (the default Bug Fix template from the task screen uses this) |
| `POST /api/v1/todos/{id}/pipeline/receipt` | one stage receipt; answers the decision |
| `POST /api/v1/todos/{id}/pipeline/hot-swap` | switch the current stage's role in place |
| `POST /api/v1/todos/{id}/pipeline/cancel` | stop it |

Every write is compare-and-set on the row's revision, so a receipt based on a stale view is refused (`pipeline_conflict`)
and retried once. The document survives a Manager restart because the row is the state.

### Read-only parallel verification group (optional)

A `review` or `verify` stage may widen into a read-only fan-out: set `parallel_roles` to two to four unique
`@role` handles from the same `/model-roles` catalog. This is an opt-in primitive for high-risk changes; every other
stage, and every stage without `parallel_roles`, stays on the single-role path described above. Validation refuses
fewer or more than two to four roles, duplicates, unknown roles, a non-review/verify kind, a worktree, and a
parallel stage without an earlier commit-producing stage. Each seat is forced `readonly=true` and `worktree=false`,
even when its catalog role is writable, and the stage's contract requires the commit and verdict.

The stage persists one strongly typed `verify_seats` entry per seat:

| Field | Meaning |
| --- | --- |
| `role` | The seat's `@role` slug. |
| `state` | Closed set: `pending`, `running`, `passed`, `changes` or `failed`. |
| `session_id`, `machine_id` | The independent read-only session and computer the seat runs on. |
| `head` | The exact upstream commit SHA the stage locked when it entered; every seat must name this same full SHA. |
| `summary`, `findings` | The seat's conclusion and its blocking findings/evidence. |
| `started_at` | When the read-only session started, anchoring the bounded timeout across restarts. |

When the pipeline advances to the stage it locks the commit the preceding commit-producing stage accepted
(`last_produced_head`) on every seat, releases the previous stage's Agent, and starts one independent session per
seat concurrently through the unified `/model-roles` resolution: each seat uses its role's real launcher, runtime,
channel, model and effort, is forced into `capability=readonly` with `enforce_readonly=true` (wire `permission_mode=plan`
for older-node compatibility; on Claude the node launches in `default` (ask) mode under its fail-closed default-deny
`PreToolUse` `readonlyguard` while keeping `PermissionRequest` / hub capability rules as a second gate, and Codex keeps
its read-only sandbox), and receives the English
single-source seat prompt naming its own `@role` and the exact commit SHA. Each seat is persisted and linked to the
to-do as soon as its own start returns, so an early report is supervised while sibling starts are in flight. Before
the previous stage's Agent is released, its session is recorded in `stage_sessions`, so rework or a later stage can
hand off from it. The task's compact summary (`role_pipeline.stages[].verify_seats`) projects each seat's role and
live state for the rails.

Each seat reports through `report_to_supervisor` (routed to the seat by its session) or the REST receipt route
(optionally naming `seat_role`, or claiming the next outstanding seat when omitted). A receipt is accepted only for
an outstanding seat, with a verdict of `pass` or `changes` and the exact locked commit SHA; it is also checked
against the stage's `artifact` and `summary` contract fields, and the accepted attempt keeps `artifact_ref` and the
summary (so `last_artifact` projects it). A different or short SHA, a missing required artifact or summary evidence,
an invalid verdict, a duplicate report or a receipt from outside the group's sessions is refused. Receipts are applied
under compare-and-set retries, so concurrent seats never lose an update.

The group reduces deterministically:

- Every seat passed the same locked commit: the stage passes, advances (or moves the pipeline to `pending_review`
  when final), and every read-only seat session is released.
- Any seat requested `changes`: the group waits until every seat is terminal (or a seat times out after its bounded
  deadline or fails to start, which degrades that seat to `failed` instead of waiting forever). All non-passing
  seats' findings and evidence are merged into one deduplicated rework packet prefixed with `[@role]` (identical
  findings from several seats keep each role's prefix), sent back once to the upstream producing stage as a single
  rework round under `max_rework_rounds`, and all seat sessions are released. One round never creates one rework per
  seat, so heterogeneous reviewers cannot ping-pong the writer.
- No seat requested `changes` but a seat failed or timed out: the stage does not pass; the pipeline moves to
  `needs_user` with the bounded reason, and the seat sessions are released.

On a later rework round, entering the stage resets its seats to `pending` and locks the new upstream commit on every
seat. The persisted document is the state across Manager restarts: a seat that already has a session is not started
again, startup re-arms the remaining bounded timeout for persisted `pending`/`running` seats (expiring overdue seats
immediately), and a timeout degrades the seat to `failed`. When the `collaboration_roles` Labs switch is off, startup
recovery, list hydration and seat timer arming/expiry all return before reading or rewriting persisted pipelines, so no
timer, session release or Agent dispatch runs while the feature is switched off. Cancelling the pipeline or otherwise
leaving the runnable state refuses in-flight seat starts, releases their already-started sessions, and never writes
them into the terminal document. The stage composer offers the group only on `review`/`verify` stages as an optional
addition (default single role); changing the primary role keeps a unique legal seat list of two to four roles. The
full rail, compact rail and direction strip show compact seat state pills only when a stage carries several `verify_seats`, and disable
hot-swap while the current stage is a parallel group. Everything stays behind the `collaboration_roles` Labs switch.

### Worker replacement

An approved task keeps its selected permission mode and workspace when a writable stage takes over or resumes.
The manager checks the target again before dispatch. A changed target requires a new decision. Review and
verification remain read-only. Rework follows the latest producer on the same machine and checkout. A historical
stage cannot redirect a replacement to an older worktree. The conversation's full access alone does not grant
a stage full access.

### In-task role hot-swap

`hot-swap` changes the current stage's role (and optionally its runtime, model or launcher) without opening a session:
the workspace, the worktree and the permission ceiling stay. The server refuses to hot-swap a parallel verification
stage, and the rails disable the control while that stage is current. The agent already working the task receives a compact
handoff with the previous stage's last accepted conclusion and any open rework findings; `handoff_sent` records whether
the node confirmed the send. Side sessions keep working as before.

## Workspace checkpoint rewind (Labs `workspace_checkpoint_rewind`)

A finished turn's working tree is already captured in a hidden commit under
`refs/persona/checkpoints/<session>/<turn>` (`server/internal/node/checkpoint.go`). With this switch on, the message
Rewind menu loads the session's checkpoints (`GET /api/v1/sessions/{mid}/{sid}/checkpoints`) and offers **Code and
conversation (checkpoint)** beside **Conversation only**. Choosing it sends `checkpoint_turn` with
`restore: "code_and_conversation"`.

Opening a chat does not read them (#36533). The web asks once a message menu that can rewind opens, or when the optional
**Fork from checkpoint** shortcut shows on the message bar, and the open menu updates when they arrive. It reads once per
chat and again only after a new prompt; a failed read waits for the next prompt (`web/src/lib/rewind-checkpoints.ts`).

The node types its refusals (`server/internal/node/checkpointrewind`). A folder outside Git (`not_git`), and one that is
not there or that the node does not know for the session (`no_folder`), mean the session has no checkpoint: the list is
empty and a checkpoint rewind is 409 `checkpoint_not_found`. A Git command that could not read the checkpoints is 409
`checkpoints_unreadable`, with the reason as its message (#36558). The menu then keeps the plain code choice and says
**Couldn't read checkpoints** under it, and a rewind that met it says nothing was changed. An older node's untyped
failure is still a 502.

The hub makes the order safe:

1. The target turn is proved to exist on the node before anything moves.
2. The conversation is rewound first (the existing node `session.rewind`).
3. Only after that succeeds is the working tree restored from the checkpoint.

A conversation rewind that fails or is blocked leaves every file untouched. A restore writes a safety snapshot first,
`refs/persona/checkpoints/<session>/pre-restore-<unixnano>`, so the restore itself is reversible, then puts back the
files that differ and removes the untracked files created after the turn. It uses a private index throughout: HEAD,
branches, the real index, commit history and unrelated repositories are never modified. The answer carries the restored
files, their counts and the backup ref; the rewound prompt goes back into the composer.

### Checkpoint worktree forks

The same hidden checkpoint is also a generic fork primitive rather than a fixed Best-of-N flow. On the node,
`ForkToWorktree` proves the turn's `refs/persona/checkpoints/<session>/<turn>` commit exists, creates an isolated managed
worktree under the repository's worktrees directory (`forks/fork-<token>`) on its own branch, and materializes the
checkpoint snapshot through a private `GIT_INDEX_FILE`; the source worktree, HEAD, index and branches are never
touched. Fork directories are keyed by the repository's main worktree root and that common-root identity is
persisted as `root`, so a source session running in a linked worktree and a later discard resolve the same managed
directory. `DiscardWorktree` accepts only a path proved to be a Persona-managed fork worktree, removes it with
`git worktree remove` and deletes its temporary branch; it is idempotent and refuses the main worktree, unmanaged
directories and mismatched branches.

The manager component `server/internal/assistant/checkpointfork` records each candidate in `checkpoint_forks` with its
source session and turn, candidate session, worktree path, branch, optional parent to-do and closed state (`active`,
`adopted`, `discarded`), so candidates survive restarts. Each resolution atomically claims the candidate row before
any side effect, so concurrent adopt and discard requests cannot stop or remove an adopted candidate's work. All
routes require the `workspace_checkpoint_rewind` switch and a full-access device. A fork is the owner's own: a source
session in a private-chat visitor's tree, or one whose tree cannot be told yet, is refused before anything is asked of
its node (409 `visitor_session`, assistant.md "Guest conversations"):

| Route | Meaning |
| --- | --- |
| `POST /api/v1/sessions/{mid}/{sid}/checkpoints/fork` | Fork a turn (default: the latest checkpoint) into a managed worktree and start a candidate session. Optional `role` resolves through the unified `/model-roles` catalog when `collaboration_roles` is on, so its launcher, runtime, channel, model, effort and read-only boundary apply; optional `prompt`, `branch`, `title`, `parent_todo_id` and `idempotency_key` are accepted. The candidate receives a compact handoff naming the source, turn, checkpoint hash, worktree and branch. |
| `POST /api/v1/sessions/{mid}/{sid}/checkpoints/fork/resolve` | `action: "adopt"` marks the candidate adopted and links its parent task when present; `discard_siblings: true` stops and cleans the other active candidates of the same source checkpoint. `action: "discard"` stops the candidate and removes its managed worktree and branch. |
| `GET /api/v1/sessions/{mid}/{sid}/checkpoints/fork` | The candidate record when the session is a fork candidate. |

The SuperAgent tool `workspace_fork` exposes the same generic primitive (`fork`, `adopt`, `discard`) to Main and
Direction conversations. Its description and schema are injected only while `workspace_checkpoint_rewind` is on; with
the switch off the tool is absent and default prompt bytes are unchanged. The web client adds **Fork from checkpoint**
to the checkpoint action menu through the registered `core/message.rewind-fork` placement (hidden by default and
ordered with the rewind entries, so hiding every rewind placement hides the submenu), with an optional role selector
read from the enabled `/model-roles` catalog and an optional first instruction, and shows a minimal adopt / discard
bar at the top of a candidate session whose discard asks for confirmation. When the switch is off none of these
requests are made and the menu and bundle stay unchanged.

When the switch is off, no checkpoint read is made, the menu shows its existing two choices, and the first screen
bundle is unchanged: both the checkpoint loader and the role pipeline UI are loaded on demand.

## Rollout

Both switches are per-assistant, saved with the usual compare-and-set (`expected_collaboration_roles`,
`expected_workspace_checkpoint_rewind`). Turning one off hides its UI and stops its new work; stored pipelines and
checkpoint refs stay. The collaboration routes refuse with `collaboration_roles_off` while their switch is off.
