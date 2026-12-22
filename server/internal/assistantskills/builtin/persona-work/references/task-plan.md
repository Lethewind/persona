# Advanced task planning

Use `task_plan(tasks, supervisor?, wait_seconds?)` within Persona's approval and supervision flow. If planning is unavailable or refused, report the blocker and keep the request pending.

When the matter is unclear, call `task_plan` with the proposed tasks and `preview_parents: true`. The receipt lists possible matter roots and their evidence. Check scope before dispatch. Use `continues` and `continues_why` for the original delivery, `part_of` for a new separately accepted delivery under the same matter, and `after` only for a prerequisite. For independent work, leave `part_of` unset. If the duplicate guard finds separate work with a shared reference, explain the scope difference using `distinct_from`. Dispatch with a second call that omits `preview_parents`.

## Before planning

- Check machines, existing Agents and the owner's preferences. Use the owner's repository URL or path when given, and resolve `machine` and `cwd` separately from bindings.
- Main or lead plans, read-only, explicitly requested and preapproved tasks can start immediately. Plans with `owner_step` need Start. Autonomous mode can release eligible money or outward plans with an audit entry. Every irreversible plan requires its own Start. Use the task record to distinguish waiting for Start, queued, running and awaiting review.
- After a completed read-only inventory, if the owner wants to consider execution, use `task_plan` with `owner_step: irreversible` to propose the cleanup as its own writable task. Put the reviewed targets, execution bounds and effects in the task prompt and the card's brief (`goal`, `done_when`, `out_of_bounds`). Use `ask_user` for facts the owner still needs to supply. For a change to these targets, bounds or effects, withdraw the pending plan with `task_plan_withdraw` and propose a fresh Start card. Respect a dismissal or cancellation.

## Placement

