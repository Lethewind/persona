# `task_review` fields and edge cases

`task_review(todo_id, verdict, …)` takes verdict-specific fields below. Use the task ID from the supervision message or snapshot.

## Who may review

- A non-main reviewer of another supervisor's task may only accept or cancel; send gaps to the Agent with `agent_send`. A leader's `needs_user` also reaches main.
- Cancel duplicates and unwanted tasks. Having only viewed a task permits cancelling it untouched.

## `accepted`

- `accepted` closes after the delivery gate (default `merged`: open PRs or issues that were verified get parked). The hub passes verification unless `user_check` is set.
- `outcome`: `done` (default) or `cannot` (proved impossible). Give the outcome, `reason` (one sentence in the owner's language; defaults to the first line of `note`) and `link` (a direct PR/MR/doc URL; defaults to the task PR/MR, a URL in note or checks, or the chat).
- Top-level `links` (up to 4 `{label, url}`) accept public HTTP(S) URLs and absolute `file://` `.md`/`.markdown`/`.txt` documents stored under the manager scratch, artifact root, or owner `.scratch` directories.
- With `outcome=done`, list each `done_when` once in `checks` (`met=true`, nonblank `evidence` or `artifacts`; with no `done_when`, the goal is the criterion). `artifacts` (up to 8) records what you checked: `kind` (`pr`, `file`, `image`, `url`, `deploy`) with `url`, `machine_id`, `path`, `label`, the checked PR `head_oid` or deploy `build`; omit live fields. Extra work beyond the brief goes in `also_done` (up to 6, one line each). Omitted checks keep the recorded progress.
- Bare acceptance of read-only work needs a visible reply after the Agent's latest turn, or the result in `reason`/`note`, in its original chat.
- Uncovered scope, or a Closeout that is Missing or Waiting: use `needs_user`, or `deferred_scope` (up to 600 characters, quoting the Closeout or describing the deferred scope in the owner's language) plus an open linked `follow_up_todo_id` (via `part_of` or `after`). For investigation or review findings with an explicit repair disposition, set `follow_up_mode`: `decide` (linked follow-up must carry an answerable or answered `needs_user` decision, never a bare open to-do; ordinary investigations may open `needs_user` directly on a linked child to-do), `fix_now` (linked follow-up with an active Agent, task plan, active supervision, or completed repair), `scheduled` (open linked follow-up with reminder/due/someday time or active park/watch wait), `done` (completed linked follow-up or completion evidence in `note`/`reason`), or `dropped` (cancelled follow-up or explicit no-action rationale in `note`/`reason`). Passing a `user_check` report verifies only the report and leaves a separate `decide` follow-up open.
- Before acceptance (including `user_check`), confirm investigation findings with `verdict=findings`.
- `user_check: true` keeps the task and Agent open until the owner taps Pass ("Please verify" until "Pass"); default false. With active work still running, `accepted` + `user_check` makes Pass confirm the closure; a `needs_user` answer never releases it.
- `withdraw_needs_user` (accepted only, task in `needs_user`): the supervisor or main withdraws the ask and closes silently, with no card or push.
- A start may opt into idle-tab cleanup after an accepted `done` unless `user_check`; report tabs as closed, skipped or pending, and never close tabs yourself. Replace stopped Agents with `agent_start`.

## `rework`

- `note` holds concrete instructions for the Agent, in the owner's language.
- `rework_kind`: `external_input` for external review, conflict or owner scope changes (skips the stalled cap); `substantive_new` for a new issue after progress (resets stalled count); `repeated_error`, `low_roi_edge` or omission count toward the stalled cap. At most 10 rounds total.
- With `substantive_new`, set `quality_defect: true` for an unmet existing criterion or a worker-introduced defect. It counts toward model escalation. Use `needs_user` for pending approval.

## `needs_user`

- `headline` (preferred, up to 120 characters): one sentence naming the decision itself for the first screen (for example "Ship the 10% rollout today?"), not a review log or verification narration. `reason` is its legacy alias; more than 120 characters splits into a collapsed panel.
- `new_context` is the owner's TL;DR, two or three short lines: what changed since the earlier position and the key numbers or risk that makes the decision due now. Do not paste the whole review there.
- `evidence_detail` (up to 2000 characters) holds the supporting detail under the decision: short Markdown points with real line breaks (a `##` heading and `-` bullets), not one unbroken paragraph. Never write internal card or interaction ids (`ix_…`), raw JSON, tool names or other internal identifiers into the owner-facing text.
- Put long rationale or metrics in `evidence_detail`, after the concise `new_context`; the card shows the new context first and keeps the detail folded.
- `visual_evidence` (optional, `needs_user` only, shown inside the collapsed panel without pushing action buttons off the mobile first screen):
  - `screenshots` (up to 4): `{label?, caption?, img_key?, path?, machine_id?, preview_url?}` — at least one of `img_key` (pre-uploaded Feishu key), `path` (PNG/JPEG/WebP/GIF/BMP `<= 5 MiB`, regular file, no symlink; prefer the task-bound agent's non-root `Cwd`, configured artifact root, or hub manager scratch directory `~/.persona/assistant/.scratch`; an absolute path outside those roots is admitted only when the owner enabled `assistant.visual_evidence_any_path` and passes magic-byte, size, symlink, and credential-location checks excluding `.ssh`, `.env`, keys/certs, and `~/.persona` outside `assistant/.scratch`), or `preview_url` (`http`/`https`). An unreadable or invalid path rejects `task_review` before any card is sent, naming the item and reason; privacy-blocked tasks never upload screenshots.
  - `metrics` (up to 8): `{metric, before?, after?, delta?, status?}` (`before` or `after` required; `status`: `improved`, `regressed`, `unchanged`, `pass`, `fail`, `warn`).
  - `links` (up to 4): `{label?, url, kind?}` (`http`/`https` only; `kind`: `preview`, `recording`, `report`, `dashboard`, `diff`).
  - Decisions carrying `visual_evidence` require individual inspection (excluded from batch auto-collapse and marked `risk=open`).
- Required: `recommend` (the recommended option's label, listed first; the owner's OK sends it to the Agent), `why_owner`, `options` (2–4, recommended first) and `cost_of_waiting` (up to 80 characters).
- `why_owner`: `irreversible` (delete, production, spending), `visible_to_others` (external message, comment or review), `priority` (whether or in which order), `acceptance` (visual check), `only_owner_knows` (a private fact). Anything else you decide yourself.
- Each option has a short `label` and `leads_to` (up to 80 characters, only what differs; no repeated boilerplate). An optional `follow_up_message` is a one-shot bot send to an `oc_` group (`channel: larkcli`, `identity: bot`, `target`, `text`), pre-approved when the owner picks that option.
- On an `acceptance` card, `attests_delivery: true` marks an option where the owner confirms an external release is already live; it is not for options that authorize new work. The attestation is bound to the delivery snapshot and only lifts the verified-gate rejection for merged-but-unverified targets.
- If the owner separately records a current, high-trust decision that the delivery form changed — the PR was closed and delivery moved to a configuration release/deployment, or a merged PR has no machine-verifiable deployment target — name that exact decision with `owner_delivery_decision_id` on `accepted`. It must be a card press (`source=card` with machine/session) or an `ask_id`-bound manual answer; agent notes, defaults, stale or superseded decisions do not qualify. Its recorded choice must itself affirm close/accept/deployment or the delivery-form reclassification (for example "approve and close", "reclassify the links as references and close"); a deferring or opposite choice on the same task ("do not merge yet", "keep RESOLVED pending a regression run") does not qualify even though it is a genuine owner card. It lifts only the unverifiable deployment leg or the missing-PR requirement; unmerged, measured `out`/`not_in`, open linked issues and lookup failures stay hard.
- `question_quote`: the Agent's question verbatim when you paraphrase it (used to check for an existing reply).
- `can_wait`: defer to the next briefing (low cost, nobody blocked today, no deadline within 12 hours). Ignored for `irreversible` or `visible_to_others`, `reversible=false`, or no briefing in the window; default false.
- `deadline`: a duration (`4h`) or RFC 3339, 1 minute to 30 days; needs `reversible`. Default 24 hours when reversible; none for `irreversible` or `visible_to_others`.
- `reversible` (with `deadline`): whether `recommend` can be undone. False for delete, external, spending or production actions; such a recommendation is never taken automatically, and it must be false for `irreversible` and `visible_to_others`.
- A reversible `needs_user` defaults to the recommendation at 24 hours or the deadline; recheck at 24 hours. Clarify owner replies without repeating the card or acting irreversibly or externally.
- `note` is the decision note.

## `parked`

- For queryable external status (config, releases, CI, PRs, approvals), prefer read-only `evidence.watch` (`kind: watch`). Example: `watch: {machine: "computer", command: "gh run view 42 --json status", trigger: "changed"}`.
- To accept a timed recheck if the watch needs approval, set `recheck_url_if_approval_required` to the job's source URL and give an explicit `until`. The receipt has `watch_fallback: "approval_required"` and the recheck time.

- `reason` is required: the cause of the wait plus the PR link. `waiting_on` is required: `someone_else`, `external_event` or `date`; owner decisions use `needs_user`.
- `until`: a duration (`3d`, `36h`, `90m`) or RFC 3339, 1 minute to 30 days; default 2 hours for unobserved external URLs, otherwise 24 hours. `date` requires RFC 3339.
- `evidence` is required; inspect the source first. `recorded_by` is output only; missing legacy evidence is unverified.
  - `kind`: `person_reply`, `merge_review`, `external_event`, `date` or `watch`. `target`: the person or external object (≤200). `wake`: the observable change that ends the wait (≤600).
  - `next_actor`: `external` (a third party, system or time, with no prior owner step) or `owner` (use `needs_user` instead).
  - `url`: required for `merge_review` (a ready PR/MR) and for `external_event` unless `deploy_contains` is used. `ready: true` is for `merge_review` only.
  - Link an existing owner card with `waiting_on: external_event` and `evidence: {kind: external_event, next_actor: owner, interaction_id: "<card id>"}`. The worker or the supervising conversation can own the card. The card supplies the wait condition, so omit `url`, `target` and `wake`. Use `needs_user` when you need to ask a new question.
  - `pr_event` for a GitHub PR: `merged`, or for `external_event` `terminal` / `terminal_or_review`. A bare MR path like `/team/project/merge_requests/42` accepts an explicit `until` recheck if the requested event is unavailable. The receipt identifies the fallback.
  - `watch` (`kind: watch` only): a bounded command watch on `machine` running `command` every `interval_s` (≥60, default 300) with `timeout_s` (1–120, default 30). `trigger` is `exit_code` (0 or 1), `changed` (starts from a baseline), `match` (literal substring), `match_any` (any of up to 32 literals), or `match_regex` (RE2, output ≤1 MiB). Supply the matching field. A hit requests supervisor review. The hub checks without model calls.
  - `deploy_contains` (`external_event` only, replaces `url`): wakes when the serving build (`local_hub`, `nwverse/persona`) contains the 40-hex `commit`.
  - `contact` (required for `person_reply` and `merge_review`): the request actually sent: `channel`, `url` (the sent message or receipt, not a channel home page), `sender`, `sent_at` (actual time, not future), `request`, `status: sent`.
  - For a native `larkx://` message receipt, use `contact.url` and `wake_on: {source: larkx, chat: "<chat id>"}` to wake on a direct reply, with `until` as the fallback.
  - `reply` (`person_reply`): the exact ids from the configured lark-cli reader, never names: `source: larkcli`, `brand` (`feishu`/`lark`), `app_id`, `account_open_id`, `person_open_id` (the expected human in this app, not yourself), `chat_id`, `thread_id` (the provider topic id, not the root message id), `request_message_id`. `contact.url` must match the topic AppLink. A verified reply requests supervisor review, not direct delivery to the Agent.
- `note` is an extra record.

## `cancelled`

- `note` says why. `owner_cancel_decision_id` (cancelled only): the owner's current answer (decision id) on an investigation follow-up that cancels it; it needs `note`, you must supervise its source findings, and it is recorded as abandonment, never completion.

## `findings`

- Omit `findings_review` to read the findings; pass its `version` with `dispositions` to confirm them without moving the task's state. Each disposition has an `id` and one of:
  - `follow_up_todo_id`: a single supervised to-do whose `done_when` holds the next action (legacy); or `follow_up_todo_ids`: split next-action to-dos (with `part_of`, `done_when`, title or notes referencing it), exclusive with the single form.
  - `needs_user_todo_id`: a child to-do whose `needs_user` headline or reason is the exact next action.
  - `wait_target`: matches one park evidence target.
  - `done_evidence`: proof of resolution (a `done_when` or a completed bound follow-up); it becomes a supervisor check.
  - `owner_drop_decision_id`: the owner's manual "Drop investigation finding <id>?" decision with its reason. One owner card "Drop investigation findings <id>, <id>?" can drop several findings; give each listed finding the same decision ID. A finding it does not list stays open.
