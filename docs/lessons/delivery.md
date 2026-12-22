# Dispatching work and delivery

A retrospective from 2026-11-05: 8 machines and 20-plus Agents worked for a day, and only 6 items actually shipped. Most stopped at "opened a PR", "merged but off by default" or "not deployed".
What made it into the product is in `docs/assistant/todos.md` ("Delivery") (#3306, the assistant setting `done_needs_delivery`, off by default; that section says how to turn it on).

## Why work stopped halfway

1. **The definition of done was wrong**: the dispatch prompt said "open a PR / merge", the Agent did exactly that and reported done; the hub's completion check (`assistant/task_done.md`) also counted "merged the PR" as done and closed the task automatically, so what the user saw as "Done" had not actually shipped.
2. **Things needing the user's OK popped up piecemeal**: merging, deploying, turning on an off-by-default feature, sending messages outside. Each task asked separately, scattered across different chats and cards, with no single place to approve them all at once, so they just sat there.
3. **Nobody chased work blocked elsewhere**: CI runner backlog (one wait was over 40 minutes), waiting for outside reviewers. The Agent stopped with "waiting for CI" and that was the end; nobody came back to check.
4. **Capacity went into fixing Agent infrastructure**: many Agents were fixing launchers, tunnels and auth, the things Agents themselves need to run, while the real requirements waited.
5. **No real environment**: with no environment to deploy to and test in, verification could only say "untested", and finished work could not ship.

## Countermeasures

- **Done = shipped and tested, with readings attached**: say so when dispatching (the hub automatically appends the delivery standard to non-read-only tasks). Work that stops at PR / merge must say which gate it is stuck at and who clears it; off-by-default features must state how to enable them.
  When the hub judges completion it also judges delivery: it closes only tasks that shipped or never involved shipping, and keeps the rest open with the blocker written on the to-do.
- **Record delivery through tools and forge checks** (#18464). The old reply format let quoted or stale text change delivery. Keep the Agent's prose as context. Use the bound PR, observed release evidence, and the explicit completion mode for decisions.
- **Batch the items waiting on the user**: the hub groups tasks where "who clears it = the user", the assistant lists them to the user at once, the user approves in one sentence, and the assistant then tells each Agent. Do not let every Agent raise its own question.
- **Chase work blocked elsewhere**: for CI queues, waiting on people and the like, first try to clear it yourself (rerun once, switch machines); if you cannot, say who can. Follow-up belongs to the main chat's supervisor (#3124); the `gate` recorded when judging delivery is its input.
- **Count infrastructure work separately**: tasks that fix the Agents' own runtime environment get a cap. After half a day, stop and change course (another machine, another model, handle it manually) so it does not crowd out real requirements.
- **Prepare a real environment first**: before dispatching work that must ship, confirm there is an environment to deploy to and test in (test hub, simulator, real device); if not, make "set up the environment" the first task instead of letting every task write "untested".

## Keep a mirror claim separate from its facts and retry status (#10290)

A claimed scheduled-briefing completion is already handled by its dedicated mirror, including while the post is
pending or being retried. Returning only "no facts" for that state lets a repeated callback send a generic card
under a different UUID. Check the retained turn claim before the facts TTL, and distinguish handled from ordinary
follow-up turns. During an existing mirror retry, unreadable channel status is not proof that pushes are disabled:
consume that bounded retry budget and recheck before posting. Keep the same card and key; do not claim restart or eviction
deduplication from this memory-only state.

Classify every Feishu frequency-limit code at the shared rate-limit boundary (#11849). `boardPut` deliberately keeps
the existing board after a transient edit failure so the next update edits that message; treating error 230429 as
permanent replaces it with a duplicate board. Cover both typed and text-wrapped errors, and assert the next update's
message id rather than only counting posts.

## Stage evidence is not runtime state (#3380)

The final handoff alone misses progress while an agent still works or waits on background jobs. Observe complete assistant replies from session lists and followed items too, but never use user text, tool output or partial deltas as delivery evidence. Skip list snippets ending in an ellipsis and items marked with `FullSize`; never fetch full transcripts in the session-list event queue. Final handoffs and complete followed items supply the missing evidence. Keep list-row deduplication to avoid repeated deploy checks.

A pending plan-approval card is reliable; `working` and a reply mentioning a plan are not. Show plan as a temporary view of a pending `IxPlan`, and recompute it when agent ownership changes, including the old task. Delivery writes leave the stage independent. Stored progress is forward-only. Only an explicit review can withdraw verification. Run the deploy gate before applying stored delivery to an unconfirmed keyword guess, and never cap a confirmed deploy with old delivery. Record explicit verification only after acceptance is saved, not when a supervisor submits `accepted` while the owner still needs to verify. Default to code unless read-only or the acceptance criteria explicitly describe non-code work without code wording.

Every path that closes a task has to apply the delivery rule, not only the judge's finish: a supervisor's `task_review accepted` used to close a task with an open draft PR while `done_needs_delivery` was on and the stage ledger already said "not in the running hub" (#6428). Set `completion_mode` to `draft` or `ready` when the task ends at a PR.

An explicit completion mode is the planner's word, not evidence of code (#36757). Planners put `landed` or `verified` on operations and audit tasks ("published", "confirmed live"), and the PR requirement then left a finished task with no code unclosable except through an owner card. Ask for a PR only when the hub observes code: a bound repository, a named PR, a recorded change, code words in the goal or `done_when`, or a change in the Agent's directory. Fail closed when any of these cannot be read.

Keep a reported wait independent from delivery evidence (#17256). A PR can merge while a task still waits for a
decision, translation or publication window. Match the exact linked PR (and check its observed head) before treating
an external wait as CI. Apply build observations to the linked PR under the stage lock so a delayed comparison
cannot mark a different delivery live.

## Not done yet

- The iOS / Mac to-do cards do not yet show where delivery is stuck (web and Android already do).
- "Waiting on the user" is still just a group in the assistant snapshot; there is no card where you can tick items one by one and approve them all with one tap.
- Following up on blockers (checking CI again at a set time, nudging reviewers) is handed to the supervisor (#3124): when a supervised task has not been delivered, the supervisor message includes the blocker, but there is no automatic check-back at a set time yet.
- There are no statistics or alerts yet for the share of infrastructure tasks or their cap.

## Read a task's kind from evidence, not from every word in its criteria (#11590)

A verification task's third criterion said what to do if the check found a code problem ("fix it, add unit tests and
redeploy; otherwise leave the code alone"). The stage kind matched "code" and "deploy" anywhere in `done_when`, so the
task drew the six-step code bar, and since acceptance moves only deployed work to Verified (#3240) the bar stayed on
Develop after the task was accepted. Words that only name what is read or used ("cite the code", "a test account",
"redeploy") had the same effect, and a task with no criteria defaulted to code.

- Prefer facts the hub observed: a linked PR, a closeout's commit or branch artifact, a held delivery, a read-only start.
  Keep the facts on the stage record so a later recompute does not lose them (a recompute that passes `readonly=false`
  makes a read-only task code by its words).
- From words, take only a change asked for outright, outside conditional and negated sentences, and let a doubt read
  general: a missing strip costs nothing until the change appears; a strip on work that changes no code never moves.
- Finished work needs an ending the strip can show without claiming a step: Done after the steps taken, not Verified.

## A stage PR is a saved delivery link too (#17788)

`setTaskStage` saves every stage PR as a repository link with the default role, and the store keeps an explicit
`delivery` role as the same empty value. So on Postgres, "the task has a saved delivery PR" holds for every task with a
stage PR. #17714 skipped closeout recovery whenever a saved delivery link existed. That turned recovery and the non-PR
cleanup off on every real hub, and an issue number recorded as a PR blocked acceptance with a 404 again (#8248). The
memory store has no repository store, so only the Postgres cases showed it, and the PR's `-run` filter selected tests by
name and missed them.

- Store explicit delivery intent on the link (#17792). Stage equality is a recovery fallback for rows without
  provenance, and stage mirrors can still be cleaned up. A deliberately bound PR keeps its delivery gate even when
  its URL also appears in the current or earlier stage record. Preserve the binding through report replays and
  title edits, and check for it again before cleanup in case the link changed during forge verification.
- When a change reads saved links, run the Postgres cases of every test file that reaches that gate on the hub. A name
  pattern such as `.*Delivery` is not enough.

## Reconcile every delivery projection after a link edit (#18796)

A `reference` role on the canonical repository link does not by itself clean an older stage mirror or a post-closure
subscription. Polling, readiness and briefing code must share one exclusion rule, including normalized `seen_urls`
receipts that prove a previously saved link was removed. Compare the saved set before legacy import with the committed
set when pruning stage history; otherwise the import itself makes every old stage PR look like an explicit demotion.
Keep valid default-role delivery bindings and unrelated legacy stage PRs untouched.

Core task link reads use the saved repository set directly (#19908). The legacy repository view can import stage
history while reading, which changes the set's revision and is unsuitable for projecting links in a read-only view.

A satisfied dependency is another delivery projection, not an immutable fact. If removing the merged-delivery evidence
leaves the prerequisite open, revalidate it at the readiness boundary and reopen only eligible unfinished, unstarted
dependents into a new epoch. Completed prerequisites and started or completed dependents keep their old round.

## Write nothing a closure guard reads between verification and the closure (#30444)

An accepted review verifies the delivery first, then closes under a guard that compares what it verified with what is
persisted (#18538). The stage book is one settings row that each manager writes whole from memory. Any write of it in
between, even one that only keeps an advisory field such as the task's check, puts this manager's copy over a change
another writer made meanwhile. The guard then finds nothing changed, and the other change is lost. Keep such evidence
in the review itself, or keep it before the verification starts.

## A reported wait needs a durable wake

A blocked report is a message, not a timer. Normalize a timed supervisor handoff into a date wait before testing
whether the supervisor must act immediately. Keep the next action as the parking reason; do not turn a future
observation readback into an immediate owner decision. Use the existing parking ledger and provider observers,
including their restart guards and bounded reminders. An ambiguous clock or unbound event needs the supervisor to
record evidence and a deadline rather than a guessed schedule.

A reported deployment commit is observable only when its local environment, supported repository and full commit
are unambiguous. Bind it to the existing serving-build observer; a generic blocked timeout or a build artifact
is not proof that the serving hub contains that commit.

A missed-start repair is a retrospective observation, not new work. If the current turn already reported a wait,
repair its work receipt without clearing that declaration or its park. Test report → stopped transcript → settlement
with a missing start → watch/due delivery, including both parking/recovery orders; calling only the backfill helper
misses this race. Keep an older turn's wait distinguishable so actual new work still invalidates it.
Retire an older round's review or park during that repair, while retaining the current declaration and any park
already created from it; preserving every old supervision state would strand the newer wait.

Do not apply new-park lead-time validation again to an accepted runtime deadline during delayed settlement or
restart recovery. Preserve its instant and test both the last minute and an already expired deadline.
A runtime owner wait must also reach the existing cardless supervisor handoff when its stopped-turn judgment
never arrives; an external approval not observed by the system is not proof that the owner has not approved it.

Before adding a provider observer, check whether its notification already enters the Inbox. Distinguish raw
collector events, published connector feed, host Inbox rows, matched forwarding receipts and supervisor delivery.
An exact external-wait object link can reuse the existing Inbox ledger; a notification is evidence to verify,
not permission to resume a parked worker. Keep provider-specific filtering and identity mapping in its connector.

A final `Status: blocked` is not the same as `report_to_supervisor(kind="blocked")`. Earlier progress metadata can
mask a text-only stop, while cleanly stopped sessions intentionally skip generic silent-agent alarms. Recover an
explicit stopped closeout into the existing durable wait/blocker paths; preserve its original deadline through
restarts and retrospective start repair. For deployment waits, resolve a short head only from fresh task-bound
repository facts, then use serving-build containment. A helper that has already stopped is not active work, but
an unreachable, working or interactive helper is never assumed finished.

Do not authorize a wait subscription from the closeout display projection: its waiting text is clipped. Use the bounded scheduling parser, retain negative conditions and competing commit references, and send an actionable reminder when the declaration exceeds its bound. A recovered wait belongs to the exact native stop, not a matching display summary.

## Owner approval failure diagnostics

Owner approval persists its ask before committing the reviewed task. The closure can refuse a changed delivery or
verification round as well as fail on storage. Log the original closure error before restoring the ask; classify known
guard failures before the storage wrapper at the HTTP boundary. Keep a failed approval retryable (422 for a guard,
503 for unavailable storage), and test the database-backed route and restored ask rather than only a fake Agent reply.

A deferred owner Pass may outlive the supervisor's delivery snapshot. Keep the delivery guard: a changed link set
requires a fresh supervisor review, even if all new PRs are merged. Compare saved round times as instants with
nanosecond precision; UTC string equality rejects equivalent offsets and fractional representations.

Test Pass as the first request after a restart (#30850). A saved card can load before the in-memory task list. Read
the task before deciding whether the card needs delivery verification. A missing host connection is not a failed
save: leave the card open and tell the owner how to restore access. An inherited live gate can accept a confirmed
merge with no applicable deployment target, never a failed lookup or an explicit verification commitment.

## Queue receipts must preserve the admitted reminder

A durable queue receipt is not delivery. When admitting a parked reminder advances the next reminder key,
queue revalidation must still accept the latest admitted key for the same park and retain its resend number.
Reject older reminders after a newer admission, and invalidate all of them when the park ends. Exercise the
queue's final recheck after writing the admission receipt; checking signal generation alone misses this boundary.

Report-time wait inference must use the same bounded scheduling parser as stopped-turn recovery, never the
short display projection. Keep the complete bounded declaration for authority checks; if it was clipped, ask
for clarification instead of subscribing. Only then byte-limit the display reason to its wire admission limit:
a rune limit can exceed that limit in CJK text, and an ellipsis can add bytes even to an ASCII report.

Stopped-turn recovery must keep the same byte limits as report admission even when it writes runtime state
directly. Reserve the bytes of a deployment annotation before clipping its prose, then append the complete
commit annotation; clipping the combined result can silently remove the observed SHA.

A deployment wait reason is also a persisted observer binding. After byte clipping, reparse it and check that
the authorized environment, repository and commit still round-trip. Reserve a complete wait-and-commit
annotation when prose loses that binding; if the cut creates a partial repository token, retain only the
authorized annotation. Display summaries and generic blocker reasons do not replace the typed observer.

## Rejection facts and delivery receipts are separate (#21667)

A rejected runtime report carrying a PR is not necessarily an association failure. Tag only explicit association
failures with their exact PR, and recheck the delivery role before dispatch; keep time, provider and authorization
errors as their original failures. Never infer an association condition from human-readable error text.

A stable missing-delivery-PR watch event can acknowledge a confirmed dispatch even on a legacy assignment without
supervisor acceptance authority. Clear its dedup reservation key only after delivery or durable queue admission;
leave unconfirmed outbox reservations retryable across a manager restart.

Keep retractable association/watch sources in separate outbox and fingerprint slots from ordinary blocked reports.
Joining their prose first can either hide a still-current error when the association resolves, or retain an obsolete
association alongside it. Restore older watch slots without treating an unconfirmed reservation as an ACK.

A resolved association condition also retires a notice whose earlier send is in doubt: delivery uncertainty cannot
make the resolved condition true again. Recheck before retrying a reporting notice, while retaining normal
transcript reconciliation and the same retry identity when its association condition is still unresolved.