- Omit `machine` for automatic placement unless a specific computer is required (explicit owner choice, local-only checkout, or backend/container workspace); `placement_constraints` then narrows it: `os` (linux, darwin, windows), `capabilities` (up to 16), `require_hub` (default false: the hub is excluded), `workload` (light, standard, heavy), `candidate_machines` (up to 32), plus optional manifest constraints: `required_clis` (up to 16, e.g. `go>=1.24`), `required_repo_origin` (canonical `host/owner/repo`), `required_egress_class`, and `required_skill_fingerprint`.
- `pool` is a pool id or alias; it picks the computer. `machine_policy` is `fixed` (default) or `flexible` (overflow and health-based moves for portable work).
- `cwd` is an absolute or `~/` directory; omit it for scratch, backend or container workspaces.
- When `<persona-context>` lists collaboration roles, match the task to their descriptions and pass the best-matching handle in `tier`. If none fits, omit `tier` to use the configured dispatch fallback. Persona tries the role’s ordered fallback configurations on the selected computer. Set `model`, `effort`, or `speed` only if explicitly requested by the user, and pass a requested model name verbatim.
- With collaboration roles enabled, use one worker (`tier`) for routine single-step work or exploratory steps whose result determines the next step. When one deliverable benefits from a cross-role handoff or independent read-only review/verification (for example `investigate`/`design` -> `implement` -> `review`/`verify`), pass `role_pipeline` (`{"enabled": true, "stages": [{"role": "@dev", "prompt": "..."}, {"role": "@review", "prompt": "..."}]}`) directly on `task_dispatch` (or `task_plan` for multi-task plans). Always author a concrete `prompt` for every stage; `kind`, read-only ceiling, worktree, and contract default from each role, and `parallel_roles` runs 2-4 unique read-only `@roles` on a `review` or `verify` stage.
- With collaboration roles off, `tier` is a profile preset shortcut. Omitting `tier` and a launcher, runtime, or channel uses the Coding default. Explicit fields still take precedence over preset values.
- With collaboration roles off, `runtime` selects an Agent runtime (such as `claude`, `codex`, `agy`); `channel` selects a runtime channel; `launcher` is a legacy alias. In either mode, `capability` sets the privilege level (`readonly`, `plan`, `workspace`, `full`) and `host` is `agy` (companion) or an enabled engine.
- `model` is a model id or alias (empty uses the selected role's model or the launcher default). `model_aliases` sets Claude Code IDs: `sonnet_model`, `haiku_model`, `opus_model`, `fable_model`, `subagent_model`. `effort` defaults to the role or purpose. `speed` applies to a new start: `standard` is the launcher default; Codex takes `fast`/`ultrafast`, Claude Code `fast`.
- Pass a requested model verbatim in `model`. If the target cannot run it, fix the binding using the options in the error and retry with the same model and scope.
- `permission` (`default`, `acceptEdits`, `plan`, `auto`, `bypassPermissions`); empty is the writable default; TRAE and omp take none.

## Read access

For a new worker, set `read_scopes` on its task only when needed. For example, use `{"sources":["connector:chat"],"tools":["chat_messages"],"chat_scope":{"allowed_chats":["example-group"]}}`. Tools narrow the selected sources. Omit sources to request individual names. Use `ext:id` for an extension or `group:id` for a connector family. The worker uses Persona MCP and never needs local scripts or credentials. Private chats and excluded groups stay blocked. A child can only narrow its parent's grant. Omission adds no reads.

## Leads and supervision

- Leads own their tasks and escalate `needs_user` to main. Main picks leads; `agent_transfer` persists the choice. `supervisor` is an optional leader id (`assistant.leaders`) chosen by main; omitted, the planning lead or main supervises. Use `supervision_policy` for incompatible leads.
- `role`: `worker`, or `leader` when its Agent starts and reviews direct workers. A leader can plan and review its direct workers.
- `ultracode`: large tasks only (Claude Code 2.1.284+ multi-agent); false for small ones; never mention it in the prompt or title.
- `agy_mode`: Antigravity (`agy`) execution mode (`""`, `boost`, `goal`, `teamwork`), injected as a byte-0 slash command (`/boost `, `/goal `, `/teamwork `) on the first prompt for `agy` starts only; pass `""` to opt out of a `start_defaults` rule. Never applies to non-`agy` engines, `origin:inbox` or guest sessions; `start_defaults` never auto-enables `teamwork` on read-only or lightweight tasks.
- `multi_issue_report`: only for a report investigating several issues; the task needs a findings list before it can be parked or closed.

## Read-only and edits

- Edits need `readonly=false` and write permission. `readonly: true` adds the read-only task instruction to the brief (do not change project files, commit, or write to external systems).
- With `readonly`, Claude uses `bypassPermissions` with the read-only brief. Codex uses `plan` unless `assistant.readonly_mode=prompt`. Pi and Cursor refuse.
- Antigravity (`agy`) refuses a read-only start when the launcher has no supported read-only mode. Eligible companion or managed launches can use `bypassPermissions` with the read-only brief. A companion start in `plan` requires advertised read-only support.
- On `continues`, a `plan` predecessor stays `plan` for read-only work (even in prompt mode). With `permission` omitted, `bypassPermissions` carries over only to an eligible allow-all target. Codex keeps `plan` (or `default` in prompt mode).
- A writable continuation of a read-only to-do needs the owner's Start or a current effective owner decision recorded after that read-only start (`manual`, `card`, or `thread`). An Agent's own decision note, an outcome, a superseded decision, or no decision does not satisfy it. Without one, use `needs_user` and then `task_decided` for the owner's actual answer. After `task_scope` records the authorized `work_mode`/scope change, continue on the original to-do; do not open a duplicate or use `agent_start` to bypass the gate.
- `work_mode` (new task only): `execute`, `research` or `coordinate`; defaults to `research` for read-only and `execute` otherwise. For a **writable** acceptance, review, investigation or research ticket that checks or references another PR, you MUST set `work_mode: "research"` explicitly (even though it can write or run tests); such work must not report a `delivery_pr`. Set `coordinate` for coordination. The server does not infer the role from the prompt, so a writable acceptance/review ticket left undeclared keeps the legacy `execute` behaviour and may still be asked for `delivery_pr`; declare `research` rather than relying on the title.
- Respect an organization's read-only refusals.

## Brief and completion

- `task_type` describes this stage's deliverable. Use `architecture` for architectural decisions, `complex_plan` for a complex implementation plan, `plan` for routine planning, `research` for investigation without a diagnosis, `development` or `frontend` for implementation, `review` for code review, `visual` for visual design and `diagnose` for troubleshooting. Omit it when uncertain. Reassess each stage independently of the role. It cannot override an explicit model or grant permission.
- `title` names the deliverable. `prompt` holds the goal, bounds and new facts, and the manager adds project context, criteria and rules. `context` holds extra facts outside project background. `skip_project_memory: true` leaves project and direction memory out of the prompt.
- `agent_notes`: project or topic note slugs whose full text joins the Agent's first message when the owner has turned on `assistant.agent_notes_dispatch`, within that block's byte budget; with the switch off it adds nothing.
- Writable tasks need `done_when` (up to 6 checkable results, shared with the Agent; ignored with `continues`). Read-only tasks need `goal`; a writable task's goal defaults to its title.
- `out_of_bounds`: optional forbidden actions or areas, one per entry (up to 6).
- `completion_mode` (new task; code shipped by PR only, omit for ops/research): `inherit` = settings, `draft` draft PR, `ready` PR in review, `landed` merged, `verified` merged and live.
- `user_requested` is true only when the owner's latest message asked for it. `started_why` saves the reason for a start the owner did not request. `owner_step` is `money`, `outward` (speaking for the owner) or `irreversible` (including deletion).
- `why`: one line on the directory and model choice (and machine only when explicitly pinned).
- `due`: a date, RFC 3339, or `2h`/`3d`; omit to keep or auto-set. `expect_minutes` overrides the expected minutes (0 or omitted: automatic or 60 minutes).
- `attachments`: up to 8 absolute paths of chat files (Claude or app); they are copied and mentions updated.
- `project`: an existing `kb_list` projects slug or name; never a near-duplicate. `audience`: `human` or `autonomous`. `direction_id`: the direction.

## Overlap, continuations and pieces

{{if .TasksKernel}}Find tasks with `task_list(query?)` and check the matching ID with `task_get`. {{else}}Find items with `todo_list(query?)` and inspect them with `todo_get(id)`. {{end}}

- Use separate tasks for independent deliverables. For overlap or scope changes with a live Agent, use `task_scope`, then `agent_send` (this restarts `user_check`).
- `distinct_from` (new tasks only) explains each conflicting open to-do (`todo_id` plus a nonblank `reason`, kept in the brief). It needs separate scope or independent validation; "not deployed yet" or new requirements do not count.
- `continues` takes the original to-do id and needs `continues_why` (one-line replacement reason). It reuses the to-do and brief, stops prior Agents and reopens a closed to-do. After a scope change pass the exact `task_scope` `scope_revision`. Use `task_retry` for failed starts. Every continuation with a predecessor gets a `TodoContextHandoff` automatically; a same-machine, same-role, same-model replacement is still an anti-decay refresh, not a no-op, so do not skip `continues` just because the configuration is unchanged.
- Use `todo_id` for an open or failed-start task this conversation opened or supervises and that has no live Agent. It must equal `continues` when both are set. Pass `todo_id` with a saved backend or container `operation_id`. Preserve the existing task relationship after a scope or ownership refusal.
{{if .PersonalTodos}}- For an owner-requested handoff from the personal checklist, call `personal_todo_delegate(id)` and check the returned `task_id` before planning on it. The checklist item keeps its own completion status.
{{end}}- `part_of` names the parent request. For a legacy personal item, set it to the original to-do ID and leave that item open for owner review. `after` lists prerequisite pieces of the request.
- `inbox_item`: an Inbox id, or `none` to skip. Omitted, a strong match is inferred outside continuations. It never files or replies.

## Handoff primitives

- **Stage-gated handoff** (`agent_send.handoff`) parks the origin at one verifiable gate. A code stage gives the commit `head`; a research, proposal, docs, review or configuration stage gives an `artifact_ref` (PR, issue, document URL or artifact path). Add `check`, `until`, and optionally `stage`, `summary`, `deliverables` and `open_risks`. The receiver confirms the same evidence and its result returns the origin to review. Use it for an independent review or acceptance of one bounded result.
- **Anti-decay continuation** (`task_plan` with `continues` and `continues_why`) stops the predecessor and starts a clean session on the same to-do with an injected `TodoContextHandoff` carrying decisions, transcript evidence, the workspace diff and missing sources, even when machine, launcher, Agent, model and role are unchanged. Use it for context decay, a stall, a usage limit, or an engine or role change, not for a parallel part of the work.
- **One-way transfer** (`agent_transfer`, or a downstream task with `after`) moves supervision or ownership permanently and has no return gate. Use it when the work leaves this supervisor or starts an independent downstream stage; its result does not flow back to the origin.

## Workspaces

- `"none"` or `{"none": true}` creates no workspace.
- `"scratch"` or `{"scratch": true}` uses a managed isolated directory. Omit `cwd`.
- `{"new": {"branch": "task/example"}}` isolates the work on a named branch. Use `"new"` for the default branch `task/<todo id>`.
- `{"existing": "/path/to/checkout", "queue": false}` uses a clean checkout by path or workspace ID. Use `"queue": true` to wait FIFO for an occupied branch.
- `{"backend": {"operation_id": "op-example"}}` uses a saved operation. For cross-repository integration, use `{"container": {"selected_repo_ids": ["repo-example"]}}` or set a saved `operation_id` inside `container`. Ready repositories are required for a new container. Both objects accept an optional `host`.
- Omit `workspace` to use the defaults. Read-only work defaults to no workspace. Writable work defaults to a new workspace if the checkout is busy. Saved sources with `task_workflow: "shared_branch"` use the shared branch or container and queue when occupied.
- An engine setup failure stops dispatch. Acceptance keeps workspaces. Only the owner can close terminals on acceptance.

`wait_seconds` observes one immediately dispatchable task for up to 50 seconds.
