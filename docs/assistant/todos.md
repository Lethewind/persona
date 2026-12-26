# To-dos (Todos)

Record something to do, hand it to one or several Agents, and see in To-dos which Agents are working on it, what each is doing and how far the overall task has progressed; Agents can also be grouped by to-do on the Agents page.

## Independent task conversations (#36741)

People can explicitly start a new task with its own conversation, without choosing a runtime or configuring a group.
The existing conversation-start API accepts `task: true`; `conversation_new` accepts the same option. Check
`task_conversations` in the assistant profile before sending the option to an older manager. Ordinary conversation
creation remains unchanged. A successful task start includes `task_id` beside `session`.

The manager starts an empty conversation, creates the managed task and saves its session link before delivering the
first instruction. Its origin records the task conversation; main supervision and overview follow the source space's
privacy policy. Private tasks do not gain a main supervisor or publish a task feed there. The existing task links
retain that identity after a manager restart, a worker release or a normal membership update. The task
ID and first-message delivery key are deterministic for that conversation, so an uncertain start can be reconciled
without creating another task. Follow up through that conversation; a missing task execution does not fall back to
the main conversation.

Automatic task context contains only that task's request and state. It reuses the existing shared-memory assembler
with the task and project coordinates, including applicability, provenance and byte budgets. General published rules
can serve several tasks; unrelated task histories and global work snapshots are not automatically copied. A
space configured with `context: none` receives no automatic task or memory context. Ordinary memory settings and
other conversation types keep their existing behavior. The main conversation's existing task
and workbench projections provide the overview; a delivery topic is optional.

## Proposing a priority change

An outside caller with decision access can send this body to `POST /api/v1/decisions` or use it as the decision in `decision.raise`.

```json
{"typed_action":{"action":"set_priority","priority":"high","target_kind":"todo","target_id":"todo_example","expected_version":1796000000000000,"idempotency_key":"review-17"}}
```

Use the stored `updated_at` as Unix microseconds. The owner can explicitly approve a change to `high`, `normal` or `low`. Only `low` sets the priority override on an owner request. The other choices preserve the existing override. The recommended choice leaves the priority unchanged. There is no automatic approval. A caller can withdraw the pending decision through the ordinary withdrawal route.

Poll the existing decision ID for `receipt`. The only fields in it are status, versions and timestamps. `executed`, `version_conflict`, `target_missing`, `target_closed`, `declined` and `revoked` are terminal. After a conflict, review `current_version` and submit a new proposal with a new key. Retrying the same request returns the saved result. Keys belong to the authenticated caller. Optional `metadata` participates in the request digest but never appears on the card or in the receipt. Object order is irrelevant and numeric spellings are preserved.

## Why this is needed

One task often needs several Agents (different computers, workspaces and tabs). An Agents list arranged by project, state or computer does not show which ones are working on the same task, its overall progress, where it is blocked or who it is waiting for. To-dos collect scattered Agents under one goal for progress tracking and coordination.

## Who owns what (since 2026-11-04)

To-dos belong to the assistant (`todos.go`, `todo_decisions.go`, `todo_sessions.go`, `tasks_close.go` in `server/internal/assistant`; formerly in hub, see `docs/assistant/assistant.md`, "Boundary with hub"):

- **Assistant**: storage (the four tables below, still in the hub's Postgres, no migration, read/written only by the assistant process), every to-do API in "API overview" below, automatic project linking and following spawned sessions, reconciliation of herdr markers, snapshots of Agent titles/start errors, decision records, automatic completion and closing Agents for completed tasks.
  When hub receives a computer's session list it emits `sessions.changed`; when the user handles a card it emits `interaction.resolved`. These behaviors come from those two events.
- **Hub**: only forwards to-do APIs (`assistantwire.Routes`, carrying caller role; read-only roles still get 403), and uses the assistant's snapshot report for App session lists, question cards and pushes (`todos`: which unfinished to-do each Agent works on and which Agents are quiet, `hub/assistant_todos.go`; quiet reports only cover Agents of unfinished quiet tasks or those completed less than 7 days ago (`quietKeep`), keeping the report small; Agents from older tasks still push normally if they work again);
  `POST /api/v1/sessions` and `POST /api/v1/sessions/{mid}/{sid}/messages` with `todo_id` first ask the assistant (`assistant.todo_handoff`): does the to-do exist, is it done (if handoff is disallowed, it supplies 404/409 and the message, echoed by hub), prepend decisions to the Agent's message and project context for new Agents, all in one call. After handoff, ask assistant to link it (`assistant.todo_link`; assistant determines both linked title and to-do title); workspace renames through hub notify assistant (`todos.space_renamed`). Protocol in `docs/protocol/protocol.md`, "Bus".
- **When assistant is disconnected** (hub just started, assistant process restarting): to-do APIs return `503 assistant_offline`, "The assistant is temporarily unavailable. Try again later"; create/send with `todo_id` also return 503 (to-do existence unknown). Session-list to-do/quiet markers keep hub's last report (absent in the first second or two after hub starts before assistant reports). Hub emits no events during this period, so automatic linking, marker reconciliation and decision records wait for the next session list or answer after reconnection; workspaces renamed through hub are not migrated.

Completed ownership is display-only (#5929): `TodoReport.completed` names the most recently completed, non-dismissed
to-do for each session without an active link. Session lists expose it as `completed_todo: {id,title}`, separate from
the existing active `todo`. The Web chat menu labels it Completed and opens the to-do; it offers no fresh-link prompt.
Active task routing, supervision, counts and the existing quiet grace period still read only their original active
links/quiet report. Unknown optional fields are ignored by older clients; native menus are not changed by this fix.

A task that uses its working directory directly (#18034) is rejected before the plan is saved when the named computer, or the only reachable computer matching the placement constraints, confirms that the directory is missing. Capacity and connection failures can still wait for automatic placement. To wait for a particular offline computer, make it the only automatic placement candidate. Older nodes may return an unconfirmed directory result, which remains retryable for automatic placement. Use the existing managed scratch workspace when Persona should prepare a directory.

## Reuse hints in plan receipts

The `task_plan` receipt can suggest an idle Agent in the chosen directory or worktree even after its previous to-do
closed. It gives the machine and full session ID for an explicit `agent_send` with `text`, plus `task` for new
supervised work. The caller checks whether the context and permissions fit. Normal dispatch and Start rules still apply.

A host directory is no shared working directory (`assistant/host_dirs.go`): the machine's home (`~`, also through its
link), `/`, `/home`, `/Users`, `/root`, `/tmp`, `/var/tmp`, a home under `/home` or `/Users`, a Windows drive's or
share's root, `C:\Users` and a home under it. Unrelated work starts there, so it is not the project of every folder
below it. Two tasks in one get no same-directory duplicate hint (with its lower title threshold), no active or idle
reuse hint, and, with the same title, a suspected overlap for the owner instead of a confirmed one that dismisses the
plan; a repository rooted at one (a home kept in Git) counts the same. A shared issue or PR number, a very similar
title and the dispatch check's refusal of a repeated title still apply there. The active-Agent reuse hint also requires
the task's machine: the same path on another computer is another directory.

`agent_start` looks across conversations too (#30249, `assistant/duphints/start.go`). Right before it starts
the Agent, it applies the same duplicate signals to every conversation's work on the computer it starts on: the open
to-dos with a live Agent there, the Agents at work there, and the other conversations' starts still on their way. It
reads the session list it already takes before a start, so the check costs no extra call to the computer. A start
counts as on its way from the moment it is called, its secret hand-off card included, until it returns: until then its
to-do has no Agent, and a start waiting on its card has no to-do yet. Its answer names each match's to-do, supervising
conversation and `agent_send` ids. The hint never refuses the start, and it leaves out a to-do named in `distinct_from`.

## Permission of a planned task

A writable task that `task_plan` leaves without a `permission` gets one on the hub before the plan is saved, so the
plan card shows the mode the Agent runs in (#1897, #3026), in this order: the manager's default permission mode
(Settings › Assistant, `default_permission_mode`), then `permissions.defaultMode` in Claude Code's settings on the
computer the task lands on (Settings › Claude Code › Default permission mode, read with `claude.settings`), then
`default` (Ask every step). The last two cover the common case: someone who set Claude Code to start in Auto gets
Auto for the Agents the assistant starts, as for the ones started from the Agents page with no mode picked. A plan
saved before this, or a task that reaches the start with no mode, is settled the same way on the computer it starts
on. A computer that is offline, an older node, or a mode Persona does not know (such as `dontAsk`) gives `default`.
The card names Auto (`auto` is one of `task_plan`'s modes, and Edit offers it on every client); a Codex launcher still
takes only `plan` from it (`assistant/tasks_permission.go`). None of this reaches a launcher whose Agents run with Allow all
(Claude Code, and a Paseo provider whose approval is Auto Accept, #8141): its card says Allow all, the mode that runs
("Read-only planned tasks" below).

## Read-only planned tasks

`task_plan` treats `readonly: true` as task metadata and a first-prompt constraint. Claude-family launchers save and start with
`permission: bypassPermissions`, whether the task is read-only or writable, and so do Paseo providers whose approval is
Auto Accept (their launcher says `auto_accept`; Grok and Paseo's other ACP providers, OpenCode): they start with it on,
as the owner decided (#8141, `docs/integrations/paseo.md` "Agents Persona starts"). A read-only task's first message adds
`本任务只读：不改项目文件、不提交、不对外写入` after its own prompt, without changing the saved prompt or duplicating the
constraint on retries. With the default `assistant.readonly_mode: sandbox`, Codex read-only tasks keep `permission: plan`
and the hard read-only sandbox. TRAE CLI and omp take no permission mode or effort, so their tasks start with neither
and a read-only one has only the first-message constraint (#7559); one the call names is refused. For Antigravity, a terminal permission mode and enforced read-only dispatch have separate checks (below). Planning, card edits,
legacy plans, retries, and the final dispatch all resolve the launcher before applying this rule; a permission change is
saved with the resolved launcher and model.

An Antigravity task can run with enforced read-only access when the local companion and the host OS support it.
The resolver checks the launcher's `enforce_readonly` capability and requires the companion host. The node supplies
the sandbox and the companion uses a separate worker with restricted settings and the default ACP mode.
Selecting Plan on a new terminal session does not qualify that pane for enforced read-only tasks.

When the selected launcher and host cannot enforce the requested protection, `task_plan` returns
`readonly_unsupported` with available alternatives before it saves or starts a task. Persona checks again at launch
for edited cards and older plans. It does not silently start a writable task or substitute a launcher
(`server/internal/assistant/models/launch_catalog.go`). A pipeline's read-only stage may move to another Agent that
enforces read-only, and says so ([collaboration roles](collaboration-roles.md)).

Advanced users can choose **Settings > Assistant > Read-only task protection > Instructions only**, or use
`persona_settings` with key `assistant.readonly_mode` and value `prompt`. Agent-initiated changes require the owner's
confirmation on the phone. The confirmation explains the scope and rollback; denial, dismissal or an Agent answering
for the owner saves nothing. `sandbox` is the default and restores the existing behavior.

`prompt` keeps `readonly: true` and the first-message constraint, but starts Codex with `permission: default` rather than
forcing `plan`. The node leaves the launcher's permission arguments and Codex configuration alone; it does not add
`--sandbox read-only` or a bypass flag. Claude-family tasks and Auto Accept providers retain their existing
`bypassPermissions` behavior.
**Instructions only is not a security boundary**: the runtime's normal permissions still apply, including any sandbox
the owner configured there. The setting is per assistant, independent of the model, and is rechecked on new starts and
retries (including waiting or older saved plans). It does not restart or change running Agents. Ordinary explicit plan
starts and helpers preserving their caller's permissions are unchanged.

`persona_settings` list/get/set exposes the effective value. `GET /api/v1/assistant` returns `readonly_mode` as `sandbox`
or `prompt`, including the default when unset; `PUT /api/v1/assistant` accepts the same values. Writes require a full-role
caller and an explicit matching manager header or query parameter, as for `default_permission_mode`; other values and
`null` are rejected without changing settings. The existing Web Settings selection is a direct owner edit. Switch back
to `sandbox` in Settings or through an owner-confirmed `persona_settings` change to restore the default for future starts.

Ordinary plan-mode starts keep their existing behavior. In `sandbox` mode, for Codex read-only tasks the node must honor `plan` or refuse
the start. Terminal starts and supported terminal resumes use `--sandbox read-only
--ask-for-approval never`: no approval can escalate past the sandbox. The node retains that constraint for later
resumes, including a message that reopens the session. The terminal policy uses `never` because Codex 0.167 no
longer accepts `untrusted` on its CLI; the separate thread API policy is unchanged.

A Codex launcher with its own `-s` / `--sandbox`, `-a` / `--ask-for-approval`, `--full-auto`, dangerous bypass
(including `--yolo`), or `--approve-for-me` is refused with `readonly_unsupported` and `delivered: none` instead
of guessing which permission wins. Managed launcher arguments are checked too. A launcher argument separator
that would turn the added flags into prompt text is also refused. Non-plan launches retain their original arguments.
An already running Codex cannot receive new CLI flags, so it cannot be adopted by a read-only start.
New Cursor and Antigravity terminal sessions can start with `--mode plan` under the node's launch checks.
Neither accepts `enforce_readonly` in a pane (see `docs/integrations/launchers.md`, "Work agents").

External runtime starts fail closed unless the runtime declares `caps.readonly` (`docs/integrations/runtimes.md`):
without it a runtime may ignore the mode or fall back to a different provider at dispatch. The Paseo bridge declares it
(#3238): a plan start runs on a Paseo provider that runs Claude Code, in Paseo's `plan` mode; a non-Claude provider, no
such provider, an agent Paseo reports in another mode (archived at once), or a takeover are refused.
Update both the assistant and nodes for this behavior. This is the runtime's plan restriction on task work, not a
promise that the runtime writes no session metadata or plan files, and it does not prevent a later explicit mode
change by the user.

Health-space plans and mixed plans still wait for Start. Clients show the Read-only requested label on a waiting plan and
collapse a started plan to "Started N tasks". The saved task's `permission` is the actual launch mode:
`bypassPermissions` for Claude and an Auto Accept provider, and, by default, `plan` for Codex read-only tasks
(`default` in `prompt` mode).

## Data model

Server state is stored in the hub's Postgres database (read/written by the assistant, above):

### 1. todos table
- `id` (text, PK): opaque string identifier (e.g. `todo_3f2a1b9c`).
- `title` (text, NOT NULL): to-do title.
- `notes` (text, NOT NULL, DEFAULT ''): detailed description and requirements, sent as context when handed to an Agent.
- `done_at` (timestamptz): completion time; `NULL` while unfinished.
- `created_at` (timestamptz, NOT NULL): creation time.
- `updated_at` (timestamptz, NOT NULL): last modification time.
- `origin` (text, NOT NULL, DEFAULT ''): assistant chat that created the task (session id); empty for manual creation ([unified-entry.md](unified-entry.md)).
- `plan_id` (text, NOT NULL, DEFAULT ''): plan that created it (`task_plans.id`).
- `done_by` (text, NOT NULL, DEFAULT ''): who closed it: empty = user tapped (or launch failed, see `start_error`), `auto` = legacy automatic completion before #5732, `review` = supervising main chat accepted it (#3124), `cancelled` = supervisor cancelled it (#1851). The API continues to send `done_by = review` for cancellations so existing clients retain their review labels and reasons; it derives `cancelled_at` from `done_at` and `cancelled_reason` from the cancellation review (falling back to `done_reason`). Supervised cancellations also keep `supervision.state = cancelled`. A judge's current `done` verdict never writes completion.
- `done_reason` (text, NOT NULL, DEFAULT ''): legacy automatic-completion reason or the stored cancellation reason, cleared when user marks done or reopens. Current delivery judgments keep their conclusion in `check`, not here.
- `reopened_at` (timestamptz): last time user reopened a completed to-do; assistant only judges automatic completion again after a new turn of work follows it.
- `thread` (jsonb, NULL): the chat thread the to-do is bound to, `{"channel", "chat_id", "thread_id", "title"}` (#5279, "Chat thread" below); `NULL` while it has none. A `CHECK` requires all three keys, and a unique index `todos_thread` over `(thread->>'channel', thread->>'chat_id', thread->>'thread_id') WHERE thread IS NOT NULL` lets a thread belong to one to-do only. One value, read and written as a unit, hence a jsonb column like the ledger's `reviews` rather than four more columns on every to-do read; the binding goes with the row when the to-do is deleted.
- `source` (jsonb, NULL): where the to-do was asked for when that is another chat, `{"channel", "chat_id", "message_id", "anchor"?, "handoff"?, "no_report"?, "reported_at"?, "report_text"?, "report_due_at"?, "report_full_reply"?, "attempts"?}` (#6146, "Where it came from" below); `NULL` for any other to-do. Migration `0429` (manager side; first numbered 0428, which #6188 also took, so `db.go` renumbers it); a `CHECK` requires the three ids. Not unique (several to-dos may come from one message); one value read and written as a unit, hence jsonb like `thread`. Deleting the to-do deletes it.
- `due_at` (timestamptz) / `due_date` (date): when it is due, a moment or a whole day in the user's time zone; at most one (`CHECK todos_due_one`). `remind_at` (timestamptz): when the phone is pushed about it; `reminded_at` (timestamptz): when that was claimed, cleared whenever `remind_at` changes. `priority` (text, NOT NULL, DEFAULT ''): `''` normal, `high`, `low` (`CHECK`). Migration `0442` (manager side, #1683, "Due date, reminder, priority" below).
- `inbox_item` (text, NOT NULL, DEFAULT ''): the Inbox row it was made from (#6480, `docs/assistant/inbox.md` "Merge rows and Add to to-dos"), `''` for any other to-do. Migration `0512` (manager side). The to-do's page opens the row from it; the row links back through its chain.
- `project` (text, NOT NULL, DEFAULT ''): the slug of the knowledge-base project the to-do belongs to, `''` for none. Migration `0461` (manager side, #2581, "Project" below). Not a foreign key: projects live in the knowledge base's files.
- `kind` (text, NOT NULL, DEFAULT ''): `''` for a to-do or a task, `concern` for one of the owner's concerns (#3561, "Concerns" below). Set when it is made, never changed. Migration `0487` (manager side). `done_by` gains `reported` for a concern closed by its report.
- `part_of` (text, NOT NULL, DEFAULT '') / `after_ids` (text[], NOT NULL, DEFAULT '{}'): the to-do whose request this one is a piece of, `''` for none, and the to-dos it waits for, any to-dos, pieces of the same request or not (JSON `part_of`, `after`; "Requests in pieces" below). Migration `0542` (manager side). Not foreign keys: the manager checks them when they are written, and a deleted to-do leaves an id the readers skip.
- `restored_at` (timestamptz): when the owner last brought the to-do back from Inactive; `someday_until` (timestamptz): when a to-do the owner put off to Someday comes back, `NULL` while it is not put off, `9999-12-31` for Someday with no date. Neither is an edit: `updated_at` stays. Migration `0552` (manager side, #10226, "Restores and Someday" below).
- `responsible` (jsonb, NULL): optional responsible party that is not a Persona-started Agent, `{"kind": "session" | "person", "name": string, "machine_id"?, "session_id"?}` (#12712); `NULL` when unset. A `CHECK` (`todos_responsible_valid`) enforces a valid `kind`, non-empty trimmed `name`, and string optional hints. When `responsible` is set and no Persona Agent is linked, derived state comes from `updated_at` (updated via `PATCH /api/v1/todos/{id}`, e.g. editing notes) rather than reading as `planned`, and the direction tree counts it the same way; linked Persona Agents take precedence whenever present. Migration `20261122023000_todo_responsible.sql` (manager side).
- `external_run` (jsonb, NULL): an opt-in generic binding to one run in an external workflow system (#16160), `{"source", "run_id", "status", "summary"?, "url"?, "updated_at"}`; `NULL` when none is linked. `source` is a lowercase adapter-owned slug and `run_id` is opaque. `running` and `waiting` are active; `done`, `failed` and `cancelled` are terminal. A source + run id belongs to one to-do (`todos_external_run_identity`), an exact update is idempotent, an older `updated_at` never replaces a newer one, and a terminal run cannot become active again. The generic field carries no runner-specific concepts; an extension or runtime adapter maps its own API into it. Migration `20261130021830_todo_external_run.sql` (manager side).
- (Not in the table) `stage`, `stage_kind`, `pr_url`, `pr_status`, `delivery`: stage strip, task kind, change link, observed PR facts and delivery-card location, stored in settings `assistant.todo_stages`, merged when reading to-dos ("Delivery"); `stage_done` is worked out from them when the to-do is listed (below). `pr_url` comes from the full PR or merge request link in an Agent's reply; a PR named by number alone ("PR #7350", or "#7350" in a reply that speaks of a PR) becomes a full GitHub URL when its repository is known without guessing: the task's own PRs, the one repository the reply or the to-do's title or notes link, or the repository earlier full links from the same repository root on that computer showed (settings `assistant.repo_roots`, `assistant/pr_number_ref.go`, #7921). Anything ambiguous records nothing.
  Number-only references are recorded only after GitHub confirms a pull request, normally through the issue response's non-null `pull_request` field (#8248). An issue URL alone is not a delivery PR. If acceptance encounters a stale PR record and verification fails, it removes that record only after confirming an ordinary issue or a missing item with readable PR access; remaining PRs still pass the same delivery gate. A 404 from an inaccessible repository, permission failures, rate limits and transient errors do not discard the record. Item-level 404/422 responses do not pause unrelated PR checks.
  A complete final closeout's explicit `artifact: pr` outranks incidental PR numbers or URL artifacts elsewhere in that reply; full PR links, `#N`, `N` and `owner/repo#N` are supported. The reference must be the artifact itself, not a URL embedded in an annotation, quote, fenced example, document or ordinary reference. A closeout without a PR artifact does not fall back to incidental PR prose. Before accepting, the hub reads only the active linked agents' latest full turns, rejects peer, side-conversation, injected and unrelated-request evidence, and applies the normal merge/deployment gate to a recovered explicit PR even when the stored link is a different, valid PR. It never promotes an unproven link from saved reference history. If every active agent's own final record says `status="done"`, `merged="n/a"` and `deployed="n/a"` with a non-PR artifact, the task has no PR delivery: remove the contaminated current/history links and stale delivery hold, then check the original task criteria. Missing or duplicate applicability fields, unreadable or unrelated turns, malformed artifacts, and conflicting explicit deliveries cannot establish that exception. Legacy progress without a closeout keeps its existing link detection; normal polling still never fetches a transcript for a clipped preview. A recognizable full PR URL in `task_review.link` is checked ahead of the stored link and remains subject to the gate; an issue URL or number alone is not a PR override.
  `stage_kind` is `code` or `general` (#3380, #11590; `assistant/task_stage_kind.go`), evidence first. A linked GitHub PR or an HTTPS merge request on any host, a closeout's `artifact: pr|commit|branch`, or a delivery held at a PR or a merge makes a task `code`. A task handed out read-only stays `general` until then (plan permission alone is not read-only: code tasks start in plan mode to get a plan approved). Its stage record keeps `readonly` from the latest start and `change` once a change was seen without a PR link, so every recompute (an `agent_supervise` rescope, an adoption, a task without a kind) reads the same.
  Otherwise its goal (the brief's, else the title) and its criteria in effect are read for a code change asked for outright: fix, implement, PR, MR, merge into main, commit, refactor, unit tests or CI, with Chinese and Japanese equivalents (PR, MR and CI as written, so "Mr" names a person). A conditional sentence ("if …", "若…", "…则…", "otherwise", "whether") or a negated change ("don't change the code", "不改代码") counts for nothing, and in each clause the first kind of work named decides: "verify the fix" checks, "find the cause, then fix it" changes. Words that only name what is read, used or shipped (code, test, deploy, release, feature, bug) count for nothing either. With none of that, criteria or not, the task is `general`: a strip drawn for work that changes no code stays on Develop for good, while a code task read as `general` only goes without a strip until its change shows up. Repository or issue associations alone are no evidence (research runs in repositories too). Older clients ignore the field; every client (web, iOS, Android and the Feishu cards) omits the strip for general tasks and keeps the existing task status.
  `stage_done` (#11590) is worked out when the to-do is listed and never stored: the to-do is closed as done (not cancelled, not a failed start), its kind is not `general`, its stage is short of deploy, and nothing waits to ship (no delivery held at a PR, a merge or a switch; with a PR, only a delivery that says nothing ships). The clients then end the strip with Done after the steps it went through ("Plan ✓ — Develop ✓ — Done ✓") instead of leaving a current step. Work that went out keeps Deploy, or Verified once a check confirmed it (#3240): acceptance alone is no check of a deployment, so it never shows Verified, and a step the work never took is not ticked. Older clients ignore it and show the stored stage.
  Mid-task replies (session lists, full followed items and supervisor progress reports) and final handoffs update the same forward-only progress. List snippets ending in an ellipsis and followed items marked with `FullSize` are skipped, without fetching transcripts from the session-list handler. GitHub `/pull/N` and any host's `/merge_requests/N` or `/-/merge_requests/N` links count; bare `MR !N` does not. Web links use `PR #N` or `MR !N` respectively.
  A pending `IxPlan` approval temporarily shows `plan` before review; answering it restores the stored stage, without recording a backwards progress change. Agent-link changes recompute pending plans for both the old and new task. Other permissions and questions never imply plan approval.
  `pr_status` is additive forge evidence, not another task state: `url`, `head_oid` (the PR head commit), `state` (`open`, `merged`, `closed`), `draft`, `review`, `checks`, `conflicts`, and `checked_at`. The existing minute deployment pass reads GitHub PRs at most once per ten minutes per open to-do, independently of whether the running hub reports its commit, after its deploy checks and on a deadline of its own (one minute), so slow forge reads never delay a deploy. Failed reads never refresh old facts. After a followed delivery PR's facts are saved, an open PR with merge conflicts and a known head routes directly to the bound Agent when `assistant.pr_events_route_to_agent` is enabled (falling back cleanly on delivery failure) or emits an urgent, actionable `pr_conflict` supervision event—including while the task is parked waiting for merge—even with no running Agent (an `external_event` park on a PR the task delivers also wakes on open conflicts when not routed to the bound Agent; while a wake that told that conflict is pending, its head raises no second `pr_conflict`, also when the wake was saved before the hub recorded that the task delivers the PR; a review wake that did not record it told only the review, so the conflict is still told). Pending conflict signals recheck the followed PR's URL, head, open state, delivery role and conflict before being rendered, so a resolved, closed, unfollowed or reference-downgraded conflict is dropped. A conflict waits for its supervisor to be ready. The to-do Outbox deduplicates the routed event or supervisor wake by task, PR, and head. Returning to an already-delivered head reuses its receipt. Web uses matching facts no older than fifteen minutes and no active Agent or owner decision to show **Waiting for merge**, outside **In progress** but still open, with the existing PR link and blocker labels. A known open PR becoming merged or closed returns an external-event/someone-else hold to the same supervisor's `pending_review`; merging alone never accepts or closes it. Only that hold wakes: a to-do at work, in rework or under review keeps its state. A typed wait must record `merge_review`, `ready` and the matching GitHub PR object in `evidence.url`; its reason is not an observation binding. A different typed source or kind never falls back to prose. Only legacy parks without evidence match a reason containing a PR link or `#N` (`parkWaitsOnPR`). The park identity comes from the task snapshot before the forge request and is rechecked when its ledger changes, so an old response cannot end a park created or replaced during that request. The stage's PR is checked under the stage lock first, so a PR replaced while it was read changes neither the facts nor the supervision. Older `checked_at` observations cannot replace newer facts. Typed terminal waits reconcile again if a supervision write failed after saving PR facts, including after restart; they do not require another open-to-terminal transition. A saved PR observation carries the evidence needed to queue its review wake again after a restart. A merged observation moves the stage to merge only while the open to-do and its stage still name that PR, checked under the stage lock (`setTaskStageOn`). A personal priority/date hold or an unrelated post-deployment hold is not disturbed. Work that spans several PRs (#7935): the pass also reads up to four of the to-do's earlier PRs (`PRs`, newest first, skipping ones already known merged or closed), kept per PR in the stage record (`prs_status`) and published as `other_prs` (the same fields, newest first). The to-do waits for merge while any of its PRs is fresh, open and non-draft, and each open one shows with its own blockers; any followed open delivery PR can raise `pr_conflict` or route a merge conflict to the bound Agent (#15611). A legacy aggregate hold waits for the sampled delivery PRs to finish. A park bound to one exact PR event reconciles that PR independently (see "Parked tasks"). Older clients ignore these facts.

  Terminal-PR binding reuses the existing supervisor-review handoff; it does not directly send the Agent an acceptance instruction. The bound source can be an earlier, already terminal PR when the last other followed PR resolves. A terminal fact from before the active park cannot resolve its typed source indirectly: the source is rechecked, so a reopened source is not mistaken for an ended wait. The existing current-PR plus four-earlier-PR sample stays intact; a bound source outside it adds at most one read per existing poll interval, rather than displacing another open or unknown PR. New GitHub comments/reviews still use the existing task-linked Inbox path and its opt-in `assistant.inbox_signals`; this change neither enables that switch nor adds participant-specific reply, CI/run, deployed-version or GitLab observers. Aggregate review/check labels alone have no event identity or submission time and are not treated as fresh wake events.

  A fresh current-head change request can also end a typed merge wait (#9570). The same PR observer records optional `changes_requested_at` from an active review's provider `submitted_at`, only with a known reviewer and a `commit_id` matching the observed PR head. Later approval or dismissal by that reviewer supersedes the request; a saturated 100-review page supplies no automatic-wake timestamp. The exact recorded `merge_review` source must match, and the provider time must be strictly after this park and no later than `checked_at`; missing or ambiguous same-second times do not prove a new event. The captured park, current task/stage and latest saved facts are rechecked before changing the existing state to `pending_review`. This actionable review need not wait for other PRs to become terminal. Its provider time persists with PR facts, so a failed ledger write can reconcile after reload without another review-state edge. It preserves the original review/history and supervisor, queues the existing review signal, and never accepts/closes the task, fabricates an owner answer or sends an Agent instruction itself. Poll cadence and Inbox switches are unchanged; this does not add ordinary-comment, participant-reply, CI, GitLab or version observers.

  A merged PR's facts carry optional `merged_at`: the forge's merge time, or, from a host that reports none, the time the merge was first observed. It is kept unchanged afterwards. A merged record saved before the field existed has none and is never dated by a later read. A to-do closed less than 24 hours ago, unless it was cancelled, keeps having its repository links followed and gets one more status-only read of each of its own PRs (the current one and the earlier ones) that is not yet known merged or closed, so a to-do accepted right after its PR merged does not go on saying `open`. That read does not wait ten minutes after the last observation, and it changes the saved facts only: no claim, no supervision signal, no delivery, stage or park change; it reads no review feedback, and never a park's external PR or a reference link. A failed read is tried again ten minutes later, within the same 24 hours. A PR that merges after its to-do was closed and read is not seen. The scheduled-round `<persona-work-queue>` block starts with `PRs merged in the past hour: N`, counting the merged facts of all to-dos, open or closed, whose `merged_at` falls in that hour, once per normalized PR URL. Older clients ignore the field.

   Review notifications ask the supervisor to check each current acceptance criterion; they are not completion verdicts (#8373). The shared message retains the actual PR event or judge's reason and any recorded criterion evidence. A prerequisite PR merging or closing, or receiving a change request, does not prove the delivery criteria passed. A judged-done result is still a review candidate, not acceptance. Review state, acceptance gates and task display grouping are unchanged.

### 2. todo_spaces table
Records project workspaces (herdr workspaces) linked as a whole to a to-do:
- `todo_id` (text, NOT NULL, FK → `todos(id)` ON DELETE CASCADE): linked to-do ID.
- `machine_id` (text, NOT NULL): machine ID.
- `space` (text, NOT NULL): project name (session `space_name`, or `space_id` if absent).
- `linked_at` (timestamptz, NOT NULL): link time.
- Constraints:
  - Primary key: `(todo_id, machine_id, space)`.
  - Unique index: `UNIQUE (machine_id, space)`, ensuring a project follows only one to-do at a time.

### 3. todo_agents table
Records associations between to-dos and Agent sessions:
- `todo_id` (text, NOT NULL, FK → `todos(id)` ON DELETE CASCADE): linked to-do ID.
- `machine_id` (text, NOT NULL): machine ID.
- `session_id` (text, NOT NULL): session ID.
- `linked_at` (timestamptz, NOT NULL): link time.
- `released_at` (timestamptz): time active association was released; `NULL` while active.
- `title` (text, NOT NULL, DEFAULT ''): session-title snapshot (still displayable beyond the session-list time window).
- `cwd` (text, NOT NULL, DEFAULT ''): session working-directory snapshot.
- `agent` (text, NOT NULL, DEFAULT ''): Agent-kind snapshot (`claude` / `codex`, etc.) written by manual, adoption/dispatch, workspace/automatic, planned, spawned, quiet `agent_start`, launcher-repair, successor and independent-review links from the session or start answer's `session.agent`. Planned, spawned and quiet `agent_start` tasks fall back to the explicitly resolved launcher kind when the answer (or the adopted session after a lost answer) omits it. A repair uses only its own start answer. Empty means unknown, and a later link with an empty value keeps the stored kind.
- `start_error` (text, NOT NULL, DEFAULT ''): asynchronous creation failure reason (viewable/removable in To-dos).
- `source` (text, NOT NULL, DEFAULT 'manual'): association source:
  - `manual`: manually linked or handed to an existing Agent;
  - `space`: linked with the entire workspace project;
  - `spawned`: spawned by a parent Agent linked to the to-do.
  - `leader`: the Agent of a task handed out with `task_plan` role `leader` (#3656, [unified-entry.md](unified-entry.md), "Task leaders");
  - `worker`: an Agent a task leader handed out with its own `task_plan`; `via` is the leader's to-do id (not a session): the worker's `supervision.supervisor` is that task's leader Agent session;
  - `review`: an independent reviewer's session (kept released, hidden from the lists).
- `via` (text, NOT NULL, DEFAULT ''): association path:
  - For source `space`, project key `<machine_id>/<space>`;
  - For source `spawned`, parent Agent identifier `<machine_id>/<session_id>`;
  - For source `worker`, the leader's to-do id.
- `dismissed_at` (timestamptz): manual removal timestamp. Removal sets both `released_at` and `dismissed_at`. APIs exclude removed records, and subsequent session updates do not automatically relink them.
- Constraints:
  - Primary key: `(todo_id, machine_id, session_id)`.
  - Partial unique index: `UNIQUE (machine_id, session_id) WHERE released_at IS NULL`, ensuring an Agent actively works for only one to-do at a time.

### 4. todo_decisions table
Decisions the user has made for this task ("Decision records"):
- `id` (text, PK): opaque identifier starting with `dec_`.
- `todo_id` (text, NOT NULL, FK → `todos(id)` ON DELETE CASCADE).
- `question` / `choice` / `reason` (text): question, selected choice, reason (reason may be empty).
- `source` (text, NOT NULL, DEFAULT 'manual'): `manual`, recorded manually in the to-do; `card`, recorded automatically when user answers an Agent question card; `outcome`, conclusions, decisions and lessons extracted from the Agent's last reply (and the accepted review) when the task finishes ("Record conclusions on completion" below); `agent`, noted by an Agent on the to-do while it works (`todo_decision_add`, below); `thread`, said by the user in the chat thread the to-do is bound to ("Chat thread" below); `reported`, what the main conversation told the owner of a concern's outcome (written only together with the concern's close, "Concerns" below).
- `source_machine` / `source_session` / `source_message` (text): provenance; for `card`, the asking Agent and card (interaction id), empty for manual records.
- `supersedes_id` (text, FK → `todo_decisions(id)` ON DELETE SET NULL): earlier decision this one supersedes.
- `created_at` (timestamptz, NOT NULL).
- For a nonempty source message, writers take a transaction advisory lock on the to-do and message before inserting. The partial lookup index `todo_decisions_card_lookup` uses `(todo_id, source_message, md5(question))` to find candidates. Writers compare the full question to suppress retries, so different questions survive even if their digests match.

### 5. todo_supervision table
Ledger for tasks supervised by the main chat (#3124, `docs/assistant/unified-entry.md`, "Supervision"), one row each; unsupervised to-dos have no row:
- `todo_id` (text, PK, FK → `todos(id)` ON DELETE CASCADE).
- `supervisor` (text, NOT NULL): normally the main chat for every assistant-dispatched task, whatever conversation created it (#5732); `origin` separately preserves that dispatch conversation. Two topology exceptions remain: a manually opened Agent explicitly assigned to a leader, and a task leader's own workers. Existing legacy leaders may finish their old work; the legacy background supervisor is never stored here and receives no new work.
- `done_when` (jsonb, NOT NULL, DEFAULT '[]'): acceptance criteria (string array); `expect_minutes` (integer, NOT NULL, DEFAULT 0): expected minutes.
- `state` (text, NOT NULL, DEFAULT ''): `''` in progress, `pending_review`, `rework`, `needs_user`, `accepted`, `cancelled`; `round` (integer): rework round.
- `reviews` (jsonb, NOT NULL, DEFAULT '[]'): each review (`verdict`, per-item `checks`, `note`), at most 20 kept; `updated_at` (timestamptz).
- `owner_work` (jsonb, NOT NULL, DEFAULT '[]'): per linked Agent session, its latest authenticated owner instruction (time, `app` source, 200-character excerpt) and the latest Persona assignment sent to that session. Only the owner's own app counts: the Agent-message route is open to every full device, so a send through it is another Agent's as far as anything can tell and is never an owner instruction (#22055). The ledger keeps instruction excerpts private. An accepted review can record the count of unconfirmed instructions.
- `pending_since` (timestamptz, NULL): when the task entered `pending_review`; kept by every write while the review waits, NULL in every other state. Android and Apple read it to tell a supervisor's review under way from one that is overdue; the web lists every review alike (`docs/assistant/unified-entry.md` "Needs you and In progress: each thing once (#3387)"). Rows already waiting when the column was added started from `updated_at`.
- `resumed_at` (timestamptz, NULL): when a linked Agent started a new turn after prior judged or reviewed work (#10839). While set, `task_review accepted` on the open task is refused for both conversation supervisors and task leaders until that resumed work is judged (or the task closes). Administrative transitions such as `rehomeWorker` preserve it.
- `quiet_until` / `quiet_since` (timestamptz, NULL): a bounded silence window an Agent declares via `report_to_supervisor(quiet_until)` for a long build/test run, and the first declaration of its renewal chain. The per-session stalled/no-progress rules for a *working* Agent stay quiet inside the window; an idle/offline/unreachable session's silence fallback, stopped/gone Agents, owner waits, review and overdue signals still speak. One declaration is capped at 2h and renewals at 4h cumulative per work round; sending `quiet_until: ""` ends the window early but keeps `quiet_since`, so clear-then-redeclare cannot reset the budget, and a new Agent round or resume clears both. An expired/unparseable declaration is ignored without rejecting the report (so a replayed queue report is still accepted).

### 6. task_briefs and task_brief_todos tables
A task's brief (#3822, `docs/assistant/unified-entry.md`, "Briefs"): what was asked when the work was handed out.
A supervision message quotes at most 200 characters of the owner's message (and of the reason a task was started by
someone else); a longer one is marked as only its start, pointing to `todo_get` and the task's link (already on the entry's first
line, not repeated) for the rest (#13791, #13821):
a recurring check's prompt used to be repeated, up to 300 characters, in every message about its task.
- `task_briefs`: `id` (text, PK), `brief` (jsonb, written once: the owner's message, who started it, goal, `done_when`,
  `expect_minutes`, `estimate_source`, `estimate_evidence`, `out_of_bounds`), `state` (jsonb: the log of dispatches, scope changes,
  completions, estimate_due and overdue marks, the result), `created_at`, `updated_at`. Nothing rewrites `brief`;
  `done_when` in effect is the brief's as its logged scope changes left it, and a supervised task's
  `todo_supervision.done_when` carries the same list. Pre-feature records with no estimate source stay outside the automatic clock.
- `task_brief_todos`: `todo_id` (text, PK, FK → `todos(id)` ON DELETE CASCADE), `brief_id` (FK → `task_briefs(id)`),
  `continues` (the to-do it took the work over from), `reason`, `linked_at`. A brief's rows in `linked_at` order are its
  lineage.
- `task_estimate_rounds`: one row per new supervised plan dispatch, keyed by `round_id` with to-do and brief links.
  Its machine, repository, task kind, mode, role and tier are immutable. A durable Agent link that matches that
  cohort marks admission. The accepted review stores the first recorded completion's elapsed minutes, once. Rows
  count only while their exact accepted closure still stands. The estimator reconciles a bounded batch of recent
  completed rounds after an interrupted sample write. The manager keeps this table private.

`GET /api/v1/todos` carries both on a to-do that has a brief: `brief` (the record, its `log`, `criteria` and
`expect_minutes_now` in effect, `estimate_source_now`, `estimate_evidence_now`, `estimate_clock_at`, `estimate_due_at`,
`estimate_due_told_at`, the latest `actual_minutes` and `completion_reported_at`, `clock_at`, `due_at`, `overdue_at`,
`result`) and `lineage`. A task from before briefs gets a reconstructed one lazily.

### 7. todo_imports table
To-dos imported from another app (#4009, "Imported from Reminders" below). Migration `0499` (manager side).
- `source` (text, `CHECK` `'reminders'`) and `external_id` (text, nonempty): the item in that app; together the PK.
- `todo_id` (text, NULL, FK → `todos(id)` ON DELETE SET NULL, unique while set): the to-do it became; `NULL` once that
  to-do was deleted in Persona, which keeps the item from being imported again.
- `fingerprint` (text): short hashes of the title, notes and due date last taken from the item, one per field.
- `created_at`, `updated_at` (timestamptz).

### 8. todo_images table
Images attached when a to-do is created (#11084), in their selection order. A timestamped manager migration keeps them apart from the to-do row so ordinary list reads never carry image bytes.
- `id` (text, PK): the client-supplied UUID of the image.
- `todo_id` (text, NOT NULL, FK → `todos(id)` ON DELETE CASCADE) and `position` (integer, NOT NULL): its to-do and place in the selection; unique together.
- `name` (text, NOT NULL, DEFAULT `''`): the optional original filename, shown as a label only, never used as storage or Agent content.
- `mime` (text): `image/jpeg` or `image/png`, checked against a complete decode of `data`; `width` and `height` (integer): the decoded dimensions.
- `data` (bytea): the image itself, at most 1 MiB before base64 encoding. A create takes at most 50 images and rejects a truncated, falsely labelled, invalid or oversized image before writing anything. The to-do, its repository bindings and all its images commit in one transaction; there are no temporary uploads to reclaim.

Link/release semantics:
- When an Agent is linked to a new to-do and is active on another, the same transaction marks the original association `released` (records `released_at`); the old to-do shows it as "Previously involved".
- If an Agent previously involved in this to-do is manually linked back, clear `released_at`/`dismissed_at`, and refresh `linked_at` and snapshot information.
- When the user removes an Agent from a to-do, set that row's `released_at`/`dismissed_at` (soft removal, excluded from API results).
- When a linked Agent's conversation switches engine (Claude Code ↔ Codex), a new session runs it and names the earlier one in its `engine_history`. The session list that first shows it links the new session with the earlier link's `source` and `via`, then releases the earlier one ("Previously involved"), so the goal sync and the stuck watch follow the session running the work now. While the earlier session is still listed (a switch under way, or one that failed and stayed where it was) nothing moves, and an Agent the user removed is not linked again (#34362). A link an automatic rule gave the new session first (its workspace, its chat, the pane mark) takes the earlier link's `source` and `via` as well, so a leader or a worker keeps its role; a link made by hand keeps its own. Both writes ask again with the write lock held, so a link or a removal the user made meanwhile stands and the earlier link is kept (#34664).

## Core Task read API

The Core Task reads serve people following individual tasks. They use the same
Manager ledger as the existing to-do reads. The target Manager defaults `tasks_kernel` to on. An explicit
`false` opts out and a `null` profile update restores the default. The Hub advertises `tasks_contracts_v1` for each
Manager with the Task Kernel on and the routes available. Its common feature
requires support from every Manager participating in the merged read.
The Manager handshake advertises route support separately from wire decoding support.
Core reads report saved execution gates even when `todos_v2` is disabled.

| Read | Response |
| --- | --- |
| `GET /api/v1/tasks` | Flat `tasks` summaries with `counts` and an optional `next_cursor`. Pages have 50 rows by default. Set `limit` to 1–200 and pass `next_cursor` as `cursor` on the next read. Order is `updated_at` descending, then Manager and task ID ascending. `q` (at most 200 characters, else `400 invalid_task_search`) keeps the tasks whose title or notes contain its words, case and surrounding spaces ignored, before paging; `counts` still cover every task. A cursor goes on only with the `q` it was made with (`400 invalid_task_cursor` otherwise). Managers that take `q` name `tasks_search_v1` (#24893); the hub answers a read with `q` `409 task_search_unavailable` when a manager it would ask does not, rather than mix unfiltered rows into the page. `cards=waiting` adds the waiting tasks' cards ("Waiting tasks' cards" below). |
| `GET /api/v1/tasks/revision` | Lightweight `{"revision": tag}` validator for the visible device list. It also moves for a concern or a question of the owner's, whether or not the reader asked for owner rows. |
| `GET /api/v1/tasks/{id}` | The task and its brief, acceptance criteria, retained conversation rounds and decisions. Full credentials also see stored links, gates and handoff history, and `blocks`: the open tasks waiting for this one to be done, each `{id, title}` (#26743). A task whose Agent did not start also carries `start_failure` (`code`, `args`, `machine`, `retry`) and `retry_with` ("Retrying on another launcher", #24265). Until an Agent works on it, `planned_run` (`machine_id`, `runtime`, `model`) says who its started plan names (#38647). |
| `GET /api/v1/tasks/{id}/timeline` | Retained lifecycle facts in chronological order. An event can carry a `cause_ref` when its source is recorded. |
| `GET /api/v1/tasks/{id}/rounds` | The task's conversation grouped into rounds, paged exactly like `GET /api/v1/todos/{id}/timeline`: `?before=<round id>&limit=<n>` (20 by default, at most 100) returns `{rounds,more}` oldest-first; an unknown cursor is `409 round_not_found` and an unknown task is `404 task_not_found`. Managers that serve it name `tasks_rounds_v1` (#34745). This is the round history the Web reads; `/timeline` stays the lifecycle event stream. |
| `GET /api/v1/tasks/{id}/images/{image}` | Private image bytes for full and answer devices. |

**Waiting tasks' cards (#39368).** A summary says too little to draw a "Needs you" or "To verify" card. A full device
that asks with `cards=waiting` gets, beside `tasks`, `cards: [{id, manager, version, task}]`: one for each task of the
page in `needs_you` or `pending_review`, or with `ask_pending`, and for no other. `task` is the detail's `task` with its
long parts cut as `GET /api/v1/todos?fields=list` cuts them (notes to a preview, reviews to the ones that wait, a
report to a line). `version` changes whenever something of the whole detail row does, what the card leaves out included,
so a card on screen reads `GET /api/v1/tasks/{id}` again only when its own version moves, never because another task
changed. What a card shows moves the list's revision too: Later and Don't handle pressed on another device reach the
page with its next list read. The hub stamps each card with its manager as it does the summaries. An extension's token
and a scoped device get no `cards`, and a server that does not know the parameter sends none; the web then reads the
details of up to 30 waiting tasks one by one.

**The lists the manager keeps (#39998).** The manager answers a read of the task list from one it built before, for as
long as that one holds. It keeps the four lists read last (`todolist.Projection`); the same list in another language
counts as another one. They are read in turn: the list with the owner-only rows, for the page and the phones; the one
without them; and one for each conversation asked about. Every list has the cards, and an answer leaves them out for a
reader who has not asked for them. So a refresh of the page, which reads the open tasks and then the closed ones,
builds the list once at most, unless something changes between the two reads. A write of the manager's own ends all of
them, and the next read lets go of them. Until then they can hold up to four copies of closed tasks' notes, beside the
limits of "Older closed tasks".

An Agent at work changes the runs most seconds, and the manager looks at such a change a second later, together with the
rest (`todoViewSettle`). A list built after the last change shows it already and is kept (#40764). One that a change came
after, while it was built or later, is built again at the next read, as is one whose rows the look found different.

**Older closed tasks (#36104, #39522).** The manager's book holds every to-do, but of a task that closed more than seven
days before the manager started it holds only a header: its notes, reviews and brief stay in the database. A list reads
them there for all such tasks at once. What was read is kept, decoded, for the next list: up to 32 MiB of notes and
reviews and 8 MiB of briefs, counted by their size in the database (decoded they take about nine tenths of it). When not
all of it fits, what was used last stays and each list reads the rest again; one task too many never empties the cache.
A task that is written moves into the book, whole, and leaves the cache, so the next read has the change. What a
transaction reads is not kept, since it may not be committed. Each restart moves the seven days forward and so adds to
the older tasks.

**Saved states (#39893).** A list also needs every to-do's saved state, which holds the last review of its ledger, and to
take the last one the database unpacks the ledger. So the manager keeps the states it has read, each with the versions
of the rows it was read from (`xmin` and `ctid` of the to-do, its supervision and its repositories), and asks for the
changed ones (`ListTodoStateChanges`): the database compares the versions and sends the states that differ, in one
statement, so both are of one moment. Nothing has to tell the manager of a change: Postgres writes a new version of a row
at every update, by whatever program, and a write that is rolled back leaves the old one. When the database's processes
started is part of a version as well, since a database that was restored to an earlier moment, or lost its last commits
in a crash, uses the same transaction numbers again; under a database role that may not see those processes nothing is
kept. The state of a to-do that waits for the owner's decision is read each time, as it depends on the open decisions
too. The states may take 8 MiB, in addition to the limits above; what does not fit is read each time.

**Which to-dos are tasks.** A to-do is listed when it has task work: Agents, a plan, done-when criteria, pieces or a
`part_of` request, prerequisites (`after`), a structured wait (`waiting_kind`), a task origin, repositories, an
external run or an explicit `item_type` of `task`. The rest are the personal checklist's items. While the Personal
To-dos module is not loaded on the manager, they have no other home, so the list holds every owner to-do but concerns
and question to-dos: nothing the owner or the assistant makes is filed where the owner cannot look (#26743). With the
module loaded, its page is their home and the list leaves them out.

The list, detail, and revision use each task's own phase and wait. A wait on other tasks (`kind` `dependency`) carries
`blocked_by`, the open tasks it waits for as `{id, title}`, oldest link first, so clients say "Blocked by <title>" and
link it rather than naming a gate or an id; a prerequisite the reader cannot see, or one deleted, is left out. A to-do's
own outside wait (`waiting_kind` `external`, which `todo_create`, `todo_update`, `task_create`, `task_update` and `PATCH
/api/v1/todos/{id}` save) puts an open task that nothing else places (an Agent at work, an ask, a park, a prerequisite,
a queued start, Someday) in `waiting`, with wait `kind` `external` and the saved `waiting_on` text as its `reason`, so
clients say "Waiting · the deploy" (#27352). Dispatching the to-do ends that wait: a plan that takes it over and a retry of
its failed start clear `waiting_kind` and `waiting_on`, so a wait saved before cannot park the task while its Agent
starts. One saved after the dispatch parks it as before. A wait on the owner (`owner_decision`, `owner_action`) changes no phase:
the owner's decisions reach them as asks. An idle task also carries `idle: {reason, since?}` when the manager knows why it is idle (#24266): `not_started`, `queued`, `start_failed` (a failed start past its 48 hours, which todos-redesign 6.3 keeps open in To do), `finished` (a finished turn nobody closed), `stopped` (its Agents stopped; nobody is working on it) or `computer_offline`; `since` comes from stored facts only and is absent when none says. A client that does not know the field shows the phase alone.
A working task likewise carries `working: {reason, since?}` (#38669): `starting` (its Agent is being started), `running` (an Agent, or Persona itself, works on it now), `background` (its Agent waits on its own background work) or `reviewing` (its report is under the supervisor's review); `since` is the state's start for `starting` and `background` and the report's time for `reviewing`, and is left out for `running`, whose session's own activity says what it last did (a moment that moved with every step would change the task revision each time). A needs_you task carries `needs: {kind, since?}`: the kind of the To-dos view's most urgent ask (`plan`, `question`, `tool`, `verify`, `decision`…, `CoreTaskNeedsKind`), left out when no ask is listed or the kind is one the Core contract does not know. Neither adds a phase value, so a client that does not know them shows the phase alone.
Any task can also carry `seen_at`, when the owner last looked (Got it, opening it, or an automatic mark; the same value
as the write receipt's), and a subtask carries `part_of`, its parent's id (#39005). Both are left out otherwise. The
parent may be on another page, filtered out, or deleted since, so a client that does not find it shows the subtask on
its own. Marking a task seen or moving it changes the page's `ETag` and the task revision, although `updated_at` stays
when it is only seen. An extension's token gets `part_of` only when it is shown the parent too. A child
appears on its own row with its own status. Completion (`done_at` set with no
`start_error`) is terminal even when the owner has yet to open the delivery.
It reads as `done` or `cancelled`, with no wait. An open task under automatic
supervisor review (`supervision.state = pending_review`) reads as `working`.
Core `pending_review` is reserved for an explicit owner verification request
(`supervision.state = user_check`). A finished external run with no active
execution or owner request leaves its open task `idle`.

Use the optional `filter` to select which tasks can appear on a page.

- `active` includes all nonterminal tasks.
- `needs_you` includes tasks whose Core phase is `needs_you` or `pending_review`.
- `closed` includes tasks whose Core phase is `done` or `cancelled`.

Omit `filter` or leave it empty to page through all visible tasks together.
Keep the same filter when following a cursor. An unsupported value returns
`400 invalid_task_filter`.

Every page includes totals across the full visible list. `open` counts the
active tasks and `closed` counts done and cancelled tasks. The flat Core list
uses `TaskListCounts.needs_you` for the `needs_you` filter total. It counts
every task matching the filter, including decisions that can wait and quiet
tasks in either phase. Navigation badges and `/api/v1/todos` use
`TodoCounts.needs_you` (`todos_needs_you`) for immediate attention, excluding
quiet tasks and decisions that can wait.

Use `X-Persona-Manager` or `?manager=` to choose one Manager. A detail, timeline
or image read without a selector uses the default Manager. Unqualified device
list and revision reads aggregate the online Managers that offer the read
contract. Managers with filter support apply it before paging. The Hub takes
a merged page window in the shared order and derives `next_cursor` from its
last row if more rows remain. It then keeps the rows that match the filter.
During a rolling upgrade, older Managers can return unfiltered rows, so a
merged page can be short or empty. Follow `next_cursor` whenever it is present,
even if `tasks` is empty. The Hub sums each Manager's full visible totals.
Older Managers report `needs_you` under their previous counting rule. A
direct read uses the selected Manager's filter behavior. A failed participant
prevents the Hub from issuing a cursor for an incomplete page. A missing or
hidden task returns `404 task_not_found`.

The list's `ETag` identifies the returned page, including its filtered rows.
`X-Persona-Tasks-Revision`, when present,
identifies the full snapshot and can be reused in `If-None-Match` on the revision
route. The Hub includes the participant identities in the merged revision. An
extension granted `todos.read` can list and read visible tasks and timeline
events on its own Manager. Its list uses a scoped `ETag`. If a task's visibility
is still being resolved, the list returns `503 todo_not_told_yet` with
`Retry-After`. The revision and image routes require device credentials.

## Core Task write API

The commands serve people creating, managing, and following individual tasks. The Hub advertises
`tasks_write_routes_v1` on each Manager's roster entry when that connection supports the write
routes and reports the Tasks Kernel enabled. A write goes to the selected Manager, using
`X-Persona-Manager` or `?manager=` with the same precedence as detail. Without a selector it goes
to the default Manager, or to the extension's own Manager for an extension. An online Manager
without the write capability returns `409 tasks_contracts_unavailable` through the Hub.

Core and legacy requests share the same task ID and write service. Changes through either API
appear on the other. Both optional modules can be off while the Core writes are available.
Create, edit, seen and quiet return `{"task": {...}}` with the committed task identity, title,
notes, timestamps, quiet preference and any external run. A manager advertising `tasks_write_ack_v2` (#34745) also
returns the additive `due_at`, `priority` (the closed `high`/`normal`/`low` set), `project` and `cancelled_at`
scalars on that receipt, normalized with the same cancellation boundary rule as `TaskSummary`; older managers omit
them and clients read the detail projection. The receipt carries the moment `due_at`, not the personal `due_date`
day field. Read task detail for live execution state and related records.

The assistant's `task_create` and `task_update` tools also take `waiting_on`: what the task waits for outside it (a
deploy, a reply), saved as its external wait; an empty one clears it.

For a to-do that has never had an Agent, an outside wait with no prerequisite or existing observed park gets a
durable supervisor recheck at its due time, or after the same two-hour default as `wait_until`. Repeating the same
wait retains its deadline. Link another to-do via `after` or `task_gates` to receive the existing dependency wake
when it completes. A supervisor can register an observed park through `task_review`. Clearing the wait or assigning
an Agent supersedes the automatic recheck. The owning conversation's task snapshot includes these waiting to-dos
under the existing detail and prompt budgets.

The tools' replies add `status`, and the receipts of
`todo_create` and `todo_update` end with the same line: the status the owner now sees for the task. For an outside wait
the receipt uses the Tasks row's phase-plus-reason wording ("Waiting · the deploy"); a dependency wait names the blocking
prerequisite titles ("Waiting · Blocked by …"), matching the row's structure and blocker wording. Other states (idle,
pending review) and localized phase labels are not guaranteed to be byte-identical to the web Tasks catalog (for example
the server receipt says Japanese `待機中` while the web row says `保留中`); the receipt uses canonical server wording and <!-- i18n-ignore -->
the assistant relays the meaning in the owner's language. For an outside wait the assistant reports that line directly
without re-reading the task or the page; if the readback failed the receipt says `unavailable` and the assistant may
make one bounded `task_get`/`todo_get` read instead of reporting the write as unsaved. `todo_create` and `todo_update` name
any argument they have no field for instead of dropping it unsaid, so the assistant cannot report a state that was not
saved (#27352, #27785). The existing acceptance, supervision, decision and handoff replies
carry their round and outcome information.

| Command or companion read | Body and behavior |
| --- | --- |
| `POST /api/v1/tasks` | Create with `title` and optional `notes` and `images`. The default item type is `task`. |
| `PATCH /api/v1/tasks/{id}` | Edit fields such as `title`, `notes` and `done`. Accepts optional `expected_version` (`state_revision` CAS; mismatch returns 409 `version_conflict` with `current_version`), plus `require_close_guard`, `force` and `force_reason` when closing (`done: true`). Completing a task with active Agents, external waits, open PRs, active external runs or active watches returns `still_running` and `close_warnings` on owner closes, or 409 `todo_close_blocked` (`todo_close_active` for active-Agent-only non-owner holds) under strict/non-owner guards unless `force: true` with a non-empty `force_reason` is supplied (#39867). |
| `POST /api/v1/tasks/{id}/cancel` | Directly cancel the task into the FSM `cancelled` lifecycle state with optional `{"reason"?, "expected_version"?}` → `TaskWriteReply`. Full credentials only (403 otherwise); version mismatch 409 `version_conflict`; open concern 409; missing 404 (#39867). |
| `DELETE /api/v1/tasks/{id}` | Delete the task and return `{"ok":true}`. |
| `POST /api/v1/tasks/{id}/accept`, `/done-check`, `/retry`, `/start/answer` | Use the corresponding to-do action bodies and outcomes. |
| `POST /api/v1/tasks/{id}/decision-dismiss`, `/decision-undo-dismiss`, `/asks/{ask}/answer` | Use the corresponding to-do action bodies. Encode an ask ID as one path segment, including a slash inside a step ask. |
| `GET` or `POST /api/v1/tasks/{id}/decisions`, `PATCH /api/v1/tasks/{id}/decisions/{did}` | List, record or supersede decisions using the existing decision bodies. `?all=1` includes superseded records on the list. |
| `PUT` or `DELETE /api/v1/tasks/{id}/seen` | Mark seen or undo the mark. The task's `updated_at` stays at its previous value. |
| `PUT` or `DELETE /api/v1/tasks/{id}/thread` | Bind or unbind the task's chat thread with the same body, validation, status codes and `{"todo": Todo}` reply as the legacy `/api/v1/todos/{id}/thread` routes; the legacy paths stay registered (Wave 0 twin, #34278). |
| `PUT /api/v1/tasks/{id}/quiet` | Set `{"quiet":true}` to suppress task attention, or `{"quiet":false}` to undo it. The ordinary edit timestamp applies. |
| `PUT` or `DELETE /api/v1/tasks/{id}/agents/{mid}/{sid}` | Attach or detach an existing Agent. |
| `GET` or `POST /api/v1/tasks/{id}/handoffs` | Read saved handoffs or use the legacy handoff body to continue on another launcher. |
| `GET` or `POST /api/v1/tasks/{id}/gates` | Read `{"gates":[...]}` or bind a gate using `kind` and `target`. Kinds are `todo_done`, `pr_merged` and `manual_wait`. A `todo_done` target is any other task: no request needs to hold the two. A `todo_done` gate whose task the reader can see carries `target_title` and `target_status` (`open`, `done` or `cancelled`, #26743). |
| `POST /api/v1/tasks/{id}/gates/{gid}/satisfy`, `DELETE /api/v1/tasks/{id}/gates/{gid}` | Satisfy a manual gate or remove a gate. Prerequisites on tasks or PRs are settled by their existing observers. A deleted prerequisite leaves the dependent blocked until the gate is explicitly removed. |
| `GET`, `POST`, `PATCH`, `PUT` or `DELETE /api/v1/tasks/{id}/links` | List `{"links":[...]}`. POST accepts an issue or PR URL for a registered repository, or `kind` and `external_ref` for a generic link. PATCH and PUT take the link's `id` in the body. DELETE takes `?id=<link id>`. Add and update return `{"link": {...}}`. |
| `PUT` or `DELETE /api/v1/tasks/{id}/external-run` | Bind, update or remove the run using the typed Core Task external-run fields. The reply includes the committed task and `changed`. |

Core task detail, the link list, and the `task_get` and `task_links` tools give owner reads
the same links. They group issues, pull requests and merge requests by canonical URL and
prefer a delivery link for the group. Saved repository links carry stable `repo_link:` IDs.
An optional `inbox_item_ids` list preserves the Inbox origins when grouped links have more
origins than the primary link. Each Inbox item still has its own governed association for
confirmation, rejection and automation. Web task detail also groups code links from older
managers that return individual Inbox rows.

During the transition, adds for repositories registered with this Assistant Manager use the
same repository bindings as the legacy to-do API, PR polling and delivery checks. An edit
to a repository link can change its label or switch between `reference` and `delivery`.
Removing its last link drops a repository that was attached through a link. An explicitly
attached repository keeps its binding. Generic links, including URLs for unregistered
repositories, use the task link store and updates replace their mutable attributes. The
delegation command owns the `personal_todo` association it uses to replay a delegation.

New links default to `reference`. Only `delivery` links can carry `delivery_state`, which
for repository links reflects a known PR or MR observation. Reference and context links
leave delivery review alone.

Extension tokens with `todos.read` can read visible decisions. Those with `todos.write` can
create a task, edit visible tasks, record outcomes, and change Agent or external-run bindings
under the same visibility and scope rules as the legacy API. Handoffs, gates, links and the
owner's lifecycle actions use full credentials.

For Core creates and ask answers, send the same `X-Persona-Op-Id` on retries to recover the
original result. The receipt identifies the action URL, payload and resolved Manager. Keep
using the original action URL when retrying. Legacy creates keep the existing receipt behavior
for requests that carry images. Legacy clients continue to use their existing pagination and
write envelopes.

## API overview

`/api/v1/todos…` are assistant APIs, forwarded unchanged by hub (`503 assistant_offline` when assistant is disconnected); the last two rows are hub's own APIs, asking assistant for the `todo_id` part.

`GET /api/v1/todos?closed_window=30d` opts into a hot history window: every active to-do, closed rows at or after the hourly 30-day cutoff, and every closed ancestor or task leader needed to preserve `part_of`, effective directions and private-owner inheritance. Counts and the board still describe the complete visible list. The continuation cursor names the row just before the first omitted cold row (the top of the list when the first row is omitted), so every omitted row follows it; `closed_window=all` and an omitted parameter both return the complete legacy list. No history is deleted. The option cannot combine with `closed_limit`, `limit` or `cursor`; an invalid value or combination is 400 `invalid_closed_window`.

| Method | Path | Description |
| --- | --- | --- |
| GET | `/api/v1/todos` | All to-dos (`created_at` descending; the apps sort them themselves), each with `due_at` / `due_date`, `remind_at`, `reminded_at`, `priority`, `project` when set, and `spaces` and `agents` lists (removed rows filtered out; active first by `linked_at` descending, previously involved after by `released_at` descending); a failed start is open, a to-do waiting for the owner also has `ask` ("Waiting for the owner"), an open one nobody works on `orphaned` ("Nobody is working on this"); the hub's merged answer carries `ETag: W/"t1-<hash of its bytes>"`, and a request whose `If-None-Match` names it gets `304` with no body (#9590: most `{"type":"todos"}` change nothing the list holds; the iOS app and the web read it that way, and the web keeps the last list and its tag in memory for one login and applies that list again on a `304`); each row also has `view` and the answer `counts`, the To-dos view the manager works out (#10226, `docs/assistant/todo-status-sop.md` "The hub's view"), with the managers' counts added up by the hub before it takes the tag; counts and `shared_blockers` describe every visible row; they cover every manager only while the hub's features list `todo_view`, and clients order a merged section by `rank`, then `manager`, then `id`; an extension's token (`todos.read`) does not get a to-do it is not shown, and the rows it gets are a device's (#10941, `docs/extensions/extensions.md` "Never shown to extensions"); a list that leaves out one only not told yet says `"partial": true`, and a store that cannot tell answers 503 (#12216); `?closed_limit=` (1–200) is the opt-in bound used by Web and Android (#15683, #25103): the answer keeps every open to-do and the first N closed to-dos in `created_at` order, and for each manager that left rows out the hub adds `closed_cursors` `{manager: {"next_cursor", "has_more"}}`; Web and Android load older rows from Done/Cancelled on demand. Without `closed_limit` the complete list is unchanged for iOS and other callers. `?limit=` (1–200, 50 when only `?cursor=` is sent) and `?cursor=` (the previous page's `next_cursor`, or one of `closed_cursors`) answer one page instead: `{"todos", "counts", "next_cursor"?, "has_more", "oversized"?}`, in the same order and with the same whole-list counts (#14506). A paginated read ignores `closed_limit`, so older closed rows remain reachable. The cursor is the last row's `created_at` and `id`, never an offset, so a row added or removed between reads neither repeats nor skips one; it does not expire, and one whose row was deleted still names the place after it. A page stops before 3 MiB; one row larger than that is answered alone with `oversized: true` and never truncated. An invalid limit, closed limit or cursor is 400 `invalid_todo_limit` / `invalid_todo_closed_limit` / `invalid_todo_cursor`. A paginated read is one manager's list: the request names it with `X-Persona-Manager` or `?manager=` (an extension's token implies its own), and a hub with more than one manager and none named answers 400 `todos_pagination_manager_required` instead of a partial merge. With no installed manager the hub answers 503 `assistant_offline`. A manager that returns a legacy full list to a page request yields 501 `todos_pagination_unsupported`; without page parameters the answer keeps its existing fields and revision header, with `closed_cursors` only when the caller opted into `closed_limit` |
| GET | `/api/v1/todos/revision` | The pushed web read's lightweight validator (#13804) → `200 {"revision": tag}` or `304` when `If-None-Match` matches, with the tag in both `ETag` and `X-Persona-Todos-Revision`; a capable full-list answer carries the latter header too. The manager computes it from its per-process identity, to-do write revision (including seen, restored, Someday and brief changes) and the latest stable view classes, without formatting or projecting the full list. Sending a push alone does not change it. The hub hashes every participating manager's id and token together; any missing, failed or older manager instead returns `409 todo_revision_unavailable`, never a partial validator. The web and the iOS app use this route only while `features` lists `todo_revision` (every manager must name it), keeps its existing complete rows on 304, and falls back to `GET /api/v1/todos` on a changed revision or any failure. Extensions' separately scoped rows do not use this validator. Old clients and the full response's fields are unchanged |
| GET | `/api/v1/todos/{id}` | One to-do as the list has it, `view` included → `{"todo": row}` (#10226), without the list's `manager` stamp (clients keep the row's and send it as `?manager=`); with it (#10465, `assistantwire.TodoItemDetail`) what the paper shows of its history: `rounds` (the latest two that are not Background ones, the latest Background ones making up the rest; `[]` when none), `rounds_total`, `recap` and `results` when there are any, all four left out when its history cannot be read (`docs/assistant/todo-status-sop.md` "The to-do's timeline"); `rounds` can leave out Background rounds `rounds_total` counts, so earlier rounds are paged from the timeline route's own latest page, never from the item's; missing 404 `todo_not_found`; to-dos not loaded yet 503; an older hub or manager answers 405 (`PATCH` / `DELETE` match the path); clients take 405, and a 404 with another `code`, as "not there" |
| GET | `/api/v1/todos/{id}/timeline?before=&limit=` | Its conversation, grouped into rounds (#10465, `assistantwire.TodoTimeline`) → `{"rounds", "more"?}`: the latest `limit` rounds (20 by default, at most 100) before the round `before` names, oldest first, `more` while earlier ones are left; worked out on each read from the feed's items about it (the newest 1000: past them only the rounds that began within them), its decisions, ledger, brief and runs; a `before` that names no round 409 `round_not_found`; missing 404 `todo_not_found`; its history unreadable 503; clients send the row's `manager` as `?manager=`, as for the item; read-only role allowed; an extension's token (`todos.read`) gets no answered cards, and 404 `todo_not_found` for a to-do that may hold the health space's words (opened from or written to by a health conversation, or a run there at any time: `docs/extensions/extensions.md` "Never shown to extensions"), 503 `todo_not_told_yet` with `Retry-After` for one whose conversations or runs cannot be told yet (#12216); an older hub or manager answers 404 with another `code`, which clients take as "not there". Clients use both only while the hub's features list `todo_timeline` |
| GET | `/api/v1/todos/places` | The To-dos sidebar's places with the list's counts → `{"places", "counts"}` (#10226, `assistantwire.TodoPlaces`): All To-dos, Today and Upcoming, then each project with an open to-do and its part of Needs you; across managers the hub adds All To-dos', Today's and Upcoming's numbers and the counts up and keeps each manager's projects, stamped with `manager`; no manager with the route 404 (a manager that failed otherwise: its answer), an older hub 405 |
| GET | `/api/v1/todos/{id}/images/{image}` | The exact bytes of an image attached to the to-do (#11084), with its validated MIME, `X-Content-Type-Options: nosniff` and `Cache-Control: private, no-store`; full and answer-role devices may read it through the same authenticated manager path as the to-do, anonymous callers and extension tokens may not. The to-do rows in list and detail carry only additive `images` metadata (`id`, `mime`, `width`, `height`, manager-relative `url`, optional `name` and `size`), never base64 or a machine-local path; missing to-do or image 404 |
| POST | `/api/v1/todos` | Create `{"title", "notes"?, "due_at"? \| "due_date"?, "remind_at"?, "priority"?, "project"?, "kind"?, "responsible"?, "images"?}` → `{"todo": Todo}`; `kind` `concern` records one of the owner's concerns ("Concerns"; without the hub's database 503), `todo` or none a to-do, anything else 400; `responsible` `{"kind": "session" \| "person", "name", "machine_id"?, "session_id"?}` records a non-Persona responsible party (#12712; invalid kind or blank name 400); nonempty `title` required (400); `due_at` / `remind_at` RFC 3339, `due_date` `YYYY-MM-DD`, `priority` `high` / `normal` / `low` / `""`, `project` a knowledge-base project's slug or name (stored as its slug), anything else (or both due fields, or no such project) 400; read-only role (watch) 403. Each `images` entry is `{"id", "mime", "data", "name"?}`: a UUID, `image/jpeg` or `image/png`, base64 of a complete image of that type, and an optional display name. At most 50 images, each at most 1 MiB decoded; malformed content or a false MIME label 400, an oversized image or too many 413, and no to-do or image is written on rejection. Repository bindings and images commit atomically. The Web shows the picker only while `hello.features` lists `todo_images`, so an older manager cannot silently drop the new field. If a response nevertheless lacks the submitted metadata, the client deletes the incomplete to-do before showing an error; a failed cleanup is reported, never hidden. With `X-Persona-Op-Id` **and at least one image**, the hub's `todo_create` operation receipt returns the first answer to the same request instead of creating twice; a different request under that ID is 409 `op_id_reused`. An image-less create (no `images` field, `images: []` or `images: null`) keeps its pre-image behavior even with the header; without the header either create behaves as before |
| PATCH | `/api/v1/todos/{id}` | Edit `{"title"?, "notes"?, "done"?, "expected_version"?, "force"?, "force_reason"?, "require_close_guard"?, "due_at"? \| "due_date"?, "remind_at"?, "priority"?, "project"?, "part_of"?, "after"?, "responsible"?}` → `{"todo": Todo, "still_running"?, "close_warnings"?}`; only supplied fields change; every committed edit advances `todo.state_revision` monotonically, and supplying `expected_version` enforces CAS (negative 400, mismatch 409 `version_conflict` with `current_version`, #39867); `responsible` sets `{"kind": "session" \| "person", "name", "machine_id"?, "session_id"?}` or clears with `null` (#12712; invalid payload 400); `part_of` / `after` as "Requests in pieces" says (`""` / `null` / `[]` clear them, a link the manager refuses 400); `null` (or `""`) clears a due date or reminder, `""` takes it out of its project; either due field replaces the other; a new `remind_at` is pushed again; user completion-state changes clear `done_by` / `done_reason`, and reopening records `reopened_at`; `"done": true` runs CloseGuard over active Agents, open external waits (`parked`, `waiting_kind: "external"`, runtime `phase: "waiting"`), open non-draft PRs, active `external_run`s and active watches: owner closes preserve one-tap completion with `close_warnings`, while non-owner callers or `require_close_guard: true` return 409 `todo_close_blocked` (`todo_close_active` for active-Agent-only non-owner holds) with structured `blockers[]` unless `force: true` and a non-empty `force_reason` (<=500 characters, recorded in `done_reason`) are supplied (`force` without `force_reason`, `force_reason` without `force`, or either when `done` is not `true` 400); `"done": true` on a to-do whose Agent never started (recorded with `start_error`) is the owner closing it: `start_error` cleared, `done_at` now (#3713); `"done": true` on an open concern 409 (only its report closes it, "Concerns"); missing 404; read-only role 403 |
| POST | `/api/v1/todos/{id}/cancel` | Cancel an open to-do directly into the FSM `cancelled` lifecycle state (`done_by = "cancelled"`, `cancelled_at`, `cancelled_reason`, `state_revision` incremented) with optional `{"reason"?, "expected_version"?}` → `{"todo": Todo, ...}` (#39867); `reason` trimmed and capped at 500 characters (400); negative `expected_version` 400; stale `expected_version` 409 `version_conflict` with `current_version`; open concern 409 (must close via `ReportConcern`); missing 404; full credentials required (non-full role 403) |
| POST | `/api/v1/todos/retitle` | Give short titles to task to-dos previously named from the prompt's first line ("To-do titles") → `{"dry_run", "todos": [{"id", "old_title", "new_title"}]}`; `?dry_run=1` lists without changes; read-only role 403 |
| POST | `/api/v1/todos/import/reminders` | Import reminders from the phone `{"items": [{"external_id", "title", "notes"?, "due_at"? \| "due_date"?}]}` → `{"created", "updated", "unchanged", "skipped"}` ("Imported from Reminders"); at most 1000 items; a missing `external_id`, an unreadable or doubled due date 400 (nothing of the batch taken); read-only role 403 |
| POST | `/api/v1/todos/accept-verifications` | Accept all in the main conversation's To verify tray (#21863): `{"conversation","items":[{"todo_id","asked_at"?}]}`, 1 to 50 tasks; accepts only plain verifications in the round named and reports each item `accepted`, `handled`, `skipped` (with why) or `failed` ("Waiting for the owner"; `docs/protocol/protocol.md`); not the main conversation 403; read-only role 403 |
| POST | `/api/v1/todos/{id}/accept` | Verify a to-do from a briefing's Accept button `{"asked_at"}` (the `brief` feed item's `accept[].asked_at`, `docs/protocol/protocol.md`) → `{"ok":true}`; when no Agent can receive a recorded decision (none live, its computer offline or its Agents not listed, or a send that failed before anything was typed, such as the node's "Authentication required", #17431), the same 200 carries `delivered:"none"` and `reason` (why, one line in the request's language) and the supervisor receives the choice; no `asked_at` 400; not the round that waits now (the to-do was reopened or asked again since), already verified or never asked 409; another delivery failure answers 502 with code `accept_not_taken`, in the request's language with the reason (nothing taken or recorded, `delivered:"none"`, the button works again); a send whose answer never came or that the node isn't sure of 502 `send_in_doubt` (`delivered:"unknown"`, or `"yes"` when it reached the Agent and what followed failed), which says the recommendation may be with the Agent already and to look before taking it again (#10465; the round still waits); the Agent's node refused it with a code of its own 423 with that code (`delivered:"none"`, #7343; not the 409 other node calls answer, `apierr.Call`: the installed iOS and Android apps, and web pages before #7343, take any 409 on this route for "already handled" and lock the button, while 423 reads as a failure to all of them, which shows the hub's sentence and keeps the button): `dialog_open` (a dialog has its terminal) also carries `machine_id` / `session_id` of that Agent and `dialog`, the dialog's first line (read off its screen when the node did not say it: a Codex picker such as "Approaching rate limits"), and the web's decision row says so on the row with an **Open terminal** button, rather than taking it for a round already answered; the stored asks could not be read or the acceptance could not be saved 503 (nothing verified, the button works again); the ask may have no Lark card (the bot is not set up, or its task reports are off); read-only role 403 |
| POST | `/api/v1/todos/{id}/done-check` | Run an "Automatic completion" judgment → `{"verdict", "reason", "would_close", "skip", "replies", "signals"}`, no database write ("Automatic completion"); `{"apply": true}` (Re-check) writes it and adds `applied`, `stage` (#4867); missing 404; read-only role 403 |
| DELETE | `/api/v1/todos/{id}` | Delete to-do and associations → `{"ok": true}`; Agent sessions untouched; missing 404; read-only role 403 |
| PUT | `/api/v1/todos/{id}/spaces/{mid}/{space...}` | Link an entire workspace project → `{"ok": true, "linked": N}`; `space` is URL-encoded project name (wildcard path); completed to-do cannot be linked (409); missing 404; read-only role 403 |
| DELETE | `/api/v1/todos/{id}/spaces/{mid}/{space...}` | Unlink the project (physically delete this project's space-linked Agents under the to-do) → `{"ok": true}`; missing 404; read-only role 403 |
| PUT | `/api/v1/todos/{id}/agents/{mid}/{sid}` | Link an existing Agent (no message) → `{"ok": true}`; clears `dismissed_at`; completed to-do cannot be linked (409); missing 404; read-only role 403; for an Agent its computer does not list, when the computer is on, an extension's token gets 409 `agent_not_listed` with `Retry-After`, and the owner's token gets it only when the live node confirms the session missing (`probeUnlistedSession`; one just started is listed on a retry; an id it never lists, such as a guessed one, is refused rather than stored as a link no state reaches, #27110), while a miss the node does not confirm (a lagging list, a reconnect, a failed probe) links as before (#27139); an extension's token also gets 404 `machine_not_found` when the computer is not one of the hub's and 503 `machine_offline` with `Retry-After` when it is off, where the owner's token still links it (#10941, #12216) |
| DELETE | `/api/v1/todos/{id}/agents/{mid}/{sid}` | Remove Agent (soft removal: sets `released_at` and `dismissed_at`, excluded from API and never automatically relinked) → `{"ok": true}`; missing 404; read-only role 403 |
| PUT | `/api/v1/todos/{id}/external-run` | Link or update the generic external workflow run → `{"todo": Todo, "changed": bool}`. Body `{"source", "run_id", "status", "summary"?, "url"?, "updated_at"}` (`TodoExternalRun` in `schema/wire/todo-external-run.schema.json`). `running`/`waiting` are active (`waiting` reads as Needs you · `agent_asks` on an idle to-do; see Generic external runs); `done` moves a supervised task to review; `failed`/`cancelled` wake its supervisor for follow-up. An identical repeat is a 200 no-op. A different run already linked is 409 `external_run_linked`; an older time is 409 `external_run_stale`; the same time with different fields is 409 `external_run_conflict`; a terminal run cannot change again (409 `external_run_terminal`), and a later attempt uses a new `run_id`. A closed to-do 409 `todo_closed`; missing 404; read-only role 403 |
| DELETE | `/api/v1/todos/{id}/external-run` | Unlink the external run without deleting the to-do → `{"todo": Todo, "changed": bool}`; no binding is an idempotent 200 with `changed: false`; missing 404; read-only role 403 |
| PUT / DELETE | `/api/v1/todos/{id}/seen` | The owner saw it in Just finished (`PUT`: Got it, or opening it, #5707) or not (`DELETE`: Undo) → `{"todo": Todo}` with `seen_at` set or gone; `updated_at` does not move; `{"type":"todos"}` is broadcast; missing 404; read-only role 403 (`docs/assistant/todo-status-sop.md` "Seen") |
| PUT | `/api/v1/todos/{id}/restored` | The owner brought an inactive to-do back (Restore, #10226) → `{"todo": Todo}` with `restored_at` now; `updated_at` does not move; `{"type":"todos"}` is broadcast; missing 404 `todo_not_found`; read-only role 403; to-dos not loaded yet 503 ("Restores and Someday") |
| PUT / DELETE | `/api/v1/todos/{id}/someday` | The owner put an open to-do off to Someday (`PUT {"until"?}`, #10226: until an RFC 3339 time ahead, or with no body or `null` with no date) or took it out (`DELETE`) → `{"todo": Todo}` with `someday_until` set or gone; `updated_at` does not move; `{"type":"todos"}` is broadcast; an `until` not ahead, later than `9999-12-31T00:00:00Z` or unreadable 400 `someday_until`; `PUT` on a closed to-do 409 `todo_closed`; missing 404 `todo_not_found`; read-only role 403; to-dos not loaded yet 503 ("Restores and Someday") |
| PUT | `/api/v1/todos/{id}/thread` | Bind the to-do to a chat thread `{"channel", "chat_id", "thread_id", "title"?}` (replaces the one it had) → `{"todo": Todo}` with `thread`; the three ids are trimmed, required and at most 256 characters (400), the title is trimmed and clipped to 200; another to-do holds the thread 409; missing 404; read-only role 403 ("Chat thread") |
| DELETE | `/api/v1/todos/{id}/thread` | Unbind it → `{"todo": Todo}`; a to-do with no thread stays as it is; missing 404; read-only role 403 |
| GET | `/api/v1/todos/{id}/decisions` | Decision list → `{"decisions": [...]}`, chronological; effective only by default, `?all=1` includes superseded decisions (with `superseded_by`); `[]` when none; missing 404, and so is a to-do an extension's token is not shown (#10941, `docs/extensions/extensions.md` "Never shown to extensions") |
| POST | `/api/v1/todos/{id}/decisions` | Record manually `{"question", "choice", "reason"?, "supersedes_id"?}` → `{"decision": Decision}`; empty question/choice 400, `supersedes_id` not an earlier decision in this to-do 400; read-only role 403 |
| POST | `/api/v1/todos/{id}/decisions` (extension, `todos.write`) | An extension's outcome `{"question", "choice", "reason"?, "ref"?}` (e.g. a scheduler's acceptance evidence) → `{"decision": Decision, "inserted"}`; `source` is always `outcome` (`manual` or another source 400), `source_machine` is `extension:<id>`; `ref` (at most 200 characters, no `#`) becomes `source_message` `ext:<id>:<ref>`, so a replay with the same ref and question writes nothing and answers `inserted: false`; `supersedes_id` 400. A full device may also pass `"source": "outcome"`; `ref` is the extension's only |
| POST | `/api/v1/todos/{id}/decisions` (`"source": "reported"`) | Report a concern's outcome by hand `{"choice", "source": "reported"}` (`choice`: what the owner was told; the question is the concern's title) → `{"todo": Todo, "closed"}`: writes the `reported` decision and closes the concern in one write; already closed: the report is kept and `closed` is false; not a concern or empty `choice` 400; an extension 400; missing 404; read-only role 403 ("Concerns") |
| PATCH | `/api/v1/todos/{id}/decisions/{did}` | Mark supersession after the fact `{"supersedes_id"}` (empty string undoes) → `{"decision": Decision}`; same rules; missing 404; read-only role 403 |
| POST | `/api/v1/sessions` | Create session, optional `todo_id`: after successful creation, automatically link within the same request; missing to-do 404, completed 409, read-only role 403 |
| POST | `/api/v1/sessions/{mid}/{sid}/messages` | Send message, optional `todo_id`: automatically link after success; missing to-do 404, completed 409, read-only role 403 |

New To-dos & Tasks is on by default for each Assistant. In Web Settings › Labs, turning it off immediately restores
the previous experience and keeps saved data. Partial Assistant settings updates preserve an explicit opt-out.
Reset turns it back on. See [Web Labs](../web/web.md#labs) (#14538).

For `todos_v2` reads, the manager uses one settings snapshot for rows, counts, the board, and the list revision.
The optional `child_summary` counts direct children across the full history using the same views as the list.
`parent_title` names the direct parent when the manager can resolve it. Both fields can appear on rows and on
their entries in `board.status_groups` and `board.sidebar_tree`, even when `closed_limit` omits the related to-dos.
When the hub merges several managers' lists, `boards_by_manager` maps the IDs of managers that supplied a board to
their complete board objects. A request scoped to one manager can use its existing `board` field.

The manager reuses the serialized `GET /api/v1/todos` response across full-access clients with the same
effective filters, paging or closed-row limit, field selection, and language. The full response,
`fields=list`, and `fields=notes` use separate entries. After a change, one reader rebuilds an entry while overlapping
readers of that variant wait. This is an internal optimization, separate from the client revision endpoint;
scoped readers, including extensions, and the assistant's `todo_list` tool do not use it.

Reuse requires both the to-do and view revisions and the underlying projection inputs to remain current.
Supervision, decisions, blockers, settings, labels, and live Agent state can change what the list shows even
without a to-do edit, and time alone can change a row's placement. The manager checks these dependencies
before reuse and does not keep an incomplete read. When changing the list projection, account for any new
input or time boundary in `server/internal/assistant/todo_list_cache.go`, or do not cache the affected response.
The manager aggregates lookup and retention outcomes under fixed labels such as `revision`, `view`, `deadline`,
`input`, `store`, `incomplete`, `size` and `changed`, counts evictions, and logs at most one `todo list cache`
summary per minute. `lookup_revision` is the total revision count; `lookup_revision_rows`,
`lookup_revision_categories` and `lookup_revision_both` break that total down by the counter that changed, and
sum to it. Requests that bypass the cache contribute `skip_extension`, `skip_readonly`, `skip_other_role` or
`skip_unversioned`; a window with only bypasses still emits a summary. The labels and numeric counts never contain
raw roles, query values, extension or to-do ids, version hashes or errors.

Dependency readiness uses to-do completion, required acceptance, bound PR observations, and explicit blocker resolution.
Legacy `unlock_stage`, `unlock_contracts`, and stage-blocker conditions remain readable as context. An approved `after`
edge still names its prerequisite after a Labs rollback. The `GET /api/v1/todos/mergetrain` read endpoint retains its
`repos` and `by_todo` shape under `todos_v2`. Its position labels are display context, and entries give the observed
`conflicts`, `head_oid` and `checked_at`. Saved merge-train rows remain in storage, while Agents coordinate the work.

### Generic external runs (#16160)

`external_run` is for work a to-do tracks in a workflow system outside Persona. Core stores only
`source`, `run_id`, `status`, optional `summary` / `url`, and the runner's `updated_at`; it has no repository, CLI,
workflow, job or vendor-specific fields. An extension or runtime adapter owns the translation from its own API.

The binding is opt-in. A to-do without one keeps its existing JSON, counts and wording.
`running` and `waiting` keep the to-do out of idle and inactive states. On an open to-do with idle local execution,
`running` projects as working (`agent_running`, line `working` with the summary as `text`), while `waiting` means the
outside Agent waits on the owner (a choice or permission card in its runner) and projects under Needs you with reason
and line `agent_asks`: `run` is the `source`, `text` the `summary`, else the status. It lists no `asks` of its own (the card is
answered in the runner) but keeps the to-do's own open decision, as every Needs-you row does. Without materialized
state (the legacy reading) the same idle rule holds: a local run that works, starts or runs in the background keeps
the to-do in Working. Clients that know `agent_asks` already treat it as an Agent asking. `done` is finished
work awaiting review; `failed` and `cancelled` remain open for follow-up, and their `finished` line carries the
`summary` (why it stopped, such as a usage limit, an expired sign-in or an offline computer) as `reason` when the
runner gave one; clients that ignore unknown line arguments are unaffected. For a supervised task, an active-to-terminal
update also wakes the existing supervisor path (`review` for `done`, `idle` for a failed or cancelled run), so the
supervisor and the list agree. A terminal run is final; a retry or later attempt links a new `run_id`.

`source + run_id` identifies one run across all to-dos. Updates are ordered by `updated_at`: an identical replay is a
no-op, an older timestamp is refused instead of regressing state, and the same timestamp with different content is a
conflict. Unlinking removes only this binding and leaves the to-do, its notes, Agents and history intact.

### Session decoration fields
In session lists (`GET /api/v1/sessions` and WebSocket `sessions` pushes), hub injects to-do fields using the assistant snapshot's report (`todos.links`):
```jsonc
"todo": {
  "id": "todo_weather",
  "title": "Release weather App 1.3"
}
```
Only present when the session is currently associated (`released_at` and `dismissed_at` both `NULL`) and the to-do is unfinished. On release, transfer or completion, the field automatically clears; clients need no frontend join.
The internal `spawn_from` field carried in session reports is stripped before hub pushes to clients.

### Live WebSocket pushes
- `{"type":"todos"}`: broadcast on to-do creation, edit, deletion, whole-project link/unlink, Agent association changes, a change of its chat thread, or when its `ask` comes up, is taken or ends ("Waiting for the owner"); clients refetch `GET /api/v1/todos`. The manager sends one per write: the changes made within 100 ms of the first (`todosSettle`; one step of a task writes its to-do from several places) go out as one event, and a change made after it went out sends another, so the last read of every change starts after it (#5995). Separate writes still come in bursts: the App (`TodoStore.pushed`, #16760, #39610) keeps one such read out at a time and reads at most once every 10 s for pushes: a push more than 10 s after the last pushed read (of the list, or of its revision) ended reads at once, one sooner waits until then and every push meanwhile is that one read; the owner's own reads (a write's confirmation, a pull, a page coming up; not a reconnect, the views' clocks or a Persona conversation opening) neither start nor wait for it, cover a push already waiting for it (if that read fails, the push is read again), and for 10 s after one keep pushed reads only 2 s apart instead (the hub's echo of the owner's write, then an Agent starting on it, show within about 2 s); a task plan waiting for the owner's Start reads at once. Opening a Persona conversation (`TasksStore.load` → `TodoStore.conversationOpened`, #41256) reads the list as the app's own read, and only while it may be stale: the event socket is not connected (or is stalled), it is the first opening on this connection or since the app came back to the front, the last read failed or came from another hub or account, the last answered read is more than 30 s old, or a notification (the system's, or the in-app banner's Open: `AppModel.openExternal`), a widget or the lock screen brought the person in within 10 s; switching conversations read it every time. A pushed read whose answer is thrown away for a change made on the phone meanwhile (a rename or a tick takes the write's reply and reads nothing after it) reads its push again at once, unless a read begun after it (a write's confirmation) already landed: openings no longer cover it. It asks `/todos/revision` first while the hub lists `todo_revision`, and holds pushes while the Persona tab is not in front (at most 30 s; the tab coming back reads what waited at once). A task's ask coming up arrives as this same push, so its row can take up to 10 s; Agents' approval, question and plan-approval cards come as `interaction` pushes and never wait for it. The web (`todosPushed` in `web/src/lib/store.ts`) first settles 200 ms, then makes one lightweight conditional `/todos/revision` read when the hub lists `todo_revision`; 304 keeps the complete rows it already has, while a changed or unavailable revision uses the original complete read. A push during that check asks for one more settled check, however many arrive meanwhile. While the list keeps changing, complete reads caused by pushes start at least 2 s apart (`TODO_PUSH_MIN_GAP` in `web/src/lib/todo-pushes.ts`, #19306): a hub pushing about once a second had one tab read the complete list 50–60 times a minute. The first change after a quiet spell still reads after the 200 ms settle. Hidden pages hold the push until they become visible, and a write made by the page itself still refreshes immediately. An agent link's title snapshot drops the status mark a terminal title starts with (`todoAgentTitle`), and an unchanged snapshot is not written: an animated title from an older node or another engine no longer writes the link and pushes the list on every session list (#19306).
  The same push also goes out when what a row's `view` files it under changes with no write to its to-do (#10226, `server/internal/assistant/todo_view_push.go`): its phase, section, reason, ask ids and the card each is answered by (`interaction`, #10465), the Inactive, Can wait and seen marks or its steps' count, but never its line's arguments, `since`, `next_change_at` or `rank` alone, so a working Agent's steps send nothing (the list's bytes still carry its latest line when a client reads). The one exception is the seen mark: the first step after the owner looked at a working row clears it and pushes once. The manager keeps what each to-do was filed under as first worked out after the last push. Three things work views out and compare: every list read; a change of the sessions on a computer where an open to-do has a run (its node's list, a card, a turn seen), after one second for the rest, recomputing only the open to-dos with a run there, the to-do each is a step of and its steps; and a timer at the earliest `next_change_at` (Just finished's 24 hours, 48 hours to the Inactive mark), recomputing only the to-dos whose moment passed, never more than once a minute and never sleeping more than an hour. The last two never copy the whole list: a failed start among them is held superseded from each to-do's title, PR, plan and close alone. A difference from the recheck or the timer sends one settled push. One a list read finds waits a second first, and a push meanwhile tells it, so changes coming one after another go out as one. Views worked out from to-dos read before a push change nothing. What the apps were told lives in the manager's memory only, so the first views worked out after it starts push once: a run may have come to ask while it was away. Old clients, which work rows out themselves, just read more often when it matters.
- Session-change push: when to-do/association changes affect sessions, assistant reports a new snapshot; hub compares which computer's sessions changed and re-pushes that computer's `sessions` event.

### Status codes and roles
- Missing title or malformed parameters: 400 Bad Request.
- Missing to-do: 404 Not Found. Old hubs without to-do APIs return 404; clients hide the entry point without an error popup.
- Linking to a completed to-do: 409 Conflict. Binding a chat thread another to-do holds: 409 Conflict.
- Assistant disconnected: 503 `assistant_offline` (to-do APIs and create/send with `todo_id`).
- Read-only role (e.g. paired Apple Watch, `role: "answer"`): every to-do write API (POST / PATCH / DELETE / PUT), plus create/send with `todo_id`, returns 403 Forbidden.

### Board read contract

This contract serves to-do clients that render the same status, actions and counts across devices. For a row with
stored state, the v2 projection uses the lifecycle and execution section table and the active blocker edges.
Bound session data supplies display text and evidence for the current ask. The legacy view covers earlier rows
without stored axes and the rollback layout. An open to-do with idle local execution can use its explicitly
bound external run's recorded status. A detail read projects the target and its direct hierarchy, with
blocker labels looked up by ID. Rank belongs to a list section, so a single detail has rank zero.

- `board.project_groups` partitions the complete board by effective direction, then explicit project or the
  bound repository set. Each to-do belongs to one group. Its counts describe that group's membership, including
  folded rows. A repository set retains every binding.
- `primary_wait` carries the chosen wait and its typed target. A pull request is identified by `repo_key` and
  `pr_number`, independent of captions and catalog bindings. `repo_id` identifies the matching binding when
  present. A wait may also identify a target to-do or the persisted blocker edge.
- `board.pending_decisions` contains current answerable batch decisions. Each candidate's `ask_id` and
  `asked_at` can be sent as `expected_ask_id` and `expected_asked_at`.
- `board.due` (#19376) splits the open to-dos into `overdue`, `due_today` and `later` in the owner's time zone, with
  the moment the next to-do changes bucket (`next_boundary`). Undated to-dos are in `later`, after the dated ones.
  `duegroups.Board` reads each due the way the list's projection does (`projection.DueMoments`), and
  `projection.NextReadBoundary` includes the start of a due day so the cached list expires when a bucket changes.
  Buckets, order and merge rules: [Due buckets on the to-do board](../protocol/protocol.md#due-buckets-on-the-to-do-board-19376).
  The web and the iPhone draw them as the list's **By due date** grouping, offered only while the board carries `due`
  (the web in [web.md](../web/web.md), the iPhone and iPad in [ios.md](../apple/ios.md#directions-and-pinned-chats-4352)).
- The complete list and assistant settings expose `settings_revision` for the effective to-do settings and
  `todo_contract` for backend capabilities. The layout setting is independent of capability advertisement.
  A merged list advertises the common capabilities and includes settings revisions by manager.
- PATCH, both seen operations and DELETE can return a `summary` and signed board `counts` deltas. Apply counts
  only when `base_count_revision` matches that manager's loaded count revision, then keep `count_revision`.
  A merged board lists `count_revisions_by_manager`. A missing delta calls for a list refresh.

The board and its row projections, decisions, cursors and write deltas come from
[`schema/wire/todo-board.schema.json`](../../schema/wire/todo-board.schema.json). The hub combines the managers'
typed groups and counts in manager order. It retains unknown enum strings on the wire. Omitted project groups,
pending decisions or due buckets on a contributing board mean the merged read cannot supply that field. Go and Web share
[response fixtures](../../spec/fixtures/todo-board/README.md) for the board and closed history.

## Whole-project linking and automatic linking

### Whole-project linking
A herdr workspace can be linked as a whole to an unfinished to-do:
- On linking, batch-link every currently online Agent in the project (state not offline), `source = "space"`, `via = "<machine_id>/<space>"`.
- If the project is already linked elsewhere, unlink it first (remove the old to-do's space-linked Agents belonging to this project), then transfer to the new to-do.
- If an Agent in the to-do was dismissed, whole-project linking clears that dismissed state too.
- Unlinking deletes the workspace association and physically deletes Agent rows under this to-do with `source = "space"` and this project's `via` (manual/spawned Agents remain).
- Workspace writes (link, move, unlink, rename and task deletion) commit and publish their ownership changes in the same order. Session lookup happens outside that write boundary; a superseded request cannot later attach Agents to its former owner. Pending automatic Agent writes recheck current workspace ownership before persistence.

### Automatic linking with a project
When assistant receives a computer's session list (`sessions.changed`), it checks online Agents in whole-linked projects:
1. Agent currently has no other active to-do association (automatic rules do not take Agents away from other to-dos);
2. Target to-do has never had any record of this Agent (active, previously involved or manually removed all count as previously present, so no automatic relinking);
When both hold, automatically link to the to-do (`source = "space"`).
Automatic linking first updates assistant memory and reports to hub immediately (hub pushes that computer's session list again); database writes happen in background and roll back if they fail.
Previously hub linked it itself and included the association in that same session-list push; now it waits for the next push after assistant reports back (one bus round trip).
Automatic linking stops when a to-do is completed and resumes when reopened.

When a workspace gets another name, through hub (shared with pin/mute's rename API) or at its computer (hub sees it in the computer's list, [protocol.md](../protocol/protocol.md) ("Renamed workspaces")), hub tells assistant (`todos.space_renamed`), migrating the space name in `todo_spaces` and corresponding `via` in `todo_agents` together. Assistant writes database first, then memory and broadcasts `{"type":"todos"}`. If the new name is already linked to another to-do (unique-index conflict), this project's old to-do link is invalidated and cleaned up, with a log entry. A name no to-do is linked to changes nothing. No migration if assistant is disconnected ("Known limitations", item 5).

## Following spawned Agents

For a supervised Agent's explicit handoff to a separate session, prefer `task_spawn` (or
`personad tool task_spawn` from its terminal; the same entry runs the Agent's other own tools, such as its to-do's
`todo_decisions`, #12096). The manager records the child on the caller's existing to-do with the
same supervisor before returning; the Agent never reads a hub credential or chooses a to-do ID. See
[Separate sessions within a supervised task](unified-entry.md#separate-sessions-within-a-supervised-task-5751).
Native Codex sidecar ancestry and UI folding alone do not create a to-do link. A standalone runtime
`create_thread` without parent metadata is not a supported supervised handoff.

Child Agents spawned by a linked Agent automatically join the same to-do, tracking their parent hierarchy:
1. **Parent marker**: an active Agent on an unfinished to-do has a `persona_todo_ref` marker on its herdr pane, value `<todo_id>@<machine_id>/<session_id>`.
2. **Dispatcher passes the marker**: after launching a child, the dispatcher reads its own pane marker and writes the value to the child's pane as `persona_from`.
3. **node reports, assistant associates**: when discovering sessions, node copies `persona_from` into `spawn_from` and reports to hub; hub passes the session list unchanged to assistant (`sessions.changed`). Assistant parses to-do ID/parent Agent; if unfinished, child has no active association and no history in that to-do, automatically link it (`source = "spawned"`, `via = "<parent_machine>/<parent_session>"`). Following does not depend on parent being online or on the same computer.
4. **Grandchildren follow**: after the child joins, node also sets `persona_todo_ref` on its pane; further generations follow the same marker mechanism for display and following. This marker-based following is separate from the explicit `task_spawn` tool: the tool permits only one supervised handoff layer, and an active `source = "spawned"` caller neither sees `task_spawn` nor can invoke it (#11999).
5. **Consume the marker**: after child gets an active association, node's periodic reconciliation automatically clears its pane's `persona_from`, preventing mistaken relinking later.

### Dispatcher contract and example command
After launching a child Agent (on the same or another machine), the dispatch script should copy the marker as follows:
```sh
REF=$(herdr pane get "$HERDR_PANE_ID" | jq -r '.result.pane.tokens.persona_todo_ref // .result.pane.tokens.persona_from // empty')
[ -n "$REF" ] && herdr pane report-metadata "$CHILD_PANE" --source persona --token "persona_from=$REF"
```
Note: for a child on another machine, read the parent pane marker locally, then send the command that writes `$CHILD_PANE` to the target machine's herdr.

### botmux following
botmux sessions have no herdr pane or `persona_from`. node reads each session's Lark group (`raw.chatId`) and thread-root message (`raw.rootMessageId`) from `botmux observe --include-raw`, then reads `orchestrate-dispatch.json` in the botmux data directory (`SESSION_DATA_DIR`, otherwise the directory referenced by `~/.botmux/.data-dir`, otherwise `~/.botmux/data`): keyed by dispatched thread-root messages, with `orchSessionId` identifying the dispatching session (`botmux dispatch --session-id`). These three values report to hub with the session (`chat`, `topic`, `dispatched`) and are stripped before pushing to clients. After the first two rules, assistant tries two more, only for Agents with no active to-do and no previous record in the target to-do:
1. **Follow dispatch**: if the session's thread was dispatched with `botmux dispatch` by a session (on any computer; offline counts if still in its computer's list, i.e. offline no longer than `offlineWindow`) linked to an unfinished to-do, join that same to-do (`source = "spawned"`, `via = "<machine>/<session>"`).
2. **Follow the group**: among unfinished to-dos linked by other online botmux Agents in the same Lark group, if the largest count is at least twice the runner-up (automatic when only one to-do exists), join it (`source = "chat"`, `via` is group id; client shows **Same Group**). Ties or insufficient margin do not link; wrong links can be changed manually. Agents linked by this rule do not vote (otherwise one Agent could spread a to-do across the entire group), nor do Agents on computers with no list report for 10 minutes.

## herdr markers and reconciliation

Under herdr, to-do associations map to pane markers (shown in the sidebar):
- **Written markers**: for Agents linked to unfinished to-dos, node maintains two metadata tokens on their pane:
  - `persona_todo`: to-do title;
  - `persona_todo_ref`: `<todo_id>@<machine_id>/<session_id>`.
- **Clearing markers**: when a to-do completes, is deleted or an Agent is unlinked, node clears its `persona_todo` and `persona_todo_ref`.
- **Source/namespace protection**: all writes/cleanup use `--source persona`. Reconciliation only touches `persona_todo`, `persona_todo_ref` and `persona_from`, never user or other plugin metadata.
- **Periodic reconciliation**: assistant sends expected markers by session ID (node RPC `todo.sync_session_tokens`, via `device.call`): immediately for computers whose associations changed, no resend otherwise; on a new node/hub connection (`connected` in `sessions.changed` changes: node may have restarted, do not touch markers until received), resend all with the first session list on that connection, like hub's former immediate resend after node reconnect. node resolves live panes dynamically only from currently living sessions and host-reported current Agent sessions, compares herdr's markers with expectations, fills missing and removes surplus markers. If two sessions map to one pane, only the live one counts. node reconciles every 30 seconds; after herdr restart, pane-ID change or hot handoff, markers restore on the correct new pane without old exited sessions contaminating it.

## State calculation rules

Clients calculate to-do runtime state live from linked active Agents; it is not persisted. Use the first matching state in this priority order:

| Priority | State | Condition |
| :--- | :--- | :--- |
| 0 | Didn't Start | Agent for a task created from chat failed to launch; the manager records `open` / `start_failed`. The v1 API carries the failure time in `done_at` with `start_error` (#1077). It still waits on the owner: the To-dos SOP counts it open while rule 1 keeps it in Waiting on you, and so do the assistant's snapshot (marked "（没开起来）" in its open index) and `todo_get` (#10365). A supervised task whose new tab is kept by its computer (`shell_waiting`, `agent_start_stalled`) is first remedied, still "starting" to clients ("Remedying a start" below) |
| 1 | Done | Explicit user completion or main-chat review acceptance (`done_at != null`); `done_by = "auto"` is a legacy state from before #5732. Cancelled rows are a separate state with their reason, not Completed |
| 1.5 | Timed out | `supervision.state == "timed_out"`: an unattended stalled terminal Agent was stopped after `max(60 minutes, expect_minutes × 3)` without supervisor action or real progress. The to-do stays open and retains the original session and workspace; **Continue** resumes that session through `POST /api/v1/todos/{id}/retry`, and a new turn clears the timeout. An unrecoverable conversation keeps its invalid-conversation refusal instead of resuming. Runtime-owned sessions do not get this state (#4784; `docs/assistant/unified-entry.md` "Supervision") |
| 2 | Needs You | A linked active Agent is `needs_you` (waiting for question, plan approval or authorization) |
| 2.5 | Interrupted | A linked active Agent is stopped (`unread` / `idle`) with `turn_error`, no other participant is working or waiting to resume, and the task is not parked: a model-service failure interrupted the turn, or the hub reports a task turn with no output (`turn_error_kind` `no_output`, or `stopped` when Persona's Stop interrupted it, #10187, "Automatic completion" below), unfinished (#10399). **Continue** is only for recoverable errors or these silent turns. Account-sealed compaction marks the conversation invalid and directs the owner to a new conversation; it gets no retry. Closed tasks remain Done. A subscription usage limit is not this (the next row) |
| 2.6 | Usage limit | A linked active Agent is stopped with `turn_error_kind` `usage_limit`, and the reset is not known or not more than 10 minutes past. Not red and not Interrupted: "Usage limit · resumes <time>" when the CLI or the hub will continue it, "Usage limit · resets <time>" when nothing will. An older hub that does not send the kind stays Interrupted |
| 3 | Unread | A linked active Agent is `unread` (task finished, not viewed yet) |
| 4 | Active | A linked active Agent is `working` (working or starting) and not waiting (next row) |
| 4.5 | Waiting | A linked active Agent ended its turn but something brings it back (#3274): only background commands, subagents, Monitors or workflows it started still run (`background_working`), or the hub waits out another agent, a deploy / CI / a time, or a moment's model failure for it and wakes it (`work.phase` `blocked`, `work.on` `agent` / `external` / `transient`). A wait only the agent's own process ends (background work, a /loop) is dropped once the node lists the agent as cut off (`interrupted`): its process is gone, so the task reads Follow up and, when nothing else brings it back, Nobody is working on this (#5124). Shown with what it waits for (`work.line` / `work.wait`), its label naming what it waits on (web, #11090; `waitReason` in `web/src/lib/todo-wait-reason.ts`, first that holds): **Waiting on you** (等你) in the attention color when it waits on the owner by the sidebar badge's predicate (`waitsOnOwner`, "Sidebar and main navigation" below), so the label and the badge agree; otherwise, in a neutral color, **Waiting on background work**, **Waiting to retry**, **Waiting on a prerequisite** (another Agent, or its `prerequisite_blockers`), **Waiting to merge / deploy** (its `delivery` held by others, a fresh open PR, a park on a merge review, an `undelivered` check), **Waiting on something external** (what its Agent named in `work.wait`, a park on a person, an event or a date, a `waiting` check), else **Paused (nothing needed from you)**, never the attention color; iOS and Android still say 等待中 and follow; under way like Active in the dock, the board, Today and the brief. The hub's `taskState` sends `waiting` on task cards. On a hub with bounded lists the web reads a task's agents from the list's rows (the Agents window, and `taskRows`: the list's deltas and one exact lookup for an open task's agent outside it), not only from opened chats |
| 5 | Follow up | All linked active Agents are stalled (`idle` seen, `offline` not running, or launch failed) with nothing to bring them back |
| 6 | Not started | No linked active Agents |

- **Nobody is working on this** is not a row of this table: the hub works it out, since it needs to know whether the Agents' computers are connected and whether a wake is pending, and sends it as `orphaned` on the to-do ("Nobody is working on this"). A client that shows it puts it ahead of Interrupted and Follow up; one that does not shows the row above as before.
- **Own draft PRs** (#9426): the PR observer compares the draft author's login with the authenticated GitHub account
  (`GET /user` through the same forge). Matching open drafts carry `own: true` in their PR facts and emit `draft_pr`
  for the supervisor, even when the task is parked and no Agent is running. Other authors and unavailable identity
  never emit it; ready PR reads do not need the identity lookup. Each followed PR has its own pending signal.
  Before dispatch, the signal must still name fresh, open, own-draft facts at the same head and a PR the task and
  stage still follow. Busy supervisors keep raw signals pending, not rendered relays. The existing permanent
  task/PR/head fingerprint prevents repeated notices; a deferred delivery does not consume it. Handling lives in
  the canonical supervision instructions: check readiness or record why draft is intentional, without granting
  new ready/merge/deploy/contact authority. The observer does not accept, unpark or change the PR. Existing
  non-draft merge-wait classification is unchanged; this is not proof of a historical task's silence.
- To-do list ordering: unfinished first (same state by `created_at` descending), completed collapsed at bottom.
- Completion means the task is over: its Agents' sessions no longer say they currently work for it; **Reopen** to continue. A chat-dispatched task the hub completed also reopens when one of its Agents starts a turn again: an auto-completed one on any new turn (sent more with `agent_send`, or by the user; see "Stop Agents of completed tasks", #5892), since nobody accepted that close. A task accepted by a review (its supervisor's `task_review`) reopens only when its own conversation sent that Agent more after the acceptance (`agent_send` or `agent_interrupt` with `then` from the task's conversation, its supervisor or the background supervisor that follows it up for the main chat, or the owner's message on its card), whoever started the Agent (`task_plan`, `agent_supervise`, `agent_send` with a task, an Agent that became a task by itself, one linked by hand, `agent_start`). The background supervisor counts only for tasks whose ledger names the main chat, not for a task a side chat supervises. Such a send is noted before it goes and kept in the assistant's settings (`assistant.sends_out`), so a manager restart does not lose it (#7539); when the note cannot be saved, the send is not made and says so (try again). It reopens the task as soon as the Agent's computer takes it; a send that definitely failed (refused, or it never left the manager) reopens nothing; one whose answer never came, was lost with a manager restart, or that the computer could not confirm (its error says `delivered: unknown`, for example a Claude inbox holding the text for approval) reopens the task on the Agent's next turn, however late the Agent reads the text (a week at most), unless the task opened or was accepted again meanwhile or the Agent went to another task. A turn of the Agent that starts while the send is still out waits for its answer: when the send definitely failed (and no other send for the task is out), that turn was other work and the task stays closed; otherwise the turn and its end are the task's. A bare `/exit` or `/quit` asks for no work (the Agent's computer closes the Agent) and reopens nothing, and a message on a task's card reopens that task only. Accepting the task again, even while it is still closed, ends every send of more before it. `docs/assistant/todo-status-sop.md` ("Accepted tasks") has the details and the gaps that remain. Its Agent's other turns (its own timers and wakeups, other conversations, messages from other sessions, the owner typing in its session) leave the task closed, and their ends get no receipt, judgment or supervision signal: no new "judged done, waiting for your review" for a task already accepted (#6726, #7539). A judgment of work from before the acceptance that lands after it is dropped too: no check, delivery, stage or supervision signal from it. So is anything past the receipt of a turn whose end was being read when the task closed. **Reopen** and `todo_reopen` reopen any of them. Cancelled tasks stay closed when their Agent works again; only an explicit **Reopen** resumes their task tracking and supervision (#1851).
- **A hub restart during startup** (#3251, `assistant/tasks_recover.go`): a task start keeps the assistant busy from before its goroutine is launched until linking, failure bookkeeping or entering a retained-tab remedy has finished. The built-in manager therefore waits for it before switching binaries, subject to its existing 30-minute maximum (`docs/assistant/managers.md`). After a forced restart or crash, before its background loops begin, the assistant reads saved to-dos and plans. A started plan updated within `taskStartTimeout` (5 minutes) before this service was created, with an open task that has no agent, start error or recorded start remedy, is marked failed with an explicit restart reason. This includes read-only / plan-mode tasks and reused topic to-dos, whose plan relationship is saved in `ReuseTodo` instead of the to-do’s `PlanID`. The plan keeps the error, the conversation gets a failed receipt, and the supervisor receives an urgent failed-start signal (other tasks use the ordinary failure notification). Completed or cancelled tasks, any task with an agent, recorded remedies, older plans and starts admitted by the new service are left alone. The window uses the plan's saved update time, so approving an old draft or retrying a failed start can still qualify; historical dangling work is not replayed on deployment.
  The hub never resends these starts automatically: a node, especially a runtime bridge, may finish the previous request after its connection drops, and the saved plan has neither a start idempotency key nor a session / pane identity to adopt safely. The reason asks the supervisor or user to wait for the computer to reconnect and inspect its sessions before retrying. An offline computer does not delay recording the failure. No kept tab is invented for `beginRemedy`; existing remedies retain their normal expiry handling. Recovery requires the plan’s saved `TodoID`: it does not guess a task association if the process stopped before that link was saved.
- **Remedying a start** (#2570, `assistant/start_remedy.go`): when the new tab's shell stopped on a startup question (`shell_waiting`) or Claude's own screen stopped before its input box (`agent_start_stalled`), the computer keeps the tab for 10 minutes (`node/shellsettle.go`). For a supervised task the hub records this on the plan task (`start`: `state` remedying / started / failed, `attempt`, `by`, `machine`, `pane`, `until`, `code`, `reason`) instead of failing the to-do, and the supervision message carries the question, the tab's last lines and the retries left. The main conversation, or the task's current supervising conversation (#17273), may read the tab (`task_start_screen`), type into it (`task_start_keys`: any text up to 32 characters and keys, with a reason; the node takes them only into that kept tab while no agent runs there) and start again in it (`task_retry`, which also reopens a start that failed for good, in a new tab); at most 3 retries per task, and the hub never retries by itself. Each step is a `start_remedy` feed item. A retry that starts sends the supervisor a `started` signal. The start fails for good (`done_at` + `start_error`, the failed receipt, the bot's report) when the supervision turn that saw it ends with no retry running (the turn of the conversation that message went to, not another supervising conversation's, #4927), when the kept tab expires (checked on the supervisor's tick, so a restart catches up), or when a retry fails without a kept tab. If that turn never told the user (no `notify_user`, task review card or visible finish), the hub writes "Didn't start: <task>. <reason>" into the conversation and pushes it.
- User marks done while Agent is still launching (can take minutes on a busy machine; `done_at` written first): not **Didn't Start**, to-do stays done with no `start_error`; Agents that do launch join this completed to-do and are stopped by "Stop Agents of completed tasks" under existing rules (only after idle long enough) (#2954).

### Retrying on another launcher

A start can fail because of its launcher on that computer: the new terminal tab's shell cannot run it (`launcher_missing`
with `where: "terminal"`, for example a Persona-managed launcher whose `personad` the terminal's environment cannot see),
its health record keeps it off a fixed computer, or its error reads as its key, its model route or its subscription's
limit. Retrying the same task then fails the same way, and the health record of a terminal failure stays for 6 hours.
Since #10365 (`assistant/start_retry_launcher.go`):

- **Suggested, never swapped by itself**: such a failure fills the plan task's `retry_with`: the other healthy startable
  launchers of the same computer it may start with, ordered by default replacement priority (`agy` first, then Claude
  family with plain `claude` first when the computer has Claude Code, then other non-Codex launchers, and Codex only as
  a last-resort fallback — omitted for non-runbook tasks while any non-Codex launcher is available). Read-only tasks only
  receive read-only-capable launchers (Antigravity companion, Claude Code, or Codex). The failed launcher, unhealthy
  launchers, and managed launchers while the terminal could not run `personad` itself are excluded. The supervision
  message's failed entry lists them, and the task notice names the first. Any other failure (offline, a dropped link, a
  stalled tab) suggests none.
- **Checking the original launcher (#33580).** A fixed placement can preview its own named launcher while
  a previous start failure is still visible. The dispatch check owns the existing limited timeout retries and
  the explicit retry of a missing terminal command. It rechecks other failures and can still refuse the start.
  A retry reads the original runtime and permission policy from launcher metadata, even if that launcher is
  currently unhealthy. A new target still has to pass its own health, capability and model checks.
- **Asked for**: `task_retry` with `launcher` (and `model`), or the apps' **Use <launcher> instead** (`POST
  /api/v1/todos/{id}/retry` with `{"launcher","model"?}`, hello feature `task_retry_launcher`). The launcher is checked
  before anything is reopened: it must be on that computer, usable there now, and hold a read-only task read-only. A
  managed one asked for by name is taken even after `personad` was missing (only the suggestions leave it out): the
  terminal may have been fixed since. The task keeps its computer, directory and workspace (the checkout its
  first start made is used again), takes that launcher's default model unless one is given (a gateway's model id never
  carries over to another launcher), drops its tier, and its `why` says what changed. Its permission mode stays when the
  launcher runs the same agent as the one that failed (a Codex task in plan mode stays in plan mode on another Codex
  launcher), and is settled again for another agent, or when it was what Allow all gave the last one. The step is a
  `start_remedy` feed item with `launcher_from` / `launcher_to`.
- **From the launcher that ran**: a tier, a start-defaults policy or the `agent.new` binding may have chosen the failed
  start's launcher, which the plan does not keep (it keeps what the task named). The hub records the one that ran as the
  failed plan task's `error_args.launcher` (the node's coded refusal already names it for `launcher_missing`; the hub adds
  it otherwise, also with no `error_code`), and a retry compares with that: asking for another launcher pins it on the
  task and drops the tier, so the policy or the tier does not pick the failed one again; `launcher_from` and
  `task_retry`'s answer name the one that ran. Only the launcher the task names itself, with no tier, keeps the launcher;
  a launcher-only retry still selects and saves that launcher's native default model unless the caller supplies one.
- **Nothing started, said so**: when another start of the task is on its way (the owner's Retry, `task_retry`, a plan
  taking the to-do over) or it started since, a retry asked for on a launcher starts nothing on it: the route answers 409
  with why (`assistant-tasks.retry_launcher_not_started`) rather than 200, and `task_retry` answers an error, records no
  move and takes its own remedy mark back. A plain Retry still answers the to-do as it is (a double tap starts one Agent).
- **The same launcher's tab**: a plain Retry of a start whose shell stopped on a question goes back to the tab its
  computer still keeps (`in_pane`, until `kept_until`), so an answer typed there is not lost to a new tab that asks
  again; once the tab is gone, a new one. A retry on another launcher always opens a new tab.
- **The words**: `launcher_missing` with `where: "terminal"` answers `action: switch_launcher` and a short `summary`
  (`docs/protocol/protocol.md`, "Errors"). The web's failed rows, the task panel and the to-do page read a failed plan
  task's code before its text (`lib/start-failure.ts`): a short line for a launcher the terminal cannot run or a
  workspace left in the way (`worktree_path_taken`), the hub's whole sentence under the details. Their buttons are
  **Use <launcher> instead** (when the hub suggests one and lists the feature), **Retry** and **Remove**; Retry no longer
  needs the to-do's `plan_id`. Web, Apple and Android offer the same coded reasons, alternative launcher and Retry
  without `plan_id`: they read the code first on the failed row and the detail surfaces, keep the raw failure behind
  Details, look up the to-do's own plan first, then a non-dismissed plan by `todo_id`, and send only
  `{"launcher":"…"}` on the launcher action (Android on the failed Needs-you row, shared task detail and standalone
  to-do action bar). Ordinary Retry sends no body from Apple and `{}` from Android.
- **The Tasks detail page** (#24265, `web/src/views/tasks/TaskStartFailureCard.tsx`): its card reads the task's
  `start_failure` from `GET /api/v1/tasks/{id}` and says it the same way: the code's line first, what helps, **Use
  <launcher> instead** from `retry_with`, and **Retry start** only when `start_failure.retry` says a plain retry can
  help (a failed start, not cancelled, from a conversation, whose code is not a missing directory, a signed-out launcher,
  or a launcher or Claude Code that is not there). The computer, launcher and folder are under **Details**, the hub's
  words under its **Original**. An older hub sends no `start_failure`, and the card keeps Retry as before.
- **Words the hub codes itself** (`assistant/startfailure`): two node failures still come as fixed English
  words. A start directory that is not on the computer becomes `directory_missing` (`args.directory`), and Claude
  Code's sign-in screen becomes `claude_not_logged_in`. The hub's sentence then says what to do, and no screen the node
  captured reaches the to-do, the feed or a notification. A to-do written before this reads the same code from its text.
  The queued-start give-up sentence states its wait in words ("30 minutes"), not Go's `30m0s`.

### Answering a failed start's question

A planned task's start whose new tab's shell stopped on a startup question (`shell_waiting`: oh-my-zsh's update
question where the tab's environment could not turn it off, compinit's insecure directories, a passphrase) fails with
its tab kept by the computer for 10 minutes. Its plan task's `error_args` carry the question as the node listed it
(`line`, `screen`, `pane`, `kept_until`, `kind`, `choices`, `line_mode`, `secret`, `default`; `docs/protocol/protocol.md`
"Answering a start's question"). Since #10365 (`assistant/start_answer.go`) the owner answers it from the app instead
of going to the computer:

- **The route**: `POST /api/v1/todos/{id}/start/answer {"choice"}` (hello feature `todo_start_answer`), full devices
  only (403 `read_only` for a read-only or answer-only device and an extension's token). Only a failed start (done with
  `start_error`) whose last start stopped with `shell_waiting`, whose tab is still kept (`kept_until` ahead) and whose
  question offered that choice is answered; otherwise 409 `start_not_waiting`, `start_tab_gone` or `choice_not_offered`,
  nothing typed and nothing changed. A start the assistant is still remedying, or one starting again, has no question
  to answer here.
- **The node types it** (`start.answer {pane, line, choice}`, capability `start_answer`; an older node answers 409
  `node_outdated`, worded "update Persona on <computer>"): with `start.continue`'s guards, only an answer the question
  offers, only while that question is still the tab's last line, Ctrl-C alone into a password prompt, never "yes" to
  an ssh host key, Enter after a key a line-reading question echoes (never after a key a one-key question read). A
  question no longer on the last line (answered at the computer) gets nothing typed, and the task starts in the tab
  all the same. The node's reply says which (`{ok, typed}`; a reply without `typed`, from the first `start.answer`,
  counts as typed).
- **Then the task starts again in that tab**, as its Retry does there (`retryTaskWith` with `in_pane`): the same to-do
  reopened, no new tab. The node marks the tab typed (as `task_start_keys` does), so that start waits out the
  question's line, which stays the last one written until the shell draws its prompt, instead of refusing at once as a
  plain Retry into a tab whose question is still open does. A question after that one fails the start again with its own answers. The step is a
  `start_remedy` feed item `{action: "answer", by: "user", choice}`: the answer's id, never what a prompt asked for.
  When the node typed nothing (the question was answered at the computer, or gone by itself), the step is
  `{action: "answer_not_typed", by: "user", choice}` instead: the task's history and the supervising assistant never
  read the owner's answer as the one that took effect.
- **The web, Apple and Android** show the question card (`views/ShellQuestionCard.tsx`, Android design-system
  `ShellQuestionCard`) on the failed row, the task panel and the to-do page while the tab is kept and the hub lists the
  feature, beside Retry, which stays. Apple and Android send only the offered choice to the task answer route; the hub
  restarts the task, so no chat message is resent. Android reads the coded question before raw text, keeps the hub's
  choice order, shares the Retry busy key across Retry, launcher Retry and answering, and reports a refusal inline
  without resending. Secret prompts offer only Cancel and an SSH host-key prompt only its negative/cancel answers; raw
  terminal lines stay behind Details and the pane ID is never shown. Older clients offer Retry only, so the failure's
  words (`shell_waiting`, also the assistant's notice and 督办 detail) offer the answers only "where Persona lists
  them" and always the way at the computer: answer there, then start again.

## To-do titles

To-dos created by `task_plan` and `agent_start` (#2775), and by `agent_send` with `task` and `agent_supervise` (#3020), formerly used the prompt's first line as title, often starting with instructions to the Agent ("ultrathink ultracode 主人 11-05 19:47 的反馈，已授权直接开工：…", meaning feedback from the owner, authorized to start; "秘书派活（主人授权过…）", meaning assistant dispatch, owner already authorized), obscuring the task itself. Now two steps (`assistant/todo_titles.go`):

1. **On creation**, synchronously supply a cleaned title: remove leading keywords such as ultrathink / ultracode / think hard, provenance/timestamps such as "主人 11-05 19:47 的反馈" (owner's feedback), parenthetical notes such as "秘书派活（…）" (assistant dispatch) / "【…】", and "已授权直接开工" (authorized to start); truncate to 20 Chinese characters (20 Japanese, 40 characters for other languages). No model call, no delay to task launch.
2. **In background**, the small-task model (**To-do Title** `todo.title` in model configuration, inheriting the knowledge-organization category, through `models.complete` like chat titles `assistant.title`) reads the prompt and produces a short title explaining the task, replacing step 1. Keep step 1 if model unavailable, errors or empty result. Before replacement, verify title is still step 1's (conditional `UPDATE … WHERE title = old title` in database); never overwrite an intervening user edit. Prompts: `prompts/todo/title.md`, `title_input.md`.

Assistant-supplied titles in `task_plan`, `agent_send`'s `task.title` and `agent_supervise`'s `title`: if within the limit and without those prefixes, use as-is without a model; only first-line, overlong or prefixed titles use the two steps. Without a title, `agent_send` names the task from its text when the task still has a `done_when` or `expect_minutes` (with neither it is a plain reply and makes no to-do, #3386); `agent_supervise`, which has no instruction, keeps the session's title (else its label).

**Batch retitle existing to-dos**: `POST /api/v1/todos/retitle` selects only task-created to-dos (nonempty `origin`) whose title is still the prompt's first line truncated at dispatch: over the limit and a prefix of `notes` (truncated, with or without "…"). Short titles merely resembling prompts ("【紧急】修登录", "[Urgent] fix login"; "11/05 反馈：修登录", "11/05 feedback: fix login") count as user-created and stay untouched (to-dos do not record who named them; this is the most conservative possible judgment). Use model for each (4 concurrent), or step 1 cleanup without a model; again verify title unchanged before writing.

```sh
curl -X POST '<hub address>/api/v1/todos/retitle?dry_run=1' -H 'Authorization: Bearer <token>'   # Preview changes first
curl -X POST '<hub address>/api/v1/todos/retitle' -H 'Authorization: Bearer <token>'             # Then apply
```

## Automatic completion

Tasks dispatched by `task_plan`, `agent_start`, or `agent_send` with a new `task` in any assistant conversation have a to-do supervised by the main chat (#5732). The dispatch conversation remains in `origin`; an ordinary follow-up without `task` reuses the existing card, and sessions opened manually on the Agents page are excluded.

The completion judge no longer completes anything. Its `done` verdict records the conclusion and result link and moves the open task to **Delivered · awaiting review** (`pending_review`); `needs_user`, including a final reply with a clear owner-only action, moves it to **Waiting for you** and pushes once. Only explicit user completion or the supervising main conversation's `task_review accepted` closes a task. Manually created to-dos (empty `origin`) are not automatically judged.

**When judged**: all task Agents stop (none working, waiting for user or carrying pending cards), at the same point assistant sends the done receipt to chat (`taskTurnEnded` in `assistant/tasks_follow.go`; one receipt and one judgment per stretch of work). The receipt's `done` is the end of that stretch, not acceptance: the apps draw it "<task> stopped, not done yet" while the to-do is open and as done once it is, and the "Today" card lists as finished only to-dos that are done (#6153).

**By session and turn** (#5718, `server/internal/assistant/task_turns.go`): the receipt, the judgment and the supervision signal belong to the turn the runtime closed, not to whichever event told of it. The runtime's end of a turn in the transcript names it: the turn id of Codex's `task_complete`, else the id of the item that ends it (Claude Code's `turn_duration`, the interrupted notice of a user's stop). Each open task has one row in the `assistant.task_turns` setting: the session and turn taken up last, the stretch of work it closed, the judgment written for it and whether its signal was told.

- **Idempotency key**: (to-do id, machine id, session id, turn key). The receipt's feed id is a hash of it, so the receipt is written once whichever path writes it and whichever manager process (the `assistant_feed` primary key). The receipt's body names the run too (`machine_id`, `session_id`, #10465; the hash is unchanged), so a reader of the to-do's history can give each receipt to its run; `machine` is that run's computer's name, a label only. Receipts written before carry only the name, which on a turn ended by one of two Agents on two computers could be the other's; failed starts, which have no run, carry neither. A turn taken up again gets no second judgment: the one on the row is put back without a model call when a start was heard since (a stale `working` row after the end takes the check and the review wait off), or made now when a manager stopped between the receipt and the judgment. Its signal is told once: the row keeps the signal's kind and key and when a supervision message carried it, and a manager started again tells what was not told and does not repeat what was.
- **No working needed**: for a supervised task the supervision sweep (every 30 seconds, below) reads the last turn of the task's last Agent when all its Agents look stopped (`done`, `idle`, or `unknown`) and that row moved since it last looked. A closed turn the row does not have is taken up through the end's own checks: only when none of them refuses or puts off the end, and the transcript, read once more, still shows the turn closed, is the start nobody heard taken (what a `working` list would have done), then the receipt, the judgment and the signal as usual. An end that is not taken therefore leaves the task's stage, check and review wait as they were. An `unknown` status counts as stopped only for the row whose transcript showed the turn closed; a row is the same row while its status and its transcript's size (`rev`) are (its time counts only where it has no `rev`: a node's later list can carry a later time for a transcript that did not change). So a node that never lists a runtime as working, a manager that was down or disconnected when the turn ended, and lists that arrive out of order all end in the same one receipt, one judgment and one message.
- **Bound**: a turn that ended unheard gets its receipt within one sweep tick (30 seconds) plus two transcript reads (the sweep's and the end's own, 20 seconds at most each) of the node listing the end; with more than four such tasks at once, four looks go at a time and the rest follow on the next ticks. The judgment follows within its own limit (90 seconds, with one retry 3 seconds after a failure); one that does not land (the task's work changed while it was judged) is asked again on the next tick, then one and two minutes later, and when the third does not land either the supervisor is told `unjudged` at once. A judgment call or reply that fails is not told yet after that inline retry: the sweep makes at most four more passes on the next tick, the following tick, then one and two minutes later (about four minutes altogether). Each pass reads the latest reply; new work resets the retry budget. If all four fail, one `unjudged` says `判定服务出错（自动重判 4 次仍失败）`; a valid `unsure` verdict keeps its immediate `看不出做没做完` signal. A missing judge configuration skips the short retries and says `判定模型未配置` (Settings › Model configuration; #10435). Both of these stops (the judge not set up, or its retries used up) are marked as a judge outage and are not urgent: they wait for the 10-minute spacing, so the stops during an outage reach the supervisor together instead of one wake each (#13821; the mark is kept on the turn's ledger for a replay after a restart). The supervisor receives the current saved completion report and its evidence, including when the Agent's reply could not be read. A missing reply has a separate reason. After a judge failure the sweep retries the same stopped turn at 15-minute intervals, including after a manager restart. A new run or a supervisor review supersedes the failed judgment. The supervision message then goes out on the usual schedule (15 seconds to gather, at most one message per 2 minutes for a stop, per 10 minutes for a review; queued behind a running main chat turn). A report the Agent made with `report_to_supervisor` while still in that turn (done, blocked, a question; progress never wakes anyone) waits up to 2 minutes for the stop, which releases it, and the two are one entry of one message (`signal=<stop>+report`, the stop entry carrying the report's words, evidence and step; #13791). Before, the report and the stop seconds later were two messages about two minutes apart. A report from an Agent that is not working, or with no stop within the 2 minutes, goes out on its own as before.
- **A look that cannot finish** (the node does not answer the read, an Agent works or waits again, another look is at the same end, the judgment does not land) is tried again on the next tick, then 1, 2, 4 and 8 minutes later and every 10 minutes after that, while the row stays as it is and its node's connection is the same one. A row that moved, or a node that connected again, is looked at on the next tick whatever came before. Some states are not looked at at all, because looking cannot help:
  - **A usage limit that is waited out** (the CLI or the manager goes on after the reset): nothing is read and no start is taken until the wait is over; the turn that did not go on after all is taken up then.
  - **A computer that is not connected**: its rows are the manager's copy of its last list; nothing is asked until it is back.
  - **An end the task refuses as it stands** (a cancelled task that is still open, an Agent let go, a meeting's turn): recorded as seen after one read, not read again while the row stays, and not taken up if the task changes later.
  - **A turn stopped between its tools and its answer**: no receipt, as on the edge; left until its transcript is written to.
- **What it costs**: no call to a node unless an open supervised task's Agents all look stopped and the last one's row moved; then one `session.items` read of one turn, and a second one when the turn is taken up. Stopped sessions that belong to no open supervised task cost nothing, and after a manager start each open supervised task is read at most once.
- **A stop right after a reconnect**: a node that started over (an ssh node whose link dropped) can list a turn that still runs as stopped in the first list of its new connection. A working → stopped edge seen in that list is taken as the turn's end only once the session's transcript, read then, shows the turn closed; otherwise the row is kept as `unknown`, so its next `working` is the same turn, and the next working → stopped edge (or, for a supervised task, the sweep above) takes up its end.
- **Not recovered**: a turn of a task nobody supervises (it keeps the working → stopped edge), and a turn of a closed task (a turn found in a transcript does not reopen it). A turn that ended before the ledger was first kept, before its Agent was linked or before the to-do was reopened is recorded as seen and nothing is made of it. A turn whose transcript never gets an end record (an older runtime, a runtime that died before writing it) has no key: it is handled from the edge alone, as before.
- **A turn handled before it had a name**: the node can say an Agent stopped before the runtime has written the turn's end record (Claude Code writes it after its Stop hook; Codex in a pane is listed from the screen, not from the rollout), and the read at the end can fail. Such a turn is kept with the item that opens it (its prompt) and whether its receipt went out. Found later with its end record, it is that turn (the same opening item; where none was read, it began before the row was taken): it gets its name, and no second receipt, judgment or message.
- **Size and writers**: the setting holds one row per open task that had a turn; rows of closed tasks are taken off on each tick. A row is small (under 1 KiB usually, about 11 KiB at most: the judge's reason is 40 characters, a task has at most 6 criteria of 200 characters with 300 characters of evidence each, an error is cut at 300), and nothing caps the number of open tasks. The document is read once by a manager process and rewritten whole on a change, as the to-do stages are: a manager is one process at a time (a planned stop or switch waits for it to exit; its own service holds a lock). Where two overlap for a moment (a hub that was killed leaves its child running until it sees its input closed), an update of one can be lost to the other. The receipt is still written once (its id); the turn can be judged a second time, and its message is then held back by the 30-minute deduplication when the Agent's last words are the same.
- **Locks**: the ledger's mutex is held across its database reads and writes, so it is never taken while the task lock (`s.tasks.mu`, used all over the manager: starting tasks, routing messages, cards, stages) is held, nor the other way round. The one thing both sides need, the mark that a turn's end is being handled right now, is in memory under a small lock of its own that is held across nothing. A ledger write that does not come back (a full pool, a Postgres restart) therefore keeps the ledger's own callers waiting, up to that write's deadline, and nothing else (`turnsState` in `server/internal/assistant/task_turns.go`; `task_turns_lock_test.go`).
- **A dropped link at the wrong moment**: the stretch's receipt is reserved before the task's Agents are asked a second time whether they stopped. When that second look fails (the node does not answer, or one works again), the reservation is given back and the turn end is looked at once more 30 seconds later, so a link that dropped for a moment no longer leaves the stretch without a receipt and a judgment.

Normal receipts are written before judgment for both supervised and unsupervised tasks. At receipt time, the latest open to-do with a supervision ledger adds `review: {"state":"awaiting","criteria":N}` (the number of `done_when` entries, including zero), unless its effective supervision state is `needs_user`. This names Persona's next follow-up: `superviseJudged` signals review for finished work or idle for unfinished work; `needs_user` means the task is already waiting on the user. An accepted task that was reopened, or a cancelled task the user explicitly reopened, has an ongoing effective state and qualifies again. The receipt does not wait for the model or change the order of supervision signals. Failed / interrupted receipts carry no review. The web keeps the neutral stopped title for an open task and adds "Waiting for Persona's review", with a positive criterion count; completing the to-do hides this historical hint. Older receipts and clients remain compatible (#4893).

**How judged**: stopped is not finished; "not all changes done…" or "waiting for review" must not close. Assistant's judgment model (through hub model configuration, `app.call models.json`; **AI Twin Judge** `inbox.judge`, i.e. `inbox.judge_ai` in the manager's `manager.json`, inheriting `ai` if unset) sees three things: task title, dispatch requirements (to-do `notes`), each active Agent's latest turn (read via `session.items`: user's message and last complete reply; fallback truncated `last_text` in session list if unreadable). Later new requirements from user override original ones (already handled in earlier turns); if later messages merely confirm/answer a question ("OK", "👌", "Use A"), original dispatch requirements still apply (#1116). Model chooses one of five:

| Verdict | Meaning | Effect |
| --- | --- | --- |
| `done` | Requested work delivered, reply gives results and requires no owner action | Delivered · awaiting review; stays open |
| `not_done` | Partial, failed, blocked, or only reporting progress/plan | Stays open for follow-up |
| `waiting` | Own work finished, awaiting an external result (review, CI, someone else's reply, release queue), or no model is configured for the completion judge and the hub writes its own localized reason | Stays open |
| `needs_user` | User must decide, supply information, approve, act manually or accept | Waiting for you; one deduplicated push |
| `unsure` | Cannot tell | Stays open |

- Caveats do not prevent completion: platforms without screenshots, unmeasured environments and reminders to user are not unfinished work. Routine waits after delivery (TestFlight external-group Beta review, CI rerun) do not count as waiting either; addressing App Store / Mac App Store review feedback then awaiting review outcome does count as `waiting`.
- Prefer leaving open: unavailable model, timeout, invalid JSON or verdict other than `done` leave the to-do open and log; receipt still sends. A verdict is kept as the to-do's `check` (below).
- No judgment for a turn interrupted by model service (#1516): if an Agent stops on an API error (`turn_error`: Claude Code's last message such as "API Error: …", Codex reported by node from this turn's error, #2185), receipt has `state: "interrupted"` (summary "Model-service error interrupted the task", original error in `error`); no judgment-model call or closing to-do. `done-check` directly returns `not_done` when the last reply is such an error.
- No judgment for a turn with no output either (#2349): latest stopped Agent's turn (node `session.items`, `turns: 1`) contains no assistant text, tool calls or images and no `turn_error` (model service returns 200 with empty content; Claude Code adds an invisible "no visible output" notice, retries, then ends silently). Receipt is `interrupted` (error "这一轮没有任何输出：…", "This turn had no output: …"), notification uses interrupted, no judgment or to-do close. Unreadable items (node unreachable/no items) or user pressing Esc ("已中断" notice, "Interrupted") do not count.
  The Agent's row says so too (#10187): the hub keeps the verdict for that turn (on the turns ledger, in the same write that takes the turn up, so a restarted manager still has it) and its session lists give the stopped row `turn_error` (the same sentence, in the user's language) with `turn_error_kind` `no_output`, so the task reads Interrupted (rule 2.5) on every client and in the snapshot, never "done, not seen". The verdict is made against the row re-read after the transcript (a row that moved during the read is looked at again) and holds while that row does: the same `rev`, or without one the same time (at most 2 seconds later) and last words. It ends when the Agent starts a turn or its transcript moves. Session Triage leaves such a row alone (no model-error card, no automatic Continue); `agents_list` names it "中断了，没做完" and lists it with what needs the owner (`state=needs_you`, not `unread` or `done`), as the snapshot's Agents do. A row cut off by a model API error keeps its old label there. "Continue" holds its guard (through reads that get no answer) until the verdict no longer holds for the row, by the verdict's own row whatever row it was picked at, and checks the turn again once it holds the claim.
- A turn Persona's own Stop interrupted is stopped, not failed (#10187): stopping a reporting conversation (`stopReporting`: the app's Stop, the plugin's `/stop`) interrupts its tasks' working Agents and notes each one with the task's stretch of work it ran in (taken back if the interrupt failed). The turn that stretch's Agent next ends, when the hub hears that end after the Stop and within 10 minutes of it, and it had no output, with or without the "已中断" notice, gets an interrupted receipt with `cause` `stopped` (summary "Stopped along with its conversation", not a model-service error), no notice or report (the stopped conversation hears nothing until the owner talks in it again), and its row `turn_error_kind` `stopped`: Interrupted with "Continue" on the clients, "stopped" in the snapshot and `agents_list` ("被停下了，没做完"). Its push, if any, carries no ⚠️; a voice run reports it stopped, not failed. A turn that ended before the Stop was sent, a later turn, and a turn whose end only the sweep found (no end heard) read `no_output`; so does such a turn whose Stop was sent before a manager restart and lost with it before the turn was classified (Stops are kept in memory only; a `stopped` verdict already made comes back from the ledger, and a Stop sent after the restart counts as usual). A look that takes up a Stop's turn end spends that Stop only, never a newer one. Verdicts and Stops are let go after their time (14 days, 1 hour) on lookup, by the sweep (the apps are told the rows that lose one) and on a restart, and with a session its computer's own list no longer has.
- Known limitations of the above (#10187):
  - Stop attribution and pairing a verdict with the transcript it read are best effort: the node gives no turn identity, so an Agent that ends its turn by itself just before the Esc reaches it, or a next turn written before the computer's next list, can still be taken for the interrupted or the read turn. A follow-up would return a turn id with `session.items` and with the interrupt's answer.
  - A crash between taking the turn up on the ledger and appending its interrupted receipt (any cause) can lose that receipt: the ledger recognises the replayed end as the same turn and writes none.
  - The finished push and Session Triage (a `WorkDone` from the turn's last words) can act on such a turn before its verdict exists, and a voice run can end before it arrives.
  - The agent lists' `is:error` filters (Rust core, web, Android, iOS) still count a turn Persona's Stop ended as an error.
- Cheap signals: final reply has a GitHub PR link and mentions merging (merged / 已合并 / 合入, the latter two meaning merged), or mentions TestFlight plus a build number. Assistant includes these as hints only, never enough alone for completion.
- **Side turns** (`taskTurnSource`, `task_completion.go`): a last turn started by a peer, a meeting, an injected Persona message, a `/loop` inspection or another conversation is judged only with a fresh `report_to_supervisor` done report for this task; without one the check is `not_done` with the `check_side_turn` reason, and the log names the source type. A line with a conversation source is the task's own input, not a side turn, when it is the task's start prompt (client id `task-start:`, or the task's notes), or comes from the conversation that handed out or supervises the task: since #26538 these carry a conversation source too, and a task finished in prose must still reach the judge.
- Prompts: `server/internal/prompts/assistant/task_done.md`, `task_done_input.md` (`docs/assistant/prompts.md`).

**The check on the to-do** (#3180): every automatic judgment, supervised tasks included (before `superviseJudged`), writes `check: {"verdict", "reason", "at", "work_since"}` on the to-do, so an open task can say why it is not done: `verdict` as judged (a made-up one becomes `unsure`; with Delivery on, `undelivered` too), `reason` the judge's line, `at` when it was judged, `work_since` the start of the stretch of work it judged. It is written only while the judgment is still current (`taskCompletionCurrent`, and no new turn since under `completionMu`), so one overtaken by new work writes nothing; a reopen and an Agent's new turn clear it. Having no configured model writes a hub-generated `waiting` check with the same localized explanation shown in model settings; a model error still writes nothing.
- **Language**: the judge writes `reason` in the user's language (`{{if .Language}}` in `task_done.md`) without internal ids. The hub's own reasons (no reply read, a cut-off turn, a side-conversation reply with no evidence for this task) and the `done_reason` fallback for an empty reason come from the hub's i18n (`assistant-tasks.*`).
- **Storage**: next to `delivery` in the `assistant.todo_stages` setting (`task_check.go`, `reports.go`), no migration. It is additive: no field changes meaning, `task_cards` is unchanged, and clients that don't know it show the to-do as before.
- When a linked agy terminal returns only its unlinked-conversation notice and the task has no reply, the check explains why the reply is unavailable (#13456). The supervisor and outcome log identify the pane and up to three candidate agy conversations on that computer in the same directory, active since the link, newest first. After a transfer or restart, the notification checks which candidates the current supervisor can read. If a runtime switch queues the message or redirects it to another physical session, that session receives only the short reason. The supervisor decides whether a candidate holds the reply.
- **Clients**: web `ProgressTaskRow` and Android `trayProgress` say "Stopped, not done yet · <reason>" for a task neither working nor done whose current check is not `done` / `unsure` (`docs/assistant/unified-entry.md` "Progress tray"). iOS doesn't draw it yet (#2879).

**Visible close boundary**: the task remains in the open / attention surface after `done`, with its one-line conclusion and link. `would_close` stays in the `done-check` response for wire compatibility and is always false. Old rows with `done_by = "auto"` remain readable and reopenable; new judgments never write that state. **Reopen**, like manual completion, returns to unfinished, clears `done_by`/`done_reason`, records `reopened_at`. Before it clears them, a reopen is recorded as a `todo_reopened` work event for the legacy work statistics.

**After reopening**: the same stretch of work is not judged again; only when an Agent begins a new turn after `reopened_at` (user sends again, Agent resumes) is delivery judged again. After assistant restart the turn's start time is unknown; reopened to-dos are not judged then (prefer leaving open). A later `done` still only delivers for review.

**After accepted completion**: sessions lose to-do field, node reconciliation clears `persona_todo` / `persona_todo_ref`, whole-project linking/spawn following stop, Inbox AI twin no longer associates messages with it. Delivery alone does none of this: the assistant live snapshot keeps the task visible as delivered and awaiting review, however old it is.

**Diagnosis**: `POST /api/v1/todos/{id}/done-check` judges the same inputs, returns verdict only without database writes, `check` included (read-only role 403):

```jsonc
{"verdict": "waiting", "reason": "Waiting for App review", "would_close": false, "skip": "", "replies": 1, "signals": {"merged_pr": false, "build": false}}
```

Nonempty `skip` means automatic flow would not judge this to-do (`not_a_task` manual, `done` completed, `reopened` no new work after reopen), but API still returns model verdict for inspection.

**Re-check applies** (#4867): with the body `{"apply": true}`, which the web's Re-check sends, the check writes what it finds, as the end of a turn would.
This catches up after a turn end the hub missed, such as a restart mid-turn, and after a verdict that was only shown.
It runs only when the automatic flow would judge the to-do (no `skip`) and its agents are not working.

1. It reads the Agents' last replies for context and checks deployment evidence against the bound delivery PR. Verified deployments can ask for acceptance.
2. It judges, keeps the verdict as the to-do's `check`, and moves the task on: `done` waits for the main conversation's review, `needs_user` waits for the owner, and unfinished work stays open. It never closes the to-do.

The answer adds `applied` (whether it wrote) and `stage`. Without `apply` nothing changes.
With **Delivery** enabled (next section), response also has `delivery`; `verdict` may be hub's own `undelivered`.

### Judged against the brief (#3822)

The judge's input names the task's brief (`docs/assistant/unified-entry.md`, "Briefs") when it has one: the owner's
message that led to the work, verbatim with its day, and the criteria as logged scope changes left them, with the
dropped ones listed as no longer required. A take-over's notes are a hand-over prompt; the request and the criteria
are what the work is judged against. The main conversation's accepted review records the brief's `result`; a judge's
checks are evidence for that review, never a result or acceptance by themselves.

## Delivery

**Task phase and waiting state (#17256).** An Agent can give its current `phase` (preparing, working, waiting,
reviewing or done) in `report_to_supervisor`. A `wait_state` implies waiting and names `waiting_on` (user, external,
dependency or date), a `wait_target` with a reference and optional kind and summary, a reason and an optional RFC 3339
deadline. A new phase outside waiting clears the wait. A typed work contract can start tracking phase from the kind
of its first report. The existing stage ledger keeps these optional fields in both to-do modes and across restarts.
An external wait that explicitly asks the task's supervisor to act becomes an immediate blocked report. The task
stays actionable for the supervisor. A blocked report without a structured external wait goes straight to the
supervisor. A structured external wait without a known observer defaults to a two-hour recheck deadline; this
applies to progress and blocked reports alike. Prefer an approved command watch for queryable status. If the Agent
stops, the snapshot shows the reported blocker and its start time. The supervision watch raises a reminder at the
deadline if no park already handles it. Unstructured blockers retain their one-hour reminder.
A reminder asks for a recheck. A registered PR, observed check or matching Inbox event can still wake the task earlier. A bare
file-lock path or private check URL supplies context until a connector publishes an event for it.

For a structured task, an explicit `delivery_pr` uses a saved delivery link or the Agent's verified checkout.
The hub uses the linked PR's draft, review and check status, and the running build's commit, to update the phase and
the existing `stage` and `delivery` fields. For example, pending checks on a ready PR can put the task in Waiting and
a confirmed deployment moves it to Reviewing. Waits on other dependencies keep their own target and reason.
`Stage` gives Agents progress context. Review checks saved delivery evidence against the owner's current minimum
and any stronger commitment in the task's committed brief.

(#3306, #12034, lessons in `docs/lessons/delivery.md`) Assistant setting `delivery_gate` (`assistant.delivery_gate` in `persona_settings`, `PUT /api/v1/assistant` with `{"delivery_gate": "off" | "merged" | "live"}`, and Web Settings › Assistant › Agent follow-up) controls the three-tier delivery closeout gate, while keeping full backward compatibility with the legacy boolean `assistant.done_needs_delivery` (`true` maps to `live`, explicit `false` maps to `off`, both unset defaults to `merged`):

- **`merged` (default)**: the supervisor and Task Leader must verify every delivery PR has merged and every delivery issue has closed. A ban on self-merge limits who may merge, not when the task can close. Use `parked` while awaiting review (`waiting_on: "someone_else"`, `evidence.kind: "merge_review"`) or merge (`waiting_on: "external_event"`, `evidence.kind: "external_event"`, `url`, `pr_event: "terminal"`). The event wakes the supervisor for verification, not automatic acceptance. If a host cannot be queried, restore access or retry later. No successful review is recorded. Local scripts and research without delivery obligations still use their acceptance criteria.
  - **Link roles (`delivery` and `reference`)**. Review cards can display links without claiming them. The gate combines saved delivery links (including older links without roles) with eligible legacy PRs, excluding references and recorded removals even before stage cleanup. Explicit bindings take precedence over inferred artifacts. Automatic report imports require ownership proof. A model may edit links but cannot remove an established supervised delivery or demote it to a reference. Only the owner can make that correction.
  - **Successful review**. For supervised deliveries, models must use `task_review`, not `task_complete` or `todo_complete`. This does not change manual completion or how questions are resolved. An accepted `outcome: "cannot"` records that delivery was impossible. It cannot request `user_check` or satisfy `require_accepted_after`.
- **`off`**: no global delivery check. The task's criteria and any stronger delivery commitment still apply.
- **`live` (legacy `done_needs_delivery: true`)**: a code-change task is "done" only when live and tested, not when a PR is opened or merged. Judging only whether an Agent says finished leaves many tasks at "PR opened", "merged but off by default" or "not deployed" while showing Done. Enable via `assistant.delivery_gate` = `"live"` or legacy `assistant.done_needs_delivery` = `true` (`PUT /api/v1/assistant` with `{"delivery_gate": "live"}` or `{"done_needs_delivery": true}`); effective from the next judgment and next dispatched task. When `live` is active:

- **State criteria at dispatch.** For tasks requiring live delivery, the dispatch prompt asks for real measurements and reminds the Agent to obtain any required approvals. `report_to_supervisor` can record `delivery_pr` and `wait_state`. An explicit GitHub delivery URL is resolved on the Node with its authenticated author identity independently of the session cwd. Automatic report-text and artifact discovery still requires checkout/native-action ownership proof. Active-task, saved-reference and conflicting-delivery checks apply to both paths.
- **Delivery evidence.** `live` requires an upstream merge for every delivery PR and checks that the running build contains it wherever deployment can be verified. For another repository, a host without deployment checks, or a build without a commit ID, a confirmed merge satisfies the inherited minimum but never an explicit `completion_mode: "verified"`. A failed check, a missing merge or a known missing deployment still blocks acceptance. An issue-only task without an explicit PR commitment needs issue closure, not a deployment.
- **PR commitments.** An explicit `completion_mode` other than `inherit` requires a real delivery PR. `draft` permits open drafts; `ready` requires every PR to be merged or explicitly open and non-draft. Missing draft information is not proof. `landed` and `verified` cannot succeed without a corresponding delivery. The requirement binds only a task that shows code (#36757): a repository bound to it, a PR its Agents named, a change a reply recorded, a code delivery its title, goal or `done_when` asks for, or a change in a worker Agent's directory as the node's `git.review` reads it. A task with none of these, such as an operations task or a read-only audit, closes on its checked `done_when`. A fact that cannot be read (an unreachable node, a gone session) counts as code, and a claim that the task has no code counts for nothing.
- **Owner Pass.** The review records the effective gate, task commitment, repository revision and stage links. The hub checks these inputs again when saving the review and when the owner passes it. A stricter gate or changed delivery requires a new review and a fresh Pass. Old cards missing proof are checked against the same delivery rules outside the closing transaction.
- **Task commitments.** Normally omit `completion_mode`. `task_plan` and `agent_supervise` inherit the minimum for new work. `draft` and `ready` are available only with `off`; `landed` requires at least `merged` and cannot replace `live`; `verified` requires `live`. Reuse and continuation keep the existing contract. In `task_scope`, omission keeps the current mode. An explicit change, including `inherit`, cannot undo a stricter commitment. Neither `user_requested`, `why` nor `audience` authorizes a downgrade.
- **Existing tasks.** The next review applies the current floor even to old `draft`, `ready` and `landed` briefs. Missing, inherited and unrecognized modes never lower it. No brief is rewritten. A model must obtain owner confirmation to change either setting key, including in a batch or when restoring a previous value. Reading the setting needs no confirmation. `user_check` and permission to merge remain separate decisions.
- **Delivery PRs wake open tasks, parked ones too** (#13100, #14049, `assistant/pr_merge_wake.go`, `assistant/pr_link_follow.go`): the PR status sweep also reads delivery-role (or role-less) repository-link PRs the stage does not name—for both supervised tasks and open concerns—by adding them to the stage's earlier `prs`; `reference` links stay out. When every delivery PR is merged or closed with at least one merged (the last may close rather than merge), the supervisor gets one `pr_merged` wake per PR, idempotent across sweeps and restarts. A park waiting on that PR keeps its own `review` wake; any other park (a date, someone else) is not ended, and the wake names what it waits for. A wake for a PR closed unmerged names the task's other linked PRs that may continue it. For an open concern (`kind = "concern"`), when all directly bound delivery PRs have merged and no `part_of` child remains open, the hub emits one durable, idempotent `pr_merged` wake to the main conversation instructing independent verification and `concern_report` closeout (never `task_review` or auto-close).
- **PR feedback routing** (#16782) uses the opt-in `assistant.pr_events_route_to_agent` setting. On the task's current GitHub PR, it covers substantive `COMMENTED` reviews (review text and inline findings together, even after approval) and discussion comments on both Ready and Draft PRs. The hub sends directly to an idle Agent, queues behind an active turn, and notifies the supervisor when the Agent is stopped. The first complete read sets the starting point for each feedback stream. Later polls retry failed reads or writes and deduplicate discussion comments across new commits.
- **Durable to-do delivery** (#18464). The Outbox uses a PostgreSQL manager setting per to-do. A delivery round and purpose identify each envelope. PR status writes save a replayable observation in the same transaction. Blocker resolutions already leave a durable wake claim, and prerequisite and child completion sweeps reconstruct their wakes from committed facts. The same PR event envelope follows a worker attempt and any supervisor fallback. Relay admission and node queueing leave a delivery dispatched. The worker's confirmed send or the recipient's matching transcript entry acknowledges it. Replay checks the current task and delivery target before sending again. Concern closeout receipts cover only the PRs and child set carried by that wake.
- **PR feedback during an owner decision** (#16782) goes to the supervisor as separate `needs_user_external_info` events when the same setting is enabled. The hub keeps the pending decision card intact and checks the current PR and decision round before sending. The supervisor can use the new context to decide how to follow up.
- **Post-closure PR follow-up** (#12371, `assistant/pr_followup.go`, table `todo_pr_followups`): acceptance subscribes only to the task's current delivery PRs (repository delivery links and eligible legacy stage PRs), never to a `reference` or receipt-removed PR, and skips PRs already known to be merged. Add/set edits immediately remove affected subscriptions; every sweep and stale-briefing read rechecks the same delivery membership before polling or display. The deploy pass (`sweepPRFollowups`, on the same pass as `sweepPRStatuses`) also removes a subscription when the PR merges or closes. It saves a terminal notice only when an earlier follow-up poll saw the PR open or the forge dates the event after task closure. A new **merge conflict** or **changes-requested review on the current head** saves one notice per head (`notified_conflict_head` and `notified_review_head`). Follow-ups are carried into the original supervisor conversation (`supervision.supervisor`, falling back to `origin`) on its next turn without waking it. The task stays closed. When GitHub is not connected or the PR's host has no code host that can read review status, the subscription persists `watch_status = "host_not_connected"` (with `watch_reason` `"host_not_connected"` or `"unsupported_host"` and `watch_updated_at`) without updating `last_observed_at` or sending spam notices, surfaces honestly as unwatched in the daily briefing (`body.pr_followups`), and returns automatically to `"active"` watching once a later sweep polls the PR successfully. Transient network/forge errors leave the stored watch status unchanged for retry. Actively watched non-terminal subscriptions silent for more than 24 hours also surface in `body.pr_followups`.
- **Acceptance requires a settled result and accounted-for scope** (#12026, #13169, #17084). The hub checks the review and the Agent's last reply for an unfinished closeout, an owner-only blocker, or an inconclusive result. Structured uncovered scope needs evidence, a linked follow-up or an owner decision. An outstanding Closeout `Waiting` line or an actionable `Missing` line prompts the supervisor to record its exact text in `deferred_scope` with a linked follow-up, match it to a reviewed finding, or use `needs_user`. These checks apply when requesting owner verification with `user_check`. An explicit `outcome: cannot` can close without a Closeout follow-up disposition.
- **An accepted review must account for reported deferred scope** (#13168): when work from the original brief is held for a later decision or hand-off, report it in `deferred_scope` even if all `done_when` checks pass. Use `needs_user` for a decision or identify an open related to-do with `follow_up_todo_id`, including when the owner will verify the finished work. A same-task decide card is kept open until answered.
- **Recommended next steps in acceptance** (#18949) appear as a tool advisory when a labeled recommendation in the review or the Agent's final reply has no matching open to-do linked by `part_of` or `after`. The supervisor can link it using `deferred_scope` and `follow_up_todo_id`, or record `No follow-up: <action>` in the review when the work should be dropped. A follow-up covering a different action does not clear the advisory. The heuristic also runs with `user_check`.
- **Orchestration policy (`assistant.orchestration_policy`)**: two-tier autonomy setting (`guided` Default and opt-in `autonomous` full autonomy; the former balanced `model_led` is retired and reads and saves as `guided`, see `docs/assistant/assistant.md`). `guided` keeps the standard prompts and ceremony checks, and skips a card only for a trusted caller's strictly internal, reversible operations, each audited first (`docs/operations/config.md` under `assistant.internal_fleet_autonomy`, the plain reopen in "The assistant's todo tools" below, and extension scalar settings in `docs/extensions/extensions.md`). `autonomous` keeps all hard guardrails (`owner_step`, `scopeRisk`, `ConfirmOutbound`, single-supervisor ownership, `ownerOnlyStop`, explicit `delivery_gate`, `maxTotalReworkRounds = 10`, admission limits, and phone confirmation for setting changes) while relaxing non-safety ceremony refusals (`done_when` 1:1 repetition, missing `done_when`/`goal`/`continues_why`, default `role: "worker"` for non-task-leaders, 2-round stalled `rework_kind` cap, repository-link duplicate refusals, `deferred_scope` without `follow_up_todo_id`, optional decision/resume copy, `otherWork` title mismatch, and low re-park/scope thresholds) into advisories, appending ready unstarted backlog and active capacity on `task_review(accepted/cancelled)` and `todo_complete`, and injecting a bounded read-only `<persona-work-queue>` block into scheduled rounds. `autonomous` can only be enabled by the authenticated owner: either through App/Web Settings REST with explicit `confirm_autonomous: true`, or through an explicit owner-only confirmation card (`DecisionInPerson`, `Tier3HardRedLine`) issued by `persona_settings` (single `set` or `batch`). Cardless self-escalation to `autonomous` and rolling back a downgrade back to `autonomous` remain unconditionally blocked; REST downgrades to `guided` take effect immediately with one click.
- **Autonomous trusted callers** (`server/internal/assistant/autonomy/trust.go`, #26428): a card the autonomous tier may take off the phone is taken off only for a caller the server verified. Besides the main conversation, a standing direction leader, the background supervisor and a supervised task chain, two roles qualify. `owner_conversation` is an ordinary conversation the owner opened in an app, as the origin book noted at its start: not a backfill's guess, not opened with an extension's token, on the same machine, and outside a space that confirms or redacts what leaves it. `trusted_schedule` is the own run conversation of a saved owner schedule task, outside any such space, that has no page, to-do, workout, wake-on, inbox source, source conversation or space, and is not internal or device-made. Every taint check runs first and vetoes both roles: missing identity, a verification error, web-bundle review, guest or meeting, external watch wake, external origin and an external-data turn. An origin book or schedule that cannot be read fails closed, and the audit entry names the role.
- **Autonomous extension writes** (`server/internal/assistant/autonomy/gate.go`): a connector write the connector gate leaves to a card (no `allow` rule, an `allow` that `confirm_always` clamped, and no write policy that applies) becomes a prepared permission card (`extmgr/connectors.go` `callConnector`), and `waitPreparedCard` hands it to `EvaluatePreparedCard` before it reaches the phone; askHub-style cards go to `EvaluateHubCard`. Under `autonomous` both run the write for a trusted caller with an audit entry, so `confirm_always` keeps a card under `guided` and lets the hub decide under `autonomous`. The card stays for every taint and hard boundary listed in those functions, and for an extension write whose action name touches credentials (`connectorwire.SensitiveWriteName`: secret, password, oauth…, a token or a key it creates, rotates, sets or deletes, or a PIN code; `docs/extensions/connectors.md` "Write policies") or opens a physical lock or alarm (`unlock` or `disarm`, including `unlockFrontDoor` and `disarmHomeAlarm`), whatever the manifest or the skill says (`credential_or_lock_write_protected`). The connector write-policy gate (`connector/write_policy_gate.go`) already refuses a policy for a credential action, but these cards never pass through a write policy, so the autonomous gate checks the name again. The assistant's autonomous instructions tell it that a skill's "confirm every write on the phone" wording does not override the tier (`docs/extensions/extensions.md` "Assistant"). Under `guided` the caller check refuses every connector write before these gates; for a trusted caller it lets through only a `persona_settings` change of an extension's declared scalar fields (`docs/extensions/extensions.md` "Every setting in a conversation") and, in `EvaluateHubCard`, a card for one of the display or Tier 1 Labs settings of `assistant.auto_approve_reversible_settings`.
- **Autonomous effective defaults** (`server/internal/assistant/autonomy/defaults.go`, #26331): under `autonomous` only, a setting the owner never set reads a different default. These defaults are resolved when the setting is read and never written into the saved settings, so a saved value always wins and stepping down to `guided` restores the old defaults at once (`guided` is unchanged). `assistant.max_rework_rounds` defaults to 5 instead of 2 (`maxTotalReworkRounds = 10` still caps it). `assistant.pr_events_route_to_agent` and `assistant.prompt_worker_slim` default to on under `autonomous` (while `assistant.prompt_runtime_slim` and `assistant.prompt_context_dedup` default to on across all orchestration tiers, with explicit `false` opt-out under `guided`). Changing orchestration mode leaves model choices alone. Only launchers named in `assistant.limit_fallbacks` can take over a conversation. Saving `[]` keeps the legacy `limit_fallbacks_off` marker for older managers. A `keep_waiting` schedule whose to-do waits on something external no longer asks the owner after its 72-hour hold: the supervisor still gets the no-progress signal and decides, while a wait on the owner, or a schedule without `keep_waiting`, asks the owner as before, except while the supervisor has the to-do parked on something external. Park follow-ups (`park_contact_due`, `park_pr_review_due`) already go to the supervisor in every tier. The cross-conversation relay hop limit is 5 instead of 3, and the relay envelope tells the receiver the same limit. The back-and-forth cap, the per-pair and per-sender rates, and once-per-quote admission are unchanged. The context snapshot budget is 9000 characters instead of 6000. `GET /api/v1/assistant` and `persona_settings` report the effective values. Setting a value that equals the effective default is reported as unchanged and is not saved, so it follows the tier.
- **Owner instructions after dispatch** (#15406, #18464, #22055). The hub keeps the latest owner instruction from the owner's own app, and the latest assignment, per linked Agent session. `todo_get` shows eligible supervisors the `unconfirmed_owner_instructions` count for the open task. Accepted reviews record that count for audit. A later assignment covers the instruction, and the supervisor checks any revised criteria. The supervisor can accept with incomplete evidence or request the owner's explicit verification with `user_check`.
- A supervisor can change the estimate without reopening the scope. With `expect_minutes` and no `done_when`, the change and reason belong to the scheduling history. They grant no authority to do additional work. The review clock moves and a pending continuation keeps its Start action. For a change to the work as well, supply the effective criteria. Read `scope_revision` with `todo_get` before explicitly binding a continuation to a revision.
- **Follow-up requirements reuse the original Agent.** For overlapping work, an available original Agent keeps the conversation and code context. An exact title match with an available original Agent is checked before semantic overlap judgment. A `distinct_from` reference explains a separation once other evidence identifies a match. A settled Agent reporting `done` is reusable, including after a scope expansion has left `user_check`. A `distinct_from` declaration explains a separation once other evidence identifies a match. Every candidate that blocks the new task needs its own entry with that exact to-do ID and a nonempty reason; `task_plan` and `agent_start` apply the same coverage rule, and an uncovered or empty declaration names the missing to-do ID in the error. The reasons are kept on the new task's brief and are the authorized caller's explicit separation choice; they do not replace continuation/reuse authorization or mint the owner-only overlap override. A settled Agent reporting `done` is reusable, including after a scope expansion has left `user_check`. For follow-up requirements, expand the whole `done_when` list with `task_scope`, then use `agent_send` (`resume` and `resume_why` if stopped). A changed scope restarts `user_check` as ongoing work and invalidates the old Pass card. Archived, unreachable, or full non-compactable sessions retain the replacement route.

- **`task_scope` cannot extend a card-less review wait** (#12648, `assistant/task_scope_guard.go`): when a finished task has sat in `pending_review` past the settle window with no card the owner can answer — no open acceptance/conclusion ask, no pending worker interaction and no worker still working — an estimate extension or any other scope change is refused before the brief is written. The hub cannot tell an owner wait from a review the supervisor is merely late on, so the refusal states only that (minutes waited, no owner card) and names the whole review vocabulary: `accepted`/`rework`/`cancelled` when no owner input is needed, `needs_user` or `accepted`+`user_check` when the owner truly must act. It only fires after the same ten-minute settle the watch uses, so a card on its way is not mistaken for a silent wait; a going-on task, one inside the settle window, and a parked task (its own owner-action admission) are unaffected.
- **To-do shows the blocker.** The `delivery` fields (`state`, `gate`, `unblock`, `at`) live alongside the stage strip in `assistant.todo_stages`. A delivery write updates the delivery record. Explicit runtime reports, verified provider observations, and recorded reviews can update the stage independently.
  Web to-do rows add "At PR · Blocked on '…' · Needs your approval" while open and `state` is `pr` / `merged` / `off`; Android to-do rows (when the Agent is neither working nor waiting for you) and details show the same line (`Todo.hold` in `core:domain`); iOS / Mac do not render it yet (optional field, old clients unaffected).
- **The delivery hold follows the current wait**: the to-do and briefing combine the recorded delivery with current supervision and forge observations. An external park supplies its reason and puts the next step with someone else. A pending owner decision supplies its question. An answer, rework review or acceptance supersedes the previous approval, and a requested owner check remains available on its verification card. A verified merge can advance a PR hold to deployment. An independent owner decision stays actionable. The deploy check still uses the recorded delivery as evidence.
  Reopening a task leaves its previous decision in review history. A new judgment can renew the same approval after rework.
- **Batch user approvals**: assistant live snapshot lists delivery blockers after each task; open tasks with `unblock = user` get a separate "Waiting for user approval to go live" group (oldest ten). On a supervised task an owner hold no review followed reads `unblock = supervisor` and is not in that group (#13191, `docs/assistant/agent-work.md` "Closeout").
  Assistant CLAUDE.md tells it to present these together in one message; after user approves in one reply, use `agent_send` to notify the corresponding Agents separately, rather than asking anew for every item.


A task with no formal brief criteria and an empty supervision `done_when` carries a read-only `goal_review` (null for formal scope, omitted by older managers). Exact goal/request checks move into that projection rather than the criterion count; the stored scope and review history are unchanged. Only the latest review supplies goal evidence, so a historical goal receipt cannot displace the current final-report fallback. The Web shows a collapsible Goal and core products without a satisfied fraction. Pass keeps the existing task acceptance path; Return sends feedback through the round-bound task route with `verification: true` and `asked_at`, never a synthetic criterion action. A definite send failure keeps that round retryable; delivery is serialized with Pass, and successful or uncertain delivery invalidates the old Pass. Tasks with formal criteria keep their criterion behavior.

Acceptance cards show registered criterion artifacts and the latest supervisor checks as core products. When file or image products are not registered, full devices may read `GET /api/v1/todos/{id}/deliverables`: the manager checks the linked session, task round and ended-turn source before returning final words for the normal file/link previews. While the owner's Pass is pending, the latest accepted `user_check` review bounds this fallback to the round that review inspected; a reused session's later requests and reports cannot become this task's products. Registered criterion artifacts remain available. It does not read arbitrary sessions or derive a PR merge from prose; PR facts keep their observation date. Reads are bounded and do not change criteria, evidence or acceptance. A request quoted by a legacy check outside the formal brief is excluded from the read projection only when the complete original source matches exactly; formal criteria and stored history remain intact.

## Spot-check reviews

(#3128, `assistant/supervise_sample.go`; close behavior changed by #5732.) The assistant setting `review_sample_percent` (0–100) controls when the done judge adds its own per-criterion checks. Those checks are delivery evidence only; every finished supervised task still waits for the main conversation's `task_review`.

- **Default 100**: the judge is not asked for anything more and every finished task waits for `task_review`.
- **Turning it on**: tell the assistant (`assistant.review_sample_percent` in `persona_settings`, confirmation card on the phone), or `PUT /api/v1/assistant` with `{"review_sample_percent": 20}`; `GET /api/v1/assistant` reports the share in effect. It applies from the next judgment.
- **The judge's check**: below 100, the delivery judge of a supervised task with `done_when` also returns `checks` (per criterion, in order: `checkable`, `met`, `evidence`) and `delivery` (as in "Delivery", whether or not `done_needs_delivery` is on; it is not written to the to-do unless that setting is on). The hub matches the checks to the ledger's criteria by position. A check **passes** when every criterion is checkable, met, with evidence, and the delivery is `live`. A task without `done_when` never passes.
- **Sampling**: the legacy share now controls only whether the judge adds its checks; no separate sampled subset is selected. Sampling never changes visibility or closure: passed, unsampled and failed checks all leave the task open as Delivered · awaiting review. This deliberately keeps a human-visible acceptance boundary even when the judge is confident.
- **Historical rows**: accepted reviews `by: "judge"` from before #5732 remain valid history. No new review of that kind is written; reworked, reopened and first-round tasks all follow the same no-auto-close rule. Live delivery uses the saved facts on structured tasks and the judge's explicit field on legacy tasks. Checks that do not come one per criterion with each criterion copied in its place count as not met.
- When the independent review (`supervise_autoreview.go`) starts for a task, it runs first and its result waits for `task_review`; the judge's check does not close it.

## Close a task's tab after acceptance

When starting a new task from a plan, an owner API client can set `close_tab_on_accept: true` on that task in the
`tasks` array sent to `POST /api/v1/task-plans/{id}/start`. Omit it to keep the tab on acceptance. The plan shows the
recorded choice. To withdraw it, send `DELETE /api/v1/todos/{id}/terminal-cleanup`. The request returns
`{"terminal_cleanup":"skipped"}` until the manager has given the node its final authorization to close, including
while the node is still checking the tab. An authorized close returns 409. This is a per-task choice.

Only a supervisor or main conversation's `task_review` that saves `accepted` with outcome `done` uses that choice,
or the owner's Pass on a task that review accepted with `user_check` (#16948). Tasks still waiting for the owner's
verification keep their tabs. Pass answers at once and the close attempt follows in the background under the same
checks; a tab that is busy or watched at that moment is skipped, and the Agent is left to the completed-task stop
below (which also closes the terminal when `assistant.close_ended_terminals` is on). The manager checks current viewers and recent
owner activity again when authorizing the close. The original Claude Code or Codex tab must have been created
for this start on Herdr or Orca, with the same agent process still in its only pane. The node checks focus,
terminal viewers, drafts, queued input, interactions and work again. If there is no other tab in that workspace,
cleanup skips the close so the workspace remains open. Eligible cleanup uses the dispatch consent with no extra
phone card. The transcript, files and worktree remain available.

The `task_review` result and plan report `closed` when the node confirms the close, `skipped` when cleanup was
ineligible or could not be sent, and `pending` if the close may have been sent but its result is unknown. Repeating
the review reports the recorded result and does not send another close or conclusion. Ordinary archive-and-close
still asks for confirmation.

## Stop Agents of completed tasks

Completing a to-do stops Persona's automatic follow-ups for its linked Agents, including when a turn ends after
completion: no transient-error retry, usage-limit continuation, scheduled wake or new triage card. Triage may still
record the turn's work state. The check runs before scheduling and again before sending, including after a manager
restart. It applies to manually linked to-dos too, regardless of whether the Agent can be closed. Released or dismissed
links do not count, and an Agent linked to an open to-do can still receive follow-ups. Deleting a to-do leaves its Agents
unaffected. Direct chat messages and `agent_send` still work; a user-completed to-do stays done until explicitly reopened,
while a hub-completed task reopens on new work as described below.

After a task dispatched from assistant chat (nonempty `origin`) completes—manually or automatically—its Agent stops running (with Agent tasks on, `docs/assistant/unified-entry.md` "Agent tasks", that includes the Agents started from an app or another chat, whose to-dos have an `origin` too):
assistant checks every minute (`assistant/tasks_close.go`, reading hub's App-facing session list through `sessions.list`); once task completion, Agent inactivity and owner inactivity all reach 10 minutes (`taskCloseIdle`, measured from the latest of completion time, Agent activity, owner activity and when the pass first saw the Agent running), it asks node to stop it (`session.stop_if_idle` with `retire`, `node/retire.go`):
the Agent process quits (Ctrl+C twice, up to three rounds, until the engine no longer shows the Agent in its pane) and **its terminal stays** unless the owner enabled `close_ended_terminals` (#10355): the guarded request then closes the idle Agent and its terminal, rechecking input and cancellation before the first interrupt and the final close. An already exited Agent may only lose its marked, idle Herdr shell, with the same final activity check. With the setting off, the tab keeps the shell the Agent ran in, ending with Claude's "Resume this session with: …". Stopping never closes it (#4754); the node closes the terminal itself only once it has sat unchanged for the grace period (#10111, `docs/integrations/engines.md` "Agents run in a terminal"); an Agent that does not quit is reported (`not_stopped`) and left running, never closed to make it go.

An idle runtime-backed task session (such as Antigravity's) is released through the same opt-in path when it is
exclusive to the task, declares `capabilities.close`, has no terminal, and is not an assistant conversation. The hub
calls `closeEndedTerminal`, which asks the node for `session.retire` with `close_terminal`/`after_exit`; the node uses
the runtime's own close and answers `closed`. It never falls back to `session.close`. An older node's refusal means
"not closed" and leaves the session open; a runtime that declares a terminal stays refused.

**Owner activity protects the conversation** (#6819): `task_review` acceptance/cancellation and automatic completion
refuse to close an open task while the owner has viewed or messaged a still-linked Agent within ten minutes, or an
app with a full credential still has its conversation or terminal open. The refusal explains why and asks the supervisor to retry later;
it does not record a review or clear the task's pending decision. Live subscriptions keep a quiet page protected without
periodic client heartbeats; another app leaving cannot clear the remaining viewer. Leaving the last view starts the
ten-minute inactivity window. A terminal page remains a view when its stream ends and it polls the screen instead;
only leaving the page or disconnecting ends that presence. Machine ownership changes refresh every manager's scoped
viewer report even if the global set of viewed sessions did not change, including machines kept in a manager's own list.
A configured machine's handover updates its cached owner and offline state before publishing that refresh.
Recent reads use durable seen timestamps; input and view-exit activity use a separate
durable record, so they neither mark a future answer read nor suppress its notification. A manager restart forgets neither.
The owner may still explicitly complete a task in the UI; that does not stop its Agent.

An explicit supervisor cancellation can close a newly planned dispatch while its only Agent is passively viewed.
It requires a recent first dispatch and a readable transcript with no owner input, possible writes or delivered result.
A published review or file, an incomplete transcript, or owner input keeps the activity guard.
The retirement sweep continues to protect the open view and the normal inactivity window.

**Closure and Agent retirement are separate**: completed and cancelled tasks both keep their Agent conversations usable.
The web chat shows a persistent completed/cancelled ownership line, separate from active task ownership, with a link to
the task and a continuation hint only while sending remains available. Cancellation no longer interrupts the Agent or
answers its permission/plan cards. Only after the Agent is idle, with no queued work, background work, pending interaction
or open view, and the inactivity window has elapsed, does the hub request a safe retirement and archive the stopped
session. A refused stop never falls back to closing its terminal. The reversible archive preserves an explicit
"Stopped because its to-do was closed" reason across restarts. A new active association or a reopened task takes precedence.
Before native archival, the manager reads the node's saved stop cause after the successful stop and retains it with
that archive, even when native archival removes the live inventory row. Missing or unreadable provenance stays unknown;
neither task closure nor the requested stop cause grants recovery permission. Ownership and activity are checked again
after this read. An explicit assistant resume still verifies the node's current cause, not just the saved archive.
While a node row is still listed, the read-only archive overlay preserves that row's own stop cause and terminal
viewability, dropping live controls. It does not replace a current unknown or user stop with an older archive's cause.

**Agents a continuation replaced** (#25467, `assistant/tasks_close_superseded.go`): a `continues` or `todo_id` takeover
stops the earlier Agents and releases their links, so the pass above, which reads only current links, never reached
them. Once the task is done, the same pass also archives (never stops) such an Agent with the `task_retired` source:
only when the same to-do released it for a later Agent of its own and no other to-do has linked it since. It must be
closed and quiet as "Closed sessions archive themselves" requires, with the ten-minute window in place of
`archive_closed_days`, started by Persona, not archived or restored since the task was done, not filed under a
direction, and without owner activity. An Agent moved to another task, removed by hand, a reviewer, or one released
with no later Agent is left to the closed-session pass. Its archive keeps the row's own read-only reason, since the
takeover, not the close, stopped it.

**What stays**: to-do Agent record (machine, session id, directory) remains, not released; node's launch information (launcher, directory, model, hub `node_sessions`), transcripts and the terminal remain.
Results still read from transcripts (receipts, `agent_read`, chat page); Unread Agents may also stop.

**How to reuse**: a stopped Agent is read-only (#4754, `docs/integrations/engines.md` "Agents run in a terminal"): a message to it—`agent_send`, the task's card (`route`), the chat page—is refused (`agent_stopped`), nothing typed. The user brings it back with **Resume** on its terminal page, and the assistant with an explicit resume (below), both in the shell it left when that is still there (else a new tab), with its original launcher, directory and workspace:

| Agent | Resume method |
| --- | --- |
| Claude Code | `<launcher> --resume <id>`, with original permission mode, thinking effort and model |
| Codex | Launcher arguments (with original model substituted) `resume <id>`, through `personad codex-start` |
| Compatible Codex forks | `<launcher> resume <id>` |

**A resumed Agent stays** (#10311): an Agent of a completed task that the pass saw stopped (or stopped itself) and that runs again was brought back on purpose, by the owner's **Resume** or a message that resumed it. The finished-task rule leaves it running however old its last step is (a Resume adds none), and the idle rule below stops it once it has been still for the applicable idle delay (`idle_close_hours`, or `done_close_minutes` for a done session). The manager saves the stop evidence in Postgres for the task's specific completion and each linked Agent. A confirmed archived stop after that completion also supplies evidence for older records. A manager restart keeps the Agent on the ordinary idle rule and restarts its observation clock. Reopening and completing the task again starts a new completion. An Agent still launching when its task was completed (#2954) is not a resume.

**Resuming onto the Agent's own to-do** (#13192, `assistant/agent_resume.go`): when a supervised to-do stays open while its Agent stopped and the hub released its link (for example a follow-up after a `task_review` accepted with `user_check`), `agent_send` with `resume: true`, `resume_why` and `todo_id` re-links that same session onto the to-do instead of adopting it as a new task. The to-do must be open, have no active Agent, and the session must be its latest released (not dismissed) Agent; the caller must have opened or supervise it. A refusal rolls the re-link back, so nothing stays half-linked; `task` and `todo_id` are mutually exclusive. A `task_plan` with `continues` remains the successor path: a new Agent on the same to-do when the original session cannot be resumed. Before either, `todo_create` and `task_plan` answers name active related Agents (same working directory, to-dos the conversation opened or supervises) with exact ids, as a non-blocking reuse hint.

**The assistant's resume** (#8099, `assistant/agent_resume.go`): `agent_send` with `resume: true` and `resume_why` resumes a stopped Agent through the node call the user's Resume makes (`session.start` with `resume_session_id` and `resume_automatic: true`, so the node fills in its launcher, directory, model and permission mode, and uses the shell it left), with the text as its first message. It is for follow-up work that depends on that Agent's context (it has just found the cause and should now fix it, rework of its own work, the owner asked for "the one with the context"); unrelated work or an Agent that went off track get a new Agent (`agent_start`, or `task_plan` with `continues`), and when unsure the assistant asks the owner to choose (`prompts/assistant/claude_md.md`). The resumed Agent is never unsupervised: it is on an open task of the calling conversation already, or the call gives `task` (main conversation) and becomes one as any `agent_send` hand-off, its card marked resumed (`wakeResumed`). The owner sees it: the phone's confirmation (when outbound confirmation is on) and a `routed` line on the task's card name the Agent and the reason (`assistant-tasks.resume_note`). It is refused, with nothing started or sent and "start a new Agent" as the suggestion, without a reason, without a task to be on, for another conversation's or the owner's own task, when its computer is offline, when its context is nearly full on a runtime Persona cannot compact (below), and when the node refuses the resume (its error is passed on). Persona's own follow-ups (rework, relayed answers, digests, channel messages) still never start a stopped Agent. Rework of a retired classic herdr or Orca leader with recorded placement resumes the same session in its task workspace (#4786, #17051).

**A nearly full context is compacted, not replaced** (#11137, `server/internal/node/compact_before_send.go`). A context at 85% of its window or more (`proto.ContextNearlyFull`, from `context_tokens` / `context_window`) is no reason to lose the Agent's work. The assistant's resume then starts the session without a first message and sends the text with `compact_if_full`; an `agent_send` to a running Agent the hub sees nearly full sends that flag too (with a 15-minute wait instead of the live send's). The node decides when the text would go in: a Claude Code or Codex Agent that is nearly full gets its own `/compact` first (a Codex on its app-server `thread/compact/start`), and the text goes in once the compaction is over. Over means the transcript has a compaction record written after the `/compact` (Claude Code's `compact_boundary`, a Codex rollout's `compacted` / `context_compacted`) and the Agent no longer works; there is no fixed wait. It failed when the Agent came back to rest without such a record, wrote an error, did not begin within 3 minutes, stopped, or wrote none within 10 minutes. Then nothing is sent and the refusal (`compact_failed`) gives the reason, and only then is a replacement suggested. An Agent mid-turn that is already nearly full keeps the message on its node instead of in the runtime's own queue: once the turn ends the node checks again, compacts if still needed, then sends (`compact_after_turn` in the answer). One that cannot go in then leaves the session waiting for the owner, with why. Below the threshold everything is as before. Codex counts in all three forms Persona reaches it in. In its terminal, `/compact` is typed once its TUI shows the input box: a Codex that `codex resume <id>` just brought back reads its whole rollout first, so the node waits for its screen to show the box, for at most 3 minutes. A thread nothing runs (`codex_history`) is resumed that way in a new tab. Codex can come up behind its own update offer, whose default `Update now` installs the update and quits Codex. Every resume skips it with Esc (`settleCodexStartup`), as a new start does (#11323). Before `/compact`, the offer is skipped again if it is still there; any other dialog with numbered options is never taken for the input box and refuses with its first line (#11316). A `/compact` that was typed but whose screen did not confirm it in time is not a failure: the transcript decides. An agent that quits meanwhile is reported with the step and its terminal's last lines. A Codex on its app-server gets `thread/compact/start`. For Codex, a transcript written to after the `/compact` keeps the wait going even when its status shows no work. A reply that sees at most 60% of the context from before the `/compact` also counts as the compaction. Other agents have no compaction Persona can run: the Codex App's chats (the App takes no `/compact` from Persona and compacts on its own), a Claude outside Persona's terminals (`claude_bg`, `claude_desktop`, `claude_cli`: their inbox runs no command), pi, agy, opencode, cursor, and runtimes such as Paseo. A running one gets the message as before. Resuming a nearly full one is refused, and the refusal says which of these it is.

**Stop provenance and recovery** (#8214, #11528, #15598): every stop but the user's permits this assistant path: the recorded non-user causes (`idle`, `task_completed`, `restart`, `resume_failed`, `compact_failed`, `usage_limit`, `transient_error`, `timeout`) and, since #11528, an unknown one (no cause recorded: an Agent that quit by itself, a crash, a machine that was off longer than the restart window). Only the user's own stop (`user`: Stop, Close, Archive and close; `exit`: `/exit` or `/quit` sent through Persona) needs the user's Resume on its terminal page, and so does an archived Agent without a recorded non-user cause, an unrecognized (newer) cause, and a node that reports no capabilities. Events Persona routes on its own (a PR's, an Inbox item's) still resume only a recorded non-user stop other than `timeout`; an unknown or `timeout` stop goes to the supervisor, which may resume it with `agent_send`. An uncertain resume (a line typed into a shell, a stalled Agent, an unanswered call) holds off the assistant's next resume of that session for 5 minutes, until the Agent is seen running or a stop is recorded after it, so it is never started twice (node `resumeStarts`, in memory). The node persists the confirmed stop cause in existing session state; a user close (including a kept terminal or `/exit`) revokes eligibility, and observing a running session clears the old cause. A restart status, an old start timestamp or a lost connection alone cannot prove the cause: an unrecorded crash remains unknown (which the assistant may resume on purpose, above). Since #11441, three non-user stops are recorded. `restart`: the node records when it last saw each Agent running (`ran_at`, written at most every 5 minutes, kept by the hub with the session's record so a node that starts again still has it; until #11528 the hub dropped it, so a restart was never recorded); a session the restart cut off (`markInterrupted`) that was seen running within 10 minutes before this node started counts as stopped by the restart. That window is a trade-off: an Agent that quit by itself in the last minutes before a restart is counted as the restart's, and a machine that was off for longer leaves the cause unknown. `resume_failed`: the assistant's own resume (`resume_automatic`) refused with nothing run (`delivered: none`, no kept tab) and the Agent not running. Any other failed start stays unknown: a line typed into a shell, a stalled Agent or an unanswered call may still bring it up, and a second resume must not start it twice. `compact_failed`: an Agent that quits while the node compacts it before a message. Neither is the user's doing, and the earlier stop already permitted the resume, so the assistant may try again. A user close during the attempt still wins, since it takes the same recovery lock and writes `user` after. Legacy rows without capabilities and future causes stay read-only to the assistant. User closure first reads its saved stop back through `state.load`; a resume similarly saves and verifies unknown provenance before starting, so an interrupted attempt cannot reuse the previous idle stop (a failed one is `resume_failed`, above). A failed or unsupported save returns `stop_not_saved` without touching the terminal. Monotonic `stop_cause_at` revisions keep late metadata writes from reviving an older cause. The node rechecks the cause under the same per-session recovery lock as user closures, so a cached eligible row cannot undo a later close. Resumable `codex_history` rows enter this path only with read/terminal capabilities and no subagent; other read-only sources stay refused. The owner's explicit Resume is unchanged. Both the node and the managers carrying its provenance must support this addition; a component that drops it fails closed, not open.

When every Agent of a task has stopped, the user's message on the task's card (`route`) or the task's **Retry** starts a new Agent for it instead (`assistant/tasks_successor.go`): on the computer, in the directory and with the launcher of its latest Agent, linked to the to-do, its first message the user's after who worked on the task before and that Agent's last reply; the `routed` feed line carries `new_agent`. Every `routed` line written since #10465 names the run it reached in `machine_id` / `session_id`: the owner's words, an answer the hub worded for them and Persona's own lines alike, the new Agent's for a message that started one (absent when its start named no session). A message on the card of a task the hub closed (`done_by` `auto` or an accepted `review`, not cancelled) reopens it once the new Agent started (or may have: the start's answer never came), so that Agent's work is the task's; a start that definitely failed (its computer unreachable, its launcher refused, or it never left the manager) leaves the task closed (#7539). Persona's own follow-ups (a supervisor's rework, relayed answers to decisions, acceptance or conclusions) start nothing and are refused (`route_agents_stopped`), and so is a bare `/exit` or `/quit`: what it would close is closed already (`route_agents_exited`). One new Agent per task at a time (#8272): a second message while it is still starting (a follow-up line, a bare `/exit`, or the same one sent again after the phone stopped waiting) waits for that start and is then sent to the new Agent. If the first start was definitely refused, the waiting message can start the Agent itself. If the first message may already have reached a new Agent, the manager keeps the task open and both callers are told to check its Agents before sending again (#11245). A start still going after its own bound plus a minute answers `route_starting` (nothing sent).

When a resumed Agent starts a turn, its completed to-do (a chat-dispatched task it still belongs to that the hub closed: `done_by` `auto`, or an accepted `review` whose conversation sent the Agent more after the acceptance, see "State calculation rules" above; user-completed and cancelled tasks stay completed) reopens, as **Reopen** does (`reopened_at` recorded): the task shows as in progress, the turn's end gets its interrupted or done receipt and notice as usual, and completion is judged again (#5892). If the to-do is completed again, the Agent stops again after 10 minutes idle with no owner activity.

When an unrelated turn leaves an accepted task closed, the manager logs the first ignored start. It also logs the first turn end it drops for an accepted or automatically completed task. It remembers the 256 most recently seen diagnostics in memory, keyed by task, closure time, computer, session and event. A new closure, eviction or manager restart allows the diagnostic to be recorded again.

A cancellation stays final whether the Agent receives a user message, an `agent_send`, or continues after a background job, before or after its idle stop. It produces no new task receipt, completion judgment, supervision signal or automatic triage follow-up while the to-do stays closed. This also applies to older cancellations stored as `done_by = review` with a `cancelled` supervision ledger. The user can still explicitly **Reopen** the task. After cancellation, the linked conversation stays available for follow-up. Eligible Agents are later stopped and archived by the same guarded idle pass as completed tasks.

**A herdr leader task's workspace closes too** (#4786): the leader and its workers share one workspace named after the
leader task. Once that top-level task is accepted or cancelled and every Agent under it has retired, the same close pass
closes the exact workspace recorded for the task (`docs/integrations/engines.md` "Task workspaces"). Any shells left in
that task-owned workspace go with it; the Git checkouts and transcripts stay. User-opened workspaces and other tasks'
workspaces are never closed, and repeated close passes do nothing. On Orca (#17051), the worktree stays open.
The same pass closes individual stopped terminals whose creation records match that task and worktree.

**Do not stop**: working, waiting for user (questions, plans, permissions, any dialog, pending cards), unknown engine state; queued messages, background shells, running sub-Agents, `/loop`, listening ports (development servers); linked to another unfinished to-do; assistant chats; sessions managed by other tools (external Codex app-server, runtime, daemon, pi) or by an engine that runs Agents without a terminal (Paseo, Cindy); not started by Persona (the user's own Agents are theirs to stop); Agents other than Claude Code, Codex and compatible Codex forks.
node rejects these (`not_retirable`), assistant records them and does not ask again for 10 minutes if Agent unchanged (`taskCloseRetry`, then retries because node may have upgraded). Old nodes not recognizing `session.stop` are likewise treated as refusals, so nothing is closed while the hub is updated first; after the node upgrade, stopping resumes within at most 10 minutes. A node since #4754 answers an older hub's `session.retire` the same way: it stops the Agent and keeps its terminal.
Agents linked to no task (user-created, `agent_start`, inspection sessions such as herdr-leader) are not managed by the finished-task rule; the idle rule below covers the ones Persona started.

**Idle Agents stop too** (`assistant/tasks_idle.go`, #2784): in the same minute loop, an Agent Persona started (including a stopped one a message resumed, `agent_send` or the chat) that has been still for `idle_close_hours` (assistant setting, default 12, `0` turns it off, `GET`/`PUT /api/v1/assistant`) is stopped like a finished task's, by the same checks and the same guarded `session.stop_if_idle` call with cause `idle`. With `close_ended_terminals` on, that call can close its terminal tab too (`close_terminal`); with it off the tab stays. The idle time counts from the later of its last activity and when the hub first saw it running, so a freshly resumed Agent is not stopped at once. The hub keeps that clock in memory: its first list of a computer after it starts counts from each running Agent's own last activity, so a hub restart does not start the clock again; only an Agent that starts running after that counts from when it is seen. Besides the "Do not stop" list above, it is left running when its work state is blocked (on the user, another Agent, CI or a deploy) or has a wake due, and when it belongs to an open task, unless that task itself has had no update for three times the idle time (stalled or never accepted). Transcripts and launch state stay (the terminal too unless `close_ended_terminals` closed it); it is read-only from then on, and the user's Resume, or the assistant's explicit resume, brings it back.

**Completed sessions have a separate short grace** (`done_close_minutes`, default 30, `0` turns only this tier off): the idle pass (`closeIdleAgents`, not the finished-to-do pass `closeDoneTaskAgents`) can close a session after that much quiet time only when its terminal status is `done` or `idle` and its runtime reports `work.phase=done`. The status alone is not enough: a viewed terminal changes `done` to `idle`, while triage, failure or an unsure result may leave `work` unset, so neither is treated as completion evidence. With no open to-do, or when every open to-do linked to the session is in an intentional decision wait, this tier may bypass the ordinary three-times-idle recency window. A session still linked to an active, non-decision-wait open to-do remains under that ordinary protection, including when a second open to-do is the active one. The tier uses the same `retirableAfter` checks, owner-activity and App-viewer read, refusal window, `idle` stop cause and node-side final guard. It still keeps a session with session-level `work.wake_at`, blocked work, a user-acceptance check, pending interaction, queued input, a loop, an open port, running background work, or any other ordinary stop protection. The in-memory quiet clock restarts when working or background activity ends, however old the terminal's last-update timestamp is. If owner-activity storage cannot be loaded, both tiers fail closed.

A to-do-level parked/external wait (`primary_wait.wake_at`) is different from the session's own wake: it wakes the supervisor, not the completed coding process. It admits the short tier only while the to-do is in one of `orphanWaitsOnDecision`'s review-pending, owner-decision, parked, timed-out or closing states; personal user acceptance still excludes it, and every other open to-do linked to the session must also be in a decision wait. The to-do and its Agent link stay intact, orphan monitoring treats an intentional wait as such, and a later Resume or `agent_send(resume=true)` reuses the same session and its transcript. To-do completion is read only from `Todo.DoneAt` together with `activeBySession`; a projected `phase=done`, a session's `todo`/`completed_todo` fields, or a null `done_at` never completes a to-do for this pass.

Closed tasks keep their managed workspaces for the configured retention period. A fresh installation uses 24 hours.
An explicit older setting of zero keeps automatic cleanup off. The Manager checks for eligible closures hourly and
can run a pass sooner when a task closes or its delivery is recorded (`assistant/managedworkspace/reclaim.go`).
The pass considers closures since the policy was activated. Reopening before the Manager claims the workspace
cancels its eligibility.

The Node removes each checkout through Git without force. It checks the receipt, current HEAD and delivery evidence,
the working files, and whether a session, terminal or process is still using the workspace. Branches and their
object stores stay available after checkout removal. A checkout with only an old path and branch name has no Manager
operation to claim. [Managed Git storage](../server/machines.md#managed-git-storage) shows the retained resources and
offers an explicit preview and confirmation for eligible items.

**`/exit` from the assistant**: `agent_send` with only `/exit` or `/quit` stops a running Agent as `session.stop` does (its tab stays, holding the shell) instead of typing it in; to an Agent that is not running it does nothing, so a stopped Agent is not resumed in a new tab only to quit there.

**Terminals stay** (`node/personatab.go`): every tab Persona opens for an Agent carries the herdr pane token `persona_tab` (the session id when known). When its Agent exits, on its own (`/exit` typed by hand, an API error it gives up on, a launcher that quits) or stopped as above, the tab keeps its shell. Nothing closes it automatically: the ten-minute sweep of tabs left with a bare shell (#851) is gone (#4754). The user closes a terminal like any tab (on the computer, or a space's or tab's menu in the web's terminal list); the user's **Close** and **Archive and close** on a session still close its tab, and so does a finished review's reviewer, an internal helper (`assistant/supervise_autoreview.go`). Guards: `archguard/terminal_guard_test.go` pins the functions that ask a node to close, `node/agentexec/termhost/terminal_guard_test.go` the functions that close a pane.

## Closed sessions archive themselves

#3618 (`assistant/agent_archive_auto.go`). A stopped or closed Agent stays in the lists as not running, so after a few weeks most of the list is finished tasks' sessions that no longer run and the Agents that matter are hard to find. Every five minutes, in the loop that stops Agents, the manager archives a session when all of these hold:

- it is **closed**: its Agent runs in no host (its terminal may still hold the shell it ran in, #4754): no `pane_id`, no `host`, and it is neither working nor starting. The status does not decide it. A closed session reads `offline`, but just as often `interrupted` with state `unknown`: a node that restarts marks the sessions it had running in a pane as interrupted so the apps offer **Continue**, the mark stays until a message resumes the session, and the unified state has no value for it. Some keep the `idle` or `unknown` their host last reported. A session another tool lists (`source_kind`) counts as closed only when that tool says `offline`;
- it has been **idle for `archive_closed_days`** (assistant setting, default 3, `0` turns the pass off, 0–3650, `GET` / `PUT /api/v1/assistant`), counted from the latest of its last step, the moment its latest to-do was done, and the last time its archive state changed (so a session the user restored is not taken straight back);
- it is **on no to-do, or every to-do it is on is done**.

It uses the archive the apps use ("Agent session archives" in `docs/protocol/protocol.md`): the session moves under Archived, nothing is deleted, the tool that owns it is not asked to archive it (see below), and new activity (the user's Resume) restores it for good. At most 20 sessions are archived per pass, so a long backlog clears over a few passes.

Never archived by this pass: a session still in a host (a pane or an engine host), including one whose state the host cannot tell (`unknown`); one working, starting, or with background commands, subagents, workflows, a `/loop` or a server running; one with a card waiting for the user or queued input; one the manager is to wake or continue, or that waits on something the manager follows (`work.phase` `blocked`, or `work.wake_at` set); one linked to an open to-do; one the owner filed under a current direction (#11515, `docs/assistant/unified-entry.md` "The direction tree": once its direction ends it may be archived again; the owner's own Archive still archives it, and a session this pass archived before #11515 stays archived until the owner restores it); an assistant conversation; a review's reviewer; a subagent's row; a session another tool lists live (`source_kind` set, other than `codex_history` and `runtime`); any desktop app's session (`agent_surface` `desktop`, `archiveread.DesktopSidebarOwned`, regardless of `source_kind` — Claude Desktop, the Codex App, or any future desktop app, #8408, #40213): the node mirrors those apps' unarchived sidebars whatever their age (#3304, #3305), so only an archive in the desktop app itself (which the node omits) or the user's own Archive in Persona (which syncs natively where supported) takes one off (a Codex App thread this pass archived before #40213 stays archived until the owner restores it or new activity resumes it); with no to-do, one whose last reply asks the user something nobody answered (`awaits_reply`). Computers that are not connected are skipped, nothing runs until the to-dos are loaded, since they say which sessions open tasks count on, and a pass archives nothing while the direction filing book cannot be read, since it says which sessions a direction holds. Each candidate is looked at again just before its archive is written, with the to-dos and the book read again.

A closed non-desktop Codex thread (`source_kind` `codex_history` without `agent_surface` `desktop`, such as a command-line thread) or runtime session (`source_kind` `runtime`, such as agy's) is archived by this pass too. Every automatic archive (this pass's, and a finished task's automatic close) is Persona's alone (#25036): the tool that owns the session is not asked to archive it, nor to restore it when new activity or the user restores it, unless the tool was asked to archive it before. Only the user's own Archive asks the tool (`docs/protocol/protocol.md` "Agent session archives"). The pass reads a row's to-do links and filings under each id it is known by (its `aliases`), so an agy conversation that a to-do names by its pane's row is kept.

## Nobody is working on this

#3618 (`assistant/tasks_orphan.go`). An open task can lose its Agent without anyone noticing: the Agent ended on a model error nothing retries and its tab was closed, the user closed the tab, or the computer went offline. The task then still reads as in progress. Once a minute the manager looks at every open to-do that has Agents; the to-do is **orphaned** when every active Agent on it is gone and nothing pending brings one back.

An Agent is gone when its computer is not connected, the computer no longer lists the session, or the session is closed in the sense of "Closed sessions archive themselves" (no pane and no host, not working or starting, whatever its status reads: `offline`, `interrupted`, `idle` or `unknown`). For 2 minutes after its computer's node connects again, none of that computer's Agents is gone: a node that started over (an ssh node whose link dropped) lists its Agents again only once it has found them. It is not gone, whatever its status, when it is an assistant conversation, is starting, has a card waiting or queued input, has a wake or continuation pending or waits on something the manager follows (`work.phase` `blocked`, or `work.wake_at` set), or waits out a subscription usage limit.

`GET /api/v1/todos` then carries `orphaned: {"reason", "since"}` on the to-do, and the apps are told to read the to-dos again (`{"type":"todos"}`) when it appears, changes reason or goes. `since` comes from stored facts only (#24266): for a queued task the durable time that wait began, for the other reasons the gone Agents' last recorded activity; it is left out when none of them is listed (a computer away, sessions no longer listed), so a restart never resets it. When the manager first saw the condition stays in memory, for the offline grace and investigations.

| `reason` | Meaning |
| --- | --- |
| `error` | An Agent is closed and its last turn ended on a model error (`turn_error`) that nothing is set to retry |
| `offline` | An Agent's computer is not connected. Reported only after the computer has been away for 10 minutes, so a dropped link or a node restart flags nothing |
| `closed` | The Agents are not running: stopped by the finished-task or idle rule ("Stop Agents of completed tasks"; their terminals stay) or closed by the user, and nothing is set to wake them |
| `queued` | No Agent or start is active, and the plan has waited at least 10 minutes for a computer or workspace. The supervisor hears the queue's reason once for that stretch |

A done to-do, one with no Agent or queued start, and one intentionally waiting for a prerequisite, review, verification, or owner decision skip the orphan check. A to-do whose computer is connected but could not be asked this minute keeps what was found before.

The assistant's snapshot says it on the task's line, and a supervised task's supervisor gets the `orphaned` signal once (`docs/assistant/unified-entry.md`, "Supervision": the supervisor loop's signals). Clients that do not know the field show the to-do as before; showing it on the task card and row is each client's own work: the web (`docs/web/web.md`), Android (`docs/android/android.md`, "Closeout, decisions and tasks nobody works on") and the iOS app (`OrphanedLine`, `docs/apple/ios.md` "Closeout, orphaned tasks and answerable decisions (#3612, #3618, #3804)") do.

## Restart auto-resume

The Manager records an active checkpoint for each linked, supervised Agent when `todos_v2` or
`assistant.restart_auto_resume` is enabled. It can read both the original single checkpoint and separate
checkpoints for additional sessions. Recovery uses the recorded to-do, computer, session and interruption.

- With `assistant.restart_auto_resume` on, the Manager can resume a session that the computer reports as
  interrupted or stopped by a restart. It reports a missing session, ambiguous manager-restart evidence, or an
  exhausted attempt budget to the task's supervisor.
- With only `todos_v2` on, the Manager reports interruptions to the supervisor and spends no automatic attempts.
- With both switches off, the recovery sweep is dormant and retains existing checkpoints.

The opt-in remains off by default and is exposed through `GET/PUT /api/v1/assistant`
(`{"restart_auto_resume": true}`). Recovery waits for the computer to report its inventory. It skips manual,
inactive or user-stopped Agents and tasks that are concluded or waiting for review or owner input.

The engine in `server/internal/assistant/todo/runtime/recovery.go` commits an `operation_id` before sending.
A restarted Manager reuses that identity and checks the recipient's transcript for a matching receipt before
sending again. A definite refusal spends no attempt. A confirmed or unconfirmed send counts once, with two
attempts and a one-hour cooldown per session. Supervisor reports use the durable to-do Outbox. Resume instructions
ask the Agent to verify the current workspace and delivery state before repeating work or any external action.

## Outward follow-up promises

For people who ask Persona to reply on their behalf, a promise to return with an
update is work to follow up, not an external dependency to park (#9754).

- Successful bot topic answers, source-group reports, task-topic updates, and
  Inbox source replies record recognized promises. Inbox replies include GitHub
  connector comments, confirmed drafts, and confirmed handoff replies. The
  associated open to-do gets the exact sent wording, original topic link, and
  deadline in its notes. A promise with no open task gets a supervised follow-up
  to-do. The ledger is an assistant-owned Postgres setting, not a JSON file.
- Detection is deterministic and deliberately narrow: common first-person English
  promises to share results later, and literal Chinese follow-up phrases used in
  sent messages. Quoted lines, fenced examples, and ordinary result messages do
  not introduce a promise. There is no extra model call or model-specific behavior.
  Other send tools can explicitly record their actual receipt through
  `todo_update.outward_reply`: original HTTPS topic, sent-message permalink,
  exact text, and provider send time. Optional `promise` handles other wording;
  `due_at` states an exact deadline. This records an already-sent message and never
  sends one. An explicit receipt is the sender's attestation, not independent
  verification by the provider. Its sent-message permalink must resolve to the
  same topic: a GitHub issue/PR, a Feishu/Lark thread, or a generic HTTPS URL
  differing only in its fragment. Unrecognized permalink relationships are
  rejected rather than guessed. An uncertain send is not such a receipt.
- The default deadline is 24 hours after successful sending. Recognized message
  times are RFC3339 timestamps, numeric English/Chinese minute/hour/day durations,
  and today/tomorrow with `HH:MM` in the owner's time zone. An explicit receipt's
  `due_at` wins. Unsupported natural-language dates use the default; the sender
  can supply their resolved deadline explicitly.
- A later **successfully sent** update in the same topic fulfills earlier
  promises there only when its preparation time is strictly after the promise's
  successful send, including after a manager restart. An update prepared at or
  before that send cannot fulfill the promise just because delivery finishes
  later. An unknown preparation time cannot prove eligibility. Explicit provider
  receipts retain their provided send time for this ordering.
  A retry of the same delivery, an incoming reply, another topic, or a
  failed/unconfirmed send does not.
  Automatic bot status or delivery-error notes never create or fulfill promises;
  a missing-pieces warning is not a successfully delivered answer. Real bot
  answers, including their plain-text fallback, keep their normal receipt path.
  GitHub comment fragments do not change the topic. A task's separate Lark work
  topic is never substituted for its actual outward source. Newly captured
  Feishu source requests retain their original thread id. Migrated Inbox chat
  replies and old source reports resolve a native source chat/message with one
  readback, bounded to two seconds. Only that exact, non-deleted source message
  in that chat can supply the shared bot thread identity; a forwarded inner
  message cannot. Their internal item/task URL remains the display link.
  Unreadable or opaque sources keep an exact source-message identity (shared
  with a report to that message), with secondary legacy accounts isolated.
  Unthreaded legacy chats without a message anchor use their account-scoped
  `migratedThread`, not the transient Inbox item ID. A topic without an anchor
  stays item-scoped rather than conflating all topics in a group. No name-based
  mapping or extra retry is attempted; unavailable source identity cannot prove
  cross-topic fulfillment. A sender can record a verified topic explicitly.
- At expiry the task's existing supervisor gets a source-linked blocked-work
  signal. After another 24 hours, the task enters the existing Needs you decision
  flow, with options to prepare an update for approval or keep waiting. Nothing is
  sent externally by either deadline. Fulfillment updates the task's readable
  record, retires its matching owner decision, restores the prior supervision
  state, and invalidates queued reminders. Unrelated decisions stay in place.
- Automatic completion and supervisor acceptance cannot retire an outstanding
  sent promise or a follow-up waiting for source readback. Explicit owner completion/cancellation remains authoritative;
  fulfillment never means that all the original task's work is accepted.

Delivery and recording are separate. Source validation and local duplicate checks
precede a relevant send's intent; a failed intent write prevents the provider
attempt. A locally repeated reply neither prepares nor confirms another receipt.
Only provider readback of that exact send is an older delivery; a fresh provider
delivery keeps its actual send time. Confirmed-delivery bookkeeping is retried
without sending again, retaining its original timestamp and deadline until the
receipt, task notes, supervision, and task association are durable. After a
restart, a provider's `Already` readback never fulfills another promise, whether
its intent was saved earlier or first created by that call. Without a known
delivery timestamp, intent time is only a conservative recording bound, not
evidence that a fresh update was sent. A definitive refusal clears the intent
for that attempt. A send that might have landed stays unresolved. Without a
saved receipt for that send, after 24 hours it becomes a
source-readback task and supervisor signal. This is not another outbox and never
blindly retries a potentially delivered message.

The existing supervisor watch checks these deadlines (normally every 30 seconds);
there is no user-created recurring patrol or extra scheduling setup. These
obligations are the opposite direction from #9601's named-person reply waits.

## Decision records

A recorded owner decision that could not reach any Agent is handed to the assigned supervisor immediately through the
existing supervision route. The handoff names the decision and the delivery failure. A busy conversation can still
receive it through its relay queue, and the decision is not sent to the original Agent again.

A standing authorization answer records an Agent decision naming the grant, original user words and source. It is
committed in the same transaction as the hook's resolved question or plan, before the answer is delivered. It is not
presented as a fresh user click. The grant itself is managed through the main conversation's `persona_settings` key
and the list/delete API in [Unified entry](unified-entry.md#standing-authorizations); established task decisions keep
their provenance even after that grant is revoked.

The owner's own decisions (`source` `card`, and the `manual` ones made by choosing a decision's option) are also what
a suggested rule is counted from: after the same go-ahead three times in 14 days, the next decision offers to make it a
standing authorization
([Unified entry](unified-entry.md#a-rule-after-the-same-answer-three-times-4929)).


The costliest long-task mistake is an Agent forgetting a decision already made: asking again or silently overturning it (#1618). Decisions scattered across Agent chats disappear when switching Agents or compacting, so collect them by to-do:

- **One decision** = question + choice + reason + time + provenance (asking Agent, answering card).
- **Automatic**: when user answers Claude Code's choice question in App (`question` card, `AskUserQuestion`) and the Agent is linked to an unfinished to-do, record each answered question (`source = "card"`; hub emits `interaction.resolved`, assistant records; nothing recorded if assistant disconnected). Do not record authorization, plan approvals, terminal dialogs or ignored cards; duplicate reports of a card record once.
- **Manual**: **Decisions › Record one** in to-do details.
- **From the Agent** (#5279): an Agent on an open to-do has two MCP tools of its own (`mcp/todo/`, `agentToolNames` in `assistant/agent_control.go`). `todo_decisions` gives the effective decisions with who made each (`by`: `user`, or `agent` for `agent` / `outcome`), to reread after compaction; `todo_decision_add {question, choice, reason?, supersedes_id?}` notes a call the Agent made (`source = "agent"`, its machine and session as provenance), at most 10 in 10 minutes per Agent; it may replace an Agent's decision, never the user's (it is told to ask them). The to-do is always the one the calling Agent works on (node passes its pane's session, as for `report_to_supervisor`; an Agent without the Persona MCP calls both through `personad tool` from its pane or Codex thread, resolved the same way, #12096); an Agent cannot read or write another to-do's decisions, and outside an open to-do both say there is none. A continuation's replacement reads the decisions the to-do kept; the Agent it replaced, released, has none left. Handoff context marks these as the Agent's, not the user's.
- **Supersession**: a new decision can **Replace** an earlier one (`supersedes_id`), keeping the old one struck through; only unsuperseded decisions are effective. PATCH can mark/undo later corrections. Only earlier decisions in the same to-do can be replaced, preventing cycles.
- **Hand to Agent**: when `POST /api/v1/sessions` `prompt` or `POST …/messages` `text` carries `todo_id` (all clients' handoff does), hub asks assistant (`assistant.todo_handoff`); assistant prepends effective decisions as `<persona-context kind="context" title="待办 · <title> · 已定的决策">` ("To-do · <title> · Established decisions", prompt `server/internal/prompts/todo/decisions.md`), no client change needed; send unchanged without decisions. For an Antigravity native workflow command (`/boost`, `/teamwork`, `/swarm`, `/goal`, `/plan`, `/grill-me`, `/learn`, `/schedule`, `/browser`), the decisions and project background follow the complete command body instead, keeping `/<cmd>` at byte 0. For a take-over, the handoff also reads the effective decisions of its actual `continues` ancestors (never every to-do on the brief), oldest first, with their original question, choice, reason, time and provenance. Each to-do's effective records appear once; conflicting records on different to-dos remain separate history rather than superseding one another or creating an authorization. Missing, cross-brief or cyclic links stop the ancestor walk. On read failure (database error), still send and only log.
- Recording/superseding updates to-do `updated_at` and broadcasts `{"type":"todos"}` so clients refetch decisions.
- iOS / Mac (`apple/Persona/Views/Todos/TodoDecisionsSection.swift`, model `TodoDecisionsModel`, wire `apple/Shared/TodoDecisions.swift`): the same Decisions section in to-do details, under the notes: **Add** records one, **Revise** records one that replaces it, the row's ⋯ marks it as replacing an earlier one or undoes that, **Full History** shows the replaced ones struck through. Read again whenever the to-do's `updated_at` changes; hidden on a hub without the route (route-level 404).
- **How many show** (#6447, web `DecisionsSection` with `shownDecisions` in `web/src/lib/todos.ts`; iOS `TodoDecisionsLogic.shown`): the first five, oldest first, with **Show all N** under them and **Show the first 5** to go back; the header's fold-all button (the Agents title row's) folds the list away and **Expand all** shows it whole. The header's count is the decisions in effect, whatever is shown, and folding asks nothing of the hub. Nothing is stored: each to-do opens at the first five, and recording or revising one shows the whole list so it is in view.

- Android (`android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/CoreTaskDetailSections.kt`, `coreTaskDecisionsSection` / `CoreTaskDecisionRow`; the Add/Revise sheet `CoreTaskDecisionSheet` in `android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/CoreTaskDetailWrites.kt`; hosted by `android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/CoreTaskDetailScreen.kt`; the Add/Revise sheet calls `CoreTasksController.recordDecision` and `CoreTasksController.editDecisionSupersedes` (`android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/CoreTasksController.kt`), which write through `CoreTasksApi.recordDecision` / `CoreTasksApi.editDecisionSupersedes` (`android/core/contracts/src/main/kotlin/persona/core/contracts/api/CoreTasksApi.kt`) and then refresh detail and list via `CoreTasksStore`; the legacy `TasksApi.todoDecisions` / `addTodoDecision` and `TodoDecisionsSource` that `TasksStore` implements belonged to the retired `TodosScreen` shell and are not the chain this screen uses; #1853): the same Decisions section in to-do details, under the notes: **Add** records one, **Revise** records one that replaces it (its question filled in, the earlier choice kept struck through), **Full history** shows the replaced ones struck through, and each row says when and where it came from. Typed words are asked about before the form is dropped. Read again whenever the to-do's `updated_at` changes; hidden on a hub without the route (route-level 404). So a question nobody answered can be answered on Android too ("Questions nobody answered"). The taskskernel detail also covers the iOS row's ⋯ replacement/undo: **Revise** marks a decision as replacing an earlier one and **Unlink revision** clears that link (`editDecisionSupersedes` with an empty target, the same supersession route described above).

## Concerns

Something the owner raises in the main conversation and wants an answer to is a **concern** (#3561, `docs/design/proposals/owner-at-a-glance.md` G5 and H2): a to-do with `kind = concern`, so it is a record with a status that nothing forgets (`server/internal/assistant/concerns.go`). It reuses the to-dos and their decisions, no store of its own.

- **Recorded** by the main conversation, `todo_create {title, notes?, kind: "concern"}` (only the main conversation may; `origin` is the main conversation, no agent needed, nothing to confirm), or by hand, `POST /api/v1/todos {"title", "kind": "concern"}`. It needs the hub's database (without it a concern could never be reported, so it is not recorded).
- **Closes only after its report**: the main conversation tells the owner the outcome in its reply and, in the same reply, calls `concern_report {id, report}` with the words it told them. That writes a decision of source `reported` (`question` the concern's title, `choice` the report) and closes the concern (`done_by = reported`, `done_reason` the report) in one transaction (`db.ReportConcern`): there is never a close without its report, nor a report on a concern left open. By hand: `POST /api/v1/todos/{id}/decisions {"choice", "source": "reported"}`.
- **Never closes on its own**: the hub's judge ("Automatic completion"), a review or cancellation, a failed start, `todo_complete` and `PATCH {"done": true}` (an app, an extension) all leave it open (the PATCH answers 409, the tool says to report instead). The store refuses each of them for `kind = concern`, and memory refuses a row that would close one without `done_by = reported`. Reopened (`PATCH {"done": false}`, `todo_reopen`), it needs another report; deleting it stays the owner's choice.
- **Extensions**: `todo.changed` carries `kind: "concern"` (created, reopened, closed by its report), and each report is a `todo.decision` with `source: "reported"`, so a work-log extension can keep the concern in its record and show its answer.
- `todo_list {kind: "concern"}` lists the open concerns; `todo_list` / `todo_get` mark them `concern`.
- Clients: `kind` is on the to-do's JSON (left out for others), `done_by` `reported` on a closed one; clients that do not know them show it as a to-do. The SOP rule (an open concern sits in Working while a task of it runs, else in Other open, labelled Concern and not folded) is on the hub (`todo_triage.go`: never shelvable, so a leader's stuck report and the counts see it right) and in the Web's `web/src/lib/todo-triage.ts` (used by the former To-dos page, `Todos.tsx`, removed in #27863). The shared fixtures cover it, an open concern keeps a row of its own, and every concern row has the existing neutral tag. iOS and Android follow in their own PRs (#3582), and are not claimed here. The secretary's prompt (P1, #3609) has the main conversation record a concern whenever the owner raises one, and report it only after telling the owner the outcome. When an open concern has no active Agent and either all of its real `part_of` children have completed (`assistant/todo_parent_closeout.go`, `sigParentCloseout`) or all of its directly bound delivery PRs have merged with no unfinished `part_of` children (`assistant/pr_merge_wake.go`, `sigPRMerged`), the hub emits a durable, idempotent wake to the main conversation (never the background supervisor) instructing it to independently verify the outcome and close the concern via `concern_report` in the same turn it answers the owner. A pending wake can cover both paths when its payload carries the same completed child set and merged direct PRs. The hub records the evidence from the confirmed delivery. A later merge or newly completed child remains eligible for a wake. The concern itself is never auto-closed.

## Questions nobody answered

(#1617, `assistant/ask_todo.go`.) When a card of the assistant's own `ask_user` **expires** unanswered (2 hours, `askUserWait`), the question becomes a to-do, so it waits where the owner looks and a late answer still reaches the conversation that asked. Only an expiry does this: a dismissed card, one withdrawn because the user wrote in the chat (`replied_in_chat`), an answered one and a conversation that stopped waiting behave as before. Agents' question cards keep their own paths.

- **How an expiry is told apart**: the manager's interaction queue ends the card (`await`, history status `expired`) and hands the question a dismiss; `askOnPhone` reads the history and marks that dismiss `reason: "expired"` (`proto.DismissedExpired`; a history that says nothing, or whose end was not written, counts when the card's time is up), which only the manager sets (the apps' answers have their `reason` dropped, `fleet_routes.go`). A hub that keeps the cards itself sends a bare dismiss; it counts as an expiry once the card's `expires_at` has passed.
- **The to-do**: id `todo_ask_<the card's id without ix_>`, so the same card never makes two (a second hand-over, a restarted assistant, two assistants on one store: the id is the primary key). If its record (below) can't be written, no to-do is made and the tool says the user did not answer, as before. Title: the first question. Notes, in the owner's language: when and in which conversation it was asked, each question's options with their descriptions as written (a "(Recommended)" in a label stays), and how to answer. No Agent and no `origin` (#1852, #1909): it is not a task of the asking conversation, which is kept in its record (below) instead, since an `origin` is what makes a to-do a task for the hub and every app. So it is never listed as a task in that conversation's task board or counted as dispatched work (where an origin row would read "Starting the agent" and offer a **Message** that can't go anywhere), and `task_plan` can't reuse it as a `todo_id`. It still has a home in the asking conversation's own Needs-you bar: the ask below carries `ask_conversation`, the record's session, and the Web tray keys `todo_ask_*` membership to it without setting `origin`, so the expired question no longer vanishes from the conversation it came from while staying out of task statistics and every other conversation. Handed to an Agent (**Hand to Agent**), it is like a to-do of the owner's own: the Agent works on it, but its turns post no receipt, no done judgment closes it, nothing reopens it or retires the Agent as a finished task's; only the owner's decision, closing or deleting ends the question. Question to-dos made before had the asking conversation as their `origin`; migration `0453_ask_todo_no_origin.sql` clears it, and the snapshot's task list skips question to-dos by id all the same. The live snapshot lists it on a line of its own ("asked with ask_user, nobody answered, waiting for the user's call": don't ask again, don't go ahead), not among the tasks; the next briefings list it under "Can wait" (`laterQueue`, the same queue Agents' non-urgent questions use) until it is closed or deleted, or for 7 days as that queue keeps anything. **Handled** on that row (the web app's `brief` item, the Lark briefing card) closes the to-do as `PATCH done: true` does ("Closed without a decision" below; #1854), so the snapshot stops holding the question back; a to-do that can't be read or closed makes the press fail (503, an error toast) and the row stays. It remains an origin-less question to-do, but now carries an open owner ask rather than reading as an Agent that has not started (#9731).
- **Needs you** (#9731, `server/internal/assistant/ask_todo_choices.go`): `GET /api/v1/todos[].ask` projects an unanswered question with `outcome: "decide"`, its original `asked_at` and `questions[]` (question, header, options with descriptions and recommendation, and multiple-selection flag). The same ask carries `ask_conversation` (the record's `SessionID`, #1617 follow-up): Web homes the row in that conversation's bottom Needs-you bar, its conversation tasks panel and the optional right-hand workspace Agent roster via the same shared membership predicate and the `todo_ask_*` id convention; an older hub omits the field and the row stays in Main's watch-all tray and the global To-dos list. It is a read-only home hint, never an `origin`. A single-choice question with an explicit, matching recommendation also supplies the existing legacy `options`/`recommend` row, recommended option first; the original `questions[]` order never changes. Without that evidence, legacy clients keep their manual-answer path instead of labeling an arbitrary first option as recommended. No Agent, task origin, supervisor or new decision queue is created. Closed, dropped, answered, and actively claimed records have no ask. New records retain structured questions in `assistant.ask_todos`; old records recover them only from their matching expired interaction history. If history is unavailable, the question stays answerable in free text without invented choices. A question asked with a deadline also carries it (#18758): `deadline` and `default` as a task decision's ask says them, "taken" while its recommended options are still taken by default at the deadline (reversible, not handled yet), "never" once nothing will be (one that cannot be undone, or one whose default failed and is not retried), which keeps the deadline after it passed because the question keeps waiting. A task decision whose default is "never" likewise keeps its deadline on the list after its reminder went out. Both rank by that deadline in the To-dos view's Needs you and Can wait sections, as decisions with a deadline already do.
- **Answering inline**: the Web Needs you row reuses the question card, including one-tap single choices, multiple selections, paginated questions and Other text. It posts `POST /api/v1/todos/{id}/accept {asked_at, answers: {question: answer}}`; the existing single-choice `{option}` form works too. The complete original question set is required for this path; stale rounds return 409, malformed/incomplete answers 400 and a read-only device 403. An explicitly empty `answers` object is incomplete, never consent to the recommendation; omitted or null `answers` preserves the legacy single-choice path. A 409 refreshes the Web row and shows already-handled feedback, not Answer recorded, so a still-open question remains retryable. Inline acceptance commits the complete manual-decision set, the answered record, to-do completion and one durable late-answer relay in a single database transaction, never as Agent work. Delivery can start only after that commit; Answer recorded means the whole answer is durably accepted, even while the asking conversation is busy. Any failed decision insert, record/queue setting write or completion update rolls back the whole submission, sends nothing and leaves the complete form retryable. Decision events publish only after commit. The persisted relay retains the same once-id inputs across restart/retry, so recovery uses the existing relay delivery deduplication rather than creating another answer. A lost commit reply reloads the durable record before releasing its claim, never overwriting an answer that actually committed. Later defers only this browser's copy of the question round; closing or deleting remains the explicit drop path in its details.
- **A late answer that grants execution**: when the question asked about a read-only task (`todo_id`, or the asking Agent's own) and the owner presses its option with `grants_execute`, the task gets the decision its live card would have recorded, and it counts for what that card's would: `task_scope` takes its `decision_id` when the task's own Agent asked. Only the owner's own press grants, by naming the option with its exact label, and only while the task is open, has not been reopened since, and still has the Agent, the read-only dispatch and the scope it had when the card was raised (`askround.LateGrant`). Every other answer is recorded on the question's own to-do only.
- **Deadline state is not completion**: `DueAt` records deadline processing, not an answer. An irreversible question is only reminded and stays in Needs you until the owner decides. `ByDefault` explicitly reserves a reversible question for its recommendation, including delivery recovered after a restart; it offers no second owner answer even if its sending claim expires. A failed default clears that reservation and returns the question to the owner despite its nonzero `DueAt`.
- **Close during an inline answer**: once the answer is claimed, it owns the terminal message to the asking conversation. A concurrent close or delete must not abandon that answer or send an additional dropped notice; delivery preserves the already-closed or deleted to-do. Deletion also removes its decision ledger, but does not revoke an answer already claimed. If close or delete claims the drop first, the drop is the only terminal message and a concurrent inline answer returns 409.
- **The record**: what the message needs (the card, the asking machine and conversation, the original questions and structured choices, when) and whether it was told are kept in the assistant's settings (`assistant.ask_todos`), not on the to-do (no new column); records older than 30 days go (such a to-do is an ordinary one from then on). The record list is one setting, written whole: two assistants on one store dedupe the to-do by its id, but the last to write the list wins.
- **The answer goes back**: the first decision the owner records on the open to-do by hand (`POST /api/v1/todos/{id}/decisions`, the apps' decision form; `source = "manual"`) is claimed (written before it is sent, so it goes once; a claim not followed by the send within 5 minutes, say the assistant restarted in between, no longer holds, so the next decision goes) and sent to the asking conversation as one new message (`prompts/assistant/ask_answer.md`: "you asked … at MM-DD HH:MM; the user decided …"), through the queue `conversation_send` uses (now, or after its turn; kept across a restart; in the background, so the request that wrote the decision does not wait on the node); a conversation that is gone gives way to the main conversation of now. The to-do then closes. With several questions asked, the first decision goes and closes it; the message lists every question and says to ask again what the decision did not cover. A reply in the Lark topic the to-do is bound to is its decision too ("Replies in the thread"): the same message goes to the asking conversation (from the record, as the to-do has no `origin`) as the bot's own send (so the answer comes back into the topic), never to an Agent, and the to-do closes; if no send goes through, the claim is given back. A second decision (the to-do is closed by then) sends nothing.
- **Closed without a decision**: closing it (`PATCH done: true`, or **Handled** on its "Can wait" row) or deleting it tells the asking conversation once that the question was dropped (the same prompt, its "dropped" form). Reopening and closing it again says nothing more; a decision recorded after a reopen still goes back once.
- **Closed by the asking conversation** (#18759): in the asking conversation's own live snapshot (`snapshotAsked` lists the questions; `livesnapshot.MarkAskedBy` marks those whose record names this conversation's machine and session) the line marks the question as asked there and, when the owner wrote in that conversation after it was asked (its persisted `last_user_msg_at`, so the mark holds across a restart), says so. Only that conversation is told to judge it: answered directly in the chat, or overtaken by later work, it closes the to-do with `todo_complete` and says why in its reply; unsure, it leaves it for the owner. Other conversations see the question without the mark and leave it unless the owner asks them to close it. No keyword matching decides this. Closed by its own asking conversation, the to-do tells that conversation nothing: the close first claims the question as an answer would ("The answer goes back"), so it waits for a deadline default or an owner's answer already in flight (the tool then changes nothing and says so) and its own close tells no drop; a saved close records `asker_closed_at` and ends the claim, after which no drop is told and no deadline default goes (a decision the owner records after reopening it still does). A close that fails, or finds the to-do already closed by someone else, gives the claim back and tells the asker it was dropped when it was closed or deleted; an owner's decision recorded on the still unanswered question while the close held the claim still goes to the asker (the tool says so) and no `asker_closed_at` is kept; decisions that can't be read keep no `asker_closed_at` either. Who closed it is told by the edit itself: only an edit that turned the to-do from open to done counts as the asker's close. A question its asker closed and the owner reopened is the owner's again: it is not marked the asker's to judge, and the asker's `todo_complete` closes it as any to-do. A question already answered or dropped and reopened by the owner closes as any to-do. A claim that ran out no longer hides the question from the snapshot. The phone's confirmation for an irreversible question reads "Close the question … without an answer in the to-do". A restart between the saved close and `asker_closed_at` leaves the claim to run out after 5 minutes without the mark. Closed by any other conversation or by hand, the asker is told it was dropped as above. The mark matches the conversation by machine and session. A question asked as irreversible (a deadline marked not reversible, or asked because it is irreversible, spends money or is seen by others) is confirmed on the phone before any conversation's `todo_complete` closes it, and, declined, nothing changes; a question record that can't be read makes `todo_complete` change nothing rather than skip that check. Either way the to-do can be reopened, answered or deleted by hand as any other. The "possibly stale" fold and the 3-day hint of the issue's D2/D3 are not built.
- **The Lark card** of the expired question closes saying "Moved to to-dos" instead of "Ended".
- **Restart**: an `ask_user` waiting while the manager restarts is still cancelled (it lives in memory, #26): it makes no to-do.
- **Asked without waiting** (`wait: false`, #4928; `docs/assistant/assistant.md`, "Asking without holding the turn"): its card's expiry makes the same to-do with the same record, deadline handling and briefing row. Since no tool call is waiting to hear it, the asking conversation is told in a message that the question is now this to-do (or that its recommended options were taken by default); the owner's later decision, or closing the to-do, then reaches the conversation as above. Such a card survives a manager restart, and one whose time ran out while no manager ran becomes the to-do when the next one starts. One exception: when the owner wrote in the asking conversation while the card was up, its expiry makes no to-do and takes no default, since what they wrote may have been the answer; the conversation is told and asks again if it still needs one.

## Waiting for the owner

**Personal verification** (#10047): `task_review` with `verdict: "accepted"` and `user_check: true` records the
supervisor's review but leaves `done_at` unset, with `supervision.state: "user_check"` (**Awaiting your
verification**). The task remains open; #15680 (#15638) counts it in the calm **To verify** layer
(`counts.user_check`) instead of red Needs you, even if its delivery is already live or its reply has been read. On
Web it has its own **To verify** capsule in the Assistant bar and a calm `user_check` mark in a direction's counts,
in the main conversation's own group and in the supervising conversation's tray. The row offers one-click Pass when
its ask is absent and the round-bound Pass once the hub supplies it; an older hub that still sends the Needs you view
with reason `verify` is honored as Needs you during rolling upgrade. Lark also shows the card when task reports and
notification settings allow it.
Completed-task retirement does not select this Agent, and personal verification also protects it from the
ordinary stalled-task idle limit. This does not change the closure policy for tasks that really have completed.

**Accept all** (#21863): with two or more plain verifications in the main conversation's To verify tray, an
**Accept all N** button sits beside **All** (Web; iOS in its Needs you tray). One confirmation names the count; then
`POST /api/v1/todos/accept-verifications` accepts each task that is still a plain verification in the round the tray
showed, exactly as its own Pass would. The hub, not the app, holds the boundary: decisions (`needs_user`,
`outcome: "decide"`), questions, "cannot be done" conclusions, deliveries that wait on the owner's approval, tasks an
Agent still works on (their single Pass closes them and says what still runs) and dismissed rounds are skipped and stay in the
tray, and any conversation other than the main one is refused. A repeated press takes nothing twice.

On the web, opening a personal verification shows the task goal, supervisor summary, checked criteria and available
deliverable link. **View raw Agent session** opens the linked worker, including a released worker whose transcript
is still available. **Follow up in chat** opens the originating conversation with a removable quote containing the
task title, ID and summary. The owner's draft stays in the composer and the verification round stays open.

The owner's **Pass** (app, card or approval reply) marks the task verified, closes it by review, and permits normal
completed-task retirement. Change feedback records a new work round before relaying the words to the same Agent;
the old Pass can no longer complete that round. Failed delivery is shown as failed, not as successful rework.
The same applies to the owner's next message from the task card or directly in its Agent chat. A recorded Pass
interrupted by a hub restart is completed by the acceptance recovery sweep, not left waiting for a second Pass.
An accepted review without `user_check` normally completes the task immediately. For an open, owner-requested
read-only task, the hub finds the exact visible final reply to a dedicated result wake in the originating
conversation. The wake names the task's current work by its Agent turn receipt. During a supervision turn in the
originating conversation, the supervisor can put the result in `reason`
or `note`. The hub promotes the turn and stores the result as an informational conversation notice in the same
transaction as the review and closure. This also works for older wakes and for supervision rounds covering
several tasks.
The notice has no acknowledgement button. Matter-level reporting is tracked in #14415.

Group Inbox tasks still require owner review. Use `user_check: true` for personal verification and `needs_user` for
a decision. An open personal check or unanswered decision stays in Needs you even after a visible reply. A recorded
owner option in the current decision round lets the supervisor accept. Internal read-only inspections without a
group Inbox source can close on supervisor review.

(#2056, `assistant/todo_ask.go`.) A to-do whose result waits for the owner carries that ask on itself, so the apps can show it in the to-do list and take it with one tap, not only the briefing and the Lark card.

- **`ask` on `GET /api/v1/todos`**: `{"outcome"?, "verdict", "summary"?, "recommend"?, "link"?, "links"?, "asked_at", "risk"?}` (a decision carries more, "Decisions the owner can answer" below), the same rows and words as a `brief` item's `accept[]` but for `risk`, which only the list carries (`docs/protocol/protocol.md`, "Tasks and the chat feed"), read from the same acceptance book: a deployed to-do's "Please verify" (no `outcome`), or a supervised task's conclusion (#1226: `outcome` `done`, `cannot` or `decide`). `verdict` is the verdict line as its Lark card says it, in the request's language (the reason is as the review wrote it); `summary` is the optional supervisor summary for verification. Briefing acceptance rows use `detail` for that summary and `evidence_link` for its direct deliverable. The verification card omits a duplicate verdict and the worker session link. `recommend` only on a decision (`decide`) that recommends an option; `link` (additive, #14659) the valid `http(s)://` evidence/PR/MR URL when present and not merely the to-do's own `/todos/<id>` page; `links` (additive, #22595) the sanitized `[{label, url}]` deliverables, absent/empty on an older manager and falling back to `link` on clients that have no list; `asked_at` the round, which `POST /api/v1/todos/{id}/accept` takes; `risk` how risky answering it is, `open` when it cannot be undone or other people will see it, else `safe` (#10465, `docs/assistant/todo-status-sop.md` "The hub's view"), absent from an older manager, which clients read as `open`; `delivery: "blocked"` (#25490) on a decision whose recorded answer the Agent's computer refused before anything was typed (a dialog in its terminal), with `chosen` the answer recorded and `default` `never` with no `deadline`, since no default is taken once an answer is recorded: the round stays listed, in Needs you and in the view's `asks`, until it is answered again, which sends the recorded answer (any other answer is refused 409 `answer_recorded`, naming the recorded one; Don't handle hands the recorded answer to the supervisor to pass on and closes the round, #25534), while no reminder, board, briefing nudge, batch decision or deadline default takes it up again (`server/internal/assistant/board_rows.go`, `acceptanceRoundsOf`). A to-do with nothing waiting has no `ask`: never asked, verified, taken, acknowledged, asked before its latest reopen, a decision the review moved on from (rework, cancelled) or whose task closed, or — under the `autonomous` orchestration policy (`assistant.orchestration_policy == autonomous`) — a "Please verify" or told conclusion its owner left unanswered for 7 days after its task closed (`server/internal/assistant/acceptexpiry`; it then also leaves the briefing, the board and the snapshot, while default `guided` mode keeps existing behavior unchanged). A client that does not know the field ignores it.
- **Taking it**: `POST /api/v1/todos/{id}/accept {"asked_at"}`, as the briefing's Accept button (or, while the hub lists `todo_asks`, the asks route of "Decisions the owner can answer" below): a decision's recommendation goes to the task's Agent and is recorded in its decisions (the same path as the Lark card's "Take the recommendation"), a conclusion that only tells is acknowledged, a deployed to-do is verified. An `asked_at` from an earlier round is 409 "already handled" and takes nothing. If no Agent can receive the recommendation (none live, its computer offline, or a send that failed before anything was typed: an authentication failure on the node, a transient RPC failure, #17431), the hub still records it, answers the round, tells the supervisor to pass it on with the reason, and returns 200 `delivered:"none"` with `reason`. The web app tries an accept again twice, briefly, only through a gap that is no answer (the connection failed, or an empty or non-JSON 502/503); the round makes a repeat safe. A failure it shows says the hub's own reason, keeps the choice and offers **Send again**. Another delivery failure returns 502 `accept_not_taken` and takes nothing, unless the recommendation may have reached the Agent: 502 `send_in_doubt` then ("One route for every answer" below).
- **Direct completion of a decision** (#3038): the owner may end an open `needs_user` task without taking its recommendation. Use the existing `PATCH /api/v1/todos/{id}` with `{"done":true}` → `{"todo": Todo}` (200, `todo.done_at` set, `done_by` / `done_reason` cleared); carry its `manager` in `X-Persona-Manager` as for any to-do write. This is a completion-state edit, not a round-specific acceptance: no `asked_at` is required and no new endpoint is added. The decision disappears from `GET /api/v1/todos[].ask`, the briefing's pending `accept[]` and the board; historical feed cards remain history. A later Accept on that decision returns 409 and sends nothing. Completion itself never sends a recommendation or message to an Agent and never resumes a closed Agent. It keeps existing outcome recording and idle cleanup ("Stop Agents of completed tasks"): eligible task Agents stop, keeping their terminals, after both completion and inactivity reach 3 minutes; working or blocked Agents are not forcibly stopped. Later Agent activity does not reopen a user-completed task. Explicit `PATCH {"done":false}` reopens it but does not revive its earlier ask. Automatic rework and recommendation sends recheck completion/reopening after slow session/device lookups, before dispatch; ordinary user messages to an Agent retain their existing behavior.
- **Don't handle and Later (web, #4808)**: the Needs you row offers both actions beside the decision choices. Later hides only this browser session's copy of the current review. Don't handle persists a dismissal of the current review through `POST /api/v1/todos/{id}/decision-dismiss {review_at}`; it never completes the task, chooses an option or sends a message. The returned `dismissal_id` is the Undo receipt: `POST /api/v1/todos/{id}/decision-undo-dismiss {review_at, dismissal_id}` restores only that dismissal. `GET /api/v1/todos[].decision_review` carries `review_at` and an optional `dismissal_id`; a newer review naturally appears again. A dismissed decision is never taken by its deadline and is not reminded. It reads the same everywhere: the To-dos page does not file it under Needs you (it is not `owner_decides`, `todo_triage.go` / `todo-triage.ts`), its badge says Not handling, and the assistant's snapshot calls it "you chose not to handle this decision" instead of waiting on you. An answer given later (OK or an option on a card, an answer in the chat or on Lark, `task_decided`) is the owner handling it after all: it undoes the dismissal only once a valid answer is taken. Invalid or stale answers, failed acceptance saves and retryable delivery failures keep the dismissal. A choice that is recorded and handed to the supervisor because no Agent can receive it still counts as taken. Both writes require a full device role and the exact current review; stale rounds/receipts return 409. Old `needs_user` reviews without an `ask` initially remain visible with their original `reason` or `note` and these actions, not invented options or a fabricated acceptance timestamp; after the one `undecidable` hand-back they leave the owner queue until a fresh review. iOS and Android are unchanged in this web-only client fix.
- **The push**: a review's `needs_user` with a `recommend` (`task_review`) is pushed to the owner's devices once (not when it can wait: "Decisions that can wait" below), besides its Lark card and whether or not the bot is on: a `decide` notification (`notify.request` kind `decide`, `docs/protocol/protocol.md` "Bus") to the devices that take "needs you" pushes (quiet hours make it silent, like a card's), opening the conversation the task came from. Its APNs payload:

  ```jsonc
  {"aps": {"alert": {"title": "Conclusion: <task>", "subtitle": "Persona", "body": "🤔 Needs your decision: <reason>\nRecommended: <option>"},
           "sound": "default", "thread-id": "<origin conversation>", "category": "TODO_DECIDE", "interruption-level": "active"},
   "machine_id": "<the assistant's machine>", "session_id": "<origin conversation>", "todo_id": "<to-do id>",
   "todo": {"id": "<to-do id>", "asked_at": "<RFC 3339, the round>", "recommend": "<option>", "manager": "<manager id>",
            "ask": "todo:decision@<asked_at>", "lockscreen": "answer", "options": ["<option>", "<option>"]}}
  ```

  `todo` is `TodoDecidePush` in `schema/wire/todo-view.schema.json`; the cases are in `spec/fixtures/todo-push`. From a manager that says how the push may answer it (#10465), `todo` also has `ask`, the decision's ask in the to-do's view, which an answer from the notification names, and `lockscreen`, the view's rule for that ask (`open_only` exactly when answering it is `open`: it cannot be undone, other people will see it, or its recommendation requires the owner’s terminal, `docs/assistant/todo-status-sop.md` "The hub's view"). `open_only` (or a value the hub does not know, written `open_only`) sends category `TODO_DECIDE_OPEN`, which no app gives actions, so the notification has none and a tap opens the app, on older apps too, which lose Take Recommendation on such decisions; `answer` keeps `TODO_DECIDE` and adds `options` (the labels whole, no empty one or repeat, the recommended first, at most 4) with `aps.mutable-content: 1`, so a newer app's notification service extension can offer them as actions. A push too big for APNs or the relay's sealed limit has its alert shortened first, down to 500 characters; if it still does not fit, the hub drops `options` and `mutable-content` and fits the full alert again, never the category, `lockscreen` or `ask`, so Take Recommendation is then its one action. A push from an older manager has none of the three and is sent as before, byte for byte; the rule also needs a hub from #10465 on, since an older hub sends every decision as `TODO_DECIDE`.

  `todo.manager` is the manager whose to-do it is (`assistant` for the assistant the hub starts), as the merged list stamps each item's `manager`; OK names it in `X-Persona-Manager`, so it reaches that manager whichever one is the default. All rounds of one to-do share an `apns-collapse-id`, so a later round's push takes the earlier one's place. Through the push relay `category` and `todo` are sealed with the rest (`docs/operations/push-relay.md` "Encryption"). On the WebSocket (`ws_notify`) it is a `notify` of kind `assistant` with the same `todo`, so a client that does not know decisions shows a plain notification. The app's OK action on `TODO_DECIDE` calls the accept route with `todo.asked_at`. No push for a decision without a recommendation (nothing for OK to take), for a task from a health conversation (the lock screen says nothing of those) or a muted conversation; a deployed to-do's "Please verify" and conclusions that only tell are not pushed either.
- **The supervisor** is told what went out. With a Lark card, as before (don't ask again), plus that a push with OK went too. With the bot off it still asks the owner as before (the hub taking a push says neither that a device got it nor that its app shows OK), and is told that OK on the push may take the recommendation first.
- **Clients**: the web shows the ask on the to-do's row, its page, the main chat's task card and the task panel, with the one button that takes it (`docs/web/web.md`, "Waiting for you"); a stopped to-do with an open ask sorts with Awaiting review. iOS shows the ask in the Needs You tray and on the task board ("iOS" below) and offers Take Recommendation on a `TODO_DECIDE` push, none on `TODO_DECIDE_OPEN`; the push's `options` are not actions yet, and the watch has none of it; Android shows the ask in the Needs you tray and on the task's page (`docs/android/android.md`, "Closeout, decisions and tasks nobody works on").
- Recall and watch (#13916, #14388): decision pushes and needs-user pushes carry top-level `card_id` (`todo-ask:<to-do id>`) and `todo_id` (without `interaction_id`, so older iOS apps ignore them and `NotificationWithdrawal.stale` never removes unanswered to-do decisions). When the ask ends (answered, withdrawn, superseded, or the to-do closed), `EventFleetResolved` names `todo-ask:<to-do id>`: the hub sends a silent withdrawal push to `withdraw`-capable devices and broadcasts `interaction_resolved`, and iOS removes the matching delivered notifications. Not done here: the watch's answer-only credential can neither read `/api/v1/todos` nor call the accept route.

## Decisions the owner can answer

When recovery needs the owner’s terminal Resume, give that instruction in the decision reason. Offer choices the supervisor can carry out. When the hub refuses a supervisor’s resume, that supervisor’s next interactive decision on the task can link the affected Agent’s terminal. Automated inbox forwarding, PR updates and scheduled checks do not supply or claim that link. The web card opens it for the owner to resume the session. Mentioning a terminal in the reason does not create a link.

(#3804, `assistant/decision.go`.) A supervised task reviewed `needs_user` used to reach the owner as a title and "waiting for your decision", often for a task they had not started themselves. Now only a decision reaches them, it stands on its own, and it never rots.

The Web Decision Queue groups open, answerable decisions with options. `POST /api/v1/todos/decisions/batch` accepts
`expected_asked_at` from the displayed ask and `expected_ask_id` from its to-do view. Each is optional. An expectation
from an earlier question yields a 409 for that item and the other items are processed. Older clients that omit both
continue to answer the question waiting at submission.

- **Ask in main chat** ([#14880](https://github.com/nwverse/persona/issues/14880), Web) lets the owner ask about a pending task review decision from Needs you, the linked Agent page, or a direction's tray. It opens the owning assistant's main chat and attaches a removable quote to the existing composer. Direction cards also go to main, where the owner can discuss decisions escalated from different directions. The quote carries the task title and to-do ID, the question, each option and its consequences, the recommendation, and context asking Persona to leave the decision open. The owner can keep typing in the same draft. Sending uses the chat outbox and leaves the round and its deadline in place. The inline custom-instruction input directly below the option buttons still submits a free-text answer to the task.

- **A decision or nothing**: `task_review` with `needs_user` is refused unless it carries `why_owner` (`irreversible`, `visible_to_others`, `priority`, `acceptance` or `only_owner_knows`: why only the owner can decide), `reason` (one sentence: what is to be decided), `recommend`, `options` (2 to 4 of `{label, leads_to}`, the recommended one first; the hub moves it first if the review did not) and `cost_of_waiting` (one sentence). The refusal names everything missing and says what to do when nothing needs the owner: decide it and send the Agent on, send the work back, or close the task. A task that only waits for something is not a decision. A third `rework` is refused the same way unless it carries these fields, in which case it becomes the decision. The ledger's review keeps the fields (`supervision.reviews[]`), with the decision's `deadline` and `reversible` as the review gave them (absent when it gave none, and on reviews from before they were kept), so they can still be read once the decision is made.
- **Self-contained**: the hub, not the model, adds where the task came from and where it stands, read when the decision is asked. `from`: the origin conversation (`main` for the main chat; for a direction leader, its direction's name (the owner's, else its project's) in `title`; else its `title` when it has a name of its own), the to-do's creation time, and the owner's message that led to the work: the one the task's brief froze at dispatch (`request`, with its time; `docs/assistant/unified-entry.md` "Briefs"), else, for a task whose brief does not know, the first message the owner typed to the task (the first `routed` chat-activity entry with neither `from` nor `relay`, from before the task's first review). A to-do with no such message is `by_assistant` (with `started_by` when its brief says who: `assistant`, `leader`, `routine`, `hub`) and names that actual origin: the assistant, a leader conversation, a routine, or Persona itself; an unknown non-owner origin keeps the assistant fallback rather than guessing an owner message. `stands`: the latest Agent's closeout when it wrote one (what it did, else what is missing, what it waits for, what it verified), else its work line. Both are on the to-do's `ask`, in the decision push and on the Lark card, next to each option with what it leads to and the cost of waiting.
- **A default and a date**: a decision whose `why_owner` is not `irreversible` or `visible_to_others` gets a 24-hour deadline with `reversible: true` unless the review sets its own, and "Decision deadlines" below then takes the recommendation. `irreversible` and `visible_to_others` are never taken by default (a review that says `reversible: true` for one is refused). Nor is a recommended option with `grants_execute` (`permconfirm.GrantsByPress`): only the owner's own press grants execution, so no 24-hour deadline is added, `reversible: true` with a deadline is refused, and a deadline given with `reversible: false` only reminds. A current decision with an explicit non-reversible deadline is only reminded; once its facts are stale it goes back to its supervisor ("Old decisions are checked first" below).
- **Old decisions are checked first**: a decision that has waited 24 hours goes back to its supervisor once as supervision signal `recheck`, with the decision as it was asked: confirm the facts still hold and re-issue it, or close it. One that waits for a briefing goes back only after the owner was told of it ("Never lost" under "Decisions that can wait" below). The hand-back is kept on both the ask and the review (`recheck_at`), so a restart does not repeat it and a recheck persisted by an older release gets the same projection. While that review is current, the old round leaves `GET /api/v1/todos[].ask`, Needs you, the owner board and the decision digest; its bare `needs_user` fallback is hidden too. Its option, fixed-response, free-text answer, automatic default, card retry and push paths all refuse the old round instead of acting on stale facts. A fresh `task_review needs_user` starts a clean round and restores those paths.
- **A decision its supervisor lets lie comes back**: when the supervisor neither raised it again nor ended it within 24 hours of the hand-back (`directionwake.RaiseAgainAfter`), both marks are cleared and the same round is the owner's again (`raised_at` on the ask): in Needs you, answerable, and pushed once. After that it is pushed at most once every 3 days (`directionwake.RemindEvery`) until it is answered, the task is closed, or its supervisor raises a fresh round. Its facts were not confirmed, so nothing is taken by default any more: a reversible one loses its deadline, and no deadline reminder goes out. It is not handed back a second time. Several that came back at once are all in Needs you at once and are pushed at least 8 hours apart (`directionwake.RemindGap`), the least recently pushed first. One of a muted conversation is back in Needs you and is not pushed; it is pushed once the conversation is no longer muted. One the owner hid (Don't handle) stays hidden and is not pushed, and neither is a task the owner put off (Someday), which comes back once it is due. A briefing that brings the decision to the owner, on its card or in its list, counts as a push. A push the hub does not take is tried again a minute later. The supervisor's `recheck` still stands, and a fresh review, the same question included, replaces the round at any time. When an Agent of the task went on after the hand-back, it may have settled the question: the decision does not come back while the Agent works, or may work (its computer is on, but has not said what runs there, or leaves the session out of its list and does not confirm that it is gone), nor within 24 hours of the end of its last turn. After 3 days with the supervisor it comes back in any case, so that an Agent that never rests does not hide it. The supervisor is not told of that turn: a decision that went back is left out of `needs_user_external_info`.
- **A push that did not go out when the decision was raised**, because the hub refused it or immersive mode held it back, is kept on the ask (`unpushed`) and sent by the same sweep, unless a briefing brings the decision to the owner first. The decision does not go back to its supervisor before that. While the hub keeps refusing a push it is tried every minute, and the failure is logged once an hour per decision and reason (`directionwake.Said`).
- **The backlog**: an open task in `needs_user` with nothing the owner can answer (no ask, or one that recommends nothing) goes back to its supervisor once as signal `undecidable`: restate it as a decision, or close it. Kept on the review (`restate_at`). It waits ten minutes after the review or after an answer, so an ask being written or an answer on its way to the Agent is not mistaken for one. After that hand-back the old no-question row and any no-recommendation fallback ask leave the same owner queues and cannot be answered until a fresh review. A `restate_at` belonging to an actual fixed response does not hide the round: `explain_first` intentionally keeps it answerable while the supervisor prepares the background.
- **A card-less review** (#12648, `assistant/supervise_cardless.go`): a task judged finished waits in `pending_review` for its supervisor, and that review is Persona's to do, never the owner's Needs you. When the supervisor wants the owner to review or decide but says so only in chat — no `needs_user` conclusion, no `accepted` + `user_check`, no `ask_user` card and no pending worker interaction — the owner has nothing to answer. After ten minutes with every active worker stopped and no open ask, the watch raises the `cardless_wait` supervision signal once for the review round. The hub cannot tell an owner wait from a review the supervisor is merely late on, so the message states only what is known (a finished review has waited with no owner card) and names the full review vocabulary — `accepted`/`rework`/`cancelled`, or `needs_user` / `accepted`+`user_check` when the owner truly must act; it never reconstructs a question from chat text. A coding task leader gets the same hand-back through its own `worker_supervise.md` branch. Two guards keep the queued claim honest: the watch will not fire while a worker's machine is unreachable (`cardlessAgentsReachable` reads the watch's per-machine list errors; `taskAgentsIn` drops an unreadable machine's sessions), retrying on a later pass instead of stamping the round on an unknown state; and before a queued/batched digest renders, the hold re-runs the open-ask and stopped-worker checks against current data and drops an entry whose card or active worker appeared after the stamp. A new hand-back first keeps its pending signal in the durable supervision outbox, then records the round marker (`cardless_told_at` on `todo_supervision`). If either write fails, a later watch or an outbox restored after restart can finish the same claim; delivery rechecks the current review round, owner cards and workers before completing a missing marker. A failed revalidation write remains pending even when sibling signals in its digest are delivered or deduplicated. The marker prevents a successfully delivered round from being repeated after the short deduplication window or a restart, and a new review round clears it. An older marker with no recoverable outbox entry keeps its existing meaning and is not replayed: such a record cannot safely distinguish an earlier delivery from an earlier lost signal (#13482). The `needs_user` equivalent stays `undecidable` above; parked tasks keep their own admission and reconciliation rules.
- **"I can't answer this"**: besides its options every decision takes three fixed answers through the accept route (`{"response"}`), and none is ever a default: `decide_yourself` ("You decide"), `not_what_i_asked` ("This isn't what I asked for") and `explain_first` ("Tell me the background first"). Nothing is taken; the task's supervisor gets signal `owner_cannot_answer` once, with the answer and the decision, because the answer says the supervisor was not aligned with the owner.
  - `decide_yourself`: the task stops waiting for the owner and the supervisor decides, telling the Agent and stating its assumption. Asking the same question again is refused. When `why_owner` was `irreversible` or `visible_to_others` the step is not the supervisor's to take: the task stays `needs_user` and the only review accepted is the same decision restated as a plain approval with exactly two options.
  - `not_what_i_asked`: the task stops waiting for the owner and its Agent gets no automatic follow-up (continue, wake, CI follow-up; `workGuard`) until the supervisor reviews the task again (re-scoped with `rework`, `cancelled`, or the link to the owner's request explained in a new decision) or sends its Agent on.
  - `explain_first`: the decision stays as it is, no longer taken by default, and the supervisor re-issues it with a short background.
  - Counted: each is a work event `owner_cannot_answer` and `GET /api/v1/agents/work/stats` sums them per supervisor conversation (`docs/assistant/agent-work.md`, "Evaluation").
- **Choosing an option**: `POST /api/v1/todos/{id}/accept {"asked_at", "option"}` with the recommended label is the plain OK; another option goes to the task's Agent as the owner's choice with what it leads to, is recorded in the to-do's decisions and ends the decision. A handoff (`continues`, a provider/launcher takeover or a new Agent after the predecessor stopped) does not replace the round: the answer is recorded and routed to the replacement, waiting for an already-running handoff start when that Agent is not ready yet. The durable exact-ask fence accepts that answer while execution is queued/running only when the acceptance book and the latest `needs_user` review still name the same unanswered decision; a replaced, answered, withdrawn, superseded, rechecked or older round stays `ask_stale`. A genuinely stale accept answers 409 `ask_stale` with `delivered:"none"` and the current row, and web applies that row immediately and refetches, retiring or replacing the old card. Returning to a hidden tab also reconciles the list. A decision a linked schedule's progress check raised is the exception: either option goes to the task's supervising conversation, not its Agent (`docs/assistant/assistant.md`, "Scheduled tasks", #11587). With no Agent to receive either kind, the choice is still recorded, the decision ends, and the supervisor gets one `decision_not_delivered` signal for that round; the response is 200 `delivered:"none"`. The Lark card has a button per option and one per fixed answer. The manager's `decide` notification also names the options (the labels, the recommended first) and `responses`; the push carries the options only where the owner may answer from the lock screen (`lockscreen: answer`, "Waiting for the owner" above, #10465), and never the fixed answers, so an app can offer the options from the notification; its body lists the background, the options and the cost of waiting.
- **An answer nobody saw arrive** (`agentdelivery/decision_unconfirmed.go`): a busy Agent only answers that the message
  is queued, and an interrupted send says nothing. The hub asks the Agent's computer about it every minute. While the
  Agent is busy and has the answer queued, the card says so ("the Agent is busy and will take it when it finishes");
  once that cannot be said any more it says that delivery is not confirmed. The task's supervisor gets the answer when
  - it left the queue without entering the conversation (taken out, or listed as withdrawn), it is still queued at an
    Agent that has stopped and does not take it by itself (its runtime started again), or its runtime holds it for
    review. What a look shows must last two minutes, since a message is for a moment in neither place while the Agent
    takes it;
  - the Agent is not busy and 30 minutes passed since the answer was sent;
  - two hours passed: the computer looks for a message no longer than that (`echoWithin`).

  It is handed over once and never sent again by the hub; the supervisor is told to look in the conversation and the
  queue before passing it on. The hub goes on looking for a day: when the answer turns up after all, the card says it was
  sent, and the handover is taken back (or followed by a word saying so, when the supervisor was already told). The end of
  a round does not end this: when a newer round takes the card's place, or the round is dropped, the answer is kept
  (`unsettled_answers`) and followed the same way. One that was never sent, or that the Agent's computer had refused, is
  handed over at once. The hub hears how such an answer ended (`todo.answer_delivery`), again when it connects within a
  day, so that the app that gave it does too. When the task finished or was deleted meanwhile, the supervisor does not
  get it: one known not to have reached the Agent is told as refused, and where one that may have been sent ended nobody
  can say, so the app's write stays unconfirmed. Answers a day old when this rule arrived stay as they were.
- **An answer that names the engine to go on with** (`successor_runtime`, `agentdelivery/start_refusal.go`): when the
  task's Agent has stopped, the hub first asks for that Agent again. A new Agent on the chosen engine starts, with the
  answer as its first message, only when it is known that the old one did not come up: its computer refused before
  anything ran (`refusedBeforeRun`, with no tab left open), or the hub did not ask for it. An answer without a chosen
  engine goes to the supervisor then, as it does when the new Agent is refused as well. When the new start may have
  worked, nobody starts another one: the answer stays unconfirmed, and after the times above the supervisor is told to
  look for that Agent before passing the answer on.
- **Answered in the chat** (#6470, `assistant/task_decided.go`): the owner often answers in their own words in the main chat instead of on the card. The main conversation, or the task's supervisor, records that answer with the assistant tool `task_decided` (`todo_id`, `option`: one of the waiting decision's labels, `said`: the owner's words, `told_agent`). Without `told_agent` the option is taken exactly as the accept route takes it (sent to the task's Agent, then recorded). With `told_agent: true` (the answer already went to the Agent with `agent_send`) nothing is sent again. A decision a linked schedule's progress check raised goes to the task's supervisor either way, told whether the Agent already has the answer, and the tool's reply says so (`docs/assistant/assistant.md`, "Scheduled tasks"). Either way the decision ends as a card answer ends it: the ask is answered and leaves Needs you, its deadline default and daily raise stop, the supervision leaves `needs_user`, the to-do's decisions get a `manual` row with the conversation as its source and the owner's words as its reason, and an `owner_decided` event is written. An option that is none of the decision's, a conversation that is neither the main one nor the supervisor, and a decision no longer waiting are refused. The owner's explicit Pass (`option` "Pass" or another approval word) also settles a personal verification (`user_check`) or a closed task's "Please verify" or told conclusion still waiting, as the card's Pass does; any other option is refused there. Relaying the answer with `agent_send` alone used to leave the decision waiting. An answer in the owner's own words that is none of the options (#33302) is `option` `""`: it needs `quote`, `said` must be part of the verified message, and the words are taken as the card's words are (`answerDecisionTextLocked`): a `manual` row with the words as its choice and the conversation and quoted message as its source, sent to the task's Agent or, when no Agent can take them, handed to its supervisor; with `told_agent: true` they are recorded only.
- **Owner message in the task's Agent chat** (#9370, `assistant/decision_agent_reply.go`): a message to an active task Agent while its `needs_user` decision waits pauses that round's automatic default. The pause and source conversation are kept with the ask in Postgres, so they survive a manager restart. A person's own authenticated app also supplies the message text privately to the assistant manager. A single letter (`A`, `B`, etc., case-insensitive) selects by displayed option order; a complete option label matches after removing whitespace and punctuation, without case-folding the label. A unique exact match immediately records and ends the decision through the same record-only path as `task_decided` with `told_agent: true`, using the Agent conversation as the source and preserving the owner's words. Nothing is sent to the Agent again; a linked check's decision also goes to its supervisor, told that the Agent already has the answer (#11747). Conflicting letter/label matches, duplicate normalized labels and prose are not guessed. An exact answer can also settle a decision paused by an earlier unclear message.
- **Unclear Agent replies get supervisor attention**: an unmatched reply pauses the default and unanswered-owner reminders. Its `decision_reply` signal asks the supervisor to read the original conversation and confirm with `task_decided`, or clarify. If that turn ends with a structured `done` closeout, the ask leaves Needs you and any posted card says it was handled in the original conversation. The supervisor receives the owner's words and the closeout and still verifies the open task. No option is selected or sent. A validated notice can interject into an already-running supervisor turn on supported runtimes, and failed delivery stays recoverable. Terminal hooks carry no prompt text. Only `UserPromptSubmit` marked `prompt_source=user` pauses the decision, and replays from before the ask do not count.
- **Answered in the supervisor / direction conversation itself** (#12368, `assistant/decision_supervisor_reply.go`): a `task_review needs_user` decision card is raised by a supervisor conversation, which is never a task's active worker session, so the Agent-chat path above cannot see messages typed there. The manager reverse-looks-up the open `needs_user` to-dos whose `Supervision.Supervisor` is that conversation and whose decide ask is still waiting. When the conversation holds exactly one such card, an exact option label settles it, but only once the hub reports that this message was delivered (#13041): the hub tells `session.user_spoke` before it sends, so the manager keeps the choice in memory under the send's `client_msg_id` and settles on the `session.assistant_sent` with the same id and `delivered`. While it waits, the decision's deadline default is held, since the owner has answered and the answer is only in flight; a `failed` or `unknown` outcome leaves the card waiting but is not always the end of the message: the hub hands a send refused before typing (`conversation_busy`, a 5xx) or one whose outcome is unknown to the manager's undelivered list (`assistant/undelivered/undelivered.go`), so the choice stays and waits on that kept message, which tells no second `session.assistant_sent`. It keeps holding the default while the kept message waits, settles when the manager sends it or finds it in the conversation, and is dropped, the card waiting and its default as before, when the kept message fails (given up, the conversation gone, the device signed out, not found after a try in doubt), the owner deletes it, or the hub has not kept it 30 seconds after the notice. An entry whose outcome never comes (a send the manager refused, a hub restart) stops holding the default after ten minutes (a kept one lives as long as its kept message may still be sent), and at most 64 wait at once. The hub tells `session.user_spoke` for every try of a message, and answers a retry from its own record of the send with no second `session.assistant_sent`, so the same message told again while its kept message waits changes nothing. Told again while its send is still in flight, it keeps its original time. A new send after an unkept failure, or after its kept message is gone, starts over on its way, and its own notice settles it; a late notice from an earlier try cannot mark that retry kept. A message the manager already keeps when its choice is registered waits on that kept message from the start. Each entry belongs to the round it answered (the ask's `AskedAt`): once a new `needs_user` review replaces that round, the earlier round's choice no longer holds the default and settles nothing when its message goes in. The choice is registered under the card's action lock, the lock the deadline default holds while it looks for a waiting choice once more and takes the recommendation (`handleTaskDeadline`), so a choice that arrives while the sweep works is either seen by the default or finds the round already answered. A choice whose message went in stays in the book until it is recorded: the delivery (the notice, or the kept message going in, claimed together with that message's drop) only marks the entry as being settled; the settlement then takes the card's action lock, records the choice through `chooseOption` and removes the entry under that same lock, so neither the default nor the overdue reminder finds the book empty between a delivery and its record. An entry being settled does not expire, is not evicted from a full book, is not dropped for a kept message that is gone, and is not claimed by a second notice; it is removed when its settlement ends, whatever the outcome (recorded; the round answered another way or replaced; or not taken by the Agent, where the owner's own option has already marked the deadline answered and the card keeps waiting). Nothing about the choice is persisted while it waits, so a manager restart leaves the card waiting as the accept ledger has it, even when the saved kept message goes in afterwards. A spoke without an id (an older hub, or a client that names no message) is handed back like free text below instead of settling. Settling goes through the same delivery path an answer on the card or `task_decided` with `told_agent: false` uses (`chooseOption`): the choice is relayed to the task's Agent before being recorded, and the current round is revalidated in full under the lock (ended or superseded asks, the latest review's staleness, a scheduled recheck and an owner-returned marker), so the worker is never left without an answer and a replaced round cannot be settled. A lone option letter ("A", "b") never settles a card on this path: the supervisor conversation is usually the owner's main chat and carries unrelated one-letter replies, so such a message is treated as free text instead. Free text never guesses an option: each candidate pauses its default and emits `decision_reply` back to that conversation's supervisor, which reads the owner's words and confirms with `task_decided` or clarifies. Only this supervisor-conversation hand-back names that supervisor explicitly when it is an independent direction rather than the main conversation, so it reaches the direction that raised the card instead of falling through to the main chat. The persisted `decisionAgentReply` records that origin in `from_supervisor`, so the restart sweep (`sweepAgentDecisionReplies`) rebuilds the same explicit destination instead of the shared no-To signal; records written before that field existed stay false and keep the legacy no-To routing (the needs_user escalation to the main conversation and the runtime supervision-policy check), which the Agent-chat path and a main-conversation card still use. Two holds keep a card out of this reverse lookup entirely: a `can_wait` decision still held for a briefing (`heldForBriefing`, no card shown yet) is neither released nor settled by an unrelated supervisor-conversation message, and an active "Don't handle" dismissal is checked under the task action lock before holding, settling or handing back, so an option-shaped or free-text message cannot reopen a hidden round (a read error fails closed, as the deadline sweep does); Undo restores normal answering. When several cards are open in the same conversation, no message settles any of them silently — even one that exactly matches a single card — and all are handed back for an explicit choice. Relay and side-conversation provenance never count as an owner answer, and an empty hook payload changes nothing.
- **Non-owner inputs never touch a pending decision** (#12369, `node/hooks.go` `promptSource`, `assistant/decision_agent_reply.go`, `assistant/turnread/owner_prompt.go`): an unrelated `agent_send` wrapped as a side conversation (`prompts/assistant/side_conversation.md`), a relay, an injected Persona notice (scheduled follow-up, inbox/lost-tasks/ask_later, `<persona-wake>`/`<persona-inbox>`), a message another session sent (its line names the sender in `from`, #41246), or any prompt carrying message-source provenance is not the owner answering the task's ask. The node reports such a hook as `prompt_source=side_conversation` (or its actual source kind), which the decision whitelist does not accept. As defense in depth for an older node that still says `user`, and for another session's message, whose sender the hook does not name, the manager reads the turn's lines since the hook and blocks settlement when each of them carries side-conversation, injection or relay provenance or names another sender. One line of the owner's in that turn is their reply, whoever wrote beside it. The authenticated app path applies the same check to its supplied text. Two boundaries keep genuine owner words working: a message wrapped by `ProtectUserMessage` (`UserAuthoredContext`) is the owner's own paste even when it quotes those markers, and the hook transcript read only judges prompts no older than the hook itself minus a small clock skew — `UserPromptSubmit` fires before the prompt is appended, so a previous turn's side conversation can never block the owner's real reply. For a task waiting on the owner, a turn not yet synced, or with only others' lines so far, is read again each second, off the ordered queue, for up to 15 seconds after the hook (#26600): a long relayed or scripted prompt reaches the hook wrapped as a paste, its source block unseen, and only the transcript shows it. When no line since the hook has shown up by then, or the turn cannot be read at all, the node's classification stands: the owner's words are never taken for a script's, at worst a script's for the owner's. On a computer whose node reports its Agents' lines (`owner_lines`, #25219), the prompt then waits for its line, at most 60 seconds, and the deadline default waits with it (#28478, `ownerwords.PromptHold`). The line arrives judged by the owner words rule (`source.ReportedLine`, the node's sender search and the search of the assistant's computer included). The owner's typed line pauses the default with its words, so an exact option still settles it. A line from another sender (an Agent or wrapper script found as its sender, a relay, Persona's route) leaves the default alone. No judged line in time pauses it as before. A real owner reply therefore pauses the default about 10–20 seconds later than the hook. The owner typing directly in the Agent conversation, with no provenance wrapper, pauses and settles the decision exactly as before.
- **Replies before an ask**: when `task_review needs_user` raises an Agent's existing question, the manager checks the current Agent's recent transcript for the question and a later owner reply. It matches `reason` or an optional verbatim `question_quote` when the reason paraphrases the question. A reply in that round goes to the supervisor for review without publishing an ask. A unique full option label is also recorded. A bare letter typed before the decision card cannot select by its unpublished option order.
- **Answered in words on Lark, not delivered** (#7911, `assistant/acceptance_reply.go`): a reply in words to an ordinary decision's Lark card is recorded in the to-do's decisions and then relayed to the task's Agent. When the relay fails (a dialog open in the Agent's terminal, its computer away), the decision is still made: the supervision leaves `needs_user`, the ask is answered, and the task's supervisor gets an `idle` signal naming the owner's answer and why it did not reach the Agent, to pass it on itself. The hub never resends it, so the Agent cannot get the same answer twice; the reply tells the owner it is recorded and will be passed on. Explicit options and recommendations use the same recorded-but-undelivered outcome when no Agent can receive them; other delivery failures still take nothing. A text answer to a recurring progress check is recorded for its supervisor with the same `check` signal as an option. Replies with question marks remain a discussion with the supervisor and leave the decision open.
- **One route for every answer** (#10465, `assistant/todo_asks_routes.go`, hello feature `todo_asks`): `POST /api/v1/todos/{id}/asks/{ask}/answer` answers any of a to-do's own asks by the id its `view` lists (`todo:decision@<asked_at>`, `todo:retry@<done_at>`, `step:<step>/<id>` for a step's ask on its parent's row) and maps the answer onto the paths above: an `option` (the recommended one is the plain OK), a fixed `response`, the owner's `text`, or an `outcome` (`later`, which writes nothing; `decline`, Don't handle; `undo`, with the decline's receipt); an empty answer starts a failed start again or acknowledges a conclusion that says the work cannot be done, never a decision's recommendation. The id carries the round, so an answer from a screen that is behind is 409 `ask_stale` with the row as it is now, and the first answer anywhere wins. An answer to a round handed back to its supervisor ("Old decisions are checked first", "The backlog") is `ask_stale` too: the route reads the same rounds the view lists. It names no conversation: words for a to-do no conversation opened go to its Agent the way the hub's other relays to it go, where the conversation route refuses another conversation's task (its guard stays for that route), and words no Agent can receive are recorded and handed to the supervisor (`delivered: "none"`), as a chosen option is. A run's ask is answered at its card (409 `answer_in_session`). The reply carries the row with its view, which says whether the ask still waits (`explain_first` answers `answered` and leaves it waiting while the supervisor explains), and the hub keeps an operation receipt for it, so a notification action or a phone that lost the reply asks again with the same `X-Persona-Op-Id` and gets the first reply; one cut off while the manager had it is in doubt (502 `assistant_in_doubt`), never "nothing reached it". Every refusal says what reached the Agent (`delivered`), so the hub's receipt and its `todo_send_state` say failed only for an answer that typed nothing: words or an option whose send may have reached the Agent (its answer never came, or the node is not sure) are 502 `send_in_doubt` with `delivered: "unknown"`, and words the Agent took before the decision could be recorded (or before the to-do was deleted) 502 `send_in_doubt` with `"yes"`, in words that say to look at the to-do before answering again. The accept route answers its sends the same way (502 `send_in_doubt`, `accept_not_taken` and 423 with `delivered`; its 400, 409 and 503 come before anything is sent and say nothing of delivery, and it keeps no receipt), and so do the Lark card's button and an "OK" reply, in their own words; the conversation route says `delivered` on every refusal, 409 for all but a bad body (400) and a read-only device (403). An owner's answer in doubt also keeps its decision's deadline handled, so no default at the deadline sends the recommendation a second time. The routes above stay for clients without the feature. Cases: `spec/fixtures/todo-asks`, and what each failure says in `spec/fixtures/todo-writes`.
- **An Agent turn while a decision waits reaches the supervisor** (#14899, `needsUserAgentTurn` in `assistant/needs_user_external_info.go`): an open `needs_user` decision used to hide every later turn of the task's Agent from its supervisor. The supervisor may have sent the Agent more meanwhile, or the owner may have chosen Don't handle. A judged turn that ends after the decision's review and is not itself an owner wait (that one goes out as `idle` through `noteOwnerWait`) now reaches the supervisor as a `needs_user_external_info` signal (#13112) with the judge's reason. The supervisor keeps the card (`supervision_finish` silent) or replaces it (`task_review`). The card itself is not touched, and each turn is told once (keyed by its session and receipt time within the decision round).
- **A decision is not replaced by "Please verify"**: while a decision waits, a turn of the task's Agent that says "deployed" (or a held deploy landing) no longer starts a "Please verify" round in its place; and a review that arrives while such a round is still being written keeps its decision, the round giving way. Before, either order left a `needs_user` task with no `ask`, passed by the supervising assistant as if it were a deployed task.
- **iOS** (`DecisionRow`, `docs/apple/ios.md` "Closeout, orphaned tasks and answerable decisions (#3612, #3618, #3804)"): the same row as the web's in the Needs You tray and on the task board, answered through the accept route with `option` or `response`; an option of an `irreversible` or `visible_to_others` decision takes two taps. While To-dos is V1 (iOS, from #10465's switch-on) an option is held on the device for its Undo and then sent through `POST /api/v1/todos/{id}/asks/{ask}/answer` while the hub lists `todo_asks`, as a To-dos row's answer is, and the fixed answers go at once through that route (`docs/apple/ios.md` "To-dos (V1, #10465)"). The `TODO_DECIDE` push's one action is Take Recommendation, which calls the accept route with `todo.asked_at`; a `TODO_DECIDE_OPEN` push has none, and the push's `options` are not actions in the app yet.
- Not done here: offering the options from the decision push on Android (its notification opens the conversation) and on iOS. A task that only waits is parked: "Parked tasks" below.

### Putting a pending request off until later

**Later** (#18023) saves a two-hour deferral of one pending request in the manager's PostgreSQL settings store.
The round and receipt identify which request can be restored. An already deferred round keeps its original time on retry,
and a newer request is visible immediately. The to-do and any independent Agent questions and delivery approvals keep
their own state. The manager projects the active deferral in owner reads and refreshes the view when it expires.
In Web To-dos and Tasks, the detail says when the request returns and offers **Show now**. The confirmation offers
**Undo**. Someday remains the owner's separate action for a whole to-do.

### Decisions raised outside a supervisor

(#8235, `assistant/outside_decisions.go`.) An authorized extension, or a script on a connected computer through `personad decision`, can raise a rich owner decision without holding an Agent session or a model turn open. It supplies the same question, why it is the owner's call, 2–4 options and outcomes, recommendation and cost of waiting, plus the background and whether the action is reversible. The manager derives the displayed source from the authenticated extension or computer, never from text the caller supplies. That source and the background appear in the existing decision background, so older clients need no new field; the to-do's ask also sends them apart (#23241): the source as `outside` (`kind`, `name`) in place of a `from`, the caller's background as `stands`.

- **Its own backing row**: every outside decision has a durable `odc_…` caller id and a separate `todo_od_…` row carrying the ordinary Needs-you ask. An optional `todo_id` associates the backing row with an existing open to-do through `part_of`; it never replaces an ask already on that to-do. Without `todo_id` the decision stands alone and its push opens the main chat, respecting that chat's mute and health-conversation rules. The existing option buttons, one-tap recommendation, three fixed answers, text answers and decision push all answer this backing ask. The backing row is deliberately not quiet: standalone or attached, it is in the same Needs-you list, count and badges as a supervisor's decision. Its `part_of` association never rolls the ask onto the parent, so the backing row stays the request's one answer home and a quiet parent cannot hide its count. Its `NoCard` flag only stops the Lark retry from adding another card; it does not hide the ask or its explicit decision push. When the owner directly completes (`PATCH` with `done: true`) or deletes (`DELETE`) a pending backing row from the app, the manager atomically withdraws the pending decision first (`state: "withdrawn"`, no answer recorded, push/card cleared, and any bot handoff declined) before completing or deleting the row, preserving the caller's durable history so polling is never stranded. Non-owner callers (extensions with `todos.write` and assistant tools) are still refused (`outside_decision_pending`) while the decision is pending.
- **Polling, not a second answer channel**: the caller polls its decision and gets `pending`, `answered` or `withdrawn`, the answer and its `answered_by` (`owner` or `default`). Only the authenticated caller that raised it can read or withdraw it; another caller gets the same 404 as an unknown id. A caller-stable optional `ref` makes a lost raise response safe to retry: the identical normalized request returns the original id without another card or push, while the same ref with different content is 409 `decision_ref_conflict`.
- **No answer by Persona**: an option, fixed answer or owner's words is recorded for the caller and never sent to an Agent or supervisor. `decide_yourself` therefore means the caller should decide, not that Persona may choose for the owner; it invokes no model. The assistant's `task_decided` tool refuses these backing rows too, so a model cannot settle one through the ordinary chat-decision shortcut. `explain_first` records that response but leaves the decision pending and stops its automatic default, so the owner can answer after the caller supplies an explanation. A final answer or withdrawal closes the backing row and removes it from Needs you.
- **Default and withdrawal**: a reversible decision defaults to its recommendation after 24 hours, like a supervisor's reversible decision, unless `allow_default: false` disables that deadline for this decision. Irreversible and visible-to-others decisions never default. Disabling the default does not make a reversible answer require extra confirmation. Withdrawal is idempotent; withdrawing an answered decision is 409 `decision_closed`, and an answer after withdrawal is refused. Outside decisions do not use the supervisor's 24-hour stale-fact recheck.
- **Durability**: the owner-facing ask and caller polling record are saved together before the initial push. They survive a manager restart; a push transport failure does not roll back the durable decision. The CLI and HTTP contracts are in `docs/integrations/script-cli.md` and `docs/protocol/protocol.md` ("Decisions raised outside a supervisor").

## Decisions that can wait

(#4930, `assistant/decision_wait.go`; `docs/design/proposals/main-chat-availability.md` section 4b.) A decision nobody needs today used to ring the owner's phone the moment it was raised. A supervisor may now say that it can wait, and it arrives with the next briefing instead.

**The default, in one sentence**: a decision is pushed the moment it is raised, unless its supervisor marked it as able to wait and a daily briefing will bring it to the owner in time. Without a daily routine with `facts` nothing changes. With one, turning `facts` off on the routine (or the routine off) brings back "every decision is pushed"; there is no switch of its own.

- **The field**: `task_review` with `needs_user` takes an optional `can_wait: true`, set by the supervisor when nothing is due within 12 hours and waiting costs little. `cost_of_waiting` stays the sentence the owner reads; `can_wait` is a boolean beside it (as `user_check` and `reversible` are) because the hub only has to know push now or not, and a sentence cannot be tested. Absent or `false`: pushed as before. On any other verdict it is refused.
- **Visible immediately (#21149)**: `can_wait` and `for_briefing` defer notification, not the owner's ability to find or answer the decision. The server lists the original owner decision in Needs you and includes it in the same count immediately, including when no briefing is enabled. The existing deferred-urgency marker and SLA ordering remain; a plain run awaiting someone else's reply stays in the separate uncounted Can wait fold. Web, Apple and Android read the same section and ask. No extra question, push or channel card is created for visibility.
- **Held**: a decision that can wait gets no `decide` push and no Lark card when it is raised. It is the to-do's `ask` at once, so Needs you in the apps and the board show it, with its options and fixed answers as any decision; its `ask` says `for_briefing: true` while nothing was pushed for it. The ask is kept with `for_briefing` and `no_card` in `assistant.acceptance`; a hold that cannot be written is not kept in memory only, the decision is pushed at once.
- **Always pushed**: `can_wait` is ignored, and `task_review`'s answer says why, when `why_owner` is `irreversible` or `visible_to_others`, when the review's own deadline says `reversible: false`, when the deadline is less than 12 hours away, and when a briefing is on but none comes in time. In time means: the next run of an enabled daily routine with `facts` (the routines "Questions that can wait" count on, `docs/extensions/bots.md`) is within 24 hours and at least 12 hours before the decision's deadline. The deadline is counted from when the decision is raised, as for any decision, so with the default of 24 hours a decision is held when a briefing is due within 12 hours; a review that can wait longer gives a longer `deadline`.
- **In the briefing**: a run of a routine with `facts` lists it under "To verify" with its recommendation and **Take the recommendation**, where every open decision already is (`docs/extensions/bots.md`, "Morning and evening briefings"). The hold ends (`for_briefing` cleared, for the round the run listed) once that briefing reached the owner: the run ended normally and its finished push with the counts was sent (the run's `brief` item lists every row), or its Lark card went out with the decision's row on it. A run that was only sent, failed, or whose card had no room for the row does not end it. A decision a briefing brought to the owner stays card-less: the briefing and the to-do are where it is answered.
- **No briefing on at all**: a decision that can wait is held all the same: no push when it is raised, nor in its first 24 hours. Needs you is where the owner answers it, and a reversible default is taken at its deadline as any other's. One still open after 24 hours is pushed once, because its age then sends it back to its supervisor and takes it out of Needs you. `task_review`'s answer says so. A held decision whose briefing is switched off later is treated the same way.
- **Never lost**: a held decision is pushed after all once 24 hours passed since it was raised. While a briefing is on it is pushed earlier: when its deadline is 11 hours away (an hour after the latest briefing it could count on, so the owner has at least 11 hours to answer before a default is taken), or 13 hours after it was raised when it has no deadline, as one that recommends a grant or a follow-up. It goes back to its supervisor for its age (`recheck`) no sooner than 11 hours after the push, or after the briefing that listed it, and never while neither happened (`directionwake.WithOwner`). These pushes are the ordinary decision push: they do not break through Focus and are silent in quiet hours. Checked once a minute with the deadlines. The hold ends when the hub took the push, or a reminder at the deadline whose default did not reach the Agent, and a leader's decision is then told to the main conversation either way; a push it did not take is tried again a minute later. While the attention mode in force makes the hub hold a decision's push back (immersive), none is sent; it goes out when the mode is over. The decision's Lark card is then due as when a decision is raised: posted on the next tick of the card retry (within 10 minutes), and tried again for 45 minutes from the push. One the owner hid in the apps (Don't handle) is not pushed.
- **A leader's or the background supervisor's held decision** is not sent to the main conversation when it is raised (`escalated`, `docs/assistant/unified-entry.md` "Leader conversations", "Background supervisor"): nothing went to the owner, and the main conversation is not woken for what can wait. It is sent when the decision is pushed after all; one a briefing brought to the owner is not sent at all. The held decision keeps who raised it (`raised_by` in `assistant.acceptance`, cleared with the hold), because a background supervisor's task names the main conversation in its ledger; one held by a manager from before that is sent when its task is a leader's.
- **Unchanged**: the 24-hour default of a reversible decision, a deadline the review gives, `undecidable` and `owner_cannot_answer`. The owner can answer a held decision at any time from Needs you.
- **The supervisor** is told that nothing went out and not to ask the owner itself; when `can_wait` was ignored it is told why and the answer goes on as for any decision.
- Not done here: the briefing lists it among "To verify", where decisions already are, not in a block of its own; the Android app marks a held decision on its card and on its To-dos row (#5802, `docs/android/android.md` "Rule suggestions, held decisions, recommended setup and purpose descriptions") and the Apple apps mark it "Comes with your next briefing" on its row and card (#5803, `docs/apple/ios.md` "Suggested standing rule and held decisions"); the web marks it on the decision's card in Needs you and on the to-do's ask line (#5803, `docs/web/web.md` "Decisions held for the briefing"); nothing counts how many decisions were held; and there is no switch of its own in Settings (above). A hub rolled back to a build from before #4930 drops `for_briefing` on its next write of the asks, and such a decision is then neither pushed nor carded by either build: it is still in Needs you and in the briefing.

A daily routine with facts also groups irreversible task decisions that have waited at least 24 hours in the main conversation, including rounds returned to their supervisor for recheck. It asks the supervisor to look for work that can proceed without the irreversible action. The notice has no answer buttons. A returned round still requires a fresh review before it can be answered.

## Confirmed handoffs between active to-dos

The supervisor of a stopped to-do can ask an Agent on another open supervised to-do to check a candidate. Use
`agent_send` with `handoff` naming both to-dos, the evidence gate, the requested check and a deadline. A code stage
names the full candidate commit in `head`; a research, proposal, docs, review or configuration stage names a
verifiable `artifact_ref` (a PR, issue or document URL, or an artifact path). At least one of `head` and
`artifact_ref` is required. The optional `stage`, `summary`, `deliverables` and `open_risks` fields carry the
structured contract, which is persisted with the accepted handoff and injected into the receiving Agent's message as
a `<todo-handoff>` block beside the caller's unchanged text. This uses the existing Agent session. A node
acknowledgement, including acceptance into its queue, records the wait on the originating to-do. A refused send or one
with an unknown outcome leaves its state unchanged.

The originating to-do shows the receiving task, requested check and deadline in Waiting. The receiving Agent gets a
receipt ID in the message. It uses `report_to_supervisor` with `handoff_receipt`, the `head` or `artifact_ref` it
checked and its evidence. A receipt from the bound Agent must match the active handoff ID, originating to-do, the same
evidence and the check. Only that originating to-do returns to its supervisor for review. The result and the return to
review are stored together. The supervision sweep recovers a result that has yet to be delivered after a restart.

A failed check, a cancelled receiving to-do or a missed deadline returns the originating to-do to its supervisor
with the reason. A receiving Agent stopping by itself leaves the wait in place. New work and later reviews of the
originating to-do end the old wait. Owner decisions and acceptance keep their existing handling.

## Multi-issue investigation reports

Use `task_plan.multi_issue_report` when the task investigates multiple issues and returns a report. Only that explicit
opt-in accepts `report_to_supervisor.findings`: an ordinary task refuses non-empty findings and ignores `findings: []`,
so incidental report fields cannot create a findings gate. Each finding has a stable `id`, a short `summary`, a
concrete `next` action, and a `source` such as a report section. On an opted-in task, `findings: []` records a report
with no new findings. Earlier findings stay on the task until they are accounted for.

The supervisor reads the list using `task_review` with `verdict: "findings"`. `todo_get` prints each decision's ID so a
supervisor can reference it. Submit the displayed version in `findings_review` and record dispositions by ID. This
confirms the current report without moving the task. A follow-up may use the legacy single `follow_up_todo_id`, or
`follow_up_todo_ids` for a split; the two are mutually exclusive. Every receiver must be an independent supervised to-do,
open or already completed, and explicitly bound to the finding by `part_of` equal to the investigation, the exact
`next` action in its `done_when`, or an explicit copy of that action in its title or notes. This allows a receiver in
another direction or under another supervisor to use its own criteria without making unrelated to-dos count. A single
finding may remain on the parked task when its `wait_target` matches the validated external park evidence.

`done_evidence` is recorded directly as a supervisor check once the finding's exact `next` action is in the task's
current `done_when`; the same evidence does not also need a byte-identical `checks` entry. If the action is not in
`done_when`, the review names `task_scope` as the fix, unless a completed bound follow-up already proves it. A
contradictory `checks` entry with `met: false` for that action refuses the findings review.

For an owner decision, add a child to-do with `part_of` set to the investigation, then use `task_review needs_user` on
that child with the exact `next` action as its reason. Record the child ID as `needs_user_todo_id`. Its card stays
answerable when the investigation is accepted. An owner's explicit drop can be recorded in the to-do's decision history
as question `Drop investigation finding <id>?`, choice `Drop`, and a reason, then referenced by
`owner_drop_decision_id`. One owner answer can drop several findings when the question lists them explicitly,
`Drop investigation findings <id>, <id>?` (each ID once, at most 30); every listed finding references the same decision
ID, and a finding the question does not list, including one reported after the answer, stays open. No word stands for
all findings. An authenticated owner app can answer through `/accept`, the to-do ask route or the explicit
batch route. An individual Feishu or Lark button works when the active bot connection uses verified TLS from the
official platform and the server verifies the paired owner and chat. Grouped bot confirmation excludes these cards.
Unverified answers, chat replies, extensions, `task_decided` and automatic defaults leave the decision open for a
direct answer. The decision is recorded for the supervisor, and an immediate handoff carries its ID and chosen option.

Manual and automatic parking, acceptance (including `user_check`), owner Pass and other completion paths check the current report. A
new working turn can mark a recorded report stale while keeping its disposition history. On an open task, the current
supervisor can review that exact recorded version with the same disposition checks, or cancel the investigation with
`task_review` and keep the report as history. A follow-up with an outstanding finding stays open until the exact
action is confirmed complete, its handoff is moved, or its owner explicitly abandons that follow-up.

For the last case, use `task_review` with `verdict: "cancelled"`, `owner_cancel_decision_id` naming the existing owner
answer on the follow-up, and a `note` explaining why that choice means cancellation. The caller must supervise both
the follow-up and each source investigation. Agent decisions, defaults, superseded answers and unverified manual
entries do not authorize abandonment. Each source finding retains its original follow-up binding and records the
owner decision snapshot in `owner_abandoned_follow_ups`; `todo_get` exposes these source records even when the receiver
has no investigation report of its own. This is abandonment, never completion evidence or a met criterion. Source
records are saved before cancellation: a later close failure leaves an auditable record and an open, retryable task.
Ordinary tasks keep their existing workflow.

### Verified owner chat cancellation

`task_decided` accepts an optional `quote` selecting an owner message ID or exact words from the recording
conversation, including a verified owner quote it received. The hub verifies the source, requires `said` to match
the owner's words, and retains both words and source through record-only and relay paths. For a received
investigation follow-up, its latest effective decision may authorize `owner_cancel_decision_id` only when recorded
by the main conversation or its current supervisor and backed by that verified owner input. Source findings retain
owner abandonment rather than invented completion.

An older conversation-recorded manual decision can qualify only if its saved words can still be independently
verified against an actual owner message. Agent notes and unsupported manual reasons remain insufficient. Reopened
tasks, newer/superseding decisions, revoked quotes, unrelated conversations and input predating the task or findings
are refused. Missing old words cannot be reconstructed from an Agent's claim.

## Parked tasks

**An unrelated turn can restore a park.** When an Agent starts a turn that ends a park, the completion check may
classify its last reply as a side turn (`check_side_turn`, "the last reply did not report this task"). The hub
restores the review that turn ended when its deadline is still ahead and the recorded wait condition is still
pending. The review records the restoration time and keeps its start, deadline, reason, and evidence. The
side-turn check is cleared, and `parked_due` keeps its original key and deadline. Agent-owned waits, handoffs,
expired parks, and parks whose events already landed follow their existing paths.

**External PR events (#9775, #18954).** Set `evidence.pr_event: "merged"` on an `external_event` or
`merge_review` park to wait for this exact GitHub PR to merge. For other `external_event` waits, use `terminal` when merge or
closure ends the wait, or to `terminal_or_review` when a new submitted review also ends it. Set `evidence.url`
to that GitHub PR. A PR link used as context for another dependency keeps its timed recheck. Existing records
without `pr_event` can opt in when the supervisor confirms the condition and records a new park. Automatic closeouts
bound to one delivery PR request review when that PR merges or closes, even if another delivery is outstanding.
Current-head changes requested can also return the task to review. Reference associations stay out of delivery and runtime waits. An explicitly bound external object is observed independently of its association role.
A PR the task only waits on (another task's PR in `evidence.url`, linked as `reference` or not linked at all) wakes it
only on the requested event, and only through its supervisor. Its CI failures, merge conflicts, reviews and draft state
belong to the task that delivers it (its current or an earlier stage PR): they never reach the waiting task's Agent and
never end the wait (#33392). Inbox forwarding and Inbox signals hold to the same rule, including the external information
a task waiting for its owner hears: a PR's comments, reviews and conflict notices go only to the task delivering it,
whatever the forge (a GitLab or self-hosted merge request, or a PR's mail, as much as a GitHub pull request), a conflict
notice reaches no other task even when no task delivers the PR, and a wait on a PR event is left to the PR pass. A PR the task removed (its link receipts) or that only a supervisor
review linked is not one it delivers.
One rule says which PR an Inbox item is about, for forwarding, linking, the judge and every signal (`inboxItemPRs`):
the PR its connector's address names, else its open link, else its object, MR or PR tag, else, for a mail, the GitHub
PR its Message-ID names. Only a mail about no such object (a merge request's notification mail) is about the PRs and
MRs its text links: its subject, preview, body and the unread mail's text, the same text forwarding reads
(`inboxItemTexts`); it is the business of a task delivering any of them, and that task gets it before any task
waiting on one of them. An item about PRs is matched and linked by those PRs alone: tags and text never move it, so a
comment on another PR, or a CI mail about another PR, that mentions the task's PR or issue neither reaches nor is
linked to it, nor reaches a task waiting on that issue. A task delivers its stage PRs whatever else it is bound to (an issue, another PR). A wait on a PR the
task made a reference or removed is no wait (`taskapp.WaitExcluded`): nothing about that PR is forwarded through it,
checked again right before delivery. A queued signal is decided by what its item is about now, or by the PRs it
carries once the item left memory (a restart), and a forward that failed is dropped the same way unless the task still
waits on that PR, has not made it a reference or removed it, and the item is not a merge conflict notice
(`taskapp.WaitsOnPR`). External information queued for a task waiting for its owner is dropped the same way once the
task no longer delivers the PR it, or its Inbox item, is about. Every check compares PRs by one key
(`taskapp.PRKey`), the same for a comment anchor, query, trailing slash, page below the PR (`/files`, `/diffs`) and
the case of its host and path. A pass that cannot read the tasks' repository links forwards nothing; the next one does.
A signal, or external information for a task waiting for its owner, whose task's repository links cannot be read when
it is delivered is kept for a later digest, never dropped as moot: the delivery check reads them once and a failed
read is a retry, in the digest and in a queued message alike (`digestEntryRecheck`). An Inbox item whose task's links
cannot be read when a pass looks at its new messages is neither told nor counted (nor sent to the Agent): the next pass
takes it again, so an unchecked item never takes the place of a signal already waiting (`superviseInbox`).

The existing minute PR pass can add this exact source to its bounded sample even for a task with no stage PR.
It uses the ten-minute attempt/fact throttle. Terminal state can be confirmed on the first fresh read.
A review must name the current head and have a provider ID and submission time after the current park.
Approvals, requests for changes and comments submitted as reviews are read from the existing bounded review page.
The manager rechecks the task, captured park and latest observation before committing `external_pr` and
`pending_review` together. The review signal goes to the current supervisor, who still checks the task criteria.
Failed writes can be retried. The watch recovers a committed wake after a restart, with one delivery per park.
A merge wake changes the park to pending review. The acceptance gates still check the full delivery separately.
A ready bound PR the task delivers with no submitted review of its current head raises `park_pr_review_due` after
72 hours of observed readiness on that head; a PR the task only waits on is its owner's to get reviewed. A new head or observed draft restarts the clock. A successful, recent source read must confirm
the PR is still ready and unreviewed before the supervisor is told, once per park and head.

**Muted Inbox events for explicit waits (#19415).** With Inbox task forwarding enabled, a notification that
matches a task's exact current waiting URL can notify its supervisor even when the ordinary Inbox item was
automatically filed by a mute. A wait on a PR event is not matched: the PR pass wakes it on that event alone. The item stays muted. Ordinary task associations, bare object numbers, stale events,
background chat history, manually filed items and ambiguous task matches do not bypass a mute. Visibility exclusions,
self-authored filtering and forwarding receipts still apply. The notification is untrusted evidence for the supervisor
to verify, never proof of approval or permission to restart the worker.

**Serving version wait (#18954).** An `external_event` can supply `evidence.deploy_contains` instead of a URL.
Its fields are `environment: "local_hub"`, `repository: "nwverse/persona"` and `commit` (a full 40-digit hex SHA).
The existing deployment pass takes the serving hub's build commit, then verifies equality or Git ancestry. For
a development build that has not been pushed, the hub can use the installed commit manifest for the serving build.
Otherwise the provider must be able to compare both commits. The review ledger
records the running commit and observation time, ends the current park and wakes its supervisor for review.

(#3804, `assistant/parked.go`, `assistant/park_evidence.go`.) Parking is for an evidenced external wait, not a way to defer work or ask the owner a question. A new park must say what is awaited and include source-backed evidence.

- **New parks**: `task_review` with `parked` requires a one-sentence `reason`, `waiting_on` (`someone_else`, `external_event` or `date`), and typed `evidence` with `kind`, `target`, `wake` and `next_actor`. Use `next_actor: "external"` when a third party, system or time can move the task without an owner step. If only the owner can contact someone, approve, or trigger work, use `needs_user` with complete decision fields. Admission refuses `next_actor: "owner"` and `waiting_on: "owner_priority"`, except a linked owner card (#29829, #30469): `waiting_on: "external_event"` with `evidence: {kind: "external_event", next_actor: "owner", interaction_id}` naming a pending card of this task that the owner already has (it was told to them) and nobody has answered; the card is the wait, so it needs no external object, and the check that no linked Agent is still executing still applies. Old evidence without `next_actor` remains readable as recorded. The supervision watch still reconciles open, current legacy `owner_priority` parks into `needs_user`.
- **Background waits** (#30603): a supervisor can park an evidenced external wait after the Agent's turn ends if the node reports that every running background command is a waiting shell. A running turn, queued input, a running subagent or workflow, or a stalled shell still blocks parking. A quiet Agent alone does not establish a wait.
- **External jobs use `watch`, not the internal-delay card** (#33716): when a `date` + `next_actor: "internal"` park's reason/target/wake clearly names an external job (CI, build, deploy, Hive/batch, pipeline, ticket or external script), `task_review` refuses it with a `evidence.kind=watch` example instead of creating the owner postponement consent card; an `external_event` without any observable binding is guided to `watch` the same way. The pure classification and copy live in `server/internal/assistant/parkwaitguard`. A task that already has an active `wait_until`, command watch or future reminder also suppresses the "record task_review parked" unscheduled-wait nudge, because a durable wake already owns the wait. Only a genuine supervisor-owned scheduling delay reaches the consent card, whose headline says it is an internal postponement distinct from an external watch.
- **Internal delays ask first** (#24561, `assistant/park_delay_consent.go`; the wording rules in `server/internal/assistant/parkconsent`): a `date` park whose next step is the supervisor's own (`next_actor: "internal"`, or no external object) is not admitted silently; the same call becomes a `needs_user` consent decision ("Agree to postpone" / "Do it now"), and the park is appended only after the owner agrees. The card recommends what its proposer judged: agreeing, first. "Do it now" is recommended only when the supervisor's own reason prefers doing it now, or when the requested time is past the task's committed deadline: one given to `task_plan`, kept from the to-do, or moved since, not the one the hub derives from the estimate at start (#29059). The card's detail is the supervisor's reason and the wake time, plus the deadline when the delay passes it. Under `orchestration_policy=autonomous`, a trusted supervisor (the main conversation, the background supervisor or a standing direction leader) postponing a task it supervises parks it directly, with no card: the task shows the reason and wake time in `supervision.parked` like any park, the hub wakes the supervisor at that time, and the usual re-park and no-progress limits apply. It still asks the owner when the new time is past the task's committed deadline (as above), more than 72 hours away, or the third internal postponement in a row while the task is still parked (no agent turn in between); the limits are `parkconsent.Autonomous`. A wake condition the hub filled in for the card is reworded when no card is shown; one the supervisor wrote is kept. `guided` is unchanged.
- **Evidence**: `person_reply` and `merge_review` require `contact` with `channel`, `url`, `sender`, `sent_at`, `request` and `status: "sent"`; this records an already-sent request and its receipt, not a draft or unknown send. `merge_review` also requires `ready: true` and a PR/MR `url`. `external_event` requires the observable object's `url` or the serving version binding described above. On an `external_event`, optional `interaction_id` names the task worker's existing pending owner interaction, obtained by exact ID (for example from `agents_list`), never inferred from the target or URL. Admission refuses unknown, resolved, wrong-worker, dismissed and failed-start references before any mutation; a released worker's still-pending request remains eligible. Projection checks the exact pending card again on every read and exposes it as the existing run `OwnerAsk`, including when the worker is idle or released. A worker shared by several to-dos keeps the existing one-home routing: the session's tied to-do wins, else the first listing; the others keep their ordinary park. Once the exact card resolves or disappears, a stale session `needs_you` with that same `work.interaction_id` does not synthesize another ask; a different current card is still real owner input. The ordinary park and its fallback remain, and resolving the interaction does not itself accept or wake the task. `date` requires an explicit RFC 3339 `until` (not a duration or default). Other waits may use a duration or RFC 3339 `until`, default 2 hours for unobserved external URLs and 24 hours otherwise; all `until` deadlines must be 1 minute to 30 days ahead.
- **Named-person topic reply** (#9601, `assistant/park_reply.go`): an optional `evidence.reply` binds a `person_reply` to `source: "larkcli"`, `brand` (`feishu` or `lark`), `app_id`, `account_open_id`, `person_open_id`, `chat_id`, `thread_id` and `request_message_id`. These are source identities, never inferred from the displayed target or Inbox task linking. `contact.url` must be the actual sent request's HTTPS provider topic AppLink, with matching `open_chat_id` and `open_thread_id`. The configured reader independently reads back that request and a human reply from exactly that person in exactly that topic, under the same app/account identity before and after the read. The request must have been sent by that account or the bound app, and its source link/time must agree with the contact. No third-party reply enters the owner-only decision route.
- **Reply time and recovery**: source timestamps retain their precision as intervals, including the CLI's local minute-only format. The entire request interval must precede the current park, and the reply interval must provably follow that park and request and precede the observation. No ordering inside an ambiguous minute is guessed. With the same park still current and the task open, the manager commits a small source receipt to that review's `reply` and changes the ledger to `pending_review` in one write, then queues existing `review` for the current supervisor. Failed writes leave it parked and retryable from the source after restart; replay cannot end a later park. This is not owner consent, task acceptance, direct Agent delivery or execution.
- **Reply reader limits**: the existing minute source pass attempts up to four bound waits, longest unattempted first, with an eight-second per-wait deadline and thirty-second pass budget; each topic read is bounded to four pages of fifty messages. There is no push subscription or complete-history/latency guarantee. Missing request/reply metadata, source/account mismatch, unreadable history or an unavailable/unconfigured lark-cli reader leaves the task parked. Only explicit bindings opt in; no setting or external message is changed/sent, and the reader does not mark messages read. Unbound/legacy waits, the Lark gateway and other providers are unchanged; generic delivery remains separate (#6206).
- **Provenance boundary**: the supervisor must inspect the actual source receipt before supplying evidence. The tool validates and persists the supplied source-backed account; admission itself does not contact providers or independently verify a receipt. Automatic observation is limited to the explicit supported bindings described here, not arbitrary wake prose or URLs. It does not forward events or send an Agent instruction. `recorded_by` is server-authored for the current conversation and is output only. Legacy parks with no `evidence` mean evidence was not recorded, not that a contact or wait was verified.
- **Mechanical waits**: a mechanical wait without source evidence is no longer automatically parked; its signal remains visible to the supervisor for ordinary review. This does not change native future-wake deferral or merged-delivery advancement. Outside the supported typed bindings, the recorded wake condition is descriptive, not an event adapter. No UI, status-only, outbox or supervision-authority behavior is added here.
- **What parked means**: the to-do stays open with `supervision.state: "parked"` and `supervision.parked: {reason, until, waiting_on, count, evidence?}`. It is not a new owner question: no `ask`, push or conclusion card, and it is not filed under Waiting on you just because it is parked. The exception is an `external_event` with a verified `interaction_id`: its already-pending interaction appears once in the usual Needs you flow while it remains actionable, without creating a new ask or changing the park ledger. While parked, its supervisor gets no `stalled`, `no_progress`, `idle`, `unjudged`, `orphaned`, `overdue`, `undecidable` or no-progress `check` signal, and the manager does not send the Agent its own follow-up. At `until`, a `parked_due` message returns the task and its recorded decisions to its supervisor; the task remains parked until the supervisor acts. Delivery is not handling: when the park is still the latest review an hour after the reminder (the supervisor's turn ended on a model API error such as a 429, or the message never reached its context), `parked_due` is told again under a numbered key and says it is a resend, at most three times per park (#14048, `parkedDueResendAfter`, `maxParkedDueResends`). After one more hour without handling, the daily briefing prioritizes the task under follow-up. The review records confirmed delivery separately as `due_delivered_at`. If delivery cannot be confirmed, the briefing says so. A new review or resumed work clears the previous park from the follow-up list.
- **Typed waiting reason (`wait`, #16168)**: whenever a to-do is projected into `waiting` (parked, open PR, usage limit, run waiting on another Agent or external event, rolled-up waiting step, `todos_v2` active blocker, or its own `external` `waiting_kind`, as `external_event` with the saved text as `reason`), `GET /api/v1/todos` and `GET /api/v1/todos/{id}` emit a strongly-typed `wait` (`TodoWait`, `schema/wire/todo-wait.schema.json`, pinned by `spec/fixtures/todo-wait/`) naming `kind` (`TodoWaitKind`), `waiting_on`, `reason`, `wake_condition`, `wake_at`, `until`, `since`, `url`, `handoff_todo_id`, `contact`, `pr_blockers`, and `step`. Every timestamp is absolute RFC 3339 UTC so ETags stay stable. Non-waiting rows omit `wait`, and clients render `wait` directly without deriving waiting state themselves.
- **Leaving**: an Agent turn normally ends parking and returns the task to in progress or rework. With a native Cron/Loop, a scheduled round that reports no change keeps the existing deadline and repark count. Once at least six consecutive completed rounds of the same schedule report no change over at least three hours, the hub sends the supervisor one `loop_noop` signal for that streak. A changed result, an ordinary completed turn, or a different schedule starts a new count. The reminder leaves the park in place and the original `parked_due` still applies. A closed to-do is not parked.
- **Owner decision wake** (#8044): an owner's recorded decision ends a park waiting on `someone_else`, and still ends a legacy `owner_priority` park or its reconciled `needs_user` wait, even without an Agent turn. The supervisor receives one `park_decided` with the decision so it can resume, review or close. A decision before a later park does not end that newer park. The decision is stored before the ledger is touched, so a failed ledger write does not fail the decision request; it is logged and the watch recovers within 30 seconds. A later review or re-park does not drop an already queued `park_decided`; only `accepted` or `cancelled` does, and a decision from before a newer park does not end it. The ledger records the decision and whether supervision carried it across restarts. Agent notes, routed-card answers by the supervisor, deadline defaults and outcome records are not the owner's decision; decisions do not end `external_event` or `date` parks.
- **Not a place to forget things**: `count` is consecutive parks without an Agent turn; three re-parks are allowed, and the next is refused. An Agent turn or an owner's decision that ends the park resets the count.
- **Legacy owner visibility**: the watch moves an open, current `owner_priority` park to the existing `needs_user` state, so Needs you includes it before its old `until`. It preserves the actual review, reason, timestamps, history, supervisor and independent owner-wait record; it creates no question, recommendation, option, deadline, consent or Agent instruction. The existing `undecidable` signal asks the current supervisor once to restate a complete question, without the modern question-write settle delay or treating an older Ask as the current question. Fresh `task_review needs_user` admission remains strict. A real owner decision stored after that park wins over reconciliation and is retried after a failed write; a failed decision lookup postpones migration rather than guessing that nothing was answered. Older decision cards are stale while the latest review is that legacy park: neither clicking an old recommendation nor its automatic default can answer the new owner wait. Deadline reminders are also skipped without changing the old Ask. This lasts until a real newer review replaces the legacy marker; non-decision verification asks remain unaffected. Other external/date parks, closed tasks and newer reviews are untouched; no historical card or decision is replayed.
- **Kept on the review**: `reviews[]` carries `reason`, `until`, `waiting_on`, `parks`, `evidence` when recorded, and the existing `due_at`, `decided` and `decided_told` fields. `supervision.parked` is read from the latest review while the state is `parked`; no new column is added. A legacy review without evidence stays without it.
- **Web wait display**: use the lazy `TaskWaitInfo` display and the `ParkedTaskRow` API independently of the grouping implementation on the Parked tray, To-dos, All board and task details. List rows (Parked tray, To-dos and All board) default to a two-line collapsed card: line 1 shows the task title (and any inline badges), and line 2 shows a single-line waiting summary (target, age and due state) with an accessible toggle to expand full details inline. The line says only what is known: an unrecorded start is left out. For a wait on another task that the page already has, it also says that task's state, with no request of its own, and the details open with that state and with what happens next, said only where the manager does it: the task starts by itself (its plan's queue holds it until everything it waits for is done, or accepted where its request asks for that), Persona is told (it is linked to other tasks, is no piece of a request, and its started plan, which the page has, does not queue it), or it returns to Persona's review (a confirmed handoff). The last two need supervision messages on. The first two say nothing once any task it still waits for was cancelled or failed to start, once one was closed and the task waits for it all the same (its request asks for an acceptance), once a start that needs acceptance is held to a link that was removed, or while the page cannot tell whether one will ever be done: a task it has not loaded, a pull request, or a manual check. The Core task list does not name a pull request or a manual check; while it names a task too, one that the start queue does not list either is not seen. A row may name only one of the things a task waits for, so the words speak of everything it waits for. `web/src/lib/task-wait-next.ts` holds those rules. A details block with nothing in it is not drawn. A task held by a wait before its Agent starts says what it waits on in the In progress tray, never Starting, with a still mark. Expanded rows and the task details' own folded wait section (`expanded`) render all recorded contact, wake, source, multi-PR blocker, reason, request, fallback deadline and local reminder-draft actions. Callers retain existing membership, owner-decision and live-work eligibility. It adds no grouping rule or lifecycle/status change. iOS and Android continue to show supervised tasks as in progress.
- **Web wait source names** (#9730): source links name the recorded PR, issue or comment instead of an ordinal. An explicit park uses its own evidence URL; unrelated task PR facts do not become evidence for that wait. Without explicit evidence, the existing multi-PR merge fallback remains. A recorded Lark topic title is used only when its chat and thread IDs match the source AppLink; a recorded contact keeps its channel name. Missing names stay an honest Lark conversation label, missing or unsafe URLs produce no source placeholder, and full URLs remain inspectable without another request.
- **Wait count and age**: `Parked.count` is the consecutive parks in the current streak without an Agent turn; wait age is the earliest known request or review time in that matching streak, never `todo.updated_at` or a PR check time. Match the same wait kind, target and object (for `person_reply`, the same channel), scanning only the trailing `count` parked reviews; an Agent turn resets the streak. For each matching park, a valid sent contact's `sent_at` takes precedence over that review's `at`. A valid sent-contact start reads **Waiting**; a review-time fallback reads **Parked**. Sort wait slots oldest known first, unknown starts last, with a stable to-do-ID tie-break (`web/src/lib/task-wait.ts`, `waitStart`, `compareWaitAge`).
- **Contact and provenance**: show a last request only when its contact is complete, `status: "sent"`, its URL is a non-root HTTP(S) source without credentials, and `sent_at` is no later than now (`sentWaitContact` in `web/src/lib/task-wait.ts`; display projection `taskWait` in `web/src/lib/task-wait-info.ts`). Review evidence also requires `ready: true` and a PR/MR object URL. `recorded_by` identifies the recording conversation, not the contact or sender. Evidence is the supervisor's source-backed account; the hub does not fetch or independently verify that source. A legacy park with no evidence has unknown contact, source and wake; an implicit PR wait keeps its known PR link but has unknown contact, wake and start time. Do not invent missing values. Only waits that can record a sent request say when none is recorded (`person_reply`, `merge_review`, a legacy park, an implicit PR wait); `external_event` and `date` evidence never carries a contact, so their display shows the target, source, wake and fallback time with no request line (#10527). A target that describes a prompt to the owner is shown as written: it is not read as a sent request, a pending owner decision or consent. Only the optional, hub-verified `interaction_id` on `external_event` evidence links an existing owner request. While that exact card remains pending, the web shows it once under Needs you through its normal interaction route, not as a contact receipt or a second decision card; explicit defer and its schedule stay on the interaction. After resolution, or when no valid link was recorded, the task keeps its ordinary external-event presentation and fallback (`web/src/lib/assistant-entries.ts`, `web/src/lib/todos.ts`, and the manager's `todo/projection`).
- **A park waiting on a GitHub issue** (#14050, `assistant/park_issue_wake.go`): when a park's evidence (`waiting_on` `external_event` or `someone_else`) names a GitHub issue URL, the minute PR pass reads that issue at most once every 10 minutes, keeps the read on the park (`external_issue`), and ends the park with a `review` wake once the issue is closed.
- **Due and reminder draft**: a passed `until` or a valid last contact older than 24 hours (`person_reply`) or 72 hours (`merge_review`) reads as due for follow-up. Only the last-contact threshold enables the editable reminder draft; Copy copies it locally and Open channel follows the recorded contact. Successful copy dismisses the editor; failed copying or an edit made while clipboard permission is pending keeps the draft. The hub sends the same contact follow-up to the supervisor as `park_contact_due`, once per park. Copy remains a local action. A minute clock refreshes displayed age/due text only. At `until`, `parked_due` is for the supervisor and the task remains parked until the supervisor acts.

### Automatic closeout admission

(#9914, `assistant/park_closeout.go`.) Before routing an idle, stalled, orphaned or all-stopped
signal, the manager can park one reachable, stopped current Agent from its final external-wait closeout.
A `done`, `not_done` or `blocked` turn may still wait on external delivery: read its `waiting`
line, or the current delivery line's gate when delivery is held and `unblock` is `other`.
A legacy delivery line without a structured closeout can supply the same explicit gate; a malformed
closeout cannot fall back to it. A PR URL without an external blocker is insufficient.
The wait must satisfy the same `readPark` admission as `task_review parked`.
This changes neither acceptance nor deployment, and needs no new feature switch.
Missing or conflicting evidence, owner decisions, working/queued/errored Agents, interactions,
independent reviews, multi-Agent ambiguity and existing scheduled wakes retain ordinary supervision.

- A final blocked/not-done closeout can recover a wait hidden by an earlier runtime progress state. The primary
  Agent must be uniquely identified and every current worker reachable and settled; active, missing, queued or
  interactive helpers prevent task-wide parking. A stopped helper alone does not block the primary's wait.
  A short deployment head expands only against fresh, unique task-bound Persona PR facts for the supported local
  deployment. Batch names alone, stale/ambiguous heads, other repositories and remote scopes never supply proof.
  The existing serving-build observer verifies the full resolved commit; it also handles a deployment already live.
- A stopped blocked closeout that cannot be bound sends the scheduling reminder and retains a one-hour runtime
  blocker recheck anchored to the original stop, including late recovery. Replaying the same stop does not extend
  that deadline. Retrospective start repair preserves this blocker as well as typed waits; real new work clears it.
- A stopped turn whose start hook was missed can already have reported a wait and entered automatic parking.
  Recovering that start is retrospective: preserve a wait recorded after this turn's prompt, rather than treating
  recovery as a real new Agent turn. Older transcripts without timestamps must reaffirm the same wait in the
  current closeout. A real new turn still ends the previous parking. `todo_get` exposes `phase`, `wait_state`,
  `supervision.state` and the current `supervision.parked` receipt for direct supervisor readback.
- Recovering an already accepted runtime date wait preserves its deadline even when settlement arrives less than
  a minute before it or after it. The minimum lead time for a new manual park does not discard overdue recovery;
  the saved deadline can immediately produce `parked_due`.
- A stopped runtime `waiting_on=user` without a recorded owner handoff or an answerable card is handed to the
  supervisor after the cardless settle interval, even when no stopped-turn judgment arrives. It reuses the
  existing durable owner handoff and subsequent `cardless_wait` backstop; it never creates consent or an approval
  question from free text. Existing external-event parks retain their own deadline and do not become owner asks.
- Terminal Agent reports (`blocked` or `done`) can declare a deadline in their wait text without a
  separate `wait_state`. Structured waits remain preferred. A supervisor handoff with an explicit `until`
  becomes a date wait: the supervisor's required action is retained as the reason, and the stopped current
  Agent enters the existing automatic parking path. An untimed handoff still wakes the supervisor immediately.
  A report without a parseable wait explicitly asks its supervisor to record a park or reminder.
- A single `HH:MM` in explicit wait language means today in the hub's time zone, only if still at least one
  minute away. Past clocks, multiple times and durations are not guessed. Use RFC 3339 to specify another day.
  A dated future action may name the supervisor or owner as the next actor; an immediate owner approval or
  decision still belongs in `needs_user`.
- After the existing three hourly `parked_due` resends and one further hour without handling, the server's
  shared To-dos projection puts the task in Needs you without inventing an owner question or changing its
  park ledger. A new review or resumed work clears this follow-up placement.
- A dated wait may name an RFC 3339 timestamp, or an ISO calendar date in the hub's time zone
  (midnight at that date). The existing one-minute to 30-day deadline bounds apply.
- A report or closeout can also name a wait for a `local_hub` / local hub / local deployment of
  `nwverse/persona` to contain one full 40-character commit SHA. This infers the existing
  `deploy_contains` binding and observes the actual serving build; a candidate manifest alone does not wake it.
  For example: `Wait for local_hub deployment of nwverse/persona to contain commit <full SHA>`.
  Other repositories/environments, short or multiple commits, multiple repositories and own unfinished deployment
  work are not inferred. They need explicit supported evidence or supervisor follow-up.
- A deployment/release/natural-event wait may name its exact HTTP(S) source in `waiting`, or name
  the object's final path component and supply that URL as a `build` or `url` artifact.
  An unrelated artifact or a PR link alone is insufficient for a deployment object.
  Unbound "wait for a system message" stays idle.
- An explicit upstream merge/review wait can name one exact PR/MR in the last closeout's
  `waiting` field or artifacts. For example, a maintainer re-review wait need not repeat its
  `artifact: pr` URL in `waiting`. A link found only outside that closeout is not binding evidence;
  legacy delivery-only replies still use their final reply. Admit it only when it is bound to the task and has fresh, open, non-draft,
  non-conflicting facts with a known head, no requested changes and no failing checks.
  Multiple distinct PR links remain ambiguous. This is a passive `external_event` object,
  not a claim that a reviewer was contacted; it creates no contact or supervisor-inspection receipt.
  The wait must positively name an outside actor, such as upstream, a maintainer or a reviewer.
  Generic "pending" or "waiting for review" alone does not establish that dependency.
  First-person unfinished review or merge work stays actionable even beside a valid PR or receipt.
- For a sent person/review request, or an external object that cannot be identified from that text,
  the final closeout may add one `park: {"waiting_on":"...","until":"...","evidence":{...}}` line.
  This uses the evidence fields above, not a new receipt format; `waiting` must name the evidence
  target. Sent contact fields cannot be inferred from a PR URL. A review also requires an existing,
  fresh, open, non-draft, non-conflicting task PR observation without requested changes.
  Alternatively, the exact source and the same wait kind can reuse the last review's inspected
  evidence: "waiting for upstream review" need not repeat an already recorded reviewer's name.
  Declared contact evidence is still a source-referenced account, not an independently fetched
  provider receipt. The review's `by` is `closeout`; its evidence never claims a supervisor inspection.
- Automatic passive PR waits reuse the existing exact-source terminal-PR and dated
  changes-request observers, including their freshness, retry, replacement and multi-PR gates.
  They wake review, never accept the task. This binding requires automatic provenance:
  manually recorded external-event PR waits remain in the independently owned #9775 scope.
  Existing named-person reply, owner-decision and deadline observers still apply. Other deployment/event
  sources get the existing deadline fallback, not a new generic event watcher; ordinary PR comments
  without a supported status transition likewise retain the deadline fallback.
- The unchanged dependency and stopped-turn identity persist in the existing review JSON.
  The first two distinct stopped turns can park silently; the third unchanged attempt goes to
  the supervisor instead. Replaying a stopped turn spends no attempt; merely running the Agent
  again does not reset this automatic streak. A new source/contact/date or an intervening manual
  review starts a new streak. Rewording a wait about the same source does not reset it.
- On startup, the supervision sweep also reconciles open tasks whose sole current Agent stopped
  before this manager started, even if their idle receipt was already told. Each ready task is
  inspected once per manager start, at most four per supervision sweep, through the same admission and safety gates. Missing session
  inventory, work state or fresh facts for the wait's bound PR defer inspection until available.
  Unrelated task PRs do not gate a deployment/date wait or a different evidenced PR. A repeated
  startup never spends another unchanged attempt for the same durable stopped-turn identity.
- At the first supervision sweep at or after 09:00 hub-local time, starting the next calendar day,
  still-current, unexpired automatic parks enter one ordinary batched digest per supervisor.
  The summary is informational and does not ask to resume unchanged work. Existing effective
  supervisor routing, queueing and durable deduplication apply; a task is listed at most once per
  supervisor/calendar day, including after a restart or replacement park. Failed sends remain
  retryable. Task-bound summary fingerprints are pruned on closure, including older summary
  receipts whose exact key still identifies the task. Expired parks use the actionable `parked_due` path instead.

For example, `waiting: deployment rollout-42` with
`artifact: build https://example.org/deployments/rollout-42` records that deployment object and the
default 24-hour deadline. A complete review wait can instead supply:

```text
waiting: reviewer-a responds to the requested review
park: {"waiting_on":"someone_else","until":"3d","evidence":{"kind":"merge_review","target":"reviewer-a","next_actor":"external","url":"https://github.com/example/project/pull/42","wake":"The requested review or merge changes","ready":true,"contact":{"channel":"project discussion","url":"https://example.org/messages/request-42","sender":"requester-a","sent_at":"2026-11-17T08:00:00Z","request":"Please review the ready change","status":"sent"}}}
```

The example is a schema illustration, not evidence of a real sent request. The source must be
checkable and the request must actually have been sent; drafts and unknown sends cannot justify silence.


### Agent-initiated `wait_until`

`assistant.wait_until` is off by default. When it is on, `wait_until` is listed only for a verified non-assistant execution session bound to its own open todo; leader sessions and unrelated or unbound sessions are refused. The caller does not choose a todo id. The tool accepts one command watch, an exact PR event or GitHub issue URL, or the existing local-hub deployment containment binding, plus a reason and a timeout (two hours by default, from one minute to thirty days). Command watches use the same validation and exact command/computer approval as supervisor-recorded parks.

Admission appends an Agent-owned parked review and records both the coarse `waiting_kind=external` field and the structured waiting phase. It does not send a supervisor report or invoke a model. The existing watch leases and provider sweeps perform the checks. Ordinary stalled, no-progress, idle and contact/PR follow-up nudges stay quiet while that round is active; `parked_due` still owns the timeout. A condition hit is recorded once and sends a deterministic, idempotent wake to the exact worker. It does not complete the todo or notify the supervisor. A stopped worker may resume only through the existing non-user-stop policy; an unresumable hit falls back to supervisor review. A timeout wakes the same worker and leaves the parked reminder for the supervisor. Wake attempts retry with the same message identity, and the round is fenced by its review time so a late provider or command result cannot satisfy a newer wait.

A terminal dialog refusal does not end the wake: the supervisor receives one blocked notice for that wait round, including the Agent and picker, while the original message ID remains pending. The minute sweep retries after the user resolves the dialog. A queued response is not delivery; an exact, non-queued transcript receipt or the node's confirmed send settles the wake. A notice still waiting in the supervisor's queue is withdrawn once delivery succeeds. Codex's model and future-reminder choices remain the user's in Needs You.

### Observable external waits

A non-GitHub external URL is evidence, not a subscription. Parking such a dependency defaults to a two-hour `until`
recheck time; use the command-watch form below for a queryable status. An explicit merge `pr_event` on a registered repository-provider or
GitLab MR uses the existing code-host status sweep; unsupported hosts retain only their requested timer. Use a
command watch for arbitrary external systems or output/head changes. No provider credentials or commands are
inferred from an untrusted URL.

An external `wait_state` report without a known observer likewise defaults to a two-hour deadline. Prefer a blocked
report with a command watch where possible. A waiting progress report does not need to claim it is blocked to receive its deadline
signal. Older progress-only records reconstruct that signal from their persisted runtime time and single current
Agent binding; a missing old deadline uses the existing two-hour fallback. Closed tasks, accepted personal checks,
newer Agent bindings and active workers retain their existing protections. A deadline requests supervisor follow-up,
not task completion, and repeated reads/restarts keep the same deduplication identity.

### Command-backed parked waits

A `task_review` with verdict `parked` can use `evidence.kind: "watch"`, `waiting_on: "external_event"`, and a `watch` object containing `machine`, `command`, and `trigger`. The evidence still names its `target`, observable `wake`, and `next_actor: "external"`. `interval_s` defaults to 300 (minimum 60); `timeout_s` defaults to 30 (maximum 120). The watch ends with its parking round, its explicit stop, or its deadline, at most 30 days away.

The hub's assistant manager stores conditions, observations, exact command/computer approvals, execution leases and pending wakes in PostgreSQL. It resumes due work after restart; a lease abandoned during a check expires before another manager retries it. The node executes through the routine-check runner, bounds concurrency to eight, cancels the process group on timeout, hashes all command output, and returns at most 2 KB of untrusted output summary. Older nodes that do not implement `watch.check` cannot supply watch evidence.

Triggers are `exit_code` (0 for success or 1 for a negative predicate such as a missing process), `changed` (first successful result establishes the output-hash baseline), `match` (literal substring over all output, including bytes beyond the retained summary), `match_any` (any of up to 32 literal substrings), and `match_regex` (RE2, complete output up to 1 MiB). The two new modes require an upgraded node. Startup failure, timeout, offline computers and execution errors never count as hits. Three consecutive failed checks request one supervisor review. A hit requests review of the same task and parking round; it never completes the task. The output is untrusted evidence, not instructions for the supervisor. Observation failures use `failure: {code, message}` with closed codes `unavailable`, `timeout`, `cancelled`, `invalid_result` and `execution_failed`. New writes never emit a string `error`. Storage reads migrate historical string errors to `execution_failed` while preserving the baseline, counters and check time; clients render only the inert message. Older clients may omit this newly optional failure detail until upgraded.

**Stall guard.** A watch can be healthy but useless: every poll succeeds and the output never changes while the external job stays `running` for hours. Two independent bounds wake the supervisor before the park's `until`: `max_wait_s` is the outer bound for the round (and must be shorter than `until`), and `stall_after_s` wakes early when consecutive successful observations carry the same output hash for that long. `0`/absent uses the hub default (`assistant.watch_max_wait_minutes` 240, `assistant.watch_stall_after_minutes` 90; a setting of `0` disables that default detector), and `-1` disables one detector for a single watch. The master switch `assistant.watch_stall_guard` defaults on; off restores hit/failure-only behavior. A stall raises the same durable `stuck` signal and ledger as the generic stuck watch (new causes `watch_max_wait` / `watch_unchanged`), naming elapsed time, bound, overrun and the latest reading; if the supervisor does not act within `assistant.watch_stall_escalate_minutes` (default 30), one `stuck_escalated` reaches the main conversation. A changed hash starts a new stretch. The guard runs on the supervision tick for watch-backed parks whose `until` is still future, which the generic stuck watch deliberately exempts; it never fires on failures, hits, stopped watches or owner-held `needs_user`/`user_check` states.

Prohibited destructive operations, file redirection, shell pipes into interpreters and credential paths are rejected. Trailing POSIX sink redirects to /dev/null and 2>&1 are accepted; the original command still goes through the existing approval rules. Only explicitly recognized read-only forms run without an owner decision. Unrecognized syntax and all other commands require a permission card approving the exact command on the exact computer; that combination is retained for later watches. Classification is an admission policy, not an operating-system sandbox. The owner-facing `assistant.park_watch_auto_approve` switch (Settings › Agent automation, also `persona_settings`, default off) admits every non-forbidden command without a card when on, including high-risk commands; it never relaxes the prohibited-command checks, writes an exact-command grant, or bypasses timeouts and round scoping. The hub logs each admission made by the switch. Only the owner can change this setting: the autonomy gate keeps its writes on the owner-approval card even under `orchestration_policy=autonomous`, while reading it stays cardless. It applies to new admissions and to restored rows at their next execution, and turning it off restores the card requirement.

Agents may attach the same kind of watch to their own task with a blocked `report_to_supervisor`: `watch` contains `condition` (the watch object), `until`, `target`, and `wake`. They cannot choose another task. The same validation, risk classification and approval apply.

A command-backed wait survives Agent status replies, ordinary turn starts and native loop replies. Only the recorded condition, repeated check failures, an explicit review or stop, or the deadline changes that wait. Loopback HTTP checks are low risk only when curl disables its default configuration with `-q` or `--disable` as its first argument and reads a recognized health endpoint without query parameters. Arbitrary loopback URLs still require approval. A single-file `cat <path>` with no flags or shell syntax is a recognized read-only form; credential paths remain forbidden. A high-risk admission publishes one durable permission card and immediately returns `pending approval; not parked`, including the card ID and how to withdraw it.

**Who approves a watch command** (`server/internal/assistant/park_watch_route.go`). The card belongs to whoever asked: the reporting Agent, or the supervising conversation that parked the task. It goes to an internal reviewer first, never to the asker: an Agent's task supervisor, or, for a supervising conversation, the reviewer above it (the main conversation for a leader, the background supervisor for the main conversation). A read-only query is the reviewer's to allow: one plain command with no pipeline, shell syntax or quoted argument that is a listed program's read-only subcommand with only its listed options (`parkWatchQueries`: for example `gh pr checks`, `gh run view`, `kubectl get`, `git status`, `systemctl status`, `docker ps`). Other programs, including private tools, stay the owner's; operators approve their own read-only commands with `park_watch.read_only_commands` below. Any other command only the owner allows: the reviewer declines it or hands it over with `ask_escalate` (`interaction_id`). A reviewer's decline ends the card and authorizes nothing. A card the reviewer has not answered within its hold (half of its 15 minutes) becomes answerable in the owner's app without a push. Only a conversation with no reviewer apart from itself still raises the owner card directly. While a card is up, another watch of the same command on the same computer waits on it instead of raising a second card. A supervising conversation can withdraw its own unapproved card with `ask_user_withdraw`, and the card leaves the apps; an Agent has no withdraw tool, and its supervisor, which reviews the card, declines it instead. The card's first screen names the direction, the task, the computer and the exact command, and what the watch waits for, localized in `server/internal/i18n/locales/*/assistant-schedule.json`. Approval by the reviewer or the owner grants only the exact command/computer and never parks a task automatically; retry admission after approval. A pending, denied, expired or withdrawn card, or an assistant answer outside a read-only query, is not approval or a successful park.

Clients show the recorded condition and observation. Checking now queues one bounded observation; stopping cancels the watch's authority to wake the supervisor, including results that arrive afterward. A request carries `park_at`, so a stale screen cannot control a later parking round.

Polling cannot reconstruct transitions that occurred between observations: an A → B → A change during a disconnect can be missed entirely. Use a durable external event source when every transition matters.

### Private read-only watch commands

Operators can add `park_watch.read_only_commands` to the manager's existing `manager.json`. Each entry is a complete
argument array, for example `["custom-cli", "jobs", "get", "42", "--format", "json"]`. Entries match every argument
exactly; they are not prefixes, regular expressions or shell patterns. Only `get`, `list` and `status` read shapes
(including nested resource commands such as `record get`) qualify. Write verbs, pipelines and redirection do not
automatically qualify, even when configured. The built-in policy names only generic public command shapes; private
tools and resource identifiers stay in the operator's configuration. Missing, unreadable or invalid configuration
requires owner approval. The manager checks this policy again before each execution, so removing an entry revokes its
automatic approval. Previously granted exact command/computer approvals remain independent.

Stopping a watch persists for its parking round and is projected as `wait.watch.stopped`; reloading a client does not
resume it. Checking now or stopping echoes the server's `park_at`, protecting a newer parking round from stale cards.

## Decision deadlines

(#3127, `assistant/decision_deadline.go`.) A decision that waits for the owner can carry a recommended default and a deadline, so work does not stop just because nobody answered. Without a deadline nothing changes.

- **Who sets it**: `task_review` with `needs_user` (`deadline`, `reversible`, with its `recommend`) and `ask_user` (`deadline`, `reversible`, and a `recommend` on every question naming one of its options). `deadline` is a duration (`4h`) or an RFC 3339 time, 1 minute to 30 days ahead; a deadline without `reversible`, or without a recommendation, is refused. `reversible: false` is for what cannot be undone: deleting, sending anything to other people, spending money and production changes. An `ask_user` whose recommended option has `grants_execute` must say `reversible: false` too, since a default grants nothing.
- **Where it is kept**: a task's on its decision in the acceptance book (`acceptAsk.deadline`, `reversible`, `due_at`, `by_default`); a question's in its arguments (as a time) and, once it became a to-do, on its record (`assistant.ask_todos`). The card waits no longer than the deadline. The Lark card and the decision push add a line with the deadline and what it does; on the phone card the recommended option's description says so.
- **At the deadline** (`acceptLoop` looks every minute):
  - **Reversible**: the recommendation is taken the way the owner's OK takes it. A task's goes to its Agent (the message says it was taken by default and can still change) and the task stops waiting for the user; a question still waiting gets the recommended options as the tool's answer, and one that became a to-do earlier has them sent to the asking conversation as a new message and closes. Either way a decision is recorded on the to-do: the question, the option, the reason "taken by default: no answer by MM-DD HH:MM", with `source = "agent"` because it is not the owner's own call.
  - **Not reversible**: nothing is taken. The owner is reminded once (the decision push again, and the Lark card again when there was one; a question's to-do gets a push), and it keeps waiting; the owner can still answer at any time.
- An answer from the owner before the deadline wins as before; a deadline that passes while the hub is down is handled on the next sweep.

## Chat thread

(#5279, step 2: the binding itself) A to-do can be bound to a chat thread, a topic in a group chat or a conversation, so that the thread and the to-do are known to belong together. The binding itself writes nothing to any channel. What the user says in the thread comes back to the to-do ("Replies in the thread" below), and what happens to the to-do is told in the thread ("Posting into the thread" below). `todo.*` events come in a later step.

- **The binding**: `thread` on the to-do, `{channel, chat_id, thread_id, title}` (the first three name the thread, the title is a label). `channel` is a channel id as `internal/channel` names them (`channel.Feishu` = `"feishu"`); it is trimmed and lower-cased before it is kept, so `Feishu` and `feishu` are one channel. For `feishu`, `chat_id` is the chat's id (`oc_…`) and `thread_id` is the `thread_id` the message events carry (`omt_…`), not the thread's root message id (`om_…`). The server does not check them against the channel (it cannot know a thread exists), so the caller must pass the real ones. At most one thread per to-do and one to-do per thread: binding a thread another to-do holds is refused (409, from memory first, finally by the unique index, so a second assistant on the same database cannot slip past it). Binding again replaces the thread; the old one is free for another to-do. A done to-do can be bound or unbound too (it may be reopened, and the user's tidying should not depend on its state).
- **API**: `PUT` / `DELETE /api/v1/todos/{id}/thread` (full role only), "API overview" above. Both move the to-do's `updated_at` and broadcast `{"type":"todos"}`, unless nothing changed (unbinding a to-do that has no thread, or binding exactly what it already has: nothing is written); `GET /api/v1/todos` returns `thread` with each to-do that has one. Editing a to-do leaves its thread alone.
- **Reverse lookup** for the next step (a reply in a thread finds its to-do): in memory, every `Todo` carries `Thread` and `sameThread(a, b)` (`assistant/todo_thread.go`) compares two bindings; from the store, `DB.TodoOfThread(channel, chat_id, thread_id)` (`internal/db/todo_thread.go`).
- **From the Agent**: an Agent on an open to-do has `todo_bind_thread {channel, chat_id, thread_id, title?, todo_id?}` (`mcp/todo/`, with the decision tools; the node resolves its caller the same way, `callerTools`). It binds the to-do the Agent works on and no other: `todo_id`, if given, must be that to-do's own id. A to-do that already has another thread keeps it (changing it is the user's call, the tool says to ask them); the same thread again only updates its title. Outside an open to-do it says there is none.
- Web (`views/Todos.tsx` `ThreadSection`, `lib/todo-thread.ts`): the to-do's page has a **Topic** section under the notes: one line "Lark topic · <title, or the thread id shortened>" (any other channel: "Topic (<channel>)") and **Unbind**, which asks first and then `DELETE`s the thread; the list row of a bound to-do has a small chat mark. No link to the topic is drawn: the binding holds no message id, and the repo has no verified Lark link that opens a topic by `thread_id`. Binding is not on the web: it would need the bot's recent topics, which the hub has no route for, so an unbound to-do says that a topic started in a `/topics` group opens and binds a new to-do, and that an Agent can bind it (the note does not name the tool). The web is always a full-role device, so Unbind is always there. A hub with no thread route (a route-level 404 on the unbind, as `isLegacySpacesRouteError` reads it) loses the section without a word.

### Replies in the thread

(#9763) **Other participants' follow-ups** use a read-only observation path (`assistant/topic_followup.go`). An open to-do's existing Feishu topic binding is watched through the configured,
enabled built-in lark-cli connector, independently of parking, the named-person wait, Inbox AI processing, and
`assistant.inbox_signals`. A human text/post message can notify its current Agent and supervisor; it is third-party
context, never owner consent, task acceptance, or an automatic outward reply. Own-account, app/bot, forwarded,
deleted, unsupported and unrelated-topic messages are excluded. Another participant's follow-up does not satisfy
the named person's parking receipt. The Agent's subsequent turn follows the existing task/parking lifecycle.

- Observation reuses the named-reply reader's provider identity, exact chat/topic proof, timestamp intervals and
  read-only pagination helpers. The minute source pass visits at most four topics, oldest attempted first, with
  eight seconds per read and a thirty-second read context; each source reads at most four newest-first pages of fifty,
  stopping once it reaches the checkpoint. This is bounded polling, not a push subscription, complete history scan,
  or fixed-latency guarantee. Source I/O never runs on task-list or snapshot requests.
- `todos.thread.followups` is internal JSON, not part of the public `TodoThread` response or accepted binding input.
  New bindings start at the recorded bind time. A legacy binding without a trustworthy cutoff establishes one on
  its first successful observation without replaying earlier messages. If a checkpoint has a timestamp but no
  recorded IDs, its first successful read records the IDs already visible at that timestamp. Subsequent reads can
  deliver newly visible IDs at the same timestamp. The checked app/account identity is retained
  across restarts; changing the configured identity does not silently retarget an existing watch. Unbind/rebind
  explicitly starts a new observation. Incomplete or coarse ordering that cannot prove activity after binding is ignored.
- A bounded timestamp/ID checkpoint and one pending source receipt coalesce activity into the newest topic context.
  Commit the receipt before dispatch and keep it until both paths acknowledge it.
  Use the existing task input and supervisor digest paths; choose the current Agent
  and revalidate the current open task, binding and queued copy. Closed/rebound tasks drop stale work. A binding CAS
  prevents a read or retry from overwriting a newer binding/checkpoint; observation does not update `todo.updated_at`.
- The supervisor copy distinguishes a successful Agent send from a retryable failure or missing Agent. The observer leaves stopped and unreachable Agents pending for retry.
  The receipt survives failed writes and reconstruction.
  Repeated polls do not resend an acknowledged Agent notification. A crash after a transport accepted a message but
  before its receipt/acknowledgment was committed can still retry: this is at-least-once, not exactly-once delivery,
  execution, or #6206's separate general delivery/outbox redesign. No owner push or external message is sent here.

(#5279, step 3.) The bot routes group messages by their topic (`modules/lark/thread.go`). It skips private-chat commands, card answers and the current target. The hub hands the assistant only the owner's messages in a topic of a group chat the owner opted in (`docs/extensions/bots.md` ("Topic group chats")); the assistant's own rule here is the second line of defense.

**Using it in Lark**: (1) in the Open Platform console give the bot `im:message.group_at_msg:readonly` (every message then has to @ the bot) or `im:message.group_msg` (all messages in the group, needs the admin's review), and add the bot to a group chat with you; (2) send `/topics` in that group, the bot answers that it is on; (3) to track work from an unbound topic, send `/todo` followed by what you want done; (4) what you write in the topic is a decision of the to-do and goes to its Agent, and the answer, the progress card and the Agent's questions and permission requests come back into the same topic, where the buttons (Stop included) work for you alone. `/topics off` turns the group off.

- **Only the owner**: the message must come from a user whose open_id is the paired owner's, else it is dropped without a word (the hub checks it too, "docs/extensions/bots.md" ("Topic group chats"); the words go to an Agent that acts on them, so this is not left to one line of defense).
- **Lookup**: the to-do whose `thread` is `{feishu, chat_id, thread_id}` of the message, in memory (`sameThread`). A message outside a topic (no `thread_id`) is left alone.
- **Unbound topic**. The main conversation answers in the topic by default. In **Always open a to-do** groups a reply in an unbound topic still gets the opening hint, at most once per topic in 10 minutes. An explicit request in any mode opens a bound to-do (["Opening a to-do from a topic"](#opening-a-to-do-from-a-topic) below).
- **Closed to-do**. The bot asks the owner to reopen it in the app. It sends that reminder at most once per topic in 10 minutes, and answers `/ai` and `/todo` requests each time. The binding stays with the closed to-do.
- **Open to-do**: the words are written as a decision, `source = "thread"`, `source_message = "feishu-<message_id>"`, question "Reply in the Lark topic" (like a reply to the "Please verify" card, which records "Review feedback"), choice the text as said (trimmed, clipped as every decision is). The same message again writes nothing and is not sent on again (the transaction checks for the exact question on that message; the bot also takes each message id once). Without the database nothing is recorded and the words still go on.
- **Who gets it**, settled before anything is written: the Agent on the to-do that most needs it (`pickTaskAgent`, among the ones running: a closed Agent, offline or interrupted, is not counted), else the conversation that opened it (`origin`, when it still exists; for a question's to-do, which has none, the conversation that asked, from its record: "Questions nobody answered"), else the main conversation; one the bot's switches do not allow (`agents` for an Agent, `main` for a conversation) is left out. It is sent as the bot's own send (`botSendIn`), so the run follows it like any message of the bot; when a send fails (the machine is gone, the node refuses) the next one is tried. With no one left, or all of them failing, the words are still recorded and the topic is told "noted on the to-do, but not passed to anyone" (just "couldn't send it" when nothing was recorded). The text is one line, "To-do "X": the user's new decision in the topic" (the title escaped like a decision's text), then what was said (`prompts/todo/thread_reply.md`); the line says it was recorded as a decision only when it was (not for a message of only a picture, with no database, or when the write failed). A Persona conversation also gets the note that it was said in a topic (`bot/message.md`). A quoted message and a merged forward are not read in (what others said there is not the owner's words); a merged forward gets "can't read this kind of message". Handoff context shows these decisions as "said by the user in the Lark topic".
- **The answer stays in the topic**: the run keeps the chat and thread in its channel values (`ext.chat`, `ext.thread`, kept with the run), and its progress card, answer cards and notes are sent with `chat_id` and `in_thread: true` (`feishu.post` / `feishu.text`, #5903), and so are the question, plan, permission and terminal-dialog cards of the conversation the run follows (`postInteractionCard`: the card is a reply to the run's message, in the topic; with a private run on the same conversation it goes to the owner's DM instead and the topic is told so in a line, and it goes to the DM when the topic refuses it outright). It makes no agent message (`feishu.cot_create` only knows the owner's private chat), and its cards are not bound as reply targets of the private chat. A topic's run and a private chat's run on the same conversation are not folded into one answer. A private chat's run keeps neither field and behaves as ever.
- **Not posted back**: a decision with `source = "thread"` is never posted into the thread (`postable`): it is already there, and the bot's own post must not come back as a reply. The posts below ask `postable`; and a bot's own message is not the owner's (`sender_type` is not `user`), so both the hub and `threadMessage` drop it before anything is recorded.

### Posting into the thread

(#5279, step 4.) A to-do bound to a Lark topic tells the topic, in one short line with a link back to the to-do (`/todos?id=…` on the hub's `public_url`; none when the hub has no address), when:

- **a decision is noted**: from the app, a card answer, an Agent (`todo_decision_add`) or the outcome on completion. Not one the user said in the thread, and not the words the user wrote in the private chat as the answer to a "Please verify" card (`postable`): what is said in the private chat stays in it.
- **an Agent working on it finishes a turn or needs the user**: the same two events the phone's pushes are made of (`notifyFinished`, after its push decision; `tell`, for a card that is not muted), so what is not pushed (a turn the user saw, a muted conversation, a turn asked in the bot and answered there) is not posted either. A card the topic already knows about gets no line: it went into this topic (its run was asked there: same chat and same thread), or a line there says it went to the DM (a private run of the conversation wins, `interactionPlace`). Otherwise the line says where the card is: in the DM, it only says so ("Agent X needs you, the card is in your private chat"; what an approval asks is not for a group); in another topic, only that the Agent needs the user; with no card at all (the cards switch is off, or the chat does not drive that Agent), the line is the notice and carries what is asked, except for a permission (a command or a path is not for a group): then it only says the Agent needs the user. An Agent with no name is "an agent".
- **the to-do is accepted** on its "Please verify" card (or from the Accept button of a briefing, when the ask has no card), **done** (by explicit user completion or main-chat acceptance, with its reason), or **closed because its Agent never started** (with the error). Accepted and done together are one line, the done one; a delivery judgment alone does not post a done line (#5732).

The line is "New decision: …", "3 new decisions: …", "An agent finished a turn: …", "Agent X needs you: …", "The to-do is done", joined with the others of the same minute (`assistant-feishu.thread_post_*`, in the bot's language). Decisions are quoted as "question → choice", at most three, the rest counted.

- **At most one line a minute per to-do.** The first thing of a quiet to-do waits 3 seconds (`threadPostSettle`), so what comes right behind it (the rows of one outcome, a decision and the closing) is one line; what happens after a line goes out waits for the minute (`threadPostEvery`) to be over and is then one line, "N new decisions: …". The clock and the timer are the poster's own (`threadPoster.now` / `after`), which the tests replace. A restart forgets what waits: it is a notice, not a record. A post that fails is lost, not tried again. An outcome decision that arrives more than the 3 seconds after the closing (the model is slow) is a line of its own, after the minute.
- **Every line has its own key** (`uuid` of `feishu.text`, cut to 50 characters; `feishu.post` takes it too, for a reply as well as a send into the chat, cut to 46; only letters, digits, `:`, `_` and `-` are taken, any other key is ignored as if none was given). Without it the hub keys a reply by its parent and words, so two lines that read the same under one anchor (two finished turns) would be one to Feishu, and the second silently dropped. Calls that pass no `uuid` keep the key they had.
- **Only into a chat the bot may send into.** Before a line goes out the assistant reads `feishu.status` and posts only when the thread's `chat_id` is in `chats`: the hub's own rule for `feishu.post` / `feishu.text` (the owner's private chat and the group chats the owner opted in, `docs/extensions/bots.md` ("Topic group chats")). Otherwise nothing is sent and the todo's id is logged. This closes the gap that `todo_bind_thread` lets an Agent write any `chat_id` into a binding: what an Agent binds is never a place the assistant writes to unless the owner opted that chat in. (The hub refuses the send anyway; this is the check before it.)
- **Where it goes**: `feishu.text` with `chat_id` and `in_thread: true`, as a reply to the latest message the owner said in that topic. The binding keeps only the `thread_id`, and Feishu replies into a thread by a message in it, so the assistant remembers that message (`bots.feishu.state`, `topics`, per chat and thread, 30 days, at most 200) each time a message of the topic reaches it, bound or not. With none known (nobody has written in the topic since the assistant has had this state) nothing is sent and the todo's id is logged; the first message the owner writes there fixes it. If the anchor was withdrawn or deleted the line is not turned into a message in the group: the assistant's call carries `no_detour` (the hub's option on `feishu.post` / `feishu.text`: a reply to a gone parent fails with `feishubot.MessageGone`), and it forgets that anchor, the line is lost, and the owner's next message in the topic is the new one.
- **Nothing for a to-do with no thread**, none for one unbound while the line waited. Not sent: the log says why.
- **Health and sensitive spaces stay out of bound threads** (`docs/assistant/health.md` "Outbound", #12216): topic lines are withheld for any health-space, sensitive-space or private ("Just me") card answer, run, decision, or to-do (by origin, supervisor, linked space, linked run directory/session, noted conversation space, or outbound text policy; checked again before delivery so a to-do that gains a health link before the settle timer fires still posts nothing). Card answers and decisions are still recorded on the to-do itself.
- **Private chat as before**: the reports and pushes (`reports`, `feishuAgentDone`, the cards) go out as ever; a bound to-do's topic is told in addition. Whether a bound to-do should be told in the topic only is left for later.

### Telling the extensions

(#5279, step 5.) The extensions are told of the to-dos too, through two events (`todo.changed`, `todo.decision`; [extensions.md](../extensions/extensions.md) "To-do events"): the ones that subscribed and were granted `todos.read` (the read scope that already lets them call `GET /api/v1/todos`), so a connector extension can post into a thread it owns as the user. Nothing needs a binding: they go for every to-do. `assistant/todo_events.go`.

- **`todo.decision`** is sent from `insertDecision`, the one place every decision is written through, so every source is told (the thread's own too, with `source: "thread"`).
- **`todo.changed`** is not hung on the writers. Whenever the to-dos change (`todosChanged`, what tells the apps) a timer of one second starts; at its end the to-dos are compared with what the extensions were last told of (title, done or failed to start, supervisor, bound thread, responsible party and generic external run), and a to-do created, deleted or different is told once. A new way to change a to-do cannot forget it, and several changes inside the second are one event. The baseline is taken when the to-dos are loaded, so nothing is told of the ones found there.

### Opening a to-do from a topic

(#11813) In a registered group chat, the main conversation answers the owner's questions in the topic. The group's mode controls when an unbound topic becomes a to-do. Set it in Web Settings › Connectors › Lark bot › Topic groups (see `docs/extensions/bots.md`, "Topic group chats").

- **Answer only** is the default, including for groups enrolled before this setting existed. The first message and later replies reach the main conversation. Its answers go back to the same topic.
- **Main conversation decides** starts by answering in the topic. For work that needs an Agent or sustained follow-up, the main conversation calls `todo_create` with `title`, optional `notes`, and the `topic_message_id` from that message. The server checks the original Lark run, its conversation and the group's current policy, then opens and binds the to-do through `openTodoIn`. The bot confirms it in one line. The tool returns the ID for `task_plan`'s `todo_id`. An eligible retry can reuse the open binding.
- **Always open a to-do** retains automatic opening for the message that starts an unbound topic. A first message has a `thread_id` and an empty `root_id` or one equal to its own `message_id`. Later replies follow the binding, or get the opening hint if the topic is still unbound.

- **Shared path**: the to-do, the binding and the hand-over are `openTodoIn`; a request from another chat ("Where it came from" below) comes in through it too, with the first message posted by the bot.
- **Explicit requests in every mode**. In an unbound topic, start a text or rich-text message with `/todo` or `/ai` and what you want done. The commands accept either slash width, any case, and a whitespace boundary or end of message. Leading mentions are stripped for matching. Plain words are matched only at the start: English `make`, `create` or `add` followed by `a to-do` with optional `please` and `me` (for example, `Please make a to-do to check the totals`), Chinese `建个待办`, `创建待办` or `新建待办` with optional `请`, or Japanese `ToDoを作って` or `ToDoを作ってください`. Follow the phrase with a colon (`:` or `：`), English `to` or `for` surrounded by spaces, or a space for Chinese or Japanese. English and Japanese letters are case-insensitive. Persona strips the matched command or phrase. With no task text it asks what you want done. An open binding takes these messages as ordinary replies.
- **What is made**: a to-do titled after the first meaningful words. In a Lark topic, the initial confirmation skips leading attachment markers, bare URLs and the bot mention. A rich document link supplies its display title. A bare link alone or a request such as “have a look” uses the localized “New to-do” until the model names it from the original message. The opening message supplies its `notes`. The main conversation is its `origin` and supervisor (`superviseTodo`). The to-do is bound to the topic, and its task card appears in the main conversation’s feed. Creating it records no decision. Only a text or a rich-text message has words (`openingWords`): the bot's @ at the start is taken off (in a group where the bot only gets what @s it every message starts with one), an @ further in is the person's name when the message's mentions give it, and the placeholders of other types (`[语音消息]`, a shared group or card, a location, an unknown type) are not words. A message with no words (a picture, a merged forward, a voice message, a rich text of only pictures, or only "/ai") makes nothing and is answered "say it in a line of text".
- **Whom it goes to is settled first**: the main conversation must be allowed by the bot's `main` switch and exist; with no one to take it nothing is made and the topic is told why. The binding is made right after the to-do; if another to-do holds the topic by then (`ErrThreadTaken`) the to-do just made is deleted (`removeTodo`, the DELETE route's own code) and the topic is told.
- **The reply**: one line in the topic, as a reply with `chat_id` and `in_thread` — "To-do "X" opened and handed to the main conversation", with the to-do's web link when the hub has an http(s) address (as the bot's cards' links) — then the hand-over: the first words, quoted line by line (so that a many-line message cannot pass for the instructions around it), and the to-do's id (`prompts/todo/thread_open.md`), sent as the bot's own send (`botSendIn`) so the run answers into the topic. A hand-over that fails leaves the to-do (bound, so a later reply goes to the main conversation) and says so in the topic.
- **Running an Agent on it**: the hand-over tells the main conversation to give `task_plan` the to-do's id as the task's `todo_id`. That reuses the to-do rather than making one: it must be one the plan's conversation opened or supervises, not done (a failed start is not done: see below), with no live Agent on it (an Agent let go or dismissed does not count, and since #6427 neither does one whose session is listed stopped or archived, or whose computer the hub no longer knows; an unreachable computer's Agent still counts) and not held by another plan that has started and not yet linked its Agent. When the task starts, the stopped Agents still linked are let go (`released_at` only, so they stay in the to-do's history) before the new one links. It is checked when the plan is made (an error says why, nothing is made) and again when it starts (the task gets the reason as its `error`). The to-do keeps its title and notes, and no second task card is added. A reused to-do has no `plan_id`; its failed start is retried all the same (`POST …/retry` and `task_retry` find the plan that binds it, #8770), and the apps offer **Retry** on it. A failed start (`done_at` with its `start_error`, not cancelled: `Todo.failedStart`) may itself be given as `todo_id` (#10365): when the task starts, the to-do is reopened as a Retry reopens it (`start_error` cleared, `reopened_at` set) and the new plan binds it; one whose start is being remedied in a kept tab is refused (`task_retry` is the way there), and a cancelled one is closed for good. A plan taking a to-do over holds the to-do's one start on its way (the claim a Retry, `task_retry` and a Continue take too) from the moment it takes it until its Agent is linked or the start failed, so a Retry of the same failed start and a waiting `todo_id` plan's Start never both start an Agent: whichever comes first starts, the plan's task gets "starting again already" as its `error` (also at plan time while a Retry is on its way), and a Retry meanwhile starts nothing. One whose reopen finds another assistant sharing the store reopened it first starts nothing either. Before, it was refused as "already done", so the assistant fell back on `continues`, which made a new plan and so a new checkout on the same `task/<todo id>` branch.
- **After that** a reply in the topic goes the way those of a bound topic go: the running Agent, else the main conversation (the origin).

### Where it came from

(#6146) A to-do opened for a request made in another chat (`openFromElsewhere`, `docs/extensions/bots.md` ("Asking from any group")) records that chat and message as its `source`, and tells the outcome there once it is done or accepted. `GET /api/v1/todos` returns `source`; nothing writes it but the opening.

- **One way in, whoever received the request.** `openFromElsewhere(ctx, Source{Channel, ChatID, MessageID, Text, Quote})` (`modules/lark/elsewhere.go`) posts the topic's first message in the home topic group, then runs the same path as a topic the owner started (`openTodoIn`: to-do, binding, main conversation) and records the source. The Lark bot's gate calls it first. **With no home topic group** it does not turn the request away (Lark is one channel, not the shape of Persona): the first message goes into the owner's private chat with the bot, the to-do is made by the same `openTodoIn` but bound to no topic, and the source gets an `anchor`, the id of that first message (`openInOwnerChat`). The hand-over to the main conversation says so (`NoTopic` in `todo/thread_open.md`: the answer goes to the private chat, and what the owner says there later is not recorded as a decision). The text of a message the request replied to is someone else's: it goes into the notes under a label that says so, and to the main conversation as an escaped context block of its own titled as written by someone else, never in the quotation of the user's words. Another channel (say an extension that sees the owner's own chats) calls it the same way, and tells the outcome back itself: it is added to `sourceChannels` and `sendSourceReport` (`assistant/todo_source.go`); a request from a channel that is not there is refused before anything is posted.
- **When it is planned.** When the to-do becomes done (explicit user completion or main-chat acceptance), when its Agent never started, or when the user accepts it on its "Please verify" card or from a briefing's Accept button, whichever comes first. A delivery judgment alone does not plan a completion report (#5732). A done to-do waits for its outcome (`todo_outcome.go` reads the Agents' last replies and asks a model): the report is planned the moment the recording is through, or after `sourceReportWait` (3 minutes) with what there is; a start that failed waits a moment (`threadPostSettle`) only. Only a to-do that is done (not reopened since) and was done within the last 7 days is reported. Reopening and closing again makes no second report.
- **What is told.** The default is the first line of the latest outcome note (`#o` in `todo_outcome.go`), cleaned of links, code, paths, markup and mentions and limited to 600 characters. It says "Done." when there is no usable outcome and "Couldn't get this done." when the task failed to start. When the owner enables full replies, Persona uses the completed answer of the most recently linked Agent with a matching turn in the current task round. A task handled directly in the main conversation uses only the answer to its original handoff (`source.handoff`, or the existing private-chat anchor). It reads truncated transcript items in full and takes the assistant's final text after the tools. If it cannot match a complete answer, it reports that the answer is unavailable. The text uses literal rich-text elements so an answer cannot activate mentions. Long answers go as text attachments (requires the bot's file upload permission, `im:resource`).
- **Preview and delivery.** A positive wait sends the owner the planned text in the task's topic or private chat before planning the original reply. A zero wait skips the preview. The stored report keeps the exact text, format and deadline through restarts and delay changes. Turning off full replies prevents a pending full answer from going out while the setting is off. Reopening before the claim clears the plan. Unbinding the task from its topic prevents delivery unless the task has a private-chat anchor. The sender claims the stored plan, so a stale in-memory copy cannot supply an earlier time, different text, or different format.
- **Once, and retried only if it may pass.** `source.reported_at` is written before the send (a conditional update, so two assistants on one store cannot both win) and the send carries a key made of the to-do and the message, so Feishu drops a repeat. A look at every to-do with a report to make runs when the todos are loaded and every 10 minutes (`sweepSourceReports`): it plans what is not planned, tells what is due, and retries a try that failed for a reason that may pass (no answer from Feishu, a rate limit, a server error): the claim is given back, and the hub allows a source two replies, so a report has two tries in all (`source.attempts`). A report that can never go (the hub refuses the chat, the original was withdrawn or deleted, Feishu says no) or has used its tries keeps its claim, is not tried again, and the topic is told "Couldn't post the outcome where it was asked: <why>". One that could not be told because the bot was not ready claims nothing and is found by the next sweep. A to-do reopened between the plan and the time cancels it (the text and the time are dropped, `ClearTodoSourcePlan`); closed again, the text is worked out afresh, a new reply is planned with the current delay and, if the delay is positive, a new preview.
- **Don't report back.** "/noreply" (also the full-width slash, any case, and nothing else in the message besides the bot's own @, which a group that only sends what @s the bot starts every message with) said in the topic sets `source.no_report`; sent before delivery it cancels the report. A reply configured to go out immediately has no preview window. Decided by the text alone, never by a model; recorded as a `source = "thread"` decision of the to-do ("Don't report back to where it was asked"); not passed to any Agent; works while the to-do is done and not yet told. After the report went out it says so. On a to-do with no source it says there is nothing to stop. The topic's first message says it. A to-do with an `anchor` has no topic to say it in: the owner replies `/noreply` to the anchor (the bot's first message in the private chat), to the notice, or to any answer under them (the reply's `root_id` or `parent_id` is the anchor); it is recorded as a `source = "manual"` decision ("Reply in the Lark chat") and not passed on. A `/noreply` in the private chat that replies to none of those is an ordinary message.

## Record conclusions on completion

Step 3 of the three-loop process (#2820): Agent conclusions automatically settle into the to-do/knowledge base, without user opening Agent; next dispatch for the same project includes them (`server/internal/assistant/todo_outcome.go`).

- **When**: main-chat-dispatched task (nonempty `origin`) becomes done through main-chat acceptance (`accepted` in `task_review`, `reviewDoneTodo`) or explicit user completion (`done: true` in `PATCH /api/v1/todos/{id}`). A delivery judgment alone does not record an outcome because it does not close the task. Legacy automatic completions are handled on reload as before. Excludes manual to-dos, tasks ended by launch failure and review-cancelled tasks (`cancelled`). Runs in background, not slowing completion.
- **Extract**: read last-turn replies from all still-linked Agents (fallback session-list `last_text`; ignore model-service-interrupted turns), use model (`kb.project`, prompts `server/internal/prompts/todo/outcome.md`, `outcome_input.md`) to extract one-sentence conclusion (at most 120 characters), PR/deploy links (at most 3), decisions and lessons (at most 5 each); invent nothing not in the input. Reply reads get at most 1 minute, model 90 seconds, decision/timeline writes another 45 seconds, so a slow model does not delay writes.
  A text that only leads into tool calls is not a reply (#25023): when the turn's last text ends with a colon (ASCII or full-width) or an ellipsis and tool calls follow it, it is passed over for an earlier text of the turn that is not one, and the session list's `last_text` is not used in its place (nor one that ends that way). Only the outcome reads replies this way; the task's lessons ("Lessons from accepted tasks" below) and other readers of an Agent's last reply still read the turn's last text.
  When an accepted review closed the task, the model also reads that review's note and the evidence of each criterion it found met (the criteria's recorded evidence when the review listed no checks), and the Agent's done report to its supervisor (`report_to_supervisor` kind `done`) when it has one, as its one-line text only (never its detail, which only the apps read, #3181); none from before the to-do was last reopened. The review is read from the ledger the close left, so it counts even when every Agent's last turn had nothing usable.
  Without a model outcome (unconfigured, paused, quota, unparsable reply, or an empty `outcome`), the conclusion falls back to the latest usable Agent reply, else the done report, else the review's note, compressed to one line (at most 120 characters); links only GitHub PRs from replies, no extracted decisions/lessons. Every use of the fallback logs one `outcome: <why> (<source> instead)` line, a paused model included. When nothing usable is left, no conclusion is written at all (no decision row, no `log.md` line, nothing for a handoff) and the log says so: no conclusion is better than a wrong one.
- **Decision section**: record conclusion ("Completion conclusion" + conclusion/links), each decision (question/choice/reason), each lesson ("Lessons learned") separately, `source = "outcome"`, provenance latest Agent (`source_machine` / `source_session`).
  Once per completion: `source_message` is `outcome:<to-do id>:<completion time>#<index>`; duplicate triggers (two paths together, again after hub restart) check database first. Write conclusion first; only successful writer proceeds with decisions, lessons and timeline (one wins with two assistants sharing database); deleted to-do gets no writes. Reopen then complete is a new occurrence. The Decisions view labels a previous completion summary “Earlier phase outcome”; the tools distinguish it from the current completion using the time in the recorded key, even if its write arrived late. The result and its source session stay in the record. Web provenance says "Recorded when Agent finished"; handoff includes these in established decisions, marked "Recorded when Agent finished, not decided by user".
- **Knowledge base**: uses the same project ownership chain as dispatch and worker memory (`projectsForTask`: the to-do's live explicit `Project`, then the live project of its unique current direction, then each Agent working directory via `kb.Engine.ProjectsForWork`: first registered code `dirs`; if none match, match directory name to projects with no registered code dirs by name/slug/alias, never name-match projects with registered dirs),
  append `结论：<conclusion> <at most two links>` ("Conclusion: …") to `log.md` (at most 200 characters per line: keep links whole, truncate conclusion to remaining space), source `待办 · <title>` ("To-do · <title>", remove ` · ` from title, at most 60 characters), one line per project. When a supervised task closes on `task_review(verdict="accepted")`, the same pass also settles the project's `memory.jsonl` append-only and idempotently (keyed by `accepted:<todo_id>:<done_at>`, with zero extra model calls), promoting existing `agent_reported` outcomes/decisions/pitfalls for that to-do via `supersedes_id` to `verification: "accepted"` or writing the accepted records directly when no worker records existed. Not limited by `kb.agent_turn`'s one-per-Agent-per-30-minutes rule. If knowledge base not open, retry once after 30 seconds; otherwise only record decisions. A to-do in a health/protected space or a `NoKBWrite` / `HideFromExtensions` track writes nothing to `log.md` or `memory.jsonl`; its outcome is still read off its Agent's last reply (one model call) and recorded as the to-do's own decision, which only the owner's apps show, and one whose conversations cannot be told yet is held and written only once told shown (#10941, #24056, `docs/extensions/extensions.md` "Never shown to extensions").
- **Project summary rewrite**: the existing `kb.project` refresh independently reads at most 5 outcomes, 5 effective decisions and 3 pitfalls from `memory.jsonl`, newest first by kind, alongside the old summary, latest 40 timeline entries and related chats. Its fixed **Decisions and reasons** section preserves each decision's reason, result matched by durable record ID, source time and verification without merging conflicting IDs or inventing missing fields. The bounded records participate in freshness and the frozen-input commit guard. Projects with no usable `memory.jsonl` keep their previous summary input and need no migration; dispatch behavior and explicit-direction ownership remain unchanged.
- **Project context at dispatch**: for a new Agent, ownership is the to-do's live explicit `Project`, then the live project of its unique current direction through `Supervision.Supervisor` (unwrapping a task leader with `leaderAbove`), and only then the target directory's projects as above. `task_spawn` carries the same `TodoID`, explicit `Project` and raw supervisor source into its child, so a child working in another project's directory still reads and writes its assigned direction.
  With usable `memory.jsonl`, the first prompt has three fixed sections (`server/internal/prompts/todo/project_memory.md`): bounded `summary.md` (1500 runes for a short project, 2500 for a long direction; `OneLine` only when the summary is absent or empty), the latest 5 outcome records, then the latest 5 effective decisions with reasons and at most 3 pitfalls. Newest-first selection is per kind, not one shared JSONL tail limit. Only explicit `supersedes_id` removes an old decision; different IDs with contradictory choices all remain with their timestamps. `agent_reported` records are visibly marked as not supervisor-accepted; legacy M1 outcome rows with an inline decision remain readable without inventing a timestamp. Extension `project_context` blocks follow the pitfalls.
  Without a usable `memory.jsonl`, the old project keeps the existing `OneLine` plus latest 5 `待办 ·` conclusions from `log.md` and the original `server/internal/prompts/todo/project.md` rendering; dispatch does not create or migrate the file. At most two project blocks appear. Extension contributions are enough to render a block, as before. Send unchanged without project, nothing to say, or knowledge base closed.
  - Assistant `task_plan` (`startTaskAgent`, retry includes decisions too), `agent_start`: prepend directly; tab names still use original title/prompt. Their optional `skip_project_memory` is false by default; true omits the direction notes, project block, lessons and extension project context for that start only. `task_plan` saves it on the task so queueing, retries and reloads retain it. The assignment, criteria, to-do decisions and framework rules are unchanged.
  - App **Hand to Agent → New** through hub: `POST /api/v1/sessions` with `todo_id`/`prompt` asks assistant (`assistant.todo_handoff` with `new: true`, `machine_id`, `cwd`; expand `~/` and empty cwd using that computer's home), project context before decisions.
    Clients' Claude starts in background then sends first message (`async`, empty prompt): hub remembers "session newly created for this to-do" (memory, 15 minutes), treats its first message as new Agent's first input with context/decisions; recognizes iOS / Android first messages even without `todo_id`. Forget only after successful send; failed sends (rejected/nothing entered) retain context on retry; answer-only devices do not count. If hub restarted between, send unchanged.
  - Handoff to an existing Agent (message) includes decisions only, not project context.

Not yet: manual editing/undo of conclusions (currently **Replace** in decisions), Lark reporting (#2768), iOS / Android decision lists.

## Lessons from accepted tasks

A task the supervisor accepts after corrections teaches the next Agents of its project what to do better (#12295,
`server/internal/assistant/task_lessons.go`). It is a short retrospective written in the background. It asks which
mistakes came back, what background the owner had to add, which steps wasted time and what would make this kind of task
go better. The answers become lessons that new tasks of the same project get by themselves, so nobody has to remember
them.

- **Switch**: "Learn from finished tasks" (Settings › Persona; `task_lessons` in `GET/PUT /api/v1/assistant`;
  `persona_settings` key `assistant.task_lessons`, approved on the phone), **off by default**. Off, nothing here runs: no
  model call, no lesson written, and every first prompt is byte for byte what it was. Lessons learned before stay on
  their projects' pages, where they can still be edited or deleted.
- **When**: a supervised task (one with a supervision ledger) is accepted (`task_review` `accepted`, in `reviewDoneTodo`
  beside the outcome and the learned estimate). It runs in the background, so the acceptance answer never waits for it.
  A rework round triggers nothing by itself: its review is read when the task is accepted. Cancelled tasks, failed
  starts, to-dos without a ledger, and to-dos whose history may hold the health space's words or cannot be told yet
  (`todoVerdicts`) teach nothing.
- **Only after friction**: the model is called only when the stretch of work the acceptance closes had something to
  learn from. That means a rework round or a needs_user review, a criterion a review found not met, a scope change in
  the brief's log, an answer the owner gave on the to-do (a question card, a note on it, its chat thread), or at least
  twice the estimate. A continued to-do counts only the reviews, changes and answers since its earlier acceptance. A task
  accepted at once and in time makes no call.
- **Who writes it, from what**: one call of the Information processing model (`kb.project`, the purpose that writes the
  outcome; prompts `server/internal/prompts/todo/lessons.md`, `lessons_input.md`). It reads the title, the owner's
  request, goal and criteria from the brief, the scope changes, each review of the stretch (verdict, round, note, the
  criteria not met with what was found), the owner's answers, how each criterion ended, the estimate against the time
  taken, the newest Agent's last reply (2,000 characters), and the primary project's 12 newest live lessons and 12
  newest deletion records, each with its ID. It receives the deletions in a separate list and skips lessons it recognizes
  as repeating one, even in different words. The supervisor's instructions and `task_review` are unchanged.
- **What it answers**: at most 3 lessons, each `{kind, text, same_as}`. `kind` is `repeated_mistake`, `missing_context`,
  `wasted_step` or `improvement`, and `text` is one sentence of at most 200 characters in the owner's language that says
  what to do next time. `same_as` names a lesson of the project the new one repeats. Nothing is invented, and an empty
  list is the usual answer. A lesson of another kind, an empty one, or one that the shared-transcript scrub
  (`transcript.SanitizeShareText`) would redact (a key, a token, a password, a secret in a link) is dropped. Without a
  model nothing is learned.
- **Where**: typed `lesson` records in the project's `memory.jsonl` ([knowledge.md](knowledge.md)), under the ownership
  worker outcomes use (`projectsForTask`: the to-do's live project, then its direction's project, then the projects of
  its last Agent's directory). Without a project nothing is learned. A record keeps `kind`, the text in `conclusion`,
  the to-do (`todo_id`), `verification` (`accepted`, or `owner` once corrected), `seen`, `first_seen_at`,
  `last_seen_at`, `recorded_at` and up to 5 `sources`. Lessons never go into the direction's notes, which stay the
  owner's own text. A manager from before lessons skips these records, and the outcome, decision and pitfall records
  and their prompt are unchanged.
- **Merging, deleting, aging**: records are never changed in place. A lesson the project already has (the one the model
  named, else one with the same letters and digits, `kb.LessonKey`) is taught again: a record that supersedes it, with
  `seen` up, the to-do added to its sources and its text kept (the owner may have corrected it). A to-do already among
  its sources does not count again, and a completion is learned from once (its record IDs start with a key of the to-do
  and its completion time). A deleted lesson leaves a `lesson_retired` tombstone that keeps its text. For each project,
  the write rejects a lesson when its `same_as` names a tombstone or a linked version, or its normalized text matches
  any readable version of a deleted lesson. A lessons read scans the last 8 MiB of the file. If a linked version is
  missing or outside that range, its ID is still checked and the chain ends there. Rewordings without a deleted ID
  depend on the model recognizing the deletion. All writes go through `kb.Engine.UpdateProjectLessons`, which decides
  from the lessons as they are under the store's lock, so a merge, an edit and a delete never supersede the same
  version twice.
- **Handed to new Agents**: every new Agent of the project gets, after the project's own block (`todo/project.md` or
  `todo/project_memory.md`, both unchanged), a block of its own (`server/internal/prompts/todo/project_lessons.md`). It
  holds the fresh lessons, the most repeated first and then the most recently taught. At most 2 of one kind, 5 in all and
  1,200 characters, each with its kind, `seen` and last date. A lesson not taught again for 90 days is left out. The block
  says the lessons were learned from accepted tasks and that the task's own instructions win where they differ. The
  starts are the same as for the project context ("Record conclusions on completion" above).
- **Seen and changed by the owner**: the project's page in Knowledge on the web lists them, with the kind, the text,
  how many times, the last time, the newest source task and whether it is still handed out, and offers Edit and Delete
  (Delete asks first). Its routes are in `docs/protocol/protocol.md` "Project lessons", for the owner's apps only.
- **Cost**: at most one model call per accepted task that had friction, none otherwise; no call at dispatch, which reads
  a bounded tail of the file.
- **Checks**: `server/internal/kb/project_lessons_test.go` (chains, tombstones, stale writes, the read's bound, dispatch
  memory unchanged); `server/internal/assistant/task_lessons_test.go` (an accepted rework learned end to end and handed
  to the next Agent, off by default and byte-identical, no call for a smooth acceptance, nothing without a model,
  merges and deletions, selection bounds, friction, the routes); goldens `todo_lessons.*`, `todo_lessons_input.*`,
  `todo_project_lessons.*` in `server/internal/hub/testdata/prompts`; web `web/src/views/knowledge/ProjectLessons.test.tsx`
  and `web/src/views/settings/AssistantSettings.task-lessons.test.tsx`.
- **Direction leaders**: a direction leader bound to a KB project also receives a strictly byte-bounded, deterministic snapshot section (`server/internal/prompts/assistant/snapshot_leader_kb_memory.md`) and compaction recovery entries carrying the project's latest effective `memory.jsonl` decisions and pitfalls plus fresh accepted lessons when `assistant.task_lessons` is enabled, under `ownersPersonal` and protected-space fail-closed guards (#24056). Projects without `memory.jsonl` keep byte-identical legacy snapshots.
- **Not yet**: the iOS, Android and HarmonyOS project pages and switches; ranking lessons by how well they match the new
  task's words; promoting a lesson into the direction's notes;
  measuring rework rounds and owner corrections per accepted task before and after (the evaluation #8231 asks for).

## Due date, reminder, priority

#1683. A to-do can be due at a moment (`due_at`) or on a day (`due_date`, read in the user's time zone: due by the end of it), have a reminder (`remind_at`) and a priority. The assistant's `remindLoop` (`todo_plan.go`) sleeps until the next reminder (at most a minute, woken when the to-dos change) and pushes each one once when it is due:

- It claims the reminder in the store first (`reminded_at` set only while `remind_at` is still that moment, not yet pushed and the to-do not done), then pushes it like `notify_user`: to every device (opening the main conversation) and to the Feishu bot and the channels with pushes on. The phone and other-channel sends keep their once-per-claim behavior; later scans, a restart or a second manager do not reopen that claim.
- The push's title is the to-do's, its body the due date (or "was due" once it has passed), the first line of the notes, and when it went out more than two minutes late (the manager was down), the time it was for.
- A done to-do is not reminded; changing `remind_at` re-arms it; a mesh member on standby leaves it to the center, as with scheduled tasks.
- An ordinary Feishu copy keeps the complete notes within the existing card budget, opens the to-do detail, and routes replies to the original main conversation with to-do context. Health reminders keep their generic notice without a task identifier, detail link or to-do reply context. A transient status or send failure retries only this copy (#12609), using the mirror's existing three additional attempts, 30 seconds apart, with a separate 30-second context per attempt. Unknown status consumes an attempt without authorizing a post; confirmed notification-off, unpairing, permanent refusal, completion, deletion or a changed reminder time stops recovery.
- A reminder pins the owner and pairing time from its first ready status. Its bot posts carry an internal `todo_reminder_pairing` constraint; the actual transport checks that constraint, the pushes switch and private-chat-only route against the same settings snapshot that supplies the API client and destination. Re-pairing stops old reminders, including a change between the assistant's status read and its post. Requests already admitted to transport remain pinned to the old recipient; this cannot retract an in-flight request. No chat, reply or send permission is added.
- Once a source is classified as health, every retry keeps the same generic title and body; an unknown source is conservatively hidden too. A known ordinary source keeps normal reminder content. After any bot-card attempt, even one with an unknown receipt, recovery stays on that bot route rather than switching to a newly polling notifications companion. A companion matched before any bot attempt still takes the initial notice as before. Partial reminder failures do not emit an unbound missing-pieces message.
- Each reminder card has a stable key derived from the to-do ID, original `remind_at` and card index. Replaying all cards after a failed continuation reuses those keys, including cards accepted before their receipts were lost; different occurrences and cards remain independent. The provider documents UUID-based at-most-once delivery for one hour; it does not promise that a repeated call returns the original message ID. Missing receipts remain unknown, not confirmed delivery, and use the same finite retry budget without marking the copy delivered. An attempt delayed beyond the one-hour retention period is not replayed. Retries are process-local. A process exit loses pending retries, and the durable reminder claim still prevents replay after restart. This is bounded runtime recovery, not a durable delivery queue or an unlimited exactly-once guarantee.

**Selecting several (web, 2026-12-01)**: Select above the list turns the rows' rings into check boxes; a click, Space or a
Shift+click range picks rows, and the bar at the foot completes them, sets their due date or deletes them (asking first).
A row's right-click menu ends with **Select**, which starts selecting with that row picked; while selecting, a right click on
a row picks it and opens the bar's actions there for all that is picked (the owner, 2026-12-03; `views/todo-row-menu.ts`,
`features/todos/list/TodoBulkBar.tsx`).

**Selecting several (iPhone and iPad, #23288)**, as the web's touch does it: a row's long-press menu starts with **Select**,
which starts selecting with that row picked, and the list's menu (Filter and Sort) starts with **Select**, with none picked.
While selecting, a tap picks or unpicks a row (its pick mark takes the tick's place, as the Inbox's rows do, #2059), the top
bar says how many are picked with Done, which ends it, and the bar in place of the tabs has **Complete**, **Change Date**
(Today, Tomorrow, Next Week, Pick a Date…, No Due Date; a to-do due at a time keeps its time on the new day, the web's
`duePatch`) and **Delete**. Each ends selecting and says what it did with Undo in the toast (`Theme.Motion.todoUndo`, the
single tick's): Complete closes the open ones and leaves concerns to their report, and Undo reopens those still closed;
Change Date's Undo moves them back; Delete asks first with the count, then the rows leave at once while their DELETEs wait on
the device until the toast is gone and the window is over, so Undo sends nothing (nothing undeletes a to-do on the hub; an
app ended inside the window deletes nothing). The picks, the plans and the windows are `apple/Persona/Views/Todos/TodoBulk.swift`
(`TodoBulkTests`); `TodosSelectUITests` walks it against the mock hub (`MOCK_TODO_LIST=1`).

## Restores and Someday

#10226 (`assistant/todo_marks.go`), from stage 1 of the To-dos redesign (`docs/design/proposals/todos-redesign.md`,
sections 6.1 and 6.3). Two of the owner's marks live on the to-do, on the hub, so every device can agree on them, as
they already do on seen (`docs/assistant/todo-status-sop.md` "Seen"):

- **Restore** (`PUT /api/v1/todos/{id}/restored`): the owner brought an inactive to-do back. `restored_at` is the moment,
  meant to count as activity for the to-do's status only (inactive again after another 48 hours without a move), as a
  device's own restore does today.
- **Someday** (`PUT` / `DELETE /api/v1/todos/{id}/someday`): the owner's own "not now". Only an open to-do is put off (a
  failed start counts as open: it waits on the owner to retry or close it); a closed one is refused with 409. Taking it
  out works on any to-do. `someday_until` is when it comes back, no later than `9999-12-31T00:00:00Z`; Someday with no
  date is stored as that time, so that "put off until" is the one rule for both. A to-do is in Someday only while
  `someday_until` is ahead: the field stays after the time passes, and the status the hub works out decides, never a
  client reading the raw field. Closing the to-do keeps the mark; reopening it, or retrying a failed start, takes it out
  of Someday, since the owner is on it again. So does starting a plan that takes it over (`todo_id` or `continues`,
  #39648), with the write that queues its start (`db.TakeTodoRun`), whether its Agent starts at once or has to wait. The
  mark does not come back when that plan is cancelled before the start. One put on after the plan was started stays, also
  when the start then goes ahead. Handing the to-do to an Agent without a plan takes it out too (#39661), with the write
  that links the Agent (`db.LinkTodoAgentHandedOver`): `agent_start` on it, the apps' hand-over to a new or a running
  Agent, and a link by hand (`PUT /api/v1/todos/{id}/agents/{mid}/{sid}`) of an Agent that is not on it already. A start
  that fails links nothing and leaves the mark, and `agent_start` leaves one put on since it was called. Links
  nobody asked for leave it as well: by a shared workspace, by a sub-Agent, after an engine switch, or by the creation id
  of a start that never answered.
  A start the hub keeps for a computer that is off takes the mark off when the Agent starts, also one put on meanwhile.
  Resuming the to-do's stopped Agent on it (`agent_send` with `resume` and `todo_id`, #39777) takes it out once the
  Agent has the message, not with the link, which is made before the owner is asked (`takeUpResumed`). A send that is
  refused, declined or fails leaves the mark, and so does one whose answer never comes, though its link is kept.
  A failed start that the resume reopened goes back to Someday with its failure.
  The owner's hand-off to another engine or role (`POST /api/v1/todos/{id}/handoff` and its Task twin, #39784) takes it
  out with the write that links the new Agent. The automatic starts on the same path do not: moving a computer's work,
  the change of model after rework, and the dispatch executor. Both leave a mark put on after they were asked for: the
  manager keeps the `state_revision` of each to-do's last Someday write (`taskapp.SomedayMarks`) and compares it, as
  two marks with no date read the same.
  Other ways of putting an Agent on it leave the mark: those that go on with its work (a successor after its Agents
  stopped, a checkpoint fork), and resuming an Agent that is still linked to it, without `todo_id`.
- Neither is an edit: `updated_at` stays, as with seen. Both send the settled `{"type":"todos"}`.
- The manager's `view` on every row of `GET /api/v1/todos` reads both (the redesign's status projection, the
  proposal's section 6.3, rows 12 and 13; `docs/assistant/todo-status-sop.md` "The hub's view"), but no client reads
  `view` before stage 2. The hub's triage (`todo_triage.go`) still places every to-do with no restore, and the web,
  iOS / Mac and Android keep their restores on the device (`docs/assistant/todo-status-sop.md` "Shelving") until they
  read the view, from stage 2.
- Clients use both routes only while the hub's features list `todo_view` (a manager capability, listed while every
  manager has it; the proposal's section 7.3, "Writes"); without it they keep the restore on the device and offer no
  Someday. An older hub or manager answers 404 `not_found`, which a client can't tell from a to-do that is gone except
  by the code: these routes answer an unknown to-do with `todo_not_found`.

## Imported from Reminders

#4009 (`assistant/todo_imports.go`). The iPhone can import the user's Reminders as to-dos, one way. The phone reads the
lists the user picked (Settings › Phone data › Reminders) and sends their incomplete reminders to
`POST /api/v1/todos/import/reminders`; the manager matches each by its `external_id` (`todo_imports`):

- **New**: a reminder never seen becomes a to-do with its title, notes and due date (a moment, or a day for an all-day
  reminder). One without a title is skipped.
- **Changed**: only the fields that changed in Reminders since the last import are written, so a title the user changed
  in Persona stays until the reminder's title changes too. A due date removed in Reminders is removed here.
- **Left alone**: completing or deleting a reminder does nothing to its to-do, and nothing is ever written back to
  Reminders. A to-do deleted in Persona stays deleted: its reminder is skipped from then on.
- One batch at a time per manager; when two managers import the same new reminder, the second removes its copy.

The import runs only while the app does (launch, return to the foreground, a change in the Reminders database while it
is in front), since only the phone can read Reminders; it is not real time. There is no background refresh yet, which
keeps it out of the battery budget (#1633). A batch the hub already took (same hash, same hub) is not sent again
(`apple/Persona/PhoneTools/RemindersImport.swift`). A request takes at most 1000 reminders; the phone sends more in
several requests, in a stable order, and counts the set as sent only once every request was taken.

## Personal to-dos module

Personal to-dos serves people who keep their own quick notes, checklists and reminders. It is off by default and
publishes `module.personal-todos` while loaded. The `modules` switch applies immediately on managers with live
switching. Web and iOS open the checklist as soon as the selected manager reports `personal-todos` in `loaded`.
They offer the restart path when the selected manager still needs to load it. Core runs one reminder loop after
recovery, so reminders keep working with the checklist off. The Core Tasks list then holds its items too
("Core Task read API", #26743), and the web opens a to-do's address in Tasks. Requests go to the selected manager, with
the default manager used when none is selected. The routes require full device credentials and answer 404 on a
connected manager with the module off.

Routes under `/api/v1/modules/personal-todos`:

| Request | Input and response |
| --- | --- |
| `GET /items` | Personal checklist items in newest-first order, as `{"items": [...], "due": {...}}`. `due` splits the active items (not done, not set aside for Someday) into overdue, due today and later in the owner's time zone, the To-dos board's due buckets in the same shape and by the same rule (`docs/protocol/protocol.md` "Due buckets on the to-do board (#19376)"). The assistant's `personal_todo_list` tool returns the items without it. |
| `POST /items` | Title, optional notes, section and checklist, plus the legacy `due_at`, `due_date`, `remind_at` and `priority` fields. Returns 201 with `{"item": ...}`. |
| `GET /items/{id}` | One item by its original to-do ID. |
| `PATCH /items/{id}` | Edit supported fields, including `done`. Omitted fields keep their values. To clear a due date or reminder, send null. |
| `DELETE /items/{id}` | Delete the item. Returns 204. |
| `PUT /items/{id}/someday`, `DELETE /items/{id}/someday`, `PUT /items/{id}/restored` | Set or clear the same owner marks the legacy API uses. |
| `GET /items/{id}/handoff` | Main, eligible conversations and Agents, and localized quick asks. `handoff_conversations=all` includes every eligible conversation. |
| `POST /items/{id}/handoff` | Deliver the item to Main or record a delivery from the app. Returns `{"item": ..., "session": ..., "reused": ...}`. |
| `POST /items/{id}/delegate` | Legacy delegation for clients already using it. Returns 200 with `{"task_id": "todo_…"}` for the task on that manager. |
| `GET /calendar?from=YYYY-MM-DD&to=YYYY-MM-DD` | Due entries on civil dates in the manager's configured time zone, from inclusive to exclusive. All-day dates keep their written date. `show_done=true` includes completed items. Like `GET /items`, it lists personal checklist items only, never a `schedule_only` task (below). |
| `POST /import/reminders` | The Apple Reminders batch and result documented above. Both routes share the same per-field fingerprints and deletion tombstones. |

A to-do that is both a task and a personal item (`schedule_only`: a task with a due date, reminder or priority, or a
personal note later taken up as a task) keeps its ID here, but neither the list nor the calendar shows it (#31510).
Its dates are the task's: `task_plan` gives every supervised task a deadline for the stuck watch
(`server/internal/assistant/plan_due.go`), so the personal calendar would otherwise fill with Agent work, and a drag
there would move a supervision deadline. The detail carries `schedule_only`, so a client that opens one by ID can edit
the schedule here and open the task to edit its content or completion. Section and checklist edits and both hand-off
routes return 409 for these mixed items. Items outside the personal checklist return 404.

The manager stores the `section`, `checklist`, and recent `handoffs` on `pt_items`. It creates that row with a new
item or on the first checklist edit or recorded hand-off for an eligible legacy item. Membership preserves scheduling
access if an older client later takes up the note as a task. The `todos` row holds the title, notes, completion and
schedule. Deleting the to-do removes its checklist details and hand-off receipts.

`section` is trimmed and limited to 64 Unicode characters. An empty string selects the default group. A checklist
has up to 50 ordered `{id, title, done}` steps. IDs and titles must be nonempty after trimming, and IDs are unique in
the item. Sending a checklist replaces it. Use `[]` to clear it. Omit either field to keep its current value.

The hand-off offers reuse the Inbox picker. The response includes `main` as a session reference, or null when
the manager will open Main on the first send. `targets` and `more` describe eligible Agents. `conversations` and
`more_conversations` describe eligible conversations. Each preset includes `id`, `title`, and the localized `ask`.

- To send to Main, post `{text, client_id?}`. The manager puts the to-do ID, title, section, due time or date,
  notes, and the open and completed steps before the owner's text. It uses the same once-only delivery as Inbox,
  opening Main first if needed.
- To record delivery to an existing conversation, a new conversation, or an Agent, post
  `{session: {machine_id, session_id}, kind: "conversation" | "agent", title, client_id?}` with empty or omitted
  `text`. The app sends the message through the chosen conversation or Agent's own API.

A repeated operation returns its original session with `reused: true`. Supply one `client_id` per operation.
With no ID, sending uses the item and trimmed text, and recording uses the item, session and kind. The manager
keeps operation receipts beyond the five most recent history entries. A retry after a failed history write
keeps its original destination and message ID. The item carries `handoffs` in recording order and
`linked_tasks` with the ID, title and Core phase of each task with a `personal_todo` reference to the item,
when present. The owner controls checklist completion separately.

Legacy delegation copies the title and notes into a new Core Task and commits it together with the reference.
A repeat request returns that task while it exists. A historical mixed item uses its existing ID, including when
its execution history exists only in a linked brief. The existing planning and approval flow starts execution
on the returned task. This route remains available during the client transition to hand-offs.

The module exposes `personal_todo_list`, `personal_todo_create`, `personal_todo_update`, `personal_todo_complete`
and `personal_todo_delegate` while enabled. They are deferred by default in Assistant sessions with tool discovery,
use the same checklist operations as the routes, and share the `persona-work` guide with the legacy tools.

Both APIs use one reminder loop with the existing `reminded_at` claim. When the module is off, the manager still runs
the loop, and older clients can still view and edit their to-dos and import Reminders.

## Task Workspace module

Task Workspace serves people coordinating multiple Agent tasks. It starts off. During the Tasks Kernel experiment
(#19908), a manager loads it on restart when `tasks_kernel` is on and the standard `modules.enabled` list includes
`task-workspace`. The manager announces `module.task-workspace` while loaded. While loaded it also runs the triage of
the owner's own words into its tasks, as its background job `owner-words-triage` ([owner-utterances.md](owner-utterances.md)
"Triage", its settings `assistant.owner_words_triage_enabled` and `assistant.owner_words_triage_every_minutes`); with the
module off the triage does not run and the owner's lines wait, pending. It also runs the progress
conversation (its job `owner-words-progress`, its tools `workspace_progress*`, its setting `assistant.progress_away_hours`
and the Progress route below; [owner-utterances.md](owner-utterances.md) "Progress"), which keeps each task's rolling
progress on `task_workspace_tasks`.

The Hub forwards these full-device routes to the selected manager. Reads use the default manager when none is selected.
A connected manager with the module off returns 404 for every route under `/api/v1/modules/task-workspace`.

| Request | Response |
| --- | --- |
| `GET /api/v1/modules/task-workspace/board` | `200` with status, direction and project groups, task counts, and pending decisions. |
| `GET /api/v1/modules/task-workspace/history` | `200` with a page of completed or cancelled tasks, including folded descendants. |
| `GET /api/v1/modules/task-workspace/capabilities` | `200` with `["module.task-workspace"]` while loaded. |
| `GET /api/v1/modules/task-workspace/health` | `204` once the shared to-do inventory and Fleet data are ready, or `503` while waiting for them. |
| `POST /api/v1/modules/task-workspace/progress` | The Progress button: `202` with `{started, tasks, waiting}` (a progress run started, or the one under way and its counts), `503` while the progress conversation is not available. |
| `POST /api/v1/modules/task-workspace/triage/window` | Starts a one-off triage of a past window of the owner's words, `{since, until, max_new, dry_run}` (`dry_run`: a measurement with the triage's own model that writes nothing, #28779): `202` with the run; `409` `window_running` (with the run) or `triage_busy`; `503` while the triage is unavailable ([owner-utterances.md](owner-utterances.md) "Sorting a past window"). |
| `GET /api/v1/modules/task-workspace/triage/window` | `200` with the latest window run, and with `?rows=1` what each line became (the owner's words, masked and cut short); `404` `no_window_run` before the first. |
| `POST /api/v1/modules/task-workspace/triage/corrections` | Records the owner's correction of a line, `{line, verdict, task}` (`task` or `not_task`; `new_task` naming the task it opened): `200`; `404` `no_line` or `no_task`; `400` for a correction the queue refuses. |

The board is fetched on demand. Rows with execution work stay on the board even if they have personal reminder
fields. It uses the v2 status buckets and the Core terminal phases. A task with a saved completion time and no
start error belongs to `done` or `cancelled` even if its delivery is unread. A failed start can still need attention.

`counts` and `status_groups[].total_count` count the same matching tasks, including folded children.
`open_total` sums Needs you, Can wait, In progress, Pending review, Waiting and To do.
`needs_you` is the Needs you bucket total, including quiet tasks in that bucket. `done` is the Done bucket total.
Cancelled and Someday have their own totals. A direction's `counts.done` counts its matching Done tasks,
including folded ones. `visible_count` counts the entries actually shown in a status group.

- `direction` matches the task's effective direction, including inherited membership on older rows.
- `repository` matches a saved repository binding by ID, including on a task grouped under a project.
- `stale=true` keeps open tasks whose last progress is more than 72 hours old. Progress comes from reports or visible
  Agent activity, then notes on an externally assigned task or task creation when there is no report. Supply a positive
  `stale_hours` to use that age instead. An explicit `stale=false` leaves staleness unfiltered.
- `include_open_children=true` keeps open children as entries. Each entry with a visible open parent in the same
  direction supplies that parent's ID in `part_of`. When child folding is enabled, completed and cancelled
  descendants fold under the closest visible ancestor in their direction. Omit the option or use `false` for the
  existing folding behavior.

Filters combine and the counts and folding reflect the matches. `child_summary` counts direct matching children,
including cancelled children in `done`. `folded_count` counts the descendants hidden under an entry by folding.
Invalid staleness or child option values return `400`.

### Workspace history

Read history on demand. The page includes the title, phase, effective direction and direct parent of each matching task.
Using the same direction and repository filters, the `done` history total equals the board's completed count before
folding. A parent title remains available when the parent falls outside the selected status, repository or page.

- `status` selects `done` by default or `cancelled`.
- `direction` matches an effective direction ID. Omit it for all directions or use `__uncategorized__` for tasks
  without an effective direction.
- `repository` matches any selected saved repository binding ID. Repeat the parameter or separate IDs with commas.
- `q` matches a case-insensitive substring of the title, parent title, direction label or a bound repository label.
  Leading and trailing whitespace is ignored.
- `limit` is an integer from 1 to 100 and defaults to 20. Send the returned `next_cursor` as `cursor` with the same
  filters to read the next page. Invalid status, limit or cursor values return `400`.

Pages sort by `updated_at` newest first, falling back to the task's creation time when its update time is zero. IDs
break timestamp ties in ascending order. `total_count` counts matches across all pages. `items` is an empty array
when the current page has no rows. The last page omits `next_cursor`.

### Workspace configuration

Paths below are relative to `/api/v1/modules/task-workspace`. Configuration writes require
an explicit manager in `X-Persona-Manager` or the `manager` query parameter. If a request sends both, they must agree.

| Request | Configuration |
| --- | --- |
| `GET /directions`, `GET /directions/{id}` | List directions or read one, including its notes and `notes_at` revision. |
| `POST /directions` | Create an outside direction with `name` and `project`. The optional `machine_id` and `session_id` refer to an Agent on this manager. |
| `PUT /directions/{id}/name`, `PUT /directions/{id}/notes`, `POST /directions/{id}/end` | Rename, replace notes, or end a direction. A notes edit sends the `notes_at` it read. Use an empty `notes` string to clear and `null` for the revision when there were no notes. A stale edit returns `409` with the current notes and revision. |
| `GET /workspace-profiles`, `PUT /workspace-profiles` | Read or patch this manager's workspace rules and `task_workspace_preference`. The response includes saved rules, effective rules, system defaults, and the naming version. A `null` rule restores the default. |
| `GET /attention-prefs`, `PUT /attention-prefs` | Read or save `digest_window_minutes`. Valid values are 0, 30, 60 and 120. Zero turns grouping off. |

The direction book and workspace naming settings are shared with the compatibility routes
under `/api/v1/assistant`. Saved task plans and running workspace operations still use their original snapshots.

Core owns repository bindings through `/api/v1/assistant/repositories` and its related routes. Manage those bindings
in **Settings › Capabilities › Repositories** or **Settings › Assistant › Repositories** in legacy Settings.
Task Workspace reads the Core catalog for task detail labels and uses saved binding IDs in the board and history
`repository` filters. See [Repository references](managers.md#repository-references) for the Core API and MCP contracts.

The digest reads the existing Assistant preference until the first workspace save. From that point, the single
`tw_attention_prefs` row is authoritative. The compatibility settings route reads and writes that same value.
The notification gate honors it after a restart with Task Workspace off, subject to the existing `todos_v2`
switch and notification exemptions. Quiet hours and the other to-do preferences keep using Assistant settings.

The `workspace_directions`, `workspace_profiles`, and `workspace_attention_prefs` tools are available when the module
loads. Assistant sessions with tool discovery defer them by default. The tools
inspect the same manager's saved configuration and use the existing owner confirmation cards for changes.

### Workspace orchestration

Paths are relative to `/api/v1/modules/task-workspace`. Writes require an explicit manager, as for workspace
configuration. The commands use the same task ledger and topology rules as the legacy routes. The module's switch
controls these routes independently of the legacy To-dos v2 switch.

| Request | Response |
| --- | --- |
| `GET /hierarchy/{task_id}` | Read `part_of`, the immediate child IDs in `children`, and their Core `TaskSummary` records in `child_items` in the same ID order. `parent` is the immediate parent's `TaskSummary` when that task exists. |
| `PUT /hierarchy/{task_id}`, `DELETE /hierarchy/{task_id}` | Set `part_of` to the given parent ID or detach the task. A move preserves the task's children, direction ownership, and prerequisites. The manager refuses cycles. |
| `POST /tasks/{id}/split` | Create one to twenty `children` on the source task in a single transaction. `after_indices` are zero-based positions in that request. The command can move active blockers and copy repository links as references. A retry with the same split reuses the child IDs. |
| `POST /tasks/{id}/merge` | Transfer a `source_id` into the target. The command moves the child relations and transfers links, blockers, and decisions before closing the source in the same transaction. Merging a source with an active Agent requires the explicit `force_with_active_agent` option. |
| `GET /write-conflicts` | Project overlapping write scopes from the current saved plan assignments for open tasks. Supply `task_id` to see only pairs involving that task. A parallel override can allow a static overlap. Shared changed files still call for serial work. |
| `GET /mergetrain` | Read the queue and positions of open delivery PRs from saved observations. The historical `auto_merge` policy label identifies an approved PR. Reading the queue only reports those facts. |

Hierarchy summaries use the same `id`, `manager`, `title`, `phase`, optional `wait`, and `updated_at` as
`GET /api/v1/tasks`. Roots have an empty `part_of`. A task without children returns `children: []` and omits
`child_items`. Full device credentials are required for hierarchy HTTP reads.

`workspace_hierarchy_get`, `workspace_hierarchy_set`, `workspace_split`, `workspace_merge`,
`workspace_write_conflicts`, and `workspace_merge_train` use these same commands and projections. Assistant
sessions with tool discovery defer all six by default. In `workspace_hierarchy_set`, an empty `part_of` detaches
the task. Both legacy split and merge tools remain available under the To-dos v2 switch.

### Workspace governance and causal trace

These routes serve people coordinating several Agent tasks. They use the owner credentials and manager selection
described above. Paths are relative to `/api/v1/modules/task-workspace`.

| Request | Response |
| --- | --- |
| `GET /decisions/groups` | Group decisions currently awaiting the owner by shared blocker, PR, parent, or reason in the same direction or project. A question without a shared cause gets its own group. `total_pending` counts eligible task decisions. Each item includes `task_id`, `ask_id`, `asked_at`, and the question with its answer options. |
| `POST /decisions/batch` | Submit 1 to 50 `items` with `task_id`, either `option` or `reply`, and both `expected_ask_id` and `expected_asked_at` from the question shown. The response reports `succeeded`, `failed`, and `results` in request order. |
| `POST /reorganize` | Move one or more `ids` to a parent or direction using the existing topology command. An empty `part_of` or `direction_id` clears that field. `include_children` extends the direction change to descendants. `transfer_supervision` can hand supervision to an active direction lead. The receipt lists updated rows and any transferred IDs. |
| `POST /retitle` | Apply the existing cleanup of old task titles copied from their prompts. `dry_run=1` previews the proposed names. The `todos` array reports each `id`, `old_title`, and `new_title`. |
| `GET /tasks/{id}/trace` | Read the task's Core lifecycle events and their recorded causes. `nodes` are identified by `kind` and `id`. An `edges` entry links its `cause` to the event at the zero-based `event_index` of `task_id`. |

Batch decisions validate the two fields for each item against the current Core ask. A refused item carries an `error`
with a status, message, and a code when available. A missing field returns `ask_fence_required`. A replaced or
answered question returns `ask_stale`. Refresh the question before asking for a new answer. `send_in_doubt` means
the answer may already have reached the Agent. Check the task before retrying. An `ok` receipt means Core settled
the question and handled any delivery or hand-off.

The trace follows task causes upstream within the selected manager for up to eight task links. The response retains
each recorded edge, including links to a task already visited. A non-task cause or deleted task appears as a reference
without events. `truncated` indicates there are further tasks beyond the depth limit. The module builds the trace from
Core timelines on request.

`workspace_decision_groups`, `workspace_decisions_batch`, `workspace_reorganize`, `workspace_retitle`, and
`workspace_task_trace` use the same operations. Sessions with tool discovery defer all five by default. Tool writes
use the owner's confirmation card. Reads and retitle previews run as soon as requested.

## Calendar

#2029. The to-dos page switches between the list and a calendar (List | Calendar at its top, kept per device; the calendar's Day | Week | Month too). The calendar shows the to-dos that have a due date, from the same list the page already has: `GET /api/v1/todos` keeps returning them all by default, so switching needs no request and works offline from the cache. Web and Android opt into `closed_limit`. Show Done includes any older rows the list has already loaded. Android also offers to load older rows from the calendar.

- **Where a to-do goes**: due at a moment (`due_at`) on the time axis of the day and the week, the block's top edge at that moment. A due moment is not a span, so every block is the same height (about 50 minutes, a tap target). Due on a day (`due_date`, a day in the user's time zone) in the All Day row above the axis, on that day on every device. Blocks that would overlap sit side by side; on an iPhone's week, whose columns are a few characters wide, they become one block that says how many and opens their day (Android keeps them side by side there too, narrower, so each can still be dragged; #4200).
  - The web since #27121 (`web/src/lib/todo-calendar.ts` `planAxis`, the same on the To-dos page and Personal To-dos): every to-do is in sight. Each timed to-do is a line of its own in its hour (24 px, 26 px apart); an hour is as tall as its lines, `max(40, 6 + 26 × lines)` px, and the week's days share each hour's height (the busiest day's). On the day a line ends with its time, "Overdue 11:30" in red once overdue; the week's columns show the title only. A run of hours with nothing due on any day shown is one 20 px hatched band labelled with its first hour, never the hour of the moment; a click on it (or on its label, a button) opens those hours at 40 px each until the day changes, and so does a to-do dragged and held over it for half a second. In the moment's hour the to-dos due before it stack above the red line and the rest below, the line at its share of the hour as far as they allow. Past 6 in an hour, 5 lines and "N more to-dos", which opens the hour in place; the All Day row lists 6 on the day (two columns where there is room) and 3 a day on the week, past that "N more to-dos", which opens the row. "N more to-dos" is one pill everywhere (the accent's, red while an overdue one is among those it hides, "+N" in a phone's month). Within an hour minutes map linearly onto its height, within a band onto the band: a click makes a to-do there, a drag lands at the quarter hour under its top edge, and one let go where it was picked up keeps its time. Personal To-dos scrolls the axis inside the calendar, so it opens where `firstHour` says with the day's head and All Day row in place.
  - iOS / iPadOS since #27122 (the web's #27121, its rules in iOS points that grow with the text): each timed to-do is a line of its own in its hour, its tick, the title with its flag and bell, and at the trailing end on a day its time ("Overdue 11:30" in red once overdue), after a state someone acts on in its color where there is room (needs you, working, waiting, finished unread); a few days' or a week's narrow columns keep the title, their end saying "Overdue" or the state where there is room. An hour is as tall as the day shown with the most lines in it (`TodoCalendar.axis`: 3 pt above the first line, 26 pt a line, 40 pt at the least, the moment's hour 10 pt more); past six in an hour of a day, five lines and the pill "N more to-dos" (red while one it hides is overdue), which shows the rest in place. A run of hours with nothing in any day shown (no to-do, none of the phone's events) is one hatched band 20 pt high, its first hour's time beside it, never the moment's hour; a tap on it or its time opens its hours, until another day is shown, and a dragged to-do or a new one's place held over it half a second opens it. In its hour the lines due by the moment's time of day stack above its red line and the rest below, on each day shown; the line sits where it falls, moved only as far as they need (5 pt either side). A finger's time is read through the hours and bands (`CalendarAxis.minutes`: as far into its hour or band as it is). The day's All Day row lists up to six (one column on a phone, two where the calendar is 600 pt wide), a week's day three; past that the last place is the pill, which shows the whole row ("Show Less" again on a day). The axis opens with the moment in its upper part on today (two hours before it, or the band that hour is in), an hour before the first timed to-do on another day, else at 8:00; Today scrolls back to the moment, and pages either side keep the same time in sight. The moment's time is white in a red capsule; a week's other days carry its line faint. Two fingers pinch the least an hour takes (and an opened band's hours) taller or shorter, 40 to 150 pt, the moment between them staying under them, kept per device (`todos.calendar.hourZoom`, a factor of the text size's hour). The sizes grow with the text (`@ScaledMetric`, so a line holds a whole line of it), and so do the month's weeks, whose Stacked days show dots from the xxLarge text size on. A to-do due at a moment is drawn in its hour however late: 23:59 is a deadline with a time, not a day (a day without a time is `due_date` and goes in the All Day row; the hub never stores one as 23:59, so there is nothing to tell apart); scrolled to its end the axis shows the day's last line whole (`TodoCalendarTests.testALateToDoScrollsIntoSightWhole`).
- **The month**: each day shows up to three lines (all-day first, then by time), or two and "+N" (phone) / "N more" (iPad, Mac). On the web (#27121) that is the "N more to-dos" pill, which lists the whole day in a popover with "Open this day ›" at its foot. Tapping a day opens it in the day view; on Android a sheet lists that day's to-dos first (state, when, flag and bell; a tap on one opens it, as the month did before the day and week), with Show Day to open the day view.
  - iOS / iPadOS since #18857, as the system Calendar's: the months scroll up and down, one under another (a year either side of the one opened, the list centred again when a month further off is asked for), each with its name over its own days only; the weekday row stays on top; the Back above names the year of the month in sight; Today scrolls back. A day's figure is today's red disc or the weekend's quieter one, with the Chinese calendar's day in Simplified Chinese. The month's menu picks its style, kept per device (`todos.calendar.monthStyle`): **Stacked** (the default: each to-do a tick ring and its title, red once overdue, filled once done; an iPad with its time), **Compact** (a few dots in the to-dos' colors) or **List** (dots, and the picked day's to-dos listed under the months with their ticks; a tap on a day picks it, Today picks today). A day with more than three to-dos shows two and the pill (#27122): "+N" on a phone, part of the day, whose tap opens its card; "N more to-dos" on an iPad, a button that lists the day in a popover (each with its tick, in the card's order) with Show Day at its foot; red while one it hides is overdue. In Stacked and Compact a day opens its day level on an iPad; on a phone (#21698) it opens the day's card from the bottom (`TodoCalendarDayCard`, as Android's day sheet), half the screen high, dragged up to the whole screen and down to close, while the months above it still scroll and a tap on another day changes the card (the picked day marked as the list style's, its week scrolled above the card when the card covers it). The card lists every to-do and event of the day whole, what is still to do first (#26076, `TodoCalendar.cardOrder`): open to-dos and the phone's events, overdue ones first, then all-day, then by time; then the done ones, all-day first, then by time (the hub and the Personal To-dos module order no day; the month's lines and the axis keep the drawing order: all-day first, then by time). Each row: the to-do's tick (done or open again with Undo, as on the axis), its title, its time or All Day (overdue in red), and under it the state's dot and word, the project and the Agent (the session's title, the one linked last, "+N" for the rest; how many Agents when that title only repeats the to-do's), a flag and a bell. A row opens the to-do inside the card, the whole screen high, its Back coming back to the day; an Agent opened from there closes the card first. An event opens its read-only card. A tap on one of a day's lines opens the same card with that line marked. Show Day in the card's bar opens the day level, zooming out of the day as a tap did before; leaving the month closes the card. A to-do's line is dragged to another day of any month in sight (`MonthDropMap`: each month's grid as laid out in the scroll's content, with the scroll counted), near the top or bottom the months scroll on.
- **Looks as in the list**: the bar and the dot are the state's color (needs you, working, done unread, not started); overdue is red, before the state; done is faded and struck through (Show Done, in the calendar's options, hides them, per device); a flag for high priority and a bell while a reminder is still to be pushed, as on the row. A reminder is not drawn on its own: it is not something to do, and would show the to-do twice. The moment is a red line on today. On iOS (#18857) an overdue line keeps the neutral fill: its tick and its "Overdue" are red, so an evening of past to-dos still says what each waits on.
- **Ticking one** (iOS / iPadOS, #18857): the line's tick marks the to-do done, or open again once done, as the list's swipe does (`TodoDoneUndo`: at once, with Undo in the toast, a light tap); the V1 list's Upcoming calendar uses that list's own tick (`TodosListModel.tapTick`), and one someone works on opens instead, where Done asks first. VoiceOver reads the tick as the list's ("<title>", "Not done" / "Done").
- **Without a due date**: not on the calendar; a bar under it says how many and goes back to the list.
- **Moving around**: Today, previous / next, and on iOS and Android a sideways swipe; the day view has the week's strip (a dot for each open to-do, a few) to pick a day; a day of the week, or of the month, opens that day. A swipe from the screen's left edge stays the system's Back on a pushed To-dos page (#18857): no swipe, hold or scroll of the calendar takes a touch that starts there (`TodoCalendarTests.testLeftEdgeSwipeGoesBack`), nor a day's card that is up (#21698, `testLeftEdgeSwipeGoesBackWithTheCardUp`).
  - iOS / iPadOS levels (#18857, as the system Calendar): on a phone there is no Day | Week | Month control. The day level's menu beside List | Calendar picks Single Day or Multi-Day (two days from the one shown, a day a swipe; the stored `week`); the period row's Back goes up ("‹ November" to the month, "‹ 2026" to the year); a month of the year opens the month, a day of the month opens the day level last used. Down a level zooms out of the place tapped, up closes back into it (`CalendarZoom`); a fade under Reduce Motion and for a level picked from an iPad's control or the day level's menu. An iPad keeps the segmented Day · Week · Month · Year, its title going up a level, with previous / next. The year shows its months three across, this month and today in red, a dot under each day with an open to-do; up and down it goes on to the years around. The day and the few days (an iPad's week) follow the finger and settle on a page by how far and how fast they were let go, keeping the hours in sight (`CalendarPager`); the week's strip turns a week the same way. VoiceOver turns pages with its three-finger swipe.
  - Today is a red disc (red figures while another day is picked), the picked day a disc in the text's color, the weekend's figures quieter; the day view's date line under its strip is the page's heading. In Simplified Chinese the days carry the Chinese calendar's day (its month's name on the first), the date line its whole date and the year its name, from the system's Chinese calendar (`CalendarLunar`); other languages show none.
- **Where a week starts**: on the system's or browser's first day of the week, the same for the day's strip, the week and the month. Apple: the first weekday the user chose (Language & Region), else Monday in Simplified Chinese or on the Chinese mainland (Apple's data still says Sunday there; current CLDR and the browsers say Monday), else the region's (`TodoCalendar.userCalendar`). Web: `Intl.Locale` week info for the browser's language (`zh-CN` Monday, `en-US` Sunday); a browser without it goes by the language's region (`weekStartDay`). Android: the region of the app's language (the web's CLDR table; a language without a region goes by its usual one, `zh` → CN, Monday; `weekStart` in `core:domain`).
- **Making one**: tapping the empty axis offers a new to-do due there (snapped to the half hour; the All Day row: that day), only its title to type (`TodoQuickAddSheet`; the reminder, priority and notes are set on its page; at the accessibility text sizes the date is a wheel under its label and the sheet opens full height, as in "Change Due Date…"). The page's "+" in the calendar makes one due on the day shown; with a phone's day card up (#21698), due on the card's day, over the card. `POST /api/v1/todos` takes `due_at` / `due_date` with the title.
  - iOS / iPadOS since #18857, as the system Calendar: a tap on the empty axis makes nothing. A finger (or a pointer) held still there 0.35 s places "New To-Do", ringed in the accent with its time in the hours' column, which follows the finger a quarter hour at a time (`Theme.CalendarGrid.snapMinutes`, a tick at each; over the All Day row, that day; near the axis's top or bottom it scrolls), and where it is let go New To-Do opens due then. A hold on a to-do picks that to-do up instead; one on its tick means nothing. For VoiceOver each hour is an element with a "New To-Do" action ("New To-Do on <day>" for each day of a few days or a week).
- **Moving one** (#2045; the web, iOS / iPadOS and Android): drag a to-do on the axis of the day or the week to another time (its top edge snaps to the quarter hour) or another day's column, onto a day's All Day row (due that day, all day), or in the month onto another day (the same time there; an all-day one stays all day). Every to-do on the calendar can be moved, done ones too. While it is dragged, it fades where it was and where it would land shows with the time; letting go saves it at once (`PATCH /api/v1/todos/{id}` with `due_at` or `due_date`, either replacing the other), dropping it where it was sends nothing, and a failed save puts it back and says why. A mouse drags after a few pixels of movement, so a click still opens the to-do; a touch drags after a press held still, so a swipe still scrolls and turns pages.
  - Web: a touch picks it up after 350 ms; Escape puts it back. The drop rules are pure in `web/src/lib/todo-calendar.ts` (`dropOnAxis`, `dropOnDay`, `dropPatch`).
  - iOS / iPadOS: a press held still 0.35 s picks it up on the day, the week and the month; on an iPad a trackpad or mouse drags after a few points of movement. While it is carried the time shows in the hours' column, the page doesn't turn, and near the top or bottom edge of the axis, or of a month taller than the screen, it scrolls; a phone's week block that stands for several still opens their day. A light tap on pick-up, a tick at each new quarter hour or day; once the hub has it, a success haptic and a toast "Moved to …" with Undo; a failed save puts back only that to-do with an error haptic and the error. VoiceOver and Switch Control have "Change Due Date…" on each to-do of the day, the week and an iPad's month (a date and All Day, saved the same way; at the accessibility text sizes the date is a wheel under its label and the sheet opens full height, `FormDatePicker`). The drop rules are pure in `apple/Shared/TodoCalendar.swift` (`dropOnAxis`, `dropOnDay`, `moves`, `due`); the gesture, where a finger is on the grids and the save are in `apple/Persona/Views/Todos/Calendar/TodoCalendarDrag.swift`, the store's side in `TodoStore.reschedule`. The Mac app is frozen and doesn't drag.
  - Android (the day and the week, #4200): a long press on a block or an all-day chip picks it up, as in the month; the block's top edge, where the finger carries it, lands on the quarter hour (00:00 to 23:45) in the column under the finger, the target drawn in the accent with the time over the block; above the axis, the All Day row of the day under the finger takes it all day. Near the axis' top or bottom edge it scrolls (not over the All Day row, a place to drop on). A to-do let go at its own quarter keeps its own minute (18:07 stays 18:07). A sideways swipe turns the day or the week; not while one is carried. The same buzzes, snackbar, Undo and failure as the month; a block's "Change Due Date…" for TalkBack and Switch Access. Day | Week | Month beside List | Calendar, kept per device (the month until another is picked, the calendar Android users had); the day and the week turn with Today, previous / next and a swipe; the day view's week strip and the week's day headers open a day.
  - Android (the month): a long press on a to-do drawn in a day picks it up, after the system's long-press time (it follows the user's touch-and-hold delay); those folded into "+N" are moved from the day's sheet with "Change Due Date…". A block follows the finger with where it would land ("Thu, Nov 19, 18:00"), the day under it is outlined in the accent (the faded days of the months around count), the month doesn't turn while one is carried, and near the top or bottom of a month taller than its space it scrolls. A tap on pick-up, a tick at each new day; once the hub has it, a success buzz and the shell's snackbar "Moved to …" with Undo (which moves it back without a second notice); a failed save puts back only that to-do and is shown as the shell shows failures (an error buzz; a nudge while offline). TalkBack and Switch Access move one without dragging: the month's day has "Change Due Date: <title>…" for each of its to-dos, a row of the day's sheet "Change Due Date…"; both open a sheet with the date, All day and the time (18:00 for an all-day one given a time, as iOS), saved the same way. Drop rules pure in `core/domain/.../tasks/TodoCalendar.kt` (`dropOnDay`, `moveTo`, `monthDropIndex`, `edgeScroll`), the save in `TasksStore.setTodoDue`.
- **What it draws**: entries, not to-dos (`CalendarEntry`: a source, a title, a start, an optional end, all day or not, the state's look). A to-do is one source (`TodoEntrySource`); the phone's calendar events are another (below), and the layout (`TodoCalendar`: the days of a mode, clusters, event lanes, what a month's day fits, where a finger lands) takes both.
- **The phone's calendar events** (iOS / iPadOS, #18857): off by default; Settings › Devices & Persona Server › This iPhone › Calendar, "Show Events in the To-dos Calendar", turns them on, and asks for calendar access then, the one place it is asked for: the calendar never asks (`TodoCalendarTests.testTheCalendarNeverAsksForCalendarAccess`); refused, the switch stays off and iOS Settings opens. They are read on the phone only (EventKit, off the main thread, for the range shown, again when the phone's calendar changes; `PhoneCalendarEvents`), never sent to the hub and never written back. A timed event is a block as long as it lasts in its calendar's color, under the to-dos' lines, side by side where events overlap (`TodoCalendar.eventLanes`); one past midnight runs on from the next day's top; an all-day one is a chip in the All Day row of each day it covers. In the month an event is a line with its calendar's color where a to-do's ring would be (dots in Compact and List), and a day's VoiceOver value counts its events apart from its to-dos; the year counts to-dos only. An event is never dragged or ticked; tapped, a read-only card says what it is, when and its calendar, with Open in Calendar (the system Calendar at its day). A hold on an event still makes a new to-do there. DEBUG `-calendarSampleEvents YES` draws made-up events instead, so the UI tests never meet the system's prompt. A source is asked for the days shown (`entries(in:)`), so once the hub pages its to-dos the calendar can ask it for a range (`due_from` / `due_to` on `GET /api/v1/todos`, written as `todo_list`'s `due_after` / `due_before`).
- **Code**: `apple/Shared/TodoCalendar.swift` and `TodoCalendarAxis.swift` (pure, `TodoCalendarTests`), `apple/Persona/Views/Todos/Calendar/` (the views; the Mac's to-dos page shows the opened to-do beside the calendar), tokens in `Theme.CalendarGrid`. Checked by `TodoCalendarTests` (iOS UI, mock hub: showing, opening, adding, a phone's day card (#21698), and moving by drag, by a pointer on the iPad and by "Change Due Date…"). Android: `core/domain/.../tasks/TodoCalendar.kt` (pure, `TodoCalendarTest`), `feature/agents/.../TodoCalendar.kt` (Day | Week | Month, the month, the day's sheet, the drag, "Change Due Date…" and `TodoQuickAddSheet`), `feature/agents/.../TodoCalendarTimeline.kt` (the day and the week: the strip, the All Day row, the axis), tokens in `CalendarTokens`, checked by `TodoCalendarDragTest` (the month), `TodoCalendarAxisTest` (the day and the week: switching, paging, moving, Undo, making one, "Change Due Date…") and shots `TodoCalendarShotsTest`.

## Read-only progress board (web)

#12713. The web To-dos page's Board mode uses the already-read `GET /api/v1/todos` rows; it adds no manager route, storage or model/Agent work. It lists open rows by their stored `project` (No project for none), with responsible party, latest progress time and one-line summary, and an owner-decision mark. Per-project open / waiting / stale counts use the page's existing `countsAsOpen` and `owner_decides` rules. Staleness is strictly longer than a positive hour threshold (72 by default, kept only in the browser); it reads latest progress, or `created_at` when no progress exists. The board has no editing, completion, assignment or automatic follow-up controls; a row opens the ordinary to-do detail. The exact progress-source precedence and browser checks are in `docs/web/web.md` and the display rules in `docs/design/DESIGN_SYSTEM.md`.

## List filter and sort

#3740 (Android, iOS and the web). Beside List | Calendar (on the web, beside the search field), the list view has one filter button whose menu picks what the list shows and how rows are ordered; both are kept per device (per browser on the web) and worked out on the device from the list it already has, so nothing is asked of the hub.

- **Show**: All (the default), No due date, Today, This week, This month, each with how many to-dos it would show. Today, This week and This month take the to-dos due in them (a due day by its day, a due moment by itself) and also open to-dos already overdue; a done to-do counts only by its own due date. The week is the calendar's ("Calendar" above): Monday to Sunday in Chinese, the same days the calendar view shows.
- **Sort by**: Recent activity (the default: most recently active first, the list as it always was), Due date (earliest first, those without one last) or Priority (high, normal, low; then by due date). Rows are ordered inside each status section; the sections keep their order, so Needs you stays first. A merged row sorts by its earliest due and its highest priority member.
- **With the sections and counts**: the search and the filter pick the to-dos first, then the SOP places them (`docs/assistant/todo-status-sop.md`), so a section with nothing left does not show and each section's count is the to-dos its rows list. Only whether a failed start was superseded (SOP rule 1a, #3713) is decided on every to-do: a search or filter that leaves out its finished work does not put it back in Needs you, nor in the count of those the filter leaves out. A filter opens Other open; Shelved and Done stay folded with their counts. Needs you is filtered like the rest, and a line over the list says how many to-dos waiting on the user it leaves out ("1 more waiting on you, not in This week"), with Show all. The sidebar's badge and the assistant's Progress read every to-do, whatever this page shows (the badge counts only the open ones that need the owner, "Sidebar and main navigation" below).
- **Seen**: an active filter shows as a chip beside the button that clears it (`docs/design/DESIGN_SYSTEM.md` 3.4, "List controls"); the button is filled while the filter or the order is not the default (on the web it carries a dot). A filter that leaves nothing says so ("Nothing due this week") with Show all.
- **Code**: Android `core/domain/.../tasks/TodoListFilter.kt` (pure, `TodoListFilterTest`) holds the date / sort / grouping rules. The legacy `feature/agents/.../TodoListControls.kt` menu that drove them was removed with the unreachable `TodosScreen` shell in #34278 PR-4; the task-kernel list (`android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/PersonalTodosScreen.kt`) currently exposes only the simpler Active / Someday / Done strip (`PersonalTodoFilter`), so the full date / sort / group-by menu and its `TodoListPrefs` persistence are not yet ported to the kernel. The pure rules remain the parity reference alongside the iOS and web implementations; see `docs/android/android.md`.
- **Code**: iOS `apple/Shared/TodoListFilter.swift` (`TodoListLogic`, pure, `TodoListLogic.list` the filtered sections and the line; `TodoListFilterTests`; the week from `TodoCalendar.userCalendar`), the button and the list in `apple/Persona/Views/Todos/TodosView.swift`, kept in `UserDefaults` (`todos.filter`, `todos.sort`); `TodosListTests` (UI, mock hub `MOCK_MANAGERS=0 MOCK_TODO_LIST=1`) taps "N related" and the filter.
- **Code**: web `web/src/lib/todo-list-filter.ts` (pure: `matchesListFilter`, `listFilterCounts`, `sortTriageGroups`, `hiddenWaiting`; `todo-list-filter.test.ts`), the button, chip and line in the former To-dos page (`Todos.tsx` and `Todos.filter.test.tsx`, removed in #27863), kept in `localStorage` (`persona.todos.filter`, `persona.todos.sort`). The filter also narrows the grouping by folder; the order applies to the status sections. The header's counts follow the filter, not a search.

## Smart Categories

Smart Categories (#21001) are an optional way to organize the legacy To-dos list across Personal and Tasks. Each manager
keeps up to eight ordered categories in its Postgres settings, and each to-do has at most one assignment in
`todo_category_assignments`. The assignment is separate from the authoritative to-do ledger. The `#19908` Task Kernel,
personal checklist and workspace contracts keep their own storage and switches.

In Web To-dos, open the grouping menu and choose **Manage categories**. The toolbar gains a category filter and **By
category** grouping when categories exist. Starter categories fill the settings form for review. Automatic matching and
the optional AI fallback both start off. Saving, pausing or reordering categories applies to new to-dos and later edits
to their titles, projects, origins or repositories. A category can be paused for automatic matching while keeping its
existing assignments and manual choices. Removing a category clears it from the list and preserves manual locks on its
to-dos.

Rules use a linked repository URL, a knowledge-base project slug, a source, a literal title phrase or a Go regular
expression applied case-insensitively to the title. Repository rules take precedence over project rules, then source
rules, then title rules. Category order breaks ties. A GitHub Inbox item matches either the GitHub or Inbox source rule.
These checks use zero model calls. The opt-in fallback queues one bounded background classification per unmatched
to-do. It sends only the title, candidate IDs, names and hints to the configured Inbox triage model, with the KB model
available when triage is unconfigured. Inference and result persistence run separately from the foreground category
lock. The store applies a result only while its input attempt and catalog revision are current. A full queue, an
unavailable model or an unclear result leaves the to-do uncategorized. The classifier cannot start work or change a
task's lifecycle.

Legacy list and detail rows expose optional `category_id` and `category_source` (`auto_rule`, `auto_ai`, `manual`).
Choosing a category or choosing Uncategorized manually locks that to-do. The detail offers a rule based on one linked
repository, the project, or the title phrase, in that order. Saving the rule requires the same manual assignment and
matching evidence to still be present. The same rule is moved into the selected category if it existed elsewhere.
Category writes use the list revision and push so active clients can refresh without changing the board or count revisions.

| Owner route | Contract |
| --- | --- |
| `GET /api/v1/todos/categories` | The selected manager's `revision`, `enabled`, optional `use_ai` and ordered `categories`. A new manager returns an empty list. |
| `PUT /api/v1/todos/categories` | Replace the catalog using its current `revision`. Omit `id` for a new category. A stale revision returns `409`. |
| `PUT /api/v1/todos/{id}/category` | Set `category_id` to a known ID or `""` for Uncategorized. Returns the manual assignment and a `rule` suggestion when available. |
| `PUT /api/v1/todos/{id}/category/rule` | Save the supplied `category_id` and `rule` suggestion. Returns the updated catalog. A stale suggestion returns `409`. |

## Project

#2581. A to-do can belong to one knowledge-base project (`todos.project`, its slug; `todo_project.go`), usually a long-term one standing for an area of the user's work. The knowledge base already keeps these areas with a summary and a timeline; the to-do only points at one.

- **Setting it**: the apps through `POST` / `PATCH /api/v1/todos` (`project`), the assistant through `todo_create` / `todo_update` and each `task_plan` task's `project`. A slug, a name or an alias is accepted (`kb.Engine.FindProject`; a merged project's name leads to the one it went into) and stored as the slug; no live project of that name, or the knowledge base off or not open, is refused. The assistant's CLAUDE.md tells it to set one when the area is clear, reusing an existing project (long-term first) and never making a near-duplicate.
- **Outcomes**: a finished task in a project writes its conclusion to that project's timeline only ("Record conclusions on completion"); the directory-inferred projects get it when it has none, or when its project was deleted or ignored since.
- **The web To-dos page** groups open to-dos under their project's name (from `GET /api/v1/kb/projects`; the slug while the list is not loaded) before the groups by repository, which only to-dos without a project still fall into; those with neither go last under **Unsorted**. The detail picks the project from a menu (long-term projects first). An area's group never folds for being quiet and shows no "Done" when no agent is at work: its to-dos are the user's open ones. The iPhone and iPad (#7077) show it too: a **Project** row in the detail with the due date, reminder and priority (the same choices and order as the web's picker), and **Group By › Project** on the To-dos list (a section per project, the one with the most pressing to-do first, then **Unsorted**, then Done folded, as the other groupings). The Mac and Android ignore the field for now. Checked by `scripts/test/web_todo_project_e2e.py` (mock hub, light and dark, wide and phone width).

## Requests in pieces

When one thing the owner asked for is split into several pieces of work, the pieces say so on the to-dos themselves (`assistant/todo_pieces.go`): `part_of` is the to-do that stands for the request (its root, usually the owner's words as a to-do). `after` is the to-dos a to-do waits for: any to-dos, pieces of the same request or not, with or without `part_of` (#26743: before, `after` named only pieces of the same request, and an assistant asked to make one task wait for another made up a request to hold them). The web's To-dos page draws them as a graph under **By request** (`docs/web/web.md` "Todos").

- **Who writes them**: the assistant through `todo_create` / `todo_update` and each `task_plan` task's `part_of` / `after`, the apps through `PATCH /api/v1/todos/{id}`. The graph is advisory by default; owners can opt into enforcement below.
- **The manager's checks**, whenever they are written: the to-dos named exist; a to-do names neither itself nor a to-do that is itself a piece (one level: a request's root is no piece, and a to-do with pieces cannot become one); `after` closes no cycle and a piece does not wait for its own request (done only once its pieces are); repeats and blanks are dropped. Changing `part_of` leaves `after` as it is, and a to-do others wait for can move to another request or out of one. A refusal says what is wrong (a tool error, or 400). The write checks them once more while holding the to-dos' write lock (`todoBook.writing`, taken by every link write: `editTodo`, `insertTodo`), so two writes at once that each pass against the graph the other is changing (A after B, B after A) can't both be stored: the later one is refused (#8556 review).
- **A piece that waits** is a to-do with no Agent. Made with `todo_create` and `part_of` by a conversation that may hand out tasks, it is that conversation's (`origin`, as a leader's pieces are, but not supervised until an Agent works on it), so when its turn comes `task_plan` with its `todo_id` runs an Agent on that same to-do: its id, and every `after` naming it, stay. From an Agent's session it is a plain to-do.
- **`task_plan`** checks a task's links when the plan is made and writes them when the task starts. For advisory requests, a stale link is logged and left out rather than stopping an approved start. The apps' edits of a plan card do not change links.
- **Deleting** a to-do leaves its id in other to-dos' `part_of` / `after`. The graph cannot draw edges to missing nodes; enforced starts stay blocked until their references are repaired.
- `todo_list` / `todo_get` show a piece as `(piece of todo_…, starts after todo_…)`, and a to-do that only waits as `(starts after todo_…)`. The assistant tells the owner in plain words ("B starts once A is done"), never the field names (`prompts/assistant/claude_md.md`, the `persona-work` guide's record page).
- **The request's own row** (web, #11858): its status line says its steps as the hub counts them on its view (`view.steps`, closed of all; iOS's "Steps 2/5"): with no Agent of its own, "Steps 1/3" in place of Not started and nothing about handing it over, and once every step is closed "3/3 steps done · Next step not arranged yet"; with one, "· Steps 1/2" after its Agent count. Its page says the same. A row without the view (an older manager) reads as before; its section is unchanged.

### Enforce prerequisites at launch

An owner can set `{"require_accepted_after":true}` on the root to-do with `POST /api/v1/todos` (alongside `title`) or `PATCH /api/v1/todos/{id}`. It defaults to `false`. Use the existing `part_of` and `after` fields to relate pieces; there is no separate editor or assistant tool for the switch. This gate applies to manager task plans, not to standalone agents launched outside a plan.

1. Create the pieces, then use `task_plan` with each piece's `todo_id`. To change a recorded piece's links, edit that to-do rather than putting new links on the plan. A plan for a new piece can instead supply `part_of` and `after` directly, but stale links must be fixed before that plan can start.
2. Approve the plan on its card. A piece with prerequisites requires explicit approval even if other policies would let it start immediately. Independent pieces can start without waiting for one another. Blocked pieces list the outstanding to-do IDs in their queue status and do not take a machine slot.
3. A prerequisite clears on an accepted task review, not when its agent merely finishes a turn or when its to-do is marked Done. If the review asks the owner to verify it, the gate also waits for their Pass. A reopened, cancelled, deleted, or unaccepted prerequisite stays blocking; the **By request** graph uses `prerequisite_blockers` from the to-do list to show the manager's state.

An approved start is remembered across manager restarts and rechecked by the task queue (normally within a minute). After it clears prerequisites, normal capacity checks still apply. A waiting start checks the prerequisites it was approved with as well as any new links; removing a link or turning enforcement off does not waive that approval's prerequisites. To release work with revised prerequisites, cancel the old start and approve a new plan. If the manager loses confirmation of a launch, it does not send it a second time automatically: check the computer. This version does not support direct Retry or a `continues` handoff for gated starts; after a definitive failure, make a new plan on the same to-do and approve it.

The manager uses the saved prerequisite graph for to-do views, wake delivery, queues and launch checks.
A legacy `after` write creates or replaces `todo_done` bindings in the same transaction. The `after_ids` column
remains the v1 read projection. Approved `blocked_by_pr` input creates `pr_merged` bindings. An upgrade imports
existing bindings and legacy inputs once. Saved stage and contract names remain context. Plain legacy `after`
edges stay advisory for ordinary v1 starts and remain enforced for existing workspace and request queues.
Turning off To-dos v2 keeps approved prerequisite and PR waits in force.

A repeat that matches an existing to-do reports a conflict when that to-do lacks a requested binding. An active
edge is satisfied by a current fact observed at or after the edge's creation. A PR wait requires an observed merge.
A manual wait can be confirmed with `POST /api/v1/todos/{id}/blockers/{blockerId}/satisfy`. The v1 API still accepts
and emits `external_pr` for PR bindings and `resolved` for the satisfied state. An explicit removal cancels an active edge.
Deleting a prerequisite leaves the waiting to-do's binding in place. A missing, cancelled or failed-to-start prerequisite
holds the gate. Deletion, cancellation, launch failure and reopening return a previously satisfied edge for an unstarted
dependent to active in the same transaction, with a new epoch and its earlier wake receipt cleared. Removing or
demoting the delivery link that satisfied a still-open prerequisite applies the same rule: only an unfinished, unstarted
dependent returns to active with a new epoch and has its old readiness wake marker cleared. A completed prerequisite,
or a started or completed dependent, is unchanged. Open prerequisites are revalidated against current delivery roles at
readiness and delivery boundaries, and reference or removed PRs never appear as upstream delivery evidence.
Queued dispatch claims lock the affected to-dos and check the saved graph in the same transaction as the queue update.
The manager checks the gate again before sending a launch to the node.
Satisfaction commits its wake receipt with the edge. After commit or after restart, the manager rechecks the
receipt and hands it to the supervision outbox. A stale observation or an old receipt cannot settle the new epoch.

Split, merge and reorganize use the same relation command. The operation keeps unrelated bindings in place and
specifies which edges to retarget or cancel. Split children store `split_from`. A merged source stores
`merged_into` and closes with the same reason through the lifecycle state machine. Its original notes and review
history remain available. To-do creation and reassignment store direction ownership in `direction_id`. Older
rows with unset ownership retain their previous attribution. Moving a to-do in the hierarchy leaves its saved
direction and execution dependencies in place. Critical-path ranking follows active to-do prerequisite edges.

- **A scheduled round is told what nothing will pick up.** Under `autonomous`, the
  `<persona-work-queue>` block of a scheduled round carries four patrol lines ahead of its queue lines
  (`assistant/autonomy/patrol.go`), each a count and at most three entries, with titles cut to 30 characters and
  direction names to 24:
  - **Ownerless to-dos**: open tasks with no supervisor that neither a current direction nor the main conversation
    would pull by autopull's ownership rule. A cancelled task, a failed start, one put off to Someday and the owner's
    personal items are left out.
  - **Starving directions**: a direction with ready to-dos and room under its cap, whose oldest ready to-do is more
    than an hour old and which was not woken in the past hour, with the latest autopull outcome as the reason. A
    direction never woken since the hub started counts from the hub's first autopull sweep, so a restart neither
    makes every direction starving nor hides one for good; with autopull off no direction is listed. When the
    autopull reading is not available the line says `unknown`.
  - **Half-moved to-dos**: labelled for a current direction that has a conversation, still supervised by another
    conversation, with no Agent working on it.
  - **Waiting over 7 days**: an open task that carries `waiting_kind` or `waiting_on` and has not changed for seven
    days. Autopull never pulls a waiting to-do, and the mark has no expiry of its own.

  The lines are the same for every session that gets the block, and the block's bound grew by 950 characters to
  hold them, so the queue lines keep the room they had. The daily list of handed-out tasks nothing works on
  (`assistant/card_ledger_unattended.go`) is split the same way, into the ownerless ones and those queued in a
  direction or with a supervisor, and the self-check's stalled summary counts the first part as optional
  `unassigned`.

### Direction label and supervisor

A to-do's `direction_id` says which direction it is filed under; its supervision ledger says which conversation
watches the task while it runs; `conversation_id` ties it to one conversation's room. They are separate facts, and
changing the label alone never moves a supervisor.

- **Who a to-do belongs to** is read in one order everywhere work is pulled, listed or claimed: the supervisor its
  ledger names; without one, the current direction its label names; without either, the conversation that opened it.
  So a to-do that is only filed under a direction is that lead's to pull (autopull), list
  (`todo_list` with `conversation_id="self"`) and take (`task_plan` with `todo_id`), and no other lead's.
- **The label names a current direction or nothing.** `todo_create`, `todo_update`, a `task_plan` task's
  `direction_id` and `POST /reorganize` refuse an ended direction or any other string. Ending a direction clears
  the label of the open to-dos that were only filed under it.
- **Handing a supervised task over** is explicit: `todo_update` with `transfer_supervision=true` moves the
  supervisor with the label, by the same move as Move to and `agent_transfer`, and asks nobody. The target is the
  `direction_id` of the call (`""` is the main conversation) or, when the call leaves it out, the to-do's current
  label. The main conversation may move any open supervised task; a direction's lead only one it supervises; the
  owner's own to-dos stay theirs. The call's fields are saved first and the new lead is woken last, so
  `todo_update(id, direction_id=D, transfer_supervision=true, conversation_id="")` hands a task over whole. A
  to-do with no ledger gets none: only its label is written.
- **The receipt says what did not move.** After a call that names the direction, the room or the transfer,
  `todo_update` adds who still supervises the to-do, which room it is still tied to, or who an unsupervised to-do
  with no current label falls to.

Supervisors judge the meaning of review notes and Agent closeouts. The manager checks explicit criteria, owner decisions, required delivery proof and linked deferred work using their saved records.

Under To-dos v2, a bound target with no active or merged delivery PR contributes to `target_count` and keeps its `missing_pr` state when it holds the gate. The gate then omits `blocking_repo` and `blocking_pr`, and the binding alone leaves the task in its original list section. Gates held by an active delivery PR report the review, CI or merge state with the responsible repository and PR. Reference repositories contribute only to `reference_count` (#17937). The same delivery PR membership and observations decide a merge-based unlock. Each target needs a merged delivery PR and all its remaining delivery PRs must be merged. A green and approved open PR can make the repository ready for merge while dependents still wait for the merge itself.

An internal prerequisite in `active_blockers` carries its current `target_title` and optional `target_status` (`open`, `done` or `cancelled`). The original `target_ref` remains the edge reference. Two or more open to-dos waiting on the same prerequisite share a `shared_blockers` entry of kind `todo` with its title as `label` and its `target_todo_id` and `target_status` when available. A missing or inaccessible target has a localized label and no status or navigation link. A prerequisite-driven `wait` uses the linked to-do kind `todo_handoff` with the target title in `waiting_on`. Multiple blocker edges to the same prerequisite count as one wait (#17937).

External PR observations run separately from the supervision tick and reuse recent results. Source observation time
orders the facts. The manager refreshes a merge observation that predates a new wait. A failed lookup backs off and leaves the blocker in place. The merge queue rebuilds its order
from saved PR observations and conflict blockers. When the head merges, closes or is dismissed, the next queued task
receives a supervision wake. The PR sweep can recover that wake after a restart. Agents decide how to resolve
conflicts. Write-scope advisories use the current saved plan bindings for open tasks.

## The assistant's todo tools

#1683. The assistant has the user's to-dos as MCP tools (`todo_tools.go`, descriptions in `prompts/mcp/todo/`), so it can note what the user asks it to, or a batch of deadlines from a mail, without a hub token:

| Tool | What it does | Confirmed on the phone |
| --- | --- | --- |
| `todo_list` | Open to-dos and failed starts by default, earliest due first (none last), filtered by state, due before / after, overdue, with or without agents, project, words | — |
| `todo_get` | One in full: notes, agents, the task it is, its pending user decision and decisions in force | — |
| `todo_create` | `title`, `notes`, `due` (a day, a moment in the user's time zone or RFC 3339, `2h` / `3d`), `remind` (a moment, not past), `priority`, `project`, `part_of`, `after` (any to-dos that must be done first, "Requests in pieces"). An open to-do with the same title, due date, kind and project is returned on retry. A different requested parent is reported as a conflict. | No |
| `todo_update` | Title, notes, due, remind, priority, project, `direction_id`, `conversation_id`, `part_of`, `after`; `""` / `[]` clears. `transfer_supervision` also hands an open supervised task to the direction's lead ("Direction label and supervisor") | No |
| `todo_complete` / `todo_reopen` | Mark done / open again | Only for a task, or a to-do agents work on (completing closes its agents) |
| `todo_delete` | Delete for good | Always, except the autonomous case below |

Under `autonomous` (#26428, `server/internal/assistant/autonomy/todo_gate.go`), a card these tools would raise through `confirmTodoCard` (`todo_delete`, `todo_reopen`, `todo_complete`, including the reopen-and-resume card below) is skipped for a trusted caller, and the change runs with a structured `todo_manage` audit entry saved first (`GET /api/v1/assistant/autonomy/audit`; the entry names the tool, the to-do ids, the card's one-line summary and whether the change can be undone by hand, and it is never offered for one-click rollback). A save that fails keeps the card. The card stays for an untrusted or tainted caller, a caller or a to-do in a space that confirms what leaves it (or a to-do that cannot be found), a physical-secret, form or login card, and a `todo_complete` or `todo_delete` whose to-do still has a live Agent or an active external run. Under `guided` only a plain reopen skips the card this way: a `todo_reopen` whose input is the to-do `id` alone (or with `resume: false`), from a trusted caller, with the same checks and audit entry.

With the advanced manager setting `assistant.complete_agentless_todos` enabled (default `false`), the supervising conversation can complete its own memo without a confirmation card when no Agent is attached. A memo originating in that conversation and having no supervision ledger also qualifies. Another conversation, a planned task (with or without an attached Agent), every reopen, and health-space outbound confirmation keep their existing behavior. The setting is documented in `docs/operations/config.md` ("manager.json").

**Reopening a closed to-do to resume its stopped Agent** (#23898). A supervising conversation (a direction lead or the main conversation) can reopen a done to-do it opened or supervises and resume that to-do's latest stopped Agent in the same session in one owner-confirmed step: either `agent_send` with `resume: true`, `resume_why`, and `todo_id`, or `todo_reopen` / `task_reopen` with `resume: true`, `resume_why`, optional `resume_session`, and `text`. Ownership, latest non-dismissed Agent matching, waiting-on-user, other open to-dos, stop cause, reachability, and compactability are all checked before any confirmation card is shown. Owner approval uses a single `todo_reopen` confirmation card that displays both the to-do reopen and the Agent resume reason and message; declining leaves the to-do closed and starts nothing. If the node's start fails with a known error, both the re-link and the reopen are rolled back; if the start outcome is unknown, both remain in place so supervision is preserved. Plain `agent_send(resume: true)` without `todo_id` and background supervisor auto-resume still require an open to-do and never silently reopen a closed to-do; starting a fresh replacement Agent on a closed to-do continues to use `task_plan` with `continues`.

Persona keeps a to-do open while a linked, live Agent is monitoring, running work in the background, or waiting for a
scheduled wake. The completion tool, closing reviews and automatic completion all check this work. A supervisor can
add the requirement to the completion criteria and ask the Agent to wrap up. If the work is done but the owner must
decide whether to close despite that activity, the supervising conversation uses `accepted` with `user_check: true`;
the owner's Pass in the app closes it. A `needs_user` answer records what to do but never releases the guard. A coding
task leader instead escalates the decision to its supervising conversation with `needs_user`. The owner can also choose
Complete or Pass in the app. Declining a completion request (the `todo_complete` tool's card) keeps a supervisor from
accepting the same stretch of work before an Agent starts a new turn.

**The owner's close while an Agent still runs** (#25811; the owner chose it on 12-08, replacing #15416's permission card
in the main chat and its 45-second wait). Pressing Done (`PATCH /todos|tasks/{id}` with `done: true`) or Pass
(`POST …/{id}/accept`) in an app is the owner's confirmation: the task closes at once, whatever its Agent runs.
Nothing it runs is stopped; the hub withdraws only its own scheduled wake and work card, as for any closed task. When
the Agent still runs something, the PATCH and `/accept` success replies carry `still_running`
(`TodoStillRunning`, `schema/wire/todo-view.schema.json`): the Agent's machine, session and title, the kinds it runs
(`loop`, `background`, `monitor`, `wake`, in that order) and the wake's time. The apps say it once the task closes:
"Done: “{title}”. Agent “{agent}” is still running {things}" with **View** (that Agent's background tasks) and
**Undo** (reopen). A model, a supervisor or an extension closing the task is still refused while the Agent runs
something, and Accept all still skips such tasks (`active_work`), saying so. The asks route
(`POST …/asks/{ask}/answer`) is not one of these closes: its one action on a conclusion that says the work cannot be
done comes after the review already closed the task, so its reply carries no `still_running` (#26342).

A to-do it makes is the user's own (no `origin`), except a piece of a request it will hand out ("Requests in pieces") or a to-do it opens for a Lark topic ("Opening a to-do from a topic"): work for an agent still goes through `task_plan`. In a health conversation, anything that writes asks first (`confirmOutbound`, `health.md`). The generated CLAUDE.md tells the assistant to use `todo_create` when the user says to note a to-do or to remind them of something.

The main conversation's snapshot includes every open to-do in a compact, bounded index (question to-dos the snapshot's question line shows are left to that line), including old and personal to-dos with no `origin`; it also gives the total and a `todo_list` entrance. This is visibility only: a personal to-do stays the user's own and is not automatically supervised or dispatched to an Agent. Questions created by `ask_user` keep their dedicated snapshot section.

Only the main conversation and the ones acting for it (the background supervisor, a scheduled task's own conversation) get every task. The background supervisor's snapshot leaves out the main conversation's plan cards waiting for Start, the owner's unread chats and the iPhone line, which only the main conversation acts on (`assistant/context.go` `backgroundSnapshot`, #7315). A leader or other side conversation gets, in the task details, the open-task index, "waiting for the user to verify" and "waiting for the user's nod", only the tasks it handed out (`origin`) or supervises, under headings that say so; its first rows are taken after that filter, so other conversations' tasks never crowd its own out, and a conversation with none says "none". The total of open to-dos and the `todo_list` entrance stay (#8666, `assistant/context.go` `scopeSnapshot`). The sources are still read once for all conversations.

## Interaction design across clients

### 1. Sidebar and main navigation
- Sidebar has a **To-dos** entry with a badge of the to-dos that need the owner, not those Agents are on (web, #11085; `ownerBadge` in `web/src/lib/todo-triage.ts`). Among the open to-dos (the page's "Not done", `countsAsOpen`), quiet tasks left out (#1731), the first rule that holds wins: one that waits on the owner (`waitsOnOwner`: the page files it under Waiting on you, so a failed start to retry, an Agent that asks or was cut off, or a decision or review only they can make; or its finished work is held for their OK, `delivery.unblock = user`) counts; one whose own Agent is on it (the page's Working: working, starting, or waiting for something other than the owner to bring it back) does not; one whose pieces (`part_of`, at any depth, a loop walked once) have an Agent on them or wait on the owner does not, since a piece that waits counts by itself and the request is not counted twice; anything else counts, a personal to-do no Agent was ever on and whatever shows no Agent on it (its Agents stopped, finished work nobody looked at, a PR waiting on others). So a goal whose pieces Agents are doing adds nothing, and the same goal with one piece waiting on the owner adds 1. The badge is never more than "Not done", which is unchanged, and its tooltip and spoken label say what it counts ("2 to-dos need you"). This is the owner's preference behind #11085; maintainers decide the default. On the web's To-dos page each row the badge counts carries its mark (#11838): **Up to you** (你来处理, あなたの対応) in the badge's own accent tint, with why in its tooltip and spoken label (what it waits on the owner for, or that no Agent is working on it: `ownerNeeds`, the same rules with a reason each), and a folded section, folder, direction or "N related" says how many under it are counted ("1 up to you"). The badge and the marks come from one hook over the same inputs as the page's sections (`useOwnerNeeds` in `web/src/lib/todo-owner-needs.ts`: the current assistant's to-dos, their Agents read with the list's task rows and cards answered here, restores, one minute clock), so with nothing filtered or searched and every fold open the marked rows are the badge's number. iOS and Android still badge the open count and follow with the same rule.

### 2. To-do list and details
- List: search bar, unfinished list, collapsed completed group at bottom. Every client's default list (web, iOS / Mac and Android, #3206) is by status section (Waiting on you, Working, Just finished, PR to merge, then Other open, Shelved, Done and Cancelled folded), related to-dos merged into one row and stale ones shelved; by folder is the web's secondary view (`docs/assistant/todo-status-sop.md`). Each row shows title, state dot, linked-Agent count and latest message from the highest-priority Agent. Tap circle or swipe left to mark done.
- Search on iOS's V1 list (#10465; iOS, hubs with `todo_view`, from #10465's switch-on): the list's own field looks through the titles and notes of every to-do of the current assistant on the phone, open and closed, on the device, since `GET /api/v1/todos` returns them all; nothing is asked of the hub. What closed comes last, by the day it closed; a to-do found by its notes shows the sentence that matched (`docs/design/DESIGN_SYSTEM.md` 3.4, "To-dos list").
- Former Web To-dos dialog (#11084). The dialog accepted JPEG/PNG images, showed their thumbnails, and let you remove a mistaken selection before saving. A picture over the manager's 1 MiB or 4096 pixels is prepared in the page instead of refused (#13797, `todo-image.ts`, removed with the page in #27863). Its header is read first: a file over 64 MiB or 50 megapixels (a decompression bomb among them), or one that is not a PNG or JPEG, fails with its name before anything is decoded, and one within the limits goes byte for byte. A larger one is scaled down and encoded again with the chat's `fitPicture`, one picture at a time in the order picked. A PNG that only had to be scaled below 4096 px stays a PNG, transparency and all, when it then fits; anything else becomes a JPEG on white at 4096, 2560 or 1600 px (quality 0.8, then 0.6). It never goes below 1600 px, or below a third of its own long side, so a screenshot's words stay readable: one that would need more (a very long scrolling capture) fails with a message instead. Until it is ready the tray shows it by name under "Preparing N images…" and Create waits; a picture removed meanwhile, or picked before the dialog closed, is dropped, and a failure keeps the draft and the other pictures. The manager still checks every byte, pixel, count and type limit. Creation is one busy operation with an inline failure; retry keeps the title, notes, repository draft, selected files and operation ID, while cancel releases the local previews. Saving images alone never starts an Agent or sends an external message.
- Details: edit title/notes directly (iOS: notes can be dictated with the composer's mic, in details and in the New To-Do sheet, #2188); saved images appear under the notes and open in the existing zoom viewer. The Web reads their bytes with the to-do's credentials and manager, at most three at a time, releases object URLs when they leave the page and offers Retry on a failed read; current state; linked projects (whole-project links) and active Agents (state dot, title, machine/workspace labels, latest-message summary, update time, tap to chat; beyond session time window use snapshot and mark "Ended"; launch failures show reason/removal); collapsed "Previously involved" list; persistent bottom **Hand to Agent** and **Done / Reopen** buttons; delete in top-right more menu. On iOS the two buttons, a `StackingButtonRow`, stack whenever a label wouldn't fit beside the other (English and Japanese from xxLarge on an iPhone 17 Pro), Hand to Agent first; the button's Japanese is 「エージェントへ」 (#6151; UI `TodoPageTextSizeTests`).
- **Decisions** section under notes (web): effective decisions chronologically (question, choice, reason, time, provenance), each can **Change decision** (write a replacement) or ⋯ **Which decision did this replace?** / **Undo replacement**; when superseded records exist, **View full history**, with old records struck through. Hide whole section if hub unsupported (route 404).
- **Projects** section above Agents: each row "project · machine", with **Remove**; projects without online Agents show "No Agents currently": only sessions in current hub group, on connected computers, not offline count (same-ID computers in other groups do not; disconnected computer sessions marked unknown by hub rather than offline do not count either, matching web). Agent source says "With project <name>" or "Dispatched by <parent title>"; missing project source shows only "With project", missing parent only "Spawned", manual links unlabelled.

- **Due date, reminder, priority** (#1683): under a row's status, a flag for high priority, the due date ("Due Thu, Nov 12, 18:00", or the day alone; red and "Was due" once it has passed) and a bell while a reminder is still to be pushed. Open to-dos are ordered with what needs the user (needs you, unread; on the web also interrupted and awaiting review) first, then by due date, earliest first, then those without one as before (iOS / Mac `TodosLogic.sortTodos`, web `sortTodos`, Android `ordered`). The detail edits them: iOS / Mac a section of switches and pickers under the title (due date with All Day, Remind Me, Priority), saved shortly after each change (`TodoPlanSection`; at the accessibility text sizes each date is a wheel under its label, `FormDatePicker`, #6108); the web a row of date / time / datetime inputs and a priority menu (`TodoPlanEditor`); Android shows the line on the list only so far. Checked by `TodoPlanTests` (iOS UI, mock hub) and `scripts/test/web_todo_plan_e2e.py`.
- **Calendar** (#2029): List | Calendar at the top of the page; the calendar's day, week and month ("Calendar" above).
- **Filter and sort** (#3740, iOS, Android and the web): beside List | Calendar, filter by due date and sort inside each section ("List filter and sort" above).
- **Stage bar** (#2776; iOS `TodoStageBar` on the detail page and the chat's task card): the six steps as dots with their names under them. General work (`stage_kind`) draws none, and work closed with nothing left to deploy (`stage_done`, #11590) ends with Done after the steps it went through, all ticked, its line under the dots "Step 3 of 3 · Done". Where the six names do not fit their sixths whole (by measured width, not text size), the names give way to one line under the dots, "Step 2 of 6 · Develop", and VoiceOver reads each dot in full (#5892, `docs/design/DESIGN_SYSTEM.md` 3.8). Tests: `TodoStageTests`, UI `TodoStageBarUITests` (mock `MOCK_TASKS=1 MOCK_TASKS_NO_ASKS=1`; zh-Hans, English and Japanese at the default and the largest size, light and dark, with `TEST_RUNNER_PERSONA_SHOTS`).

### 3. Hand to Agent
- **Start a new one** or **Hand to an existing one**.
- Context follows Inbox's hand-to-AI format: `<persona-context kind="context" title="待办 · <title>" url="">notes</persona-context>` (title means "To-do · <title>"), immediately followed by user's task instructions. The manager also returns the to-do's stored images in `assistant.todo_handoff`'s additive `images` field. The hub appends them to any client-supplied images for an existing Agent and includes them with a new Agent's prompt; it sends none with an empty start, whose first message later carries them instead. On the target machine the node decodes the bytes through the same image-save path as an ordinary message, so the Agent reads image content rather than a filename or a path on the upload machine. A `task_plan` start for the to-do carries the same `images` field in its `session.start` params. An unreadable image or the node's unsupported-image refusal fails the handoff instead of pretending the Agent saw it.
- New session carries `todo_id`; message to existing session carries `todo_id` and `client_msg_id`.
- **Finding an existing one** (web, #26217): a search field (`SearchField`, as the meeting's hand-off dialog) above the live Agents keeps the rows whose shown words, the name (the folder for an untitled Agent) and the space · computer line, hold every word typed, in any case, filtered locally. A folder or computer id the row doesn't show never matches (#26991): a word of a parent folder found every Agent under it, with nothing in the rows to say why. The meeting's hand-off dialog matches its rows the same way. When the words hide the picked Agent the pick moves to the first match; when nothing matches the list says so, Send is off and the pick waits for the words to be cleared. Escape empties the field before it closes the dialog. The field takes the focus on a wide screen, not on a phone, where the keyboard would cover the rows.
- **A new one starts in New Agent** (web, #26246; iOS the same way, `TodoHandoffSheet` › `NewChatView`): the dialog's New agent tab keeps **What should it do** and the preview, says the computer, folder and launcher come next, and its button **Choose Computer and Launcher** opens the New Agent sheet over the dialog with the item as the card over the first message (`todoContextRef`, the block above), what was typed as the message (with nothing typed, New Agent's "Refer to the content above."), and the start tied to the item (`continuation.todo`, so it carries `todo_id`). The rest is New Agent's: the computer, the launcher (Model settings' default first, a blocked one with why, Manage launchers), the folder (Browse, Recent, remembered per computer), a worktree, and where the agent starts (herdr, T3 Code, …). Its Cancel comes back to the dialog as it was; once the agent is going the dialog closes. A failed start's to-do is reopened when the owner goes on to New Agent, since the hub refuses a start for a done one. Before, the tab had its own computer, launcher (#4384) and folder fields; the folder opened empty, which means the computer's home, and a runtime bound to its projects (T3 Code) turned every such start down.

### 4. Agents view integration
- Agents grouping supports **By To-do** (#1836; iOS / Mac defaults by repository when no grouping chosen, #2108): each unfinished to-do with active Agents is a separate section; header shows title/state and opens details. Unlinked manually started herdr Agents (`started_by_persona` false) have a separate expanded **Manually started** section (web: **Started in terminal**, #3057), before **Unassigned** (web: **Not linked to a to-do**; web #2608, iOS / Mac #2917: without spawn relationships or linked space no automatic rule recognizes them; link through **Link to To-do…** in row menu; spawned herdr Agents whose parent is not linked cannot be distinguished on any client and count here). Remaining unlinked Agents go in final **Unassigned** section (collapsed by default when to-dos exist, expanded if any Needs you). Web remembers each browser's grouping, keeping whatever was chosen (default By To-do if never chosen, #2812; By Machine before, #1990). When list contains multiple host types, non-herdr rows label their host.
- Web **By To-do** (#2526, #6458): the open to-dos with active Agents at the top level, each Agent under its to-do and a spawned Agent (`source = "spawned"`, `via` points to another Agent in same to-do) beneath its parent, staying under the to-do if the parent is absent or in a cycle. No repository layer: grouping by repository or folder belongs to By Repository and By Project (the old project › to-do › Agent tree took the repository most of a to-do's Agents worked in). A to-do's row says its state in the To-dos page's word (`todoStatusLabel`), so a to-do waiting on CI reads Waiting on both pages, never Done in one. Completed to-dos and done branches with last activity over 1 day ago default collapsed. Not linked to a to-do (the Agents opened by hand in a terminal too, each row ending with the Terminal source mark, #6591) and Recent (not running) follow at the same level as rows of the same kind, their Agents directly under them, each with its count and its most urgent Agent's state; Not linked to a to-do has an ⓘ saying what it holds (also its empty state). Unfinished to-dos on left of To-dos page still group by project: their own knowledge-base project first ("Project"), else the repository, items with neither last under **Unsorted**. Android By To-do is iOS's flat list (#4338).
- Source label on every Agent row (#2526): botmux **Lark Group**, tapping opens a thread link in Lark when present; herdr **Terminal**; other hosts unlabelled. Quick filters add Lark Group/Terminal for just that type. iOS / Mac have labels/filters too; Android too (filters #3154, labels #3132, labels under time, #3043). The web draws it as an icon at the row's end instead of a word (`docs/web/web.md` "Detail conventions").
- Other grouping modes add to-do-title labels to linked Agents.
- By-project headers show linked to-do labels opening details; menu **Link to To-do…**, **Move to Another To-do…**, **Remove from To-do**; picker selects unfinished to-do or creates then links. On the web each of its rows says, under the title, where the to-do stands (the To-dos page's word), its project and when it last changed, so two to-dos with one title can be told apart; its list shows five rows whole, and from 6 open to-dos (when it scrolls) it has a search over title, notes and project, where Escape first empties the search and only then closes the picker; Escape in a new to-do's title cancels only the new to-do and puts focus back on **New to-do…**, and the next Escape closes the picker. Agent groups outside herdr workspaces (no workspace id) have no labels or these menu items.
- Hide whole-project entry before list loads or when nonempty list has no `spaces` arrays; successful empty list shows it. Preserve prior support state during refresh/ordinary error; reassess after successful refresh/reconnect. Hide entry and ask for hub upgrade on whole-project API route-not-found 404; other 404s are ordinary errors. Old hub responses/local caches still decode. Picker resets input whenever opened or target project changes; session's own `todo` marker is authoritative.
- Agent quick menu (web, iOS / Mac, Android): unlinked **Link to To-do…**; linked **Move to Another To-do…** and **Unlink**. Relink directly to new to-do; hub releases old association simultaneously (#2348).
- Chat top-right more menu and session-info popup show "To-do: X", tap to open; web also shows it below top title with **Change To-do…** (#1836).

### 5. Siri and Shortcuts (iOS / macOS)
- **New To-do** (`AddTodoIntent`): say "Create a to-do with Persona" or use in Shortcuts / Action button; title required, notes optional, writes directly in background to the App's currently selected hub group, without opening App. See `docs/apple/siri.md`.

## Design trade-offs and reasons

1. **Not another Lark Tasks or Reminders**: Persona to-dos drive and track Agent workflows, focusing on which Agents share one task and their progress, not complex subtasks, deadlines, priority trees, calendar reminders or multi-party collaboration. The Reminders import (#4009) keeps to that: one way, title, notes and due date only, so a to-do started in Reminders can be handed to an Agent without retyping it; lists, subtasks, sharing and completion stay in Reminders.
2. **Lifecycle, execution, and live activity.** The manager stores the lifecycle and execution state as separate
   values (#18463). The lifecycle says whether the owner can return to the to-do, acknowledge a delivery, or see how it
   ended. Execution keeps the current attempt, review, or wait. The state machine maps these values to display sections
   and checks the relevant round and repository revision before accepting a transition. Live Agent activity still comes
   from the linked sessions.

   An open to-do recorded as `running` with no supervisor is read from its runs once they have all stopped (#27083).
   This covers an Agent linked by hand after its turn ended and a parent whose Agent moved to a subtask: no event
   ever moves either one back. A turn nobody has seen makes it Just finished, the same unread mark its Agent row
   shows. Runs that were all seen, or a to-do whose every Agent left, read as To do. The stored value stays
   unchanged. A to-do bound to an external run, one no Agent was ever linked to, and one with a run the hub does not
   list all keep `running`. A canonical parent reads its whole subtree, not one level: a working or waiting subtask
   leads it; otherwise, a To-do parent with a subtask in Just finished becomes Just finished, so a folded parent
   shows that finished results are waiting inside. A parent with no stored state of its own, such as a project that
   only holds subtasks and never had an Agent, is read by the legacy rules; they apply the same lift when the subtask
   has a stored state and nothing holds the parent (a gate, blocker, wait or queued start), and leave legacy subtasks
   as before (#27864).

   Lifecycle actions and execution writes go through the state store for either value of `todos_v2`. It writes the
   legacy completion, Someday, and receipt fields in the same transaction as the canonical values and supervision
   ledger. Older managers and v1 clients read those fields during the rollout. The state store compares each axis
   with its legacy source facts so one legacy edit can supersede the affected axis. Existing rows keep their data.
   A reviewed or automatically completed row is delivered until its seen receipt covers that completion. That is
   finished work, not an owner decision, so it never waits in Needs you: unseen, it is Just finished for 24 hours
   after its completion, then Done (the `closed_unseen` row of `spec/fixtures/todo-view/README.md`). A launch
   failure is open with execution state `start_failed`. The v1 failure timestamp remains in the legacy `done_at` field.

   Dispatch results carry their run epoch. Saved queue entries, completion judgments and direct-start receipts keep
   that epoch across restarts. A late session with a creation ID can join its original attempt. A newer attempt
   discards the old queue entry and rejects the late session or judgment. Decision replies carry the exact ask ID.

   Delivery verification reads the repository links and their revision together. Acceptance checks that revision,
   the stage's PR references and the brief's completion mode in the closure transaction. A change to any checked
   input calls for fresh verification. When acceptance is deferred to the owner's Pass, the saved review carries
   the same evidence. Supervision writes compare the version of the ledger the manager read before changing it.
3. **One active to-do**: `UNIQUE (machine_id, session_id) WHERE released_at IS NULL` ensures each Agent serves only one current to-do at a time. Assigning other work automatically marks the previous task "Previously involved", keeping context and execution goal clear.
   If the owner's Pass finds that the reviewed delivery changed substantively (delivery PR or issue bindings, observed PR head SHA, completion mode, or a stricter delivery gate), the existing review ledger records an acceptance recheck with its delivery version and reason. Non-substantive repository metadata updates that only bump `repo_revision` (such as PR title refreshes or reference-link edits) do not block Pass, while the closure transaction still guards `repo_revision` against concurrent writes. Legacy `user_check` reviews that predate newer delivery proof fields re-qualify the current delivery live before refusing Pass. The task's assigned supervisor receives a deduplicated request through the durable supervision outbox, including `delivery_review_key`. Verification cards and task details on Web, Apple, Android and HarmonyOS remain visible with Pass disabled and distinguish a queued request from one waiting to retry, keeping refusal and Pass error feedback inline on the card. A new accepted review must confirm that key against current repository associations, delivery links and completion requirements in the same write transaction; it restores owner verification instead of closing the task. A stale key cannot clear a newer wait. This request respects the automatic-supervision switch and resumes through the watch when sending is available. Older clients still receive the safety refusal; they may omit the optional `acceptance_recheck` read projection.

4. **Delivery is not acceptance**: chat-dispatched tasks have explicit requirements and deliverables, so the judge can provide a useful delivery assessment without burdening the owner with progress interpretation. It cannot know whether the result should be accepted and disappear, however, and a wrong close hides work. Since #5732 `done` therefore leaves the task visible for the main conversation's `task_review accepted`; only that review or explicit user completion closes it. This is intentionally different from the legacy model-judged automatic completion.
5. **A continuation is the same task**: `continues` reuses the original to-do and its immutable brief. At Start, stop and release prior Agents and reopen the to-do in place if closed; planning does not mutate a running Agent or closed task. A failed or unauthorized takeover must not create another to-do; an unreachable prior Agent and legacy open successor duplicates are refused. Plain `todo_id` remains limited to an open to-do without live Agents.

   Reuse the existing `task_plan` fields instead of adding an API: `agent_send` is enough for a plain follow-up to a live Agent when no permission change is wanted. To move from investigation to implementation, use `continues: "<original to-do id>"`, `continues_why`, `readonly: false`, a new implementation prompt, and an explicit writable `permission` (for example `bypassPermissions` for Codex). A fresh writable process removes Codex's launch-time plan/read-only sandbox instead of attempting to mutate it in place. The original brief and `out_of_bounds` remain unchanged; use `task_scope` for an authorized scope change.

   A writable continuation of a read-only to-do remains an owner decision. The owner may press Start, or any current effective owner decision recorded after that read-only dispatch satisfies this gate (`manual`, `card`, or `thread`; `agent` and `outcome` never qualify). A supervising conversation that is a trusted caller, within its capability ceiling, can also have it start without the owner's Start when the previous Agent has stopped and the continuation runs on that Agent's computer, under the confirmed-fleet `task_plan` checks (`docs/operations/config.md`, `assistant.internal_fleet_autonomy`); the start is audited first. The hub records the latest read-only dispatch time in the stage ledger and compares it with the decision time; legacy rows without that time, a started plan assignment, or an Agent link fail closed and still need Start. A later plan that never started does not overwrite the last read-only launch stage, and the separate `readonly_origin` marker records that a to-do ever started read-only even after a writable successor runs. Superseded and earlier decisions do not qualify. Once approved, the same-to-do continuation does not wait for another Start and may cross the predecessor's non-escalation check only for this read-only-to-writable change; unresolved approvals, unknown Agent state, private boundaries and the other handoff checks still hold. A separate new dispatch is not an approval: while the original to-do remains read-only, the overlap refusal points to `needs_user` / `task_decided`, `task_scope`, and `continues` on the original to-do instead of presenting a generic duplicate-work choice. A grant names one folder, computer and launcher. The folder may be written either way the computer itself reports its linked home (`home` and `home_real`); the hub compares those strings, never its own filesystem, and the start uses the granted spelling. Other links, `..` and unclean paths still read as a changed folder.

`continues` is an explicit task handoff, separate from task completion and acceptance. It stops prior Agents only when the
plan starts, keeps their terminals and released links in the task history, and reopens the original to-do if needed.
The new Agent's work is a new round of the to-do's supervision, and a plain `todo_id` takeover is too (#11553). The
earlier round's accepted or cancelled review stays in the ledger's history. The ledger's state goes back to going on
and its rework count to 0, so no client shows the earlier acceptance on the new work (`docs/assistant/todo-status-sop.md`,
"Accepted tasks").
The waiting plan card leaves Agents and task completion unchanged. A refused stop fails the handoff without making
a new to-do. If the computer reports no terminal for a read-only session with no terminal or launcher control (for
example, after its pane is lost), the session counts as stopped when idle and still blocks the handoff when busy.
Existing historical successor chains are still guarded against duplicate continuation.

## Known limitations

1. **Renames at the computer without a session to tell by**: a workspace renamed in herdr, Orca or another host keeps its link when a session that was in it still is ([protocol.md](../protocol/protocol.md) ("Renamed workspaces")). Otherwise, or when another workspace has the new name too, it acts as a new project; previously linked Agents remain, but later Agents in that workspace will not auto-link until it is linked again.
2. **Marker overwrite across multi-hub groups**: a computer's persistent node serves only one long-lived connection at a time. If independent hubs in different linked-hub groups connect alternately to one node, later hub's expected markers overwrite earlier hub's.
3. **Empty-workspace rename does not migrate**: when renaming through hub with no active sessions, hub cannot resolve old workspace name; `todo_spaces` does not automatically migrate, like pin/mute.
4. **`/clear` recreates session**: Agent `/clear` creates a new session uuid underneath; new session does not auto-link to old to-do, and original session row stays listed.
5. **Assistant disconnected**: to-do APIs and create/send with `todo_id` return 503; workspace renames through hub do not migrate and answered cards are not recorded as decisions ("Who owns what").

## Repository associations

Repository associations are optional metadata for ordinary to-dos and existing
single-repository tasks. They do not create or remove directories, change the
workspace mode, or advance task progress. Legacy `new` / `existing` / `none`,
Engine-created workspaces, reused directories and cleanup retain their existing
behavior. The existing `pr_url` and delivery judgment stay independent: multiple
linked PRs never imply that a task is complete.

The Web to-do creation dialog and detail use the optional **Repositories and
work** group. The detail is read-only by default: it draws the saved
repositories as rows with their issues and pull requests as links, so the
associations the agent maintains are visible without opening an editor. Each
repository row carries its provider's own mark and its project address on one
line. A link shows its saved title, then the title from a matching PR observation,
then its localized type and number. The Web matches the current and earlier PR
observations by URL and shows Open, Draft, Merged or Closed beside the link.
An open PR with merge conflicts also shows a Conflict warning. A provider extension's
repository has the extension mark and its source's name after the address (the
`provider_name` saved with it, else "Another source", never the `ext:` id); its
links open at their stored addresses, numbered `#N`, with the extension's own
`link_kinds` words for issue and pull request. While its `provider_state` is
`off` or `missing` the row shows an **Unavailable** pill and a note, and adding a
link to it is turned off. The association store holds no
physical workspace path, so a row shows no filesystem path; directory aliases
are not paths, and physical paths belong to the workspace preparation service.
Opening the editor holds the draft and the revision it began from: a to-do
version change while it is open never replaces them, and the newest store is
read again when the dialog closes. Source options are disclosed per repository.
No alias or base branch is required: an empty alias means no directory override
and a missing ref means the remote default branch. This feature does no Git or
remote issue lookup for GitHub and GitLab; a new link of a provider extension's
repository is asked of that extension (`repo.link`) before the save, never while
reading or opening a to-do.
An issue/PR URL must belong to the saved provider, instance and target repository;
links retain numeric string IDs, including IDs beyond JavaScript's integer range.
Saved GitHub issues and pull requests also appear in the external source lookup with their delivery or reference
role. Owners can find these connections without binding the same link again.
[External source bindings](../protocol/protocol.md#external-source-bindings)
When a provider extension is switched off, not running or uninstalled, its rows
and links still read and open from what was stored (`provider_state` `off` or
`missing` on reads), saves keep the links already there without asking it, and
only a new link for it fails with `task_repositories_provider_off` or
`task_repositories_no_provider`. Right after a restart, before the extensions
have listed their providers, a new link on a host no built-in owns waits for
them within the save's budget and, if they are still starting, fails with
`task_repositories_providers_starting` (409), never `task_repositories_no_provider`.

| Method | Route | Contract |
| --- | --- | --- |
| GET | `/api/v1/todos/{id}/repositories` | Returns `schema_version`, `manager`, `todo_id`, `revision` and `repositories` |
| PUT | `/api/v1/todos/{id}/repositories` | `{expected_revision, expected_catalog_revision, repositories}` replaces business associations atomically; `[]` clears them |
| PUT | `/api/v1/todos/{id}/repositories/{repo_id}/links` | `{expected_revision, links}` replaces one repository's links; `[]` clears them |

`POST /api/v1/todos` also accepts optional `repository_bindings` containing
`catalog_revision` and `repositories`. The Todo and associations commit in one
transaction. Older requests omitting it retain existing behavior; ordinary PATCH
operations never touch association storage. The catalog response and
`repositories_list` include `catalog_revision`. Writes require exact revisions;
conflicts preserve the client draft and require reconciliation. Read failures
never masquerade as an empty set.

`todo_repositories_get`, `todo_repositories_set`, `todo_repository_links_set` and
`todo_repository_links_add` expose the same manager-owned store. `todo_get` includes
its canonical associations. Both read tools show each link's `delivery` or `reference`
role explicitly, including older saved links whose role field was omitted.
The additive tool accepts `{id, links: [{url, title, role}], role}` or legacy `{id, urls, role}` (one to 50 exact issue/PR URLs in total). The top-level role is the batch default and a per-link role overrides it. Use `delivery` only for the to-do's own output; research, deduplication, historical, and upstream links need `reference`. Omitted roles preserve the historical default `delivery` for new explicit links and preserve the role of an existing link; invalid roles fail closed without a write. The tool infers repository groups offline (an address on a host a provider extension claims is read by that extension) and needs no preconfigured catalog.
Creation and replacement tools leave `requested_ref` optional. When
present, it requires `kind`: `default` omits `value`, while `branch`, `tag`,
`commit` and `ref` require a nonempty string value. A link is a `url` alone, or
a `kind` with a `number`, never both. The tool schemas state these identity
rules in descriptions, not `oneOf` branches: Gemini refuses a branch that
requires a property it does not declare, and the hub's MCP server strips such
branches for every client (`toolschema.Portable`). The tools check their
arguments before decoding them (`repository.CheckToolRows`, #18978): a key
that is present counts even when empty, and the refusal names the field and the fix,
such as `task_repositories_invalid: repositories[0].requested_ref.value must be
omitted: kind "default" takes no value`. The cases the check and the schemas are
both held to are in `server/internal/assistant/testdata/todo_repository_tool_inputs.json`.
The apps' HTTP routes decode as before, where an empty value counts as absent
and a refusal does not name the field. The manager still validates
Git ref syntax and commit hashes; its older omitted-ref default is unchanged.
Each repository has at most 50 links, and structured link numbers are decimal
strings matching `^[1-9][0-9]{0,19}$` across creation and replacement tools.
Titles are optional plain text, limited to 1,024 UTF-8 bytes after trimming; control
characters are rejected. The tool schemas describe this byte limit explicitly;
their `maxLength` is only a character ceiling, not a UTF-8 byte validator.
A nonempty title updates a retained link and increments
the association revision. Omitted or empty titles in URL-only reports or older
editors preserve known titles; removing a link removes its title. Agents obtain
titles from the related work and maintain them through the same tool. The existing
GitHub status poll also reads the PR title and refreshes a matching saved link.
Only a changed, nonempty title advances the association revision. The app
shows a localized type and number until a title is available; it never guesses
titles or performs a remote metadata request when opening a to-do.
It preserves source snapshots, aliases and requested refs. Assistant conversations
can manage their manager's to-dos; task Agents can read or edit only their actively
linked open to-do, with its ID available through `todo_decisions`; the node names
the calling Agent's session for them from its pane, as for the decision tools
(`callerTools`, #9089). Empty ordinary
to-dos need no catalog read. `todo_create` accepts the optional creation object; a matching
existing Todo with supplied bindings is explicitly refused so callers can read
and edit that Todo without silently discarding associations. Writes retain the
existing outbound confirmation rule for health conversations.

Existing `pr_url` / `prs` references are imported once before the first interactive
association read or edit. New links from this historical import carry the `reference`
role. Existing saved delivery bindings retain their role. Removing a link or explicitly changing it to `reference`
removes that PR's persisted stage mirror and post-closure subscription immediately; the pre-import edit snapshot protects
an unrelated legacy stage PR that had never been bound. Normalized receipt URLs that are no longer saved are excluded
from polling, delivery evidence, prerequisite readiness, follow-ups and upstream PR display. Missing receipts add no
exclusions; a real store read failure suppresses the dependent action instead of inventing delivery evidence.
During a meeting turn, `todo_get` and
`todo_repositories_get` read only saved associations: they never import links or
write association data, revisions or receipts. An ordinary user turn retains the
historical import behavior. The ownership check validates PR URLs from progress
reports, closeouts and structured work artifacts. Automatic imports require
a successful native PR-create tool outcome after the Agent's task link, or a node
read of its actual checkout: the published PR head branch and commit must match,
and its author must be the node's signed-in account (or a successful native push
must name that branch). A deployment or review report mentioning another task's
PRs does not claim them, even when every Agent uses the same account.
Missing node identity, an older node or an unpublished head leaves the link unclaimed.
An automatic import also skips a PR already bound as delivery on another open to-do.
That exclusion is transactional across concurrent reports. Reference links remain
available on multiple to-dos and do not affect delivery claims, polling, or merge wakes.
An explicitly enrolled external PR wait still follows its own event source. Incidental
PR mentions stay in the report, and users or Agents can save a reference through
the association tools. Rejected PRs cannot enter legacy stage PR history through reports.
If a conflicting link is already saved on both open to-dos, the automatic claim
fails without deleting either association or treating the old duplicate as accepted.
Persisted work artifacts retry the same ownership check without requiring a live
transcript subscription. Turns predating that Agent's task link, retired turns and
released or dismissed Agents contribute nothing.
An association-store failure leaves the saved artifacts retryable on the next Inbox
linking pass, including after a manager restart. The deterministic Inbox linker reads
saved delivery bindings and legacy stage PRs. Comments and reviews can return to
the existing task Agent even when `pr_url` names another delivery PR. Notes and
titles can still match issues by number within the task's repository. Ambiguous
matches remain unlinked by the deterministic pass.

The manager stores delivery provenance with each saved link (#17792). An
explicit delivery binding stays authoritative even if the stage names the same
PR. A complete non-PR closeout or a forge-confirmed non-PR can clear a stage
mirror. For links saved before provenance was recorded, the manager uses the
existing match against the current or earlier stage PRs (#17796).
The additive tool binds delivery links explicitly. A full-list save binds newly
added delivery links and links switched to delivery. Retained links with the
same role keep their provenance, including after a title edit. Switching to
reference or removing the link clears the binding.

A stored receipt prevents historical imports and repeated reports from restoring
links removed by the user. An explicit additive call can restore them.
Imports and interactive edits lock the same Todo and commit atomically; changes
broadcast the existing `todos` event even when stage and legacy PR stay unchanged.
Metadata import errors are logged and leave non-PR progress intact, but cannot
admit an unverified PR into legacy progress. Explicit tool and HTTP failures remain
errors. Link-derived repositories absent from the catalog have
`catalog_state: "unlisted"`; the association-store write itself performs no remote
lookup or catalog mutation. Recording a GitHub or GitLab association makes no
provider call; automatic imports still require the ownership proof above. In a report, a
provider extension's URL that is new is read by that extension in the background,
and not again on that to-do for 5 minutes once it has answered (an attempt that
failed or found it unavailable is tried on the next reply). Automatic PR imports
establish ownership before making that query; merely mentioning another PR, or
marking a reference as a PR artifact, does not send its address to the provider.
The provider may still reject a proven address as the wrong kind.
Reports skip such addresses while the extension is
unavailable, and the one-time import of older `pr_url` / `prs` references never
asks an extension. A provider's resolved URL, kind and title are not ownership
evidence: its background result passes the same requested-kind, report-turn and active Agent
checks before the transaction can record it. A successful resolution may be reused
during the cooldown, but each new report checks ownership again; an earlier report
without proof cannot suppress a later report's valid creation evidence.
A newer report arriving during a provider call is checked when that same
resolution completes, without making a second provider call.

Task repository storage uses manager migration `0516_todo_repositories.sql`.
Earlier branch builds recorded it as `0513` or `0514`; the existing migration
renumbering moves either record before applying the search migration that now
owns that number. Existing association data is kept.

Shared Go types and validators: `server/internal/assistant/repository/task.go`.
Web types/helpers: `web/src/lib/task-repositories.ts`. Fixed consumer fixture:
`spec/fixtures/task-repositories/contract.json`. Directory aliases use one ASCII
rule, case-insensitive uniqueness, reserved-device-name rejection and an optional
empty override. Explicit `root` layout maps one selected repository to `.`;
`container` layout uses a validated nonempty effective directory name. This
opt-in mapping never changes legacy cwd inference.

Each association saves identity and credential-free transport by value. Catalog
names are independent. A removed or identity-changed catalog entry is reported
without replacing the saved source. Catalog clients omitting `clone_url` preserve
its previous value when identity is unchanged; a changed identity gets its own
canonical fallback. Adopting a new source requires removing and reselecting the
association in separate saves. A repository row a new link adds clones from the
catalog entry's `clone_url` when there is one (`transport_origin: "catalog"`),
else from the clone address a provider extension answered for its repository
(`"provider"`), else from its canonical URL (`"canonical_default"`).

Preparation consumers use `repositorystore.ReadTodoRepositoriesTx` with the expected revision,
select repository IDs through `repository.Snapshot`, and persist that value with
their operation in the same transaction. The reader locks the Todo, including an
empty set. Digests exclude links and association revision. Consumers retain the
operation's snapshot for retries; no permanent business-association seal or
legacy-start hook exists. Physical records, paths, resolved commits and cleanup
belong to the workspace preparation service.


## Backend workspace naming

People who want to choose where Persona puts new task folders can open **Workspace
naming** in Assistant settings or on an individual to-do. Settings shows a separate
entry whenever the manager supports naming, for either workspace preference.
Reusing an existing folder keeps its path and current branch.

The base folder, task folder template and branch template each have a full-width
field. An unset field shows the server's system default in Settings or the effective
Assistant default on a to-do. Clear a field to remove its override, or choose
**Use defaults** to clear all three. Save appears in the footer when edits are pending.

**Preview naming** shows the task folder once. A task without repositories gets
only that folder. With Git repositories, the preview lists the new branches and
their starting points. **Preview options** changes the computer and layout and,
on a to-do, selects the repositories to include. The Settings example uses one
repository at the root or two in subfolders.
[Task workspace policy](unified-entry.md#task-workspace-policy-3659)
describes the dispatch policy and older-computer fallback.

The fields are `base_directory` (default `{home}/workspace`),
`task_directory_template` (`task-{task-id}`), and `branch_template`
(`persona/{task-id}`). Each field inherits task override → Assistant → product
default. Omitted patch fields preserve saved values; `null` removes an override;
empty strings are invalid on the wire. The Web editor converts a cleared field
to a null patch and uses the same fallback in preview and after reload. Assistant
writes still require the explicit manager.
Assistant GET and PUT responses keep `workspace_rules` as the saved partial
object (`{}` when unset or wholly reset). `effective_workspace_rules` contains
all resolved fields and the optional `system_defaults` reports the built-in
values directly. Saving a value equal to a default still records
an explicit override. Reading defaults never materializes them in saved rules.
Task overrides have their own CAS revision, independent of legacy Todo edits.

Folder templates support `{task-id}`, `{task-slug}`, `{yyyy}` and `{mmdd}`.
Branch templates also support `{repo}` and `{base-branch}`. `{branch}` is an alias
for `{base-branch}`. Both take the named starting branch, either from local Git or
from an explicit repository branch selection. A repository default, tag, commit
or other ref supplies no name at preview time. The settings example also uses a
repository default, so a template that requires a name produces an incomplete
preview. Optional `branch_sources` rows identify each repository's input and
include the branch name when one is available.
A root repository maps to `.` with exactly one selected repository. Containers
work with zero or more repositories and use each repository's explicit alias or
its repository name. Duplicate names fail. For zero repositories the task root
is the workspace and there are no branch names to compute.

| Route | Contract |
| --- | --- |
| `GET/PUT /api/v1/assistant` | `workspace_rules`, `effective_workspace_rules`, optional `system_defaults`, and `workspace_naming_version` (`workspace-naming/v1`). PUT patches rules with explicit manager ownership. |
| `GET/PUT /api/v1/todos/{id}/workspace-rules` | `{todo_id, revision, workspace_rules}`; PUT requires `expected_revision` and a rule patch. |
| `POST /api/v1/assistant/workspace-naming/preview` | Clearly labeled sample, using selected computer and layout; optional draft rules. |
| `POST /api/v1/todos/{id}/workspace-naming/preview` | Trusted saved Todo/repositories, explicit `machine_id`, `layout` (`root` or `container`) and `selected_repo_ids` (which may be `[]`), plus optional draft rules. Both preview routes can return `system_defaults` and `branch_sources`. |
| `POST /api/v1/todos/{id}/workspace-naming/plans` | Same selection plus required stable `operation_id`, without draft rules; saves one immutable snapshot for this operation. |
| `GET /api/v1/todos/{id}/workspace-naming/plans/{operation_id}` | Reads a saved snapshot, including after a lost save response. |

Preview calls the selected computer's read-only `workspace.naming.resolve` RPC.
It supplies its own home and native path semantics; no browser-provided home or
resolved path is trusted. The pure resolver checks lexical paths; on Darwin it
compares components without case to conservatively reserve private state even
on case-sensitive volumes, while Linux comparisons remain case-sensitive.
For a base under the node's home, the node resolves the home prefix before
deriving task paths. This applies to `{home}`, `~/` and literal paths under
that home. Receipts and mirrors likewise use physical paths under the configured
Persona state directory. The same Node path check runs at preview and preparation. It checks the base,
task root and each repository's path. Links to credential paths or physical
private state return `base_scope_denied`. Other symbolic links return
`path_symlink`. A missing tail is allowed. The preview validates branch format
locally, with no directory creation, repository fetch or Engine call.
`.persona` and `.git` task path
segments and private state directories are unavailable; `{persona-home}` has no
registered public workspace subtree in this version and is unsupported.
Windows device and extended namespaces (`//?/`, `//./` and `/??/`, including
extended UNC paths) are rejected rather than stripped: they can name the same
private directory with a different lexical volume. A Windows Node with a
namespace-form home or state directory returns `context_invalid`; ordinary
drive and UNC paths retain their native case and separator semantics.
Task-directory components follow portable rules both when saving a template and
after expanding it on the Node. Windows device names (`CON`, `PRN`, `AUX`, `NUL`,
`COM1`–`COM9`, `LPT1`–`LPT9`, and their superscript-digit forms) are rejected in
every component, regardless of case or extension. The shared repository helper
checks only reserved names: task paths still allow Unicode, internal spaces and
components longer than a repository alias. Ordinary near-matches such as
`COM10` and `NUL-backup` remain valid. This is naming validation, not proof that
the target filesystem can create the path. Preparation must recheck physical
paths when it creates or reuses resources; preview does not freeze the filesystem.

The sole resolver and wire contract are in
`server/internal/workspacenaming/naming.go`, with an exact shared vector in
`spec/fixtures/workspace-naming/contract.json`. It freezes the instant, assistant
timezone (explicit UTC fallback), title slug, effective rules, T1 selected source
snapshot, paths and task branches. `digest` is SHA-256 of the Go JSON encoding
with its own digest cleared; repositories are ordered by repository ID.

The manager persists `todo_workspace_rules` and `workspace_naming_plans` in
PostgreSQL. Their schema migration is `20261118234802_workspace_naming.sql`. Earlier
branch builds recorded `0515_workspace_naming.sql`; the existing renumbering step
moves that record before applying pending migrations. Saved rules, revisions and
operation snapshots are kept, including when an older build left both records.
Snapshot saves check the current override revision and selected source
digest in the same Todo transaction. Link-only edits do not alter that source
digest. Retrying an existing operation returns its original snapshot without
rereading settings, title, clock or computer context. Changing input requires a
new operation; associations and overrides remain editable, including after a
snapshot. Operation IDs are global: reusing another Todo's ID returns a generic
conflict before calling the computer, while a read under the wrong Todo remains
not found. Concurrent saves preserve one immutable snapshot; incompatible input
returns a conflict rather than a database uniqueness error.
Preparation can call `repositorystore.ReadWorkspaceNamingPlanTx` in its own
transaction. This read does not permanently bind the Todo or attest readiness;
preparation owns cancellation, intent checks, physical ownership, Git source
resolution, recovery and existing cleanup semantics.

Web reuses `WorkspaceRulesEditor`, `WorkspaceNamingPreview`, settings inputs,
Group and Button. Saves confirm returned values; failures keep drafts and can
reload the saved baseline without discarding local edits. Reloading also removes
preview selections for repositories no longer associated with the task; existing
selections stay unchanged and newly associated repositories require selection.
Both entry points load the shared editor through `lazyPage` when rendered, keeping
its module out of the first screen's page-preload dependencies. The connection
context guard is shared with the repository editor. Both Assistant settings and
Todo details wrap naming in a local `PageBoundary`, retaining the existing
one-time chunk reload and recoverable error. A persistent import failure leaves
the other editors mounted and saveable.
Edits and computer or assistant changes invalidate pending preview responses.
These controls never select a creation mode or start an Agent.

## Backend workspace preparation

Persona Node prepares newly isolated task folders and can also prepare a saved naming plan on request.
Associating repositories only records task metadata. An explicit preparation or a task dispatch
reserves the actual directory. A saved naming plan selects the repositories independently of later
association edits. Root layout uses one linked worktree at relative path `.`. Container layout uses
the selected subdirectories or an empty task folder when zero repositories are selected.

The Manager adopts the T1 repository snapshot and saved T2 naming plan in one transaction before
calling the Node. The shared repository contract lives in `server/internal/repositorywire`; the original
`server/internal/assistant/repository` import path retains aliases and forwarding helpers. This keeps
the Hub independent of Manager code while preserving the T1/T2 API. Naming and preparation persistence extend the Manager-owned `assistant/repositorystore` on the same database pool; no repository business storage is restored to shared `db`. New records are in manager migration `20261119163935_task_workspaces.sql`, separate from
legacy engine workspace IDs. Repository migration `0516_todo_repositories.sql` replaces its earlier
0513/0514 names through the existing renumbering mechanism; 0514 on main belongs to search. A Node
stores physical receipts under its protected `task-workspaces` directory. Bound remote repositories
use the existing bare repository and optional mirror flow. Each prepared remote worktree retains a
private object store so its branches and commits survive default cleanup. Local Git dispatches link
the worktree to the source repository's common directory and use the commit read from the selected
checkout, including unpushed commits. They require no clone or fetch. `common_dir` reports the actual
Git location in both cases. Only the worktree is owned for a local source. Folder-only preparation owns
the task directory and records an empty repository list. File APIs cannot edit the ownership receipts.

The HTTP operations are:

| Method and path | Behavior |
| --- | --- |
| `GET /api/v1/todos/{id}/backend-workspace` | Current persisted workspace or null; never prepares resources. |
| `GET /api/v1/todos/{id}/backend-workspace/operations/{operation_id}` | Persisted workspace plus a separate live Node observation or an unavailable error. |
| `POST /api/v1/todos/{id}/backend-workspace/prepare` | `operation_id`; first call also supplies `machine_id`, `layout` and `selected_repo_ids`. Saves or adopts a naming plan, then prepares. |
| `POST /api/v1/todos/{id}/backend-workspace/cancel` | `operation_id`; persists cancellation before contacting the Node. |
| `POST /api/v1/todos/{id}/backend-workspace/cleanup` | `operation_id`, optional `force` and `delete_branch` (both false by default). Returns per-repository removal and branch results plus retained Git paths. |

These routes require full credentials for extension access, like machine worktree inspection and
removal. The extension scopes for to-do metadata and naming plans do not grant physical worktree access.

The assistant's `todo_workspace` tool exposes inspect, prepare, cancel and cleanup with the same
contract. Cancel and cleanup require an explicit `operation_id`. If it is missing, the tool includes
the current operation ID when available so the caller can name its intended target. Preparation and
cleanup never start an Agent or change task stage. Missing support returns
`unsupported`; it never falls back to engine creation. Errors carry code, stage, operation, repository,
path and available actions; partial results remain in the operation record. Raw Git stderr and embedded
credentials are not returned. Default refs are discovered from remote HEAD and fetched on the Node;
typed branch/tag/commit/ref input is preserved. A resolved base commit is checkpointed before the
worktree is added. Current HEAD and dirty state never replace that source fact.

Use the same operation for transient retry. After an unknown transport outcome, inspect it first.
A canceled operation remains canceled. To correct inputs, cancel, edit associations/rules and use a
new operation on the same to-do. Unchanged successful instances at the same root are reused; changes
that would replace successful work return `resource_conflict` and require explicit cleanup. Cleanup
keeps tombstones; preparing after removal uses a new operation/workspace identity. `node_operation_id` records the operation actually admitted by the Node, which may still be the
previous one after rejected corrections. Further corrections and cleanup target that physical owner,
including when cancellation happened before any Node effects. Business metadata stays editable and
does not invalidate a ready workspace.

Node locks cover each workspace and its root, including Git subprocesses. On Unix the subprocess
inherits both lock descriptors: a killed Node cannot make an ongoing command look stopped. A new
Node reconciles the Git registration after the command exits, preserving commits and dirty files. On
Windows an interrupted in-flight command remains `operation_unknown` because the current lock
implementation cannot prove its child stopped; normal completed-command restart recovery is supported.
No native Windows execution is claimed by a cross-build.

Failed fetches reclaim temporary pack and index files and abandoned receive directories in the
workspace's owned private bare repository. Preparation retries repeat the sweep under the same locks
to recover after a crash. The sweep is best effort and defers while a command or tracked worktree
user is active. It checks the directory identity and confines deletion to temporary receive paths
without following symlinks.

Inspection, launch, resume and cleanup accept a checkout that an Agent switched to a branch of its own
(for example `git switch -c feat/...` under the repository's branch rules, #25383); the result records that branch as
`current_branch` next to `current_head` and `dirty`. They report `workspace_drift` when the checkout is
missing, its HEAD is detached or has no commit, or it is on the base branch it was prepared from, on `main` /
`master`, or on the repository's default branch (the private store's `HEAD` or `origin/HEAD`). Ownership,
registration and layout problems keep their own codes.

Cleanup uses the existing worktree rules. Running Agents and use claims prevent removal, uncommitted
changes require force, and deleting an unmerged task branch requires force. Default cleanup retains
the branch and its Git objects. A branch that already existed when a local worktree was prepared is
retained even when deleting the task branch is requested. Cleanup only ever deletes the task branch:
a feature branch the Agent created in the checkout keeps its commits, even with force. The ancestry
check for non-force branch deletion uses the frozen source, the equivalent of the source checkout's
branch. It also protects branches whose worktrees were removed by an earlier partial cleanup or
reconciled after a lost receipt. A completed branch deletion can resume without recreating the branch.
Unknown container files and additional Git registrations are preserved, including with force. A
folder-only workspace is removed once it is empty and no Agent uses it.
Cleanup results distinguish removed checkouts from retained branch storage; no retained branch is
claimed after its object store has been deleted.

### Starting an agent in a prepared workspace

For a to-do with a saved workspace naming plan, pass its `todo_id` and select
`"workspace":{"backend":{"operation_id":"op_example"}}` in the corresponding
`task_plan` item. The operation determines the computer, root and selected
repository paths. The named machine must match. Set `backend.host` to select
an enabled engine on that computer. The Manager prepares a missing checkout,
persists the all-ready result, claims the workspace and checks that the to-do
and operation still permit a start. A retry reuses the same ready checkout.

To dispatch directly into a multi-repository `container` workspace from
`task_plan`, pass `"workspace":{"container":{"selected_repo_ids":["repo_web","repo_api"]}}`
(with optional `operation_id` and `host`, and no `cwd` required). Plan creation
and card preview stay metadata-only: the Manager validates the saved repository
IDs (from the repository catalog or already bound to `todo_id`) and resolves the
container root and per-repository subdirectories via `workspace.naming.resolve`
without writing to disk. When the plan starts, a new to-do atomically binds the
selected repositories (`CreateTodoWithRepositories`), an existing `todo_id`
merges any newly selected catalog repositories while preserving its existing
associations and links, and admission reuses `EnsurePlan` and
`PrepareForAdmission` in `managedworkspace` (`workspacenaming` plans and `taskworkspace` records) to save the
immutable `container` naming plan, prepare all selected repositories, acquire
the launch use lock and start the session at the container root. Pass
`"workspace":{"container":{"operation_id":"op_example"}}` with `todo_id` to
launch directly into an existing saved or prepared `container` workspace (a
non-container `root` plan is rejected). The `new`, `existing` and `none` choices
remain available. A capable Node prepares an isolated `new` workspace.

Continuing or re-dispatching a to-do with `workspace: "new"` on a different computer requires
a clean source checkout and confirmed release of every prior use. The Manager checks the original
Node and reserves a separate workspace on the destination. The original checkout stays on disk and
its operation remains available for inspection and explicit cleanup. The move is refused if the
original Node cannot confirm the checkout's identity, cleanliness and lack of active owners.

For an owner starting a to-do directly, including one created by hand, use
`POST /api/v1/todos/{id}/backend-workspace/start`. Send `operation_id`,
a stable `start_id` for this launch, and optional `host`, `launcher` and
`prompt`. The response contains the ordinary task plan. Repeat the same
request after a lost response to retrieve it. Changing the inputs under
the same start ID returns a conflict. A subsequent launch after a confirmed
stop uses a new start ID and the existing workspace operation.

The plan's `workspace_resolved` contains `backend_workspace_id`, `operation_id`,
`path` and the repository map. Git requests to the machine can carry
`backend_workspace_id` and `repo_id` in the query for reads or the JSON body for
writes. The Node verifies the worktree identity before running the usual Git
operation in its recorded path. This also works when the root is itself the
selected repository. Existing clients continue to pass `cwd`.

The Node opens the prepared root, records the session ID, and keeps the checkout
claimed while the agent runs. The Manager reconciles a lost reply against that
receipt. An uncertain dispatch retains the claim and offers inspection. A
confirmed stop allows another plan for the same operation to choose a different
supported engine and keep the files and commits. A failed plan item exposes
`workspace_error` with its stage, operation, path, repository when applicable
and recovery actions. Preparation details and per-repository results remain
available through the operation inspection endpoint above.

The engine's workspace ID still identifies its native container. Use the
backend cleanup endpoint for the prepared repositories and the engine’s
close action for its terminal. Adding a repository, issue or pull request
association leaves the task’s launch choice and delivery progress in place.

### Managed bare repository mirrors

Developers who work repeatedly across large or multi-repository codebases on a
connected computer reuse per-`(machine, repo_id)` managed bare mirrors
stored under the Node's protected `~/.persona/repos/<repo_id>.git` directory.
Mirrors are strictly isolated from user-managed checkouts (`~/workspace/*`);
Persona never runs `git pull` on user-created working directories and never
stores Git credentials in the Hub database, reusing only the target machine's
local Git/SSH/`gh` authentication.

A backend workspace creates a mirror on demand for a registered remote
repository. The Manager enrolls the pair with `enabled=true` and
`auto_sync=false`, so enrollment schedules no background fetches. Set
`enabled=false` to prepare workspaces directly from the remote. Deleting the
configuration lets the next workspace prepare enroll the pair again.

Automatic task starts allow the mirror RPC budget for each repository and
reserve time for the direct workspace prepare, acquisition, and Agent launch.
If a mirror times out, preparation can still fetch directly from the remote.
The Hub gives manual mirror sync and workspace prepare requests time to finish
those operations.

Each Node lets two network Git commands run at a time across direct workspace
preparation and managed mirror sync. Commands for the same normalized clone
URL take turns, even if they target separate bare stores. The key ignores
userinfo, scheme and host casing, and trailing `.git` and slashes. Git uses
the stored clone URL for authentication and transport. Local mirror copies,
ref reads, and worktree creation can proceed while both network slots are busy.

The preparation deadline and the mirror flight's ten-minute deadline include
queue time. The Git command gets its own budget after admission, capped by the
remaining outer budget. A deadline while waiting for or running a workspace
source lookup or fetch is recorded as `source_fetch_timeout` in its receipt.

- **Node RPCs (`server/internal/node/taskworkspace/local/repo_mirror.go`, registered in `server/internal/node/workspace_local.go`)**:
  - `repo.mirror.ensure`: initializes `~/.persona/repos/<repo_id>.git` as a bare
    mirror if missing, or refreshes it with `git fetch --prune --tags` when
    older than the requested TTL (default 5 minutes, overridable with
    `ttl_seconds` or `force: true`). A cold network Git command gets up to
    10 minutes and an incremental one gets up to 2 minutes within the shared
    flight deadline. The Manager gives the RPC 11 minutes, including time to
    return the result. Per-repository single-flight
    locking coalesces concurrent calls. Git runs with empty hooks
    (`core.hooksPath`) and symlink/path guards (`~/.persona/repos` is also
    protected from remote file-browsing APIs in `server/internal/node/pathguard.go`).
  - `repo.mirror.status`: reports one mirror or lists all mirrors with
    `default_ref`, `head_commit`, `last_synced_at` and recursive `disk_bytes`.
  - `repo.mirror.remove`: waits for any in-flight sync on that repository,
    safely deletes `<repo_id>.git` and its metadata under
    `~/.persona/repos/`, and reports `freed_bytes`.
- **Manager persistence & opt-in periodic sync (`server/internal/assistant/repositorystore/repo_mirrors.go`, `server/internal/assistant/repomirrors/repomirrors.go`)**:
  - Per-`(machine, repo_id)` mirror settings and sync status live in
    Manager-owned table `repo_mirrors` (migration
    `20261122172523_repo_mirrors.sql`, keeping Hub thin).
  - When both `enabled` and `auto_sync` are `true`, the Manager runs a
    low-frequency periodic sync loop (`sync_interval_minutes` in `[15, 1440]`,
    default `30`) with jitter and exponential failure backoff.
  - Full-credential HTTP routes (no extension scopes):
    `GET /api/v1/assistant/repositories/mirrors`,
    `GET /api/v1/assistant/repositories/{id}/mirrors/{machine_id}`,
    `PUT /api/v1/assistant/repositories/{id}/mirrors/{machine_id}`,
    `POST /api/v1/assistant/repositories/{id}/mirrors/{machine_id}/sync`, and
    `DELETE /api/v1/assistant/repositories/{id}/mirrors/{machine_id}`.
- **Backend workspace preparation integration**:
  - During `repomirrors.Component.PrepareWorkspace` (the mirror step of `managedworkspace.Prepare`, including `task_plan` `workspace.backend`
    and `workspace.container`), the Manager enrolls eligible repositories
    without a saved setting, refreshes enabled mirrors within TTL, and passes
    `mirror_repos` for ready mirrors in `task.workspace.prepare`.
  - The Node populates each task workspace's private bare repository locally
    from `~/.persona/repos/<repo_id>.git` (with zero `objects/info/alternates`
    dependencies and keeping `remote.origin.url` pointing at the real upstream
    URL), force-refreshing once if a requested ref was pushed within the TTL
    window, and falling back to the direct remote path when a mirror is
    disabled or unavailable, an older Node lacks `repo.mirror.ensure`, or the
    mirror lacks the requested ref.

### Auditable context handoff across providers and launchers (#12980)

When a coding Agent cannot continue a to-do on its current provider or launcher (for example Claude Code → Codex, a Claude profile whose config directory lacks the latest transcript, gateway 503s, expired sign-in, or exhausted quota), the Manager builds and persists a deterministic, size-capped `TodoContextHandoff` record in `todo_context_handoffs` (`server/internal/db/todo_context_handoffs.go`, `server/internal/assistant/todo_context_handoff.go`, `server/internal/assistant/todo_context_snapshot.go`, `server/internal/assistant/todohandoff/snapshot.go`, template `server/internal/prompts/agents/todo_context_handoff.md`).

- **Inputs and auditability (no model call)**: assembled deterministically from the to-do brief (with exact `brief_revision`), the initial task prompt (preserved from to-do notes or the predecessor's opening user turn under a dedicated high rune budget, with explicit truncation notices and recovery hints if capped), effective recorded decisions, bounded predecessor transcript (`session.items`, anchored to `source_ranges`), and a scoped Git workspace snapshot (`git.review` against `HEAD`, labeled with `diff_ref`). Unreadable or truncated sources are labeled explicitly in `missing_sources`. Regeneration creates a new handoff record with `supersedes_id` pointing to the prior artifact while preserving earlier artifacts for audit.
- **Structured handoff (#26447)**: a change of model or role on the same launcher uses the same artifact and approval checks. New artifacts preserve source and target model and role as optional `source_model`, `source_tier`, `target_model`, and `target_tier`. The budget is at most 16,000 estimated tokens and uses the smallest known destination model or launcher window when it is lower. It reserves space for the replacement task prompt and context. `budget` reports `limit_tokens`, `reserved_tokens`, `kept_tokens`, and the observed `omitted_items` count. The summary keeps the initial request, recent turns including interrupted output, and recent command exit codes and output tails of up to 2,000 characters. It filters reasoning blocks and encoded payloads from the summary.
- **Anti-decay same-profile refresh**: `task_plan` with `continues` and `continues_why` builds the same artifact even when the machine, launcher, Agent, model and role are unchanged. Its strategy is `same_profile_refresh`, and the summary carries the continuation reason plus the predecessor evidence, decisions, workspace diff and missing sources. The replacement prompt already carries the current criteria, so the snapshot does not repeat them; out-of-bounds areas are not in that prompt and stay in the handoff. This is not a provider switch: the existing unresolved-approval, readonly-role, permission and workspace-quiescence gates still decide whether it may start. A continuation with no predecessor builds no handoff.
- **Source lookup**: new artifacts have up to 20 `source_ranges`, including the scanned transcript range and references to omitted items. Omitted ranges have `omitted: true` and inclusive `from_seq` and `to_seq` bounds. A recorded `history` binds those offsets to the source generation. Read the bounds through `GET /api/v1/sessions/{mid}/{sid}/items?from_seq={from_seq}&through_seq={to_seq}` and verify the returned generation when present. An earlier page outside the scan has an unknown item count. The receiver can use the machine and session references to inspect the live history when authorized.
- **Commit before stopping**: the owner command and plan continuation commit the snapshot before asking the
  predecessor to stop. They recheck the predecessor and brief before the stop, and the permission ceiling when the
  target is a provider switch; a same-profile refresh keeps the plan's existing permission gates. The shared task launch
  uses the saved snapshot and its identity for the first launch. A failed snapshot write leaves the predecessor running.
- **Prompt order and delivery tracking**: the exact persisted `summary` text precedes the replacement Agent's task prompt as a context block. A capable fresh thread can import the block as a native history item and leave its identifier in the first prompt. An unsupported import retains the inline summary. An unconfirmed import or launch remains `unknown` for reconciliation and is never automatically replayed. A confirmed launch records `accepted`, `target_session`, and `delivered_at`. A definite startup refusal records `rejected` and preserves recoverable task state.
- **Idempotency and concurrency**: `(todo_id, operation_id)` is unique and combined with the per-to-do single-flight start claim so retrying the same operation or racing two requests cannot start two active workers or inject context twice.
- **Refusal visibility, approval, permission, and quiescence guards**:
  - Provider safety refusals remain recorded and visible (`Session.ModelFallback` and refusal notices stay intact), and blind background auto-retries (`WaitTransient` auto-continue and scheduled provider recovery) never replay a safety refusal or an unavailable refusal fallback. Explicit switching, mode changes, continuation, predecessor release, and to-do recovery (`agent_switch`, `agents_switch`, `agent_modes`, `task_plan.continues`, `POST /api/v1/todos/{id}/handoff`, and restart recovery) are not blocked by provider safety refusals — including when an earlier `model_refusal_fallback` is later followed by a non-safety turn error such as 503 or quota exhaustion — so users and authorized supervisors can move blocked work to another model, launcher, or provider.
  - Unresolved owner approvals or pending interactions stay visible and are never dismissed, granted, or replayed.
  - A provider/launcher switch never raises permissions above the predecessor's permission mode. For a read-only continuation, a `plan` predecessor stays in `plan` (including in `prompt` mode, even when the caller names an explicit `permission` that read-only normalization replaces); with no explicit `permission`, a `bypassPermissions` predecessor keeps that mode on an allow-all target (Claude/agy), while Codex keeps its read-only `plan` (or `default` in prompt mode). The main conversation or an authorized direction supervisor may choose another provider, launcher or owned machine under its existing dispatch authority after the continuation guards pass. `user_requested` records provenance, not extra permission. Implicit health detours, request prerequisites and private-boundary confirmations still hold the plan; ordinary conversations retain their existing start-authorization rules. Only a declared `money`, `outward` or `irreversible` owner step produces its corresponding typed plan notification. Other blocked plans stay visible in the conversation without a category-zero owner push (#17336).
  - If the predecessor execution cannot safely relinquish the workspace (offline machine or refused stop), the handoff defers without releasing links or starting a replacement.
- **Inspection and direct owner continuation (full credentials only; no extension scopes)**:
  - `GET /api/v1/todos/{id}` includes an optional `handoff` field (the latest handoff record; omitted for extensions and ignored safely by legacy clients).
  - `GET /api/v1/todos/{id}/handoffs` returns all recorded handoff artifacts for the to-do, newest first.
  - `POST /api/v1/todos/{id}/handoff` lets the owner preview (`preview: true`), defer on missing sources (`defer_on_missing_sources: true`), or execute an auditable continuation onto an eligible target. Specify a `launcher` or `tier`, with optional `model`, `effort`, or `speed`. A role resolves through the same ordered candidates as a task launch.
  - `rerun: true` requires a `tier` and starts that role in the same to-do and workspace using its original task request. Omit `launcher`, `prompt`, `regenerate`, and `defer_on_missing_sources`. The manager uses the exact original plan task prompt or a complete opening message from its first linked session corroborated by the to-do's recorded words. If it cannot verify the original request, it returns `rerun_request_unavailable` before stopping an agent.
  - Rerun preview and confirmation carry the original request in `summary` with `strategy: "rerun_original_request"`. Confirmation retains the old session in the to-do's history and saves the operation before stopping it. The new session starts with the original request and role instruction, with no predecessor transcript, handoff, or prior to-do decisions injected. An operation ID used for a continuation cannot also be used for a rerun.
- **Screenshots**: the mock hub's `MOCK_COMPACT_HANDOFF=1` (`scripts/mock/compact_handoff_mock.py`) starts the release-notes Agent from a compact handoff, so its divider opens the saved record: the summary, the budget, the models and three source transcript ranges, the middle one omitted.

<a id="command-backed-parked-waits-1"></a>
<a id="private-read-only-watch-commands-1"></a>
For parked tasks, see [command-backed waits](#command-backed-parked-waits) and
[private read-only commands](#private-read-only-watch-commands).

## Structured criterion evidence

Task owners inspect evidence in the existing Web acceptance cards. Agent `report_to_supervisor.criteria` entries and supervisor `task_review.checks` accept optional `artifacts` alongside legacy `evidence` text. Each artifact has a `kind` (`pr`, `file`, `image`, `url`, `deploy`), optional `label`, and the corresponding `url`, absolute `path` with linked `machine_id`, PR `head_oid`, or deployment `build`. Up to eight artifacts belong to one criterion. The current criterion ledger and review history retain them through restart and reordering. A report still does not accept the task.

A PR records the checked head supplied by the reporter, or the task's existing observed head when omitted; without either, registration asks for `head_oid`. A deployment always names the checked build; optional `head_oid` pins the full checked commit. Build-only historical claims remain readable but cannot establish commit containment. These recorded revisions are claims, not live observations. Callers cannot set `stale` or `current_build`: those are server projection fields. Registration fetches no caller-supplied URL. File previews only use computers linked to the task and open read-only. Unknown artifact kinds, unsafe URLs and unrelated computers fail validation before criterion writes. Old text-only reports remain valid. `todo_get` prints registered artifacts alongside text evidence, including their checked revisions; its text evidence line is not an inventory of all proof.

## Acceptance evidence and whole-task review

The Web acceptance card keeps criteria and their evidence read-only. The owner passes the whole task through the existing Accept action and returns the whole task through the existing verification-feedback conversation route; there are no per-criterion Pass/Return controls or revision-guarded criterion decisions. Historical `return_reason` text remains visible when an older ledger contains it.

The bounded PR observation pass includes criterion reference PRs independently of delivery roles and rotates older observations first. A changed head marks only matching evidence stale, retaining the checked head and author. The configured hub's public health build is observed in the same pass for deployment evidence with no external URL. External deployment URLs are references only: the manager never probes arbitrary URLs and leaves their current build unknown. Evidence without a checked revision, including legacy text-only evidence and unpinned links, never expires merely because an observation changes. A different build alone never expires deployment proof: a matching serving manifest or a successful forge ancestry comparison establishes whether the pinned commit remains included. Missing pins, stale manifests, truncated histories and failed provider reads remain unverified; only confirmed exclusion marks deployment proof stale. The merge state is terminal and never expires with age or head changes. Other provider observations older than the existing 15-minute freshness window display unknown on the Web's shared minute clock, including artifact-only PRs; opening the card does not query the provider, and there is no manual refresh control. Observations do not rewrite checked revisions. Expired items are excluded from satisfied progress on this Web surface; older clients remain wire-compatible and show expired criteria as pending; the Web additionally names the expired evidence.

Provider observations live separately in the Postgres-backed `assistant.criterion_observations` cache; polling never advances the authored supervision progress clock or rewrites criterion evidence. `version_changed_at` retains changes to mutable PR heads, so restoring an earlier open head cannot make expired evidence current again while unchanged successful reads do not rewrite the authored ledger. An unchanged deployment observation keeps its prior in-memory read time for the 10-minute recheck interval, so the once-a-minute sweep does not invalidate every list; a changed build, hub or observed facts still updates at once. Deployment containment is recomputed for the pinned commit independently of build names. A return reason is separate from legacy text evidence, retaining the original proof for inspection.

Recorded proof time (`evidence_at`) is independent of the last owner action (`at`): whole-task feedback does not renew an old proof. The wire downgrades a formerly met item with expired evidence to pending for every client, while the stored Agent/supervisor claim remains intact. A confirmed mutable-head mismatch or deployment exclusion requires recheck; an older contradictory observation cannot approve a newer claim. Merged PR evidence remains terminal.
