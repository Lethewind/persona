# Agent goals

#2420. Claude Code's `/goal <condition>` and Codex's thread goal both mean "give the Agent a completion condition and don't stop until it is met". In Claude Code, each time the Agent is about to stop, a
Stop hook checks whether the condition holds; if not, it keeps going. Codex records a goal and its status (active, paused, blocked, usage limit reached, complete).
Before this, Persona showed the `/goal …` you typed only as an ordinary message. After scrolling a while you could not find it, and you never saw whether it was met, cleared, or why it was not met (how things were before this section).

## What the user sees

- **Top of the chat** (the expanded title on the phone, the sidebar title on iPad / split view, the row above the chat on Mac, below the top bar on Android): when there is a goal, an extra "Goal" bar appears: icon + first line of the goal + status
  (Active / Achieved / Paused / Blocked / Usage Limit). Tapping it opens the details: the full goal, status, the reason from the latest check (Claude Code), tokens and time used,
  and the token budget (Codex). With no goal the row does not appear and the screen looks as before.
- **In the chat**: when a goal is met, a "Goal achieved" notice is inserted (with the check's reason for Claude Code). When a Codex goal becomes paused, blocked, or hits its usage limit, a notice is inserted for each.
  Setting and clearing already produce two command-output notices in Claude Code, "Goal set: …" and "Goal cleared: …"; those stay as they are.
- On the phone, when the title is collapsed (it collapses by default as you read down), the collapsed title bar has a goal icon on the right (colored by status); tapping it opens the details directly.
- The web chat page shows it the same way in the activity row at the top, and opens the same details.
- An achieved goal stays visible (status "Achieved") until a new goal is set or it is cleared; once cleared the row disappears.

## Formats of the two sources (checked 2026-11-05 against real transcripts / rollouts on this machine)

### Claude Code (transcript jsonl)

Goal status is written as a `type: "attachment"` line whose `attachment.type` is `goal_status`:

| When | Fields |
| --- | --- |
| Set (`/goal <condition>`) | `{condition, met: false, sentinel: true}`, written before the command line |
| About to stop, check says not met | `{condition, met: false, reason}` |
| Check says met | `{condition, met: true, reason, iterations, durationMs, tokens}`; the hook then clears itself |
| Cleared (`/goal clear`) | `{condition, met: true, sentinel: true}`, followed by the command output `Goal cleared: <condition>` |

- Commands and output: newer versions write `type: "system", subtype: "local_command"`, older versions write a user line; the output is `<local-command-stdout>Goal set: <condition>` /
  `<local-command-stdout>Goal cleared: <condition>`. Some older versions have only these two lines and no `goal_status`, so both are recognized: "Goal set" sets an active goal,
  "Goal cleared" clears it.
- Setting a goal also writes an `isMeta` user line ("A session-scoped Stop hook is now active…"). It is meant for the model and stays hidden as before.

### Codex (rollout jsonl)

`type: "event_msg"`, `payload.type: "thread_goal_updated"`; `payload.goal` is the full current state:
`{threadId, objective, status, tokensUsed, timeUsedSeconds, tokenBudget?, createdAt, updatedAt}`. `status` is
`active` / `paused` / `blocked` / `usage_limited` / `budget_limited` / `complete` (same as the `thread_goals` table in `~/.codex/goals_*.sqlite`).
A new line is written when usage changes too. A `null` `goal` means cleared. The local corpus (Codex 0.166) only contains `active`; the other values come from the table's constraints and have not been observed.

## How it works

- **Parsing** (`server/internal/transcript`): `Meta.Goal` (`proto.GoalInfo`) updates with each line read, and the latest one wins. Claude Code's `met`
  maps to `complete`, `met: false` to `active`, and the check's reason goes into `reason`. Achievement and Codex's non-active statuses produce a `notice` in the chat, only when the status changes.
- **node**: a goal may be set at the start of a transcript hundreds of MB long, which the quick meta (reading only the last 384 KB) cannot see. So `bgScan` reads it, together with `/loop` and background tasks:
  the whole file once, then only appended data, parsing only lines containing a marker (`goal_status`, `Goal set: `, `Goal cleared`, `thread_goal_updated`).
  The session list carries `goal`, and the list signature (`ListKey` in `node/nodekit/listkey.go`) includes the goal, status, and reason, so any change triggers a push.
- **Protocol**: `Session.goal`, see `docs/protocol/protocol.md`. Fields are only added; old clients that don't know it simply don't show it.
- **Clients**: `GoalBar` on iOS / Mac (`Views/Session/SessionPanes.swift`) and the `GoalSheet` details; on the web a bar over the composer (`views/chat/GoalBar.tsx`, #5421, cindy's goal indicator) that opens the details.
  Android (#2888): `Session.goal` (`GoalInfo`) in `core:contracts`, `ChatGoalBar` below the chat's top bar (`feature/chat/ChatGoal.kt`, the design system's `JActivityBar`), tapping opens `ChatGoalSheet`;
  the achieved / stopped notices in the chat are `notice` items generated by the hub and show as ordinary notices. The top bar does not collapse, so there is no goal icon like in the iOS collapsed title.
  The structure of chat items is unchanged, so the `ChatCache` version does not need a bump.

## Plan

#5302. Besides a goal, a Claude Code agent keeps a plan: the `TodoWrite` list (each call writes the whole list, items
`{content, status, activeForm}`) or, with the newer task tools, items `TaskCreate` adds and `TaskUpdate` edits by id
(`TaskList` reads the whole list back). The session carries it counted, so the main conversation and the apps see how
far along an agent is without reading its transcript and without the agent reporting (#5271's report, when there is
one, is more specific).

- **Parsing** (`transcript/plan.go`): `Meta.Plan` (`proto.PlanInfo {done, total, current, at, items?}`) is rebuilt from the
  plan tools' successful results with the same logic as the folded runs' task lists (`fold_tasks.go`
  `foldTaskSnapshots`): `TodoWrite` replaces the todo items, `TaskList` the task items, `TaskCreate` / `TaskUpdate`
  merge into an item by id, a `deleted` task goes, and a failed call changes nothing. `done` counts the `completed`
  items, `total` all of them, `current` is the first `in_progress` item's `activeForm` (else its subject) on one line,
  clipped to 120 characters. With no item in progress `current` is empty: the next pending item is not what the agent
  is doing. A list whose items are all done stays as "N/N" until the next one; an empty list is no plan. `at` moves only
  when the counts, current step or shown items change. Subagents' sidechain calls are excluded. Codex rollout parsing
  accepts a native `plan_update` event or a successful `update_plan` response. It emits the same todo snapshot and
  coalesces the two records when they describe the same revision.
- **node**: a `TodoWrite` is often far back in a long turn, so the plan is read by the same `bgScan` as the goal. Its
  markers cover the plan call lines and Codex's `plan_update` event; a result line does not name its tool, so
  the scan also parses lines holding the id of a call still waiting for its result
  (`Meta.PlanPending`). Big first reads stay in `scanBackgroundLater`; a resident node's next hub connection goes on
  with the last one's scans (`server/internal/node/carry.go`), so its first list already has the plan. `Session.plan` is
  set for agents in panes, Claude background sessions and runtime sessions whose conversation is a local Claude or
  Codex transcript. A connected Codex app-server also publishes `turn/plan/updated` directly to the row, including
  explicit clears, without waiting for the rollout. The checklist notification is independent of the `plan` item
  carrying a proposal for approval. Both live and historical updates use the same progress counts.
- **Snapshot** (`prompts/assistant/snapshot_plan.md`): a task's line and the agents' rows say "计划 3/5：<current>";
  a task whose agent reported to the supervisor after the plan last changed shows only the report.
- **Web**: the task card has a line "3/5 · current" under the step (`data-plan-line`, `lib/plan.ts`) unless a newer
  `supervision.progress` stands; an agent row (sidebar, Agents page) has the same line while the agent works or items
  are left. The Assistant tray's In progress row says "3/5 done · current · <what it is doing>"
  (`views/assistant/TaskRows.tsx`): `done` counts finished items, never the item under way, so it is not worded
  "Step 3/5", which a progress report's `step` keeps. iOS and Android follow separately. In the chat, the plan card and
  pill (#5156, #29276) draw the plan the hub sends with each plan call that changed it (`plan_snapshot`, below); the
  web folds no calls itself. An exchange's card sits at its latest call that changed the plan, and the plan draws a
  card or the pill only with two or more items.
  The newest such call decides the pill: a plan of fewer than two items is no plan, and an older one does not come
  back. From an older node (no snapshot) a task call stays a row and draws no card, and the pill shows `Session.plan`;
  a `TodoWrite` draws its own list as before. The iPhone and iPad chat use the same snapshots and counts in the work
  card, composer pill and plan sheet (#29276).
- **Snapshot per call** (#29553, `proto.PlanSnapshot`, `schema/wire/plan-snapshot.schema.json`): `Meta.trackPlan`
  returns the plan as each successful plan call's result left it, and the parser puts it on that result as
  `Item.PlanSnapshot` (`plan_snapshot`): every item (at most 100, each text at most 400 characters), and `done`, `total`
  and `current` counted by the same `planCounts` as `Meta.Plan`, so the chat says what the sidebar says. The order is
  the plan's own: the order the items were made, a `TodoWrite`'s items after the task items once it rewrites them. A
  folded run carries its last one (`Fold.PlanSnapshot`). A big transcript opened cold from a window at its end
  (`transcript/window.go`) is seeded with the plan as a full read has it at the window's first line (`planSeed`): the
  line scan also notes the plan calls' lines, with markers that do not start with a quote (a quoted marker made the cold
  scan of a 96 MB transcript 55–95% slower; these add a few percent), and the seed parses those lines and the
  results that answer them. A call whose result does not come within 2,000 lines counts as unanswered there.
- Not persisted: it is read from the transcript on each scan, and after a node restart by the first full scan.

## A goal set at the start

A new Claude Code session can begin with a goal of its own: `session.start` carries `goal`, a one-line condition the
node types as `/goal <condition>` right **after** the first message is in the transcript, while the agent works
([protocol.md](../protocol/protocol.md), "A goal set at the start"). Claude Code runs `/goal` at once even mid-turn. It
goes after the task, and on its own, because `/goal` answers `Goal set: …` and then starts a turn toward its condition:
typed first, the agent would begin from the criteria alone, without the task (checked 2026-11-15 with Claude Code
2.1.325 through a relay launcher: with `/goal` first the agent acted on the condition before the task arrived; with the
task first and `/goal` mid-turn, the goal was set at once, the agent did the task, and the Stop hook found it met). The
node confirms `Goal set:` on the screen with a bounded wait; a refusal (an untrusted workspace, restricted hooks, a
policy not read yet, an empty or too-long condition, a CLI without `/goal`) or no answer never stops the work, and a
first message that never reaches the transcript gets no goal.

The assistant attaches such a goal when the task's `done_when` gives it something checkable, rendered as one sentence
(`prompts/assistant/task_goal.md`), and either a start-defaults rule asks for one (`goal: "done_when"`,
[assistant.md](../assistant/assistant.md) "Start defaults") or the Agent is Codex and no rule decides the goal: a new
Codex task Agent whose task has acceptance criteria gets them as its goal by default, since Codex has no Stop hook to
keep it going. The first fitting rule that names `goal` decides it, so a rule with `goal: "off"` turns that default off
for the tasks it matches even after an earlier rule that is silent on the goal. The default is not sent to a start that
cannot take it (an engine runtime, an app launcher), and a refused default is only logged. Claude Code gets a start
goal only from a rule. Tasks without criteria start without one, and only brand-new Claude Code and Codex sessions
take one. Its transcript lines, `goal_status` attachment, `Session.goal` and the goal bar are the ordinary goal's
below; nothing else about goals changes.

### Codex

A brand-new Codex start (`codex_start.go`, the terminal route) takes a goal the same way: the start passes the task as
Codex's first message, waits until the rollout has it, and then the node types Codex's own `/goal <objective>` into the
Codex terminal (`node/codex_start_goal.go`). Before typing, it checks the Codex screen as a send does (no draft in the
box, no approval or question open) and holds the session's typing lock until the command is in, so a message sent
right after the start comes behind it. Codex takes `/goal` at once, also mid-turn, and records it in the rollout:

```json
{"type":"event_msg","payload":{"type":"thread_goal_updated","threadId":"<thread>","goal":{"threadId":"<thread>","objective":"<objective>","status":"active","tokensUsed":0,"timeUsedSeconds":0,"createdAt":1795002728,"updatedAt":1795002728}}}
```

The node confirms the goal from that line with a bounded wait, not from the screen: the thread is new, so a goal updated
after `/goal` went in is this one. That line also confirms the command left the input box: the node does not wait
for an empty composer first, so a command Codex still shows in the box after taking it, or another view (the transcript
pager, a dialog) over the composer, does not hide a goal the rollout recorded (#22747). Only this thread's rollout counts,
and only a goal written after the command; anything else leaves the submission uncertain. Its objective is usually the typed text; a long one (the cap is 2000 characters) goes
in as a paste, and Codex may keep it as a paste placeholder or a file reference instead, which the node logs. Only short
objectives were checked by hand. When a turn ends with the goal still active, Codex starts the next one itself
(`task_started` with `turn_attribution.turn_trigger: "goal"`). Checked 2026-11-18 with Codex 0.169 in a herdr pane:
`/goal` typed while the first turn ran was recorded within a second, and a goal turn followed the first turn without a
new message. Only a Codex whose rollout names version 0.169 or later gets the command (`goals` is stable and on by
default there). A resumed Codex thread takes no start goal: it would replace the thread's own.

When the command cannot set the goal — an older Codex, a screen not ready for it, a clean refusal that typed nothing,
or a goal the rollout never confirms — the node delivers the same condition as an ordinary message instead
(`codexTextGoal`): the goal's text on its own, after the task's first message, under the same screen checks and typing
lock a send uses, confirmed by reading the rollout's `item_completed` / `UserMessage` lines back (a message at or after
the send, also inside Codex's own wrapper). The task's own first message never counts, even when it has the same words
as the goal. It is a delivery fallback, not a native goal: no `thread_goal_updated` is invented, and `Session.goal` only
ever shows a goal Codex itself recorded. Before the text is typed the pane is checked to still hold this session (an
engine switch leaves the goal with the old thread), and the rollout itself is read once more for a native goal, so a
confirmation the background scan has not caught up with still suppresses the fallback; a goal that starts with `/` is
left alone, since Codex would run it as a command. There is no text fallback when the `/goal` command may still sit in the
input box (neither an empty composer nor the rollout confirmed it; the two would go as one message), when the thread's rollout is unknown, or on a screenless host — those
stay log-only, and a fallback that cannot be delivered or read back is logged too. No outcome ever fails the start.
The confirmation recheck and the text send are not atomic: a native goal recorded in the small gap between them leaves
both the goal and the same condition as a message, never two commands, which does not change what the Agent is asked.

## Stopping continuations while an Agent waits

With a Codex thread goal active, Codex starts the next turn by itself each time one ends. An Agent parked by its
supervisor or waiting on something outside (an observation window, CI, an approval, a quota reset) gains nothing from
those turns: each re-reads the context to report the same wait again.

The manager therefore tells the Agent's node when the task's wait state changes (`agent.goal_sync` in
`server/internal/assistant/codex_goal_sync.go`). A task waits when its supervisor review is `parked` or its structured
runtime report records `phase: waiting` with a `wait_state`. The wait's review time or report time identifies its
generation. When the wait clears, or an Agent turn starts and ends the parking, the manager sends the corresponding
wake. The node compares generations, so unrelated task updates do not send the same transition again. A turn whose
`task_started.turn_attribution.turn_trigger` is `goal` is the goal's own continuation, not a wake: it must not clear
the park or structured wait while a pause is still taking effect. `Session.goal_turn` carries that attribution for a
start the node observed, and the recovered-turn path reads the same marker from the rollout. On node connection, the
manager reconciles that machine's current tasks once; a failed generation is not retried merely because the connection
returned.

The pause decision belongs to the session, not to one task (#33849). A long-lived Codex session can carry several open
tasks, and `/goal` is the session's: `codexgoal.SessionWaits` folds every open task with a live link to the same
machine and session, and the session waits only when it has an open task and every one of them waits. One working or
just-woken task keeps the goal active; a done task has no say. The generation sent is the single task's own, or the
sorted wait generations joined with `+`, so every linked task computes the same answer whichever write triggered the
sync, and a new wait of any of them is a new generation. The legacy `NodeGoalWait` answer uses the same decision.

New `task_review parked` admissions require `next_actor=external` plus an observable object (URL, sent contact, PR/deploy/event binding or runnable watch); a target label and clock alone are insufficient. A watch is preflighted after command approval, and the task's linked Agent must be stopped: a starting/working session, queued input or running background work rejects the park, as does an unreachable session whose stop cannot be confirmed. Internal-date postponements already awaiting an owner's consent keep their legacy approval-card path, but new requests cannot use that path to bypass the external-wait rule.

On the node (`server/internal/node/codex_goal_sync.go`):

- **Pause** an `active` goal when its session enters a wait.
- **Resume** only a paused goal this guard itself owns, after that wait clears. A goal paused by the user is never
  resumed here.
- **Leave alone** a missing goal, a goal already paused by somebody else, and goals Codex marked `blocked`, `complete`,
  `usage_limited` or `budget_limited`.

Codex records a goal's status, not who set it, so the node keeps its own durable ledger in the session state
(`server/internal/sessionexec/goalpause`). It either holds a pause the guard made (the wait generation and the rollout
update's digest), or it is **released**: the guard saw the goal active with no pause of its own, or confirmed its own
resume. A pause found after a release was made by somebody else and is the owner's manual pause. No ledger at all
means nothing is known: the guard never looked at this goal, or its record was lost. A release is stored rather than
cleared, so an older stored pause cannot come back through the state merge, and an older node reads it as "not the
guard's pause".

Where the thread has an app-server owner, the node reads `thread/goal/get` and then sends a status-only
`thread/goal/set`. It does not type into the terminal on that path. For a terminal-only Codex session it retains the
bounded `/goal pause` or `/goal resume` fallback, under the session typing lock and with rollout confirmation; Codex
0.172 or later is required for those slash commands.

A failed **pause** read or mutation is attempted once for that task generation, logged with the session, and reported
once to the task's supervisor through the existing check-error channel. It is not retried on the next session-list
tick, so a missing or corrupted goal row cannot produce an endless sequence of TUI errors. A new wait generation, or
an explicit operator action, is a new attempt.

A **wake recovery** has a different budget. Before a wake message is sent, the manager asks the node to clear the
guard-owned pause and confirm an actual resume as active; the documented non-owned/terminal `unchanged` states are not converted into an active-goal claim and retain their existing send policy. On a terminal Codex route the same request also checks that the
pane can accept input: a folder-trust prompt, hooks review, permission/approval card or another modal dialog fails the
recovery instead of allowing the message to be typed into the dialog. A missing goal, a user-paused goal, and Codex's
blocked/complete/usage/budget-limited states remain unchanged and do not authorize touching somebody else's goal; an
app-server session does not receive the terminal pane check.

Every hub wake reads the **live** goal before delivery (#33849): a `wait_until` hit, a scheduled follow-up, a
supervisor's `agent_send`. The cached session row and the remembered park only decide whether the terminal pane check
is owed; the request carries `live`, so the node reads `thread/goal/get` (or the rollout on a terminal route) whatever
it tried for that generation before, and an episode that already finished without an error runs again
(`codexwake.Book.RecoverLive`). A paused goal is set back to `active` and read back unless the ledger records it as the
owner's manual pause; with no ledger nothing says the owner paused it, and leaving the guard's forgotten pause in place
stalls the woken Agent. The reply carries the status the node read (`goal`). When the cached row and the park ask for
nothing and the live read itself fails, the send goes as it did before; a goal the read found paused that could not
be resumed holds the wake back through the same bounded recovery. The owner's own card answer keeps the cached
decision and never forces a resume. Failed wake recovery is retried once per minute, at most
three attempts for the same wake generation. The third failure reports once that the Agent could not be resumed, with
the session and sanitized node error, and the wake text is not sent as if delivery had succeeded. A failure of a
terminal class (the Agent's terminal has ended, its thread or its goal is gone: `assistantwire.TerminalGoalSyncCode`)
cannot change on a later attempt, so it ends the episode at that attempt and reports at once (`codexwake.Final`,
#35534); the durable terminal suppression keeps a later wake from reporting the same dead session again. A later
explicit wake has a new generation and a fresh budget. Generation, reserved attempts, last error, next retry time, terminal
outcome and alert marker persist in `codex_wake_recovery` by machine and session. A manager restart continues the same
budget on the next recovery call; there is no worker that reconstructs and replays an arbitrary original wake message,
so the existing send/watch retry still owns that delivery and passes through this barrier.

A confirmed resume arms a **wake fence** (`codexgoal.WakeFenceBook`) keyed by the bare wait generation (the
`wake:` namespace and any `:retryN` suffix are normalized away). A coalesced pause sync that still observes the old
parked state and carries the same generation is suppressed while the fence is live, including a node reconnect
reconciliation, because the wait outcome, the runtime clear and the turn-start write are committed a few
seconds apart and a late pause otherwise re-pauses the goal 1–3 s into the wake turn; the Agent then reads
"goal paused" and ends the task (#30468). The fence matches the wait identity, so a genuinely new wait gets a
new generation and is paused normally; on a session shared by several tasks a pause is held back while it still
carries a wait the wake consumed. The fence is cleared when a later sync observes the session outside the wait and
expires after ten minutes as a lost-event safety net. It is stored beside the session's `codex_wake_recovery` row
(`fence_generation`, `fence_expires_at`) and read back once per session by a new manager process, so the reconnect
reconciliation after a restart or hot deploy cannot pause a wake that is still working (#33849); the stored expiry
is the original one, and a clear is stored too.

The recovery and its fence are named after the wait the session is in when the wake is sent, computed from its tasks
(`sessionGoalWait`, joined when several share it), not after what this process remembers: a wake can reach a restarted
manager before its reconciliation has seen the wait (#34224). The stored row adds only the `:retryN` count of the same
wait. A session that is not waiting as a whole, because another linked task works, has no current wait to name: its
wake takes the one this process observed last, whose late pause may still come, or else `wake:manual`, which fences
nothing; it never takes the woken task's own wait, which would hold back the next joint one. When a wait ends, the
stored record of a finished episode answers for the resume only if this process confirmed that resume and has sent no
pause since; otherwise the node is asked again, which leaves an active goal and the owner's own pause as they are.

If the goal is still paused after the barrier (the node read the owner's manual pause, or an old node reports no status
and the row was paused on entry), the wake text gets one idempotent note that a paused goal does not pause the task;
owner card answers are never annotated.

Watch `match` remains one literal byte substring. New admission directs ambiguous `|` alternatives to `match_any` (up to 32
nonempty literal substrings, any hit) or `match_regex` (Go RE2, compiled at admission). Use the corresponding trigger
and field. Historical stored conditions keep their literal semantics. The node matches across full command output;
regex checks fail if output exceeds 1 MiB. New modes require the node's `park_watch_patterns_v1` capability.

This replaced the earlier guard that polled `NodeGoalWait` every five seconds and inferred waiting from `Status:
blocked`, `Waiting:` and repeated work reports. `NodeGoalWait` remains for rolling-upgrade compatibility with older
nodes, but new nodes no longer poll it and the report-inference code is gone. New managers push `goal_sync_v1` only to
nodes that advertise the capability; older nodes keep running their released guard until upgraded.

A Codex rollout's latest `thread_goal_updated` event is historical evidence, not a substitute for the goal store. If the
row in `goals_1.sqlite` is missing, `thread/goal/get` returns null and status-only updates fail with `no goal exists`;
rollout reconciliation does not reconstruct the missing row. In that state the guard leaves the session alone and
reports the failure once instead of repeatedly typing `/goal pause`.

## Screenshots

Mock hub with `MOCK_GOAL=1`: on the MacBook, "Add a home screen widget to the weather app" has an active goal (with the reason from the latest check), and the goal of "Review the changes in PR #42" is achieved;
with `MOCK_GOAL=stopped`, the widget goal has used up its token budget.
Plans: `MOCK_TASKS=1 MOCK_AGENT_PLANS=1` gives two working agents a plan (one of them a task's agent).

## Out of scope

- No setting, pausing, or clearing goals in the App: send `/goal …` in the terminal or in the composer (Claude Code commands are sent through as usual).
