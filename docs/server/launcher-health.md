# Launcher health checks and automatic repair (#2873)

Launchers on your computers break silently: the gateway rejects a bare model name (`400 Bare Claude model name cannot be routed`, and after switching models `no account match`),
the gateway key expires, the CLI is too old, or starting an Agent keeps timing out (`context deadline exceeded`). Nobody used to notice, and a dispatched Agent failed on its first message.
Now a hub manager (`server/internal/assistant/models/launcher_health*.go`) periodically checks every launcher on every computer, routes work around broken ones, repairs known errors itself, and records what it cannot repair as blocked.
**Record only, never push**: no notifications, nothing on the Dynamic Island; the App and the board read it themselves.
**Off by default** (decided 2026-11-05): general periodic checks and automatic repair only run when the manager's `manager.json` sets `agents.launcher_health.enabled: true` (`docs/operations/config.md` ("manager.json")); when it is off, failed Agent starts are still recorded and still routed around. Recorded subscription limits and transient failures can still get recovery checks. Antigravity uses independent model cooldowns of 5/10/20/30 minutes (see below); other subscription limits are checked every five minutes.

## Checks

A runtime can opt into `caps.check` and answer `launchers.check` in its own authentication context. This keeps availability
checks consistent with its normal sessions when the node's SSH login shell has different credentials or keyring access.
The node passes the existing check prompt and a temporary workspace, removes that workspace afterward, and preserves
runtime errors. Shell launchers, managed launchers and older runtimes keep their existing shell-based checks.

- It reuses "Test availability" (`docs/integrations/launchers.md`): the node's `launchers.check` runs `claude -p … --max-turns 1` / `codex exec` once in an empty directory, with a 90-second timeout, spending a few tokens.
- **The check leaves nothing behind** (#2959): it runs with `--no-session-persistence` (Codex: `--ephemeral`), and removes the empty projects directory Claude Code keeps for its temp directory even so; a CLI without the flag is retried without it. A check a hundred times a day used to leave that many transcripts, filling the 80 newest offline sessions the session list keeps and pushing the user's Agents out of it. The list also skips the check's transcripts on its own — its temp directory is gone, which is what tells them from the user's own work in a directory with a similar name (an older node's name included) — and only sessions it lists count toward the 80: one in a blocked directory or a wordless probe no longer takes a slot.
- **Interactive-readiness pre-check for Claude** (#2018): before spending that request, the node reads `hasCompletedOnboarding` from Claude Code's global config (`.claude.json`, located by Claude Code's own rule, including a `CLAUDE_CONFIG_DIR` the login shell exports).
  A headless `claude -p` probe answers even while the first-run setup is unfinished, but an interactive start then stops on the first-run screens (style picker, sign-in) and ends with a generic readiness timeout; the check therefore fails at once with an error that names the unfinished setup, without spending a request. A missing config file means Claude Code has never run there and counts as unfinished; an unreadable or malformed config is not a verdict and the real probe runs anyway. An interactive start that still reaches its readiness timeout gets the same explanation appended when the flag says the setup is unfinished.
- It reuses "Test availability" (`docs/integrations/launchers.md`): the node's `launchers.check` runs `claude -p … --max-turns 1` / `codex exec` once in an empty directory, with a 150-second timeout, spending a few tokens.
- When: it looks every 5 minutes (`HealthTick`); on computers that are online (`Reachable`), any launcher last checked longer ago than the interval (default 30 minutes) is rerun.
  When a computer comes back online, eligible launchers last checked at least ten minutes ago are rechecked, even if a transient retry is still pending. Other checks follow their usual deadlines. Launchers on one computer run one after another, and computers run in parallel, 12 seconds apart.
  Every computer runs the same probe prompt, and a model gateway can pin the same prompt to one upstream account: without the gap a round sent all computers' identical requests at once and the account served them behind one another until each timed out (2026-11-13). The gap also lets the later computers find the cache the first one wrote.
- A check that times out is asked once more right away, and only a second timeout in a row is recorded (`probeLauncherWithRetry`). A gateway can leave a single request without a first token while the same upstream account answers its other requests in seconds (2026-11-14: one shared account left a few percent of its requests silent for 90 seconds and longer); one such request used to mark a working launcher `failing` until the next round, half an hour later. Other errors (a 401, a model the gateway refuses) are recorded at once.
- **Transient recovery** (#21796): a current `other` or `timeout` failure is due for a recovery check after 5, 10, or 20 minutes according to the consecutive failure count. Each delay is capped by `agents.launcher_health.interval_minutes`. The loop wakes at an earlier retry deadline and uses the usual machine staggering. After three extra checks, the launcher returns to its regular cadence when general checks are enabled. With general checks off, only due recovery checks run and they stop when the budget runs out or a check passes. An unanswered recovery check uses one retry and keeps the last recorded health result. The count and retry timing survive a restart.
- What is checked: launchers this computer can start (`Component.MachineLaunchers`: those from ~/.zshrc minus hidden ones, plus Persona-managed ones; `kind: api` launchers do not run on a computer and are not checked).
  Runtime launchers (DSH, agy and others, whose `source` is the runtime's id) are checked when they serve the main chat or Agents' default and have an active failure, or when they are due for subscription-limit or transient recovery.
  The round uses the runtime's own `launchers.check`, as do on-demand probes and `POST /api/v1/launchers/health/check`. A reported failure updates the record's check time and a pass clears it.
  A runtime launcher of theirs that passed, or never failed there, is not checked again, so no runtime spends a request each interval; its record stays while the computer lists the launcher. Before, nothing rechecked such a record (a round dropped it instead, as a launcher the computer does not have), so the main chat's readiness could stay in setup for up to 6 hours after the cause was fixed.
  Asked for by name (`POST /api/v1/launchers/health/check?machine=<id>&launcher=<name>`, the alert sheet's **Test again**), any runtime launcher the computer lists is checked, whatever its record says and whoever runs on it (#14534): a person asked for that one request. Before, a runtime launcher that was neither the main chat's nor the Agents' got no check and an empty answer, so a failure a start had recorded stayed until it went stale.
  A check drops only the records of launchers the computer no longer lists (its whole list, not just the ones that run checks), so checking one launcher never erases another's record.
  The desktop apps' launchers (`claude_desktop`, `codex_app`), whose check runs no prompt, are never checked.
- A failed Agent start is recorded too: when `agent_start`, a task plan starting an Agent (`startTaskAgent`) or a repair Agent's start gets an error from `session.start`, it is recorded as a failure (source `start`),
  and a check runs right away to confirm (one network blip should not leave a launcher unavailable; if the check passes, it recovers).
  That follow-up reserves the same single-flight probe used by an immediate detour, including its 30-second throttle, so one failure does not run two checks.
  So are `shell_waiting` and `start_line_rejected` (#2570): the start ended in the new tab's shell before the launcher ran.
  A coded `codex_not_logged_in` error (the Codex start met its sign-in screen, `docs/integrations/codex.md` "Starting from the phone") is recorded as `auth` from its code (`CodedLauncherErrorKind`), not from the node's words, which are in its own language; the same code makes a failed task offer another launcher.
  A coded `agent_start_stalled` error is excluded: the agent opened but its session could not be identified before the deadline. It leaves launcher health unchanged, runs no probe and ends the task without an automatic retry or detour. The node stops the abandoned start before a later retry opens a replacement (see `docs/integrations/codex.md`). An older node that returns only text retains the previous generic-failure handling.
  The App's own starts count as well (#1642, `models/launcher_health_starts.go`): the hub tells the manager how a start it waited for went (`session.start_ended`: a failure, or a start the node ran before answering that worked),
  and a "New Agent" answered at once (`async`) is followed in the machine's session list, from `starting` to started or to `start_error` (counted once while the node lists it: the starts counted are kept with the records, so one is not counted again after the manager restarts; the failure's `updated_at` is the node's clock and is not compared with the record's).
  A start whose outcome the hub does not know (the computer offline, the call timed out) and a request the node refused before running anything are not recorded.
  A timed-out call is one whose own context ran out or was cancelled (`context.DeadlineExceeded` / `context.Canceled`, or an uncoded relayed error with exactly those words, `models.StartWaitEnded`, #6324): a node link stuck for the whole `taskStartTimeout` says nothing of the launcher, so it is only logged. A node's own timeout text (`session.start: context deadline exceeded`) still counts as `timeout`.
  An unanswered task start is reconciled before it fails (#6540): the hub snapshots the machine's session list before `session.start`, and when the answer never comes back (`startResultUnknown`) it lists again for up to `taskStartAdoptWait` (30 s, polling every `taskStartAdoptPoll`). A manager-started Claude start carries its own `session_id` (a v4 UUID the hub generated), and the reconciliation first matches that exact id on the machine's list — only the session that start created can carry it, so a session the owner started by hand, or another workspace-none task's session in the same directory, can never be misadopted (#6908). Only when the node is too old to honor `session_id` does the hub fall back to the heuristic (`adoptStartedSession`): a session absent from the snapshot, hub-started, with the same launcher and directory and a fresh sign of life, that no open to-do has linked yet (`todos.activeBySession`), newest wins. The open-to-do exclusion applies in every fallback, so a task can never steal another task's Agent; its remaining limit is two unanswered starts in one directory on a node that ignored `session_id`, where one could adopt the other's session (a mislabeled card, never a duplicate Agent). If the pre-start list could not be read, the machine stops answering, the to-do book cannot be read, or no matching session appears, the start fails as before and stays on its machine: an unknown result never triggers a retry or a flexible-task reroute.
- **On-demand recheck before a reroute** (#2018): a start aimed at a machine whose launcher has a failing record probes that machine once on the spot before moving elsewhere, and a fixed-machine task probes it the same way before refusing (`Component.LauncherUnusableNow`, #6324).
  If the probe passes (the launcher was fixed after the record, for example a CLI installed or a PATH corrected), the record is cleared to `ok` at once and the start stays on the asked machine.
  If it fails again, or the machine cannot answer, the usual reroute applies. Concurrent starts for the same machine × launcher wait for one probe (single flight), and a probe is not repeated
  within 30 seconds (`HealthRecheckThrottle`), so a burst of starts does not turn into a burst of probes. This also covers the case where periodic checks are off: no manual button is needed.
  A `usage_limit` is also rechecked (#9386), whether its reset is known or not: quota can recover before `resets_at`, so a passing probe clears it early. Fresh limit evidence waits 30 seconds before any on-demand probe; subsequent attempts share the same throttle. A failed probe still refuses a fixed-machine start without launching an Agent.
  The record keeps what is known of the limit per model family and changes only by the rules in "Usage-limit record rules" below.
  A probe for a family limit requests that family; an older node or runtime that ignores the model answers with another family and clears nothing. A probe's result counts as current only against the version of the record it read, compared under the record's lock. Admission rereads the published record rather than trusting the raw probe answer.
  `not_in_terminal` is not rechecked this way: the probe's login shell cannot reproduce the terminal's failure; only a real successful start clears it.
- An Agent's own usage limit is recorded too (#1710, source `session`): when a turn ends on the subscription's usage limit (`docs/assistant/agent-work.md` "Usage limits")
  and the session names its launcher, that launcher on that computer is marked `usage_limit`: until the reset when it is known and still ahead; with no reset known, the families the limit names are limited with an unknown reset for at most 6 hours after the turn (#9646, "Usage-limit record rules" below). Nothing runs for it: no check (it would spend a request to be refused) and no repair.
  The main chat's conversations count as well (they run the computer's launcher under the same sign-in). Each turn a background task wakes meets the same limit again; it is recorded once.
- Stored in the settings key `launchers.health` (Postgres), one entry per computer × launcher: success / failure, error text (redacted, truncated), error category,
  check time, consecutive failure count, repair log, state. It survives hub restarts.
- **A `model_route` failure blocks its model, not the launcher** (#35897): the record keeps the model that could not be routed (`route_model`, from the result's model or the words after `Unknown model ID:`). A start that names another model (an explicit model, a preset's model) passes the health gates (`Component.LauncherUnusableFor`, `LauncherUnusableNowFor`, the launch resolver's unhealthy flags, the presets' `unavailable`), and the model's known aliases on the launcher count as that model. A start on the launcher's default, which is what a check runs, a failure that names no model, a second different model that cannot be routed, and every other kind (sign-in, the process, the channel) still block the whole launcher.
- **Clean error text** (`internal/textfmt`): the check's output and a start's error arrive with the terminal's colour codes and prompt records (iTerm2 shell integration,
  zsh's `PROMPT_SP`) and with the shell's own startup noise (a gitstatus restart line, `Console output during zsh initialization`). The node strips the escapes before anything
  reads the text, then redacts and summarizes it to its error line, so a URL or IP that an escape wrapped is still redacted and the category is read off the error, not off a banner
  (`[oh-my-zsh] Would you like to update?` in front of a 401 stays `auth`, not `cli_outdated`). The manager cleans what it is given too, and `GET /api/v1/launchers/health`,
  `agents_list`, the launcher lists and the apps' Test strip the escapes from records an older node or hub persisted, so a banner never reaches a reader. The web's
  `lib/ansi.ts` does the same on the client.

## Usage-limit record rules

A `usage_limit` record (#9386) keeps what is known of the subscription's limit per model family, and changes only by these rules (`Component.RecordHealth`, `FoldLimit`, `Component.LauncherLimitTurnSettled`). A limit is **in force** while the record refuses starts (`unusable`).

**Each family's state.** Families are `opus`, `sonnet`, `haiku`, as the limit's words name them ("You've hit your Opus limit").

| State | Stored as | Effect |
| --- | --- | --- |
| Limited, reset known and ahead | in `limit_models`; `limit_resets[f]` = t > now | Holds until t, unless a probe of that family passes first |
| Limited, reset unknown | in `limit_models`; no `limit_resets[f]` | Holds until a probe of that family passes, or the record's evidence is 6 hours old (below) |
| Limited, reset known and past | in `limit_models`; `limit_resets[f]` ≤ now | Over as far as the record's reset goes. A new failure naming it is a new limit: the old reset is dropped first |
| A limit that names no family | `limit_models` empty; `resets_at` known or not | Any model's answer clears it |

**Non-Antigravity records.** Antigravity uses the model-specific cooldown policy below instead of reset-based expiry. For other launchers, `resets_at` is the latest of the families' resets, and unknown while any family's reset is unknown; with no family, it is the limit's own reset. A limit with a known `resets_at` holds until then; with an unknown one, until 6 hours (`HealthStale`) after the latest evidence, and in any case until each family's known reset still ahead (`familyResetAhead`): a family whose reset is unknown makes `resets_at` unknown but never shortens another family's limit. The latest evidence is `checked_at`, which an Agent's turn whose reset is unknown sets to the turn's own time, not to when the hub read it (events below). Either way an on-demand probe can clear it early, at most once per 30 seconds (`HealthRecheckThrottle`) after the latest evidence. A probe asks for the first limited family.

**Events.** "Fold" is the merge in the next table.

| Event | Limit in force | What changes | rev, check time |
| --- | --- | --- | --- |
| A usage-limit failure: probe (current), start, an Agent's turn with a reset ahead | no | The record becomes this limit: the families named, each with the failure's reset when known; no family: `resets_at` is the failure's reset | advance, now |
| A usage-limit failure: probe (current), start | yes | Fold; error text, source and failure count updated (a fresh refusal is new evidence even when the fold changes nothing) | advance, now |
| A usage-limit failure: an Agent's turn with a reset ahead | yes | Fold; when the fold changes nothing, **nothing**. This is the dedupe: the turn is judged by the families it names, not by unrelated families | advance and now only on a change |
| A usage-limit failure: an Agent's turn whose reset is unknown (or further than `HealthLimitMax`, taken as misread), less than 6 hours old | no | The record becomes this limit: the families named, each with an unknown reset; no family: no `resets_at` | advance; check time: the turn's time |
| The same | yes | Fold with an unknown reset; when the fold changes nothing, **nothing** (the same dedupe), unless the record's evidence is 6 hours old (only another family's known reset holds it): then the turn renews it | advance on a change or renewal; check time: the later of the record's and the turn's |
| An Agent's turn on a usage limit whose reset is past, or with no reset known and 6 hours old or older | any | Not recorded: the limit it met is over, or its evidence is stale | none |
| A usage-limit failure: probe that read an older version | yes | Fold only (error text and check time kept) | advance on a change; check time kept |
| The same | no | Dropped | none |
| A pass: probe (current) or the apps' Test | yes | Removes the families the answering model belongs to, with their resets; for a limit that names no family, everything. Nothing left: the record is `ok`. Covering no limited family: nothing | advance, now (on a change) |
| A pass: probe that read an older version | any | Dropped | none |
| Any other failure (timeout, auth, terminal) | yes | Nothing: it never reached the quota | none |
| Any other current result | no | The general rules (the record is replaced) | advance, now |

**Fold** (a failure naming families F with reset R, R possibly unknown, into the limit in force).

| Case | Result |
| --- | --- |
| F names families | Each f in F is added. If f's known reset has passed, it is dropped. With R known, f's reset becomes the later of its own and R. With R unknown, f keeps its known reset, or stays unknown. Families not in F are untouched. |
| F names families; the limit in force names none | As above, the old limit's known reset applies to F as a floor when R is known. With R unknown, F's resets are unknown |
| F empty ("usage limit reached"); the limit names families | Families unchanged. With R known, every known family reset becomes the later of its own and R. Unknown resets stay unknown |
| F empty; the limit names none | `resets_at` becomes the later of the two. An unknown one becomes R; an unknown R changes nothing |

Nothing is ever taken away by a failure. "No new information" means the fold changes neither the families, nor any family's reset, nor `resets_at`. It is compared as read (`LauncherHealth.LimitFamilies`, `limitResets`), so loading an older format counts as no change.

**An Agent's turn with no known reset** (#9646). The turn is the same evidence a failed probe would be: a real request the subscription refused. So it is folded the same way, with an unknown reset, and ages by the same rule as every failure without a reset: 6 hours (`HealthStale`), counted from the turn's time (`updated_at` of its session, the time its words are read against; never later than now). A turn the hub reads only later, a transcript an Agent is woken on long after it stopped, has that much less to say of the quota now, and one 6 hours old or older says nothing.
- No shorter fixed window: nothing says when a limit with no reset ends, and a family's limit can last days (a weekly one), so a short window would let through starts the limit refuses again. Holding the record costs little: any start probes it from 30 seconds after the evidence (on-demand recheck above), and a pass of the family clears it.
- A turn that repeats a limit in force changes nothing (no rev, no check time), so an Agent a background task keeps waking neither extends the limit nor holds off the next probe. After the limit ends (its 6 hours, or a pass), the next such turn is a new limit, as for a turn with a known reset.
- The record keeps one evidence time for all its families: an older turn never moves it back, and a pass that leaves a family moves it forward (as every pass does). When it goes stale, a family whose known reset is still ahead holds until that reset (`familyResetAhead`), so a Sonnet turn with no reset cannot end an Opus weekly limit after 6 hours. While only such a reset holds the record, a new turn with no reset is fresh evidence its families need, and renews the check time (once: the next repeat finds it fresh).

**Versions.** `rev` is a counter in the hub's memory. Every `Component.RecordHealth` write that changes a record advances it: every write in the events table marked "advance". It is not stored, so a restart starts again at 0, and probes in flight end with the process. A probe keeps the record it read. Its result is current only when both the check time and `rev` still match; otherwise it is an "older version" row. Deleting a record (a launcher's setup changed) is caught by the check time. `Component.SetHealthState` changes only records that are not usage limits.

**Stored fields and older formats.**
- Stored: `kind`, `error`, `checked_at`, `source`, `resets_at`, `limit_models`, `limit_resets`. `rev` is not stored.
- `main` before this change (9489ee4c81 and earlier) wrote neither `limit_models` nor `limit_resets`. When read, the families come from the error's words, each with `resets_at` as its reset.
- One rule reads it: no `limit_resets` and a known `resets_at` give every family that reset. In the current format the combination never arises with families: `resets_at` is known only when every family's reset is, and those are in `limit_resets`.
- This PR's first commit (a6d5d78dfb) wrote `limit_models` without `limit_resets`. It was never merged to `main` nor deployed; the same rule happens to read it.
- Of that draft format, a record with several families and one shared `resets_at` would read as every family resetting then. That gives a reset to a family whose reset was unknown. As the format never reached `main`, it is not handled.

Before an availability decision, the manager also reconciles cached sessions that name the launcher and report
`usage_limit` with a future reset. This covers limits already present when the hub reconnects, without another
model request. Expired limits are ignored, and an old stopped turn cannot override a newer successful check.
Tier dispatch records and synchronous task-plan responses include skipped candidates' reasons and known resets.
Antigravity reports both `Individual quota reached` and `Third-party quota reached` as subscription limits.
A check can return either warning on its own or with a `RESOURCE_EXHAUSTED (code 429):` prefix. Health records the
cooldown for the model that failed and uses the check time to turn a duration such as `Resets in 5h38m11s` into
an estimated reset within the existing maximum recovery horizon.

### Account-aware tier dispatch

A model profile groups model settings and tiers. Its ID is independent of the account a candidate runs on.
A tier candidate addresses an execution through its launcher or runtime and channel. The node publishes one
launcher per name on each computer. Configure two sign-ins as separately startable aliases or instances, or on
different computers. Fixed tasks consider only candidates on their chosen computer. Flexible tasks can use the
same launcher on another suitable computer if its account is available.

When a node can identify the account instance on both the launcher and the turn, tier dispatch matches the
computer and the node's opaque quota scope. A literal Claude Code configuration directory or Codex home uses
a digest of its canonical path. A registered runtime such as the Antigravity companion uses its registration
identity and launcher. Aliases pointing to the same known profile share its quota evidence. An older node or a
launcher with no known scope uses the existing machine-and-launcher evidence. Subscription Usage row IDs and
gateway sources describe reporting. They do not select credentials for a start. Provider-wide headroom cannot
exclude a known account instance. An explicitly configured gateway pool still uses its own capacity.

The hub retains observed account resets in its existing health settings even after a session closes. A
confirmed limit with a future reset excludes that account. The dispatch card carries the localized choice and
estimated wait at dispatch time. When every eligible candidate is unavailable and at least one reset is
known, the refusal gives the earliest known recovery. A queued receipt may carry the estimate before
dispatch, and the card refreshes from the actual decision.

## Error categories (`ClassifyLauncherError`)

| Category | Matches | Automatic repair |
| --- | --- | --- |
| `onboarding` | `hasCompletedOnboarding` missing or false: Claude Code's first-run setup is unfinished (the headless probe passes, an interactive start stalls on the first-run screens) | None, however many in a row: only a person at the machine can finish the setup. Stays `failing`; periodic and on-demand probes clear it to `ok` once setup is done |
| `usage_limit` | Checked first: Claude Code's own line (`You've hit your session limit · resets 4:20pm (Area/City)`, also after a prefix such as `Error:`; an older `Claude AI usage limit reached`), Codex's (`You've hit your usage limit`, `usage_limit_exceeded`, `usageLimitExceeded`, `usage limit reached`). A gateway's generic 429, `rate limit` or `quota` stays in its own class | None, however many in a row: nothing on the computer is broken. Unavailable until the reset (below) |
| `upstream` | Explicit upstream account-pool exhaustion (`no eligible upstream`, `no other eligible account`, `upstream attempt budget`, #13372), matched before `model_route` even when the message also names the requested model | None, however many in a row: nothing on the computer is broken |
| `model_route` | `Bare Claude model name`, `cannot be routed`, `no account match`, model does not exist / not supported | Repair Agent (reconfigure the gateway's model) |
| `auth` | 401 / 403, `invalid … api key`, `authentication_error`, `Not logged in`, expired token; a start refused with `codex_not_logged_in` (by its code) | Repair Agent (reconfigure the gateway's key) |
| `cli_outdated` | `unknown option`, a JSON-RPC `Method not found` (a CLI older than a method its runtime calls), asks to upgrade / version too old / no longer supported | First the node upgrades itself (`claude update`); if that fails, a repair Agent |
| `timeout` | `context deadline exceeded`, no answer within 150 seconds (twice: a timed-out check is asked again at once) | Counts only after two in a row; handed to a repair Agent |
| `other` | Everything else | Same: repaired only after two in a row |
| `not_in_terminal` | A start's new terminal tab could not run the launcher or its claude (`launcher_missing` / `claude_missing` with `where: "terminal"`, #1642, `docs/integrations/launchers.md` "The terminal's shell is another environment") | None: `blocked` at once, the reason says to define the launcher where the terminal's shell reads it or add it as a model provider |

## States

`ok` → on failure `failing` → while repairing `repairing` → back to `ok` when the retest after repair passes, `blocked` if the retest still fails. At any point, one passing check returns it to `ok` and clears the block.
Except `not_in_terminal`: the check runs in the node's login shell, where the launcher works, so neither the check right after the failed start nor the periodic rounds run for it, and a check asked for by hand does not clear it.
It clears when a start with that launcher on that computer works (any of the starts above: the user retrying from the App counts), or once it is older than 6 hours like any failure. It does not count against the main chat's readiness (`docs/assistant/onboarding.md`), which runs in the login shell.
`failing` / `repairing` / `blocked` all count as **unavailable** (when the latest result is within 6 hours).

**Signed out** (`not_logged_in`, #19468, #24277) is a native channel's (plain `claude`, `codex`, `agy`) neutral state: no
local sign-in, nothing broken, so it is never `failing`, never repaired and never alerted. It is **unavailable** only while
an explicit sign-in check found it signed out within the last hour (`LauncherHealth.SignedOut`, `HealthSignedOutTrust`):
the node's zero-model sign-in pre-check (`claude auth status --json`, Codex's login status, Antigravity's token file; a
check's `not_logged_in` flag; Codex's login status only for an OpenAI model provider, since it knows nothing of a custom
provider's `env_key` or `auth` command, #32720) or a start the node refused by code (`claude_not_logged_in`, `codex_not_logged_in`). The
check's time is kept with the records (`signed_out` in the stored book), never on the wire. A `not_logged_in` read off
an error's words alone (a turn's or a start's "Not logged in · Please run /login", an older node's check) hides nothing
and keeps no work off the channel until such a check confirms it, and a check that cannot tell (a timeout, a CLI too old
for `auth status`) lets the hour lapse: nothing is hidden on a guess. Every round rechecks a `not_logged_in` record last
checked `HealthNotLoggedInRecheck` (4 minutes) ago, with `agents.launcher_health.enabled` on or off, so signing in on
the computer brings the launcher back within a round or two; while the channel stays signed out the pre-check answers
without a model request, and once it is signed in the round's check is the one request that clears the record.

The apps' **Test availability** (web: **Test**, `POST /api/v1/launchers/{name}/check?machine=`) runs the same `launchers.check` on the computer it names, and a pass counts as a passing check there (#1838):
a record of that launcher failing on that computer returns to `ok`, with the periodic checks off too, so the next start stays on the computer the user picked and a fixed task can be retried.
A failed Test is not recorded (the checks and the starts judge failures, and testing a launcher still being set up must not move starts off it), a passing one of a launcher with no record keeps none, and `not_in_terminal` still waits for a start.
The main chat's **Test** (`GET /api/v1/assistant/readiness?probe=1`, `docs/assistant/onboarding.md`) runs the same check on the main chat's computer and launcher, and updates that launcher's record there the same way (#10369): a pass clears a failing record, so the setup card goes at once; a failure updates the check time of a record still in force, so the record says the launcher fails now (a single timeout does not, as in the rounds). Without a failing record it keeps nothing.
Saving a Persona-managed provider with a new key, base URL, auth, model, headers or environment drops its failure records on every computer: it counts as never checked there until the next check or start.
A `not_in_terminal` record and a usage limit before its known reset stay; a change that touches none of these (its display name) keeps every record.

A **usage limit** (`usage_limit`) is `failing`, never `repairing` or `blocked`: the request got through to the subscription, so a block left by an earlier error is lifted and no repair round takes it. An **upstream pool outage** (`upstream`, #13372) likewise never starts a repair round (`LauncherHealth.RepairNow` is false), since nothing on the computer is broken.
Its reset (`resets_at`) is read off the words when they name a time zone (`resets 4:20pm (Area/City)`), or comes from the Agent's own record of the limit (source `session`); Codex's "try again at 3:05 PM" names none.
With a reset, the launcher is unavailable until then unless a passing check proves quota recovered earlier (not bounded by the 6 hours; a reset more than 8 days off is taken as misread, as if there were none), and available again from that moment. A successful `session.start` alone does not prove the subscription can answer a model request and does not clear this record.
Periodic rounds recheck recorded subscription-limit failures every five minutes, including runtime launchers that are not the current default and while general health scans are off. Quota may recover ahead of its reset, so periodic and forced checks can run beforehand. For a known reset, the loop wakes one minute after the reset and checks the launcher if its record predates that deadline (#21796). A passing check clears it.
A check asked for by hand of that launcher (`POST /api/v1/launchers/health/check?machine=&launcher=`, or the apps' Test availability) still runs.
Without a reset it follows the usual rules: unavailable for 6 hours (an Agent's turn: 6 hours from the turn), checked at the interval; a family of it whose reset is known holds until that reset ("Usage-limit record rules"). Until the reset it counts in the main chat's readiness as a rate limit that passes by itself (`rate_limited`), and not at all after it.

- `agents_list`: gets an extra "unavailable launchers" section at the end, one line each: computer / launcher / state / category / error; a usage limit adds `resets_at=<RFC 3339>, in …`.
- The launcher list for creating an Agent and the main chat's menu (`GET /api/v1/machines/{mid}/launchers`) keep a launcher whose latest check failed in `unavailable` with its reason (Assistant includes failed defaults too), and carry `health` (`{state, error, kind, checked_at, resets_at?}`) on the ones they keep — a `not_in_terminal` entry stays and is grayed out ("In the App" below).
- `agent_start` and explicitly flexible `task_plan` tasks: when the launcher to use is unavailable on this computer, it is rechecked on the spot first (see "On-demand recheck before a reroute"); a passing probe keeps the start on the asked computer, otherwise it switches to another online computer where this launcher is healthy (a directory under the original computer's home becomes the new computer's home),
  and the "reason" in the answer / card says it switched and why (for a usage limit with a reset: `is at its subscription usage limit on <machine> (resets_at=…, in …)`); if no healthy one is found, start as originally planned and warn in the answer that the latest check failed. A task plan switches once when the card is produced and checks again when it actually starts.
  Flexible task plans verify the mapped directory with `fs.stat` on each candidate before changing the task, including during preview and retry. Only a confirmed directory qualifies; a missing path, file, unreadable response or unreachable node is skipped while other candidates are considered. If none qualifies after a failed start, the task keeps its original machine, directory and error; it does not retry that failure on the same machine. A passing follow-up probe clears health but does not by itself retry a failed start.
  Healthy first: last check passed > never checked; never checked is not treated as broken.
- `task_plan` treats an omitted or empty `machine_policy` as fixed for launcher health, quota-refusal and placement-health decisions, including saved plans without the field. Preview, start and retry retain that machine and its directory. A known unusable launcher fails on that target without starting elsewhere, after the same on-the-spot probe a reroute runs (a passing probe starts it there); normal health recovery (a passing check, including Test availability on that computer) permits a later retry there. A terminal-shell `not_in_terminal` refusal can only be cleared by a real terminal start, so an explicit task retry rechecks that shell on the same computer; it still runs the normal native authentication and startup gates. Set `machine_policy: "flexible"` only for portable work that may move. A card edit that changes the machine pins the new target unless it explicitly chooses flexible placement. An omitted policy and an explicit `fixed` value differ only for the separate refusal-spill rule below.
- The tool answers `Queued` while asynchronous dispatch is pending. This is not proof of an Agent start: errors appear on the same task and its failure receipt. A missing or foreign session in a start response is rejected; a `starting` session is not recorded as a successful launcher check.

## A launcher the computer doesn't have (#2640)

Model configuration › Agents (`agent.new`) is the one launcher purpose with no computer, and a model profile's tiers have none either, so their launcher can be a ~/.zshrc function or a wrapper script that only some computers have.
Health records can't catch that in time: the periodic checks are off by default, so the first sign used to be a failed start (`zsh:1: command not found: <launcher>`), and from then on a fixed task was refused there as unhealthy.
Every new Agent is now held to what its target computer can start before anything goes out (`models/launcher_fit.go`, `Component.FitLauncher`): `task_plan`'s card and its dispatch (`startTaskAgent`, on the computer a flexible task lands on), `agent_start`, the App's New Agent (`agents.start_params`) and a message resuming an Agent started outside Persona (`agents.resume_params`).

- **What the computer has**: `Component.MachineLaunchers` (its own list without the hidden ones, plus Persona-managed ones), the launchers `hub.json` names for it, plain `claude` and every managed launcher (both run anywhere). The same answer backs `Component.MainChatFit`, which keeps the main chat off a launcher that is gone.
- **An implicit default it lacks** (the caller named no launcher or tier; only the `agent.new` binding or a profile gave the launcher): the start gives way to the computer's highest-priority startable launcher (`agy` companion first, then Claude Code with plain `claude` first when present, then other non-Codex startable launchers, with Codex only as a last-resort fallback, or plain `claude` when none is listed).
  The default's model and effort are dropped (the new launcher runs its own default model; an effort the caller gave stays). An explicitly chosen model is preserved instead: the fallback starts that model rather than the replacement's default.
  The task's `why` says so in the user's language ("<launcher> isn't on <computer>, so this runs on claude with its default model"; with an explicit model, it says the chosen model is preserved), and the plan card names the launcher that will run: the plan is changed when the card is made, or, when the computer's list couldn't be read then, at dispatch (the card updates).
  `agent_start` puts the same line on its confirmation and in its answer (`Note: …`).
- **An explicit tier whose launcher the computer lacks** (#12032): a tier the caller named is a caller choice, the same as naming the launcher itself, so it is refused rather than swapped — no terminal or process starts, and the tier's model, effort, model fingerprint and speed are preserved on the card instead of being cleared. The same applies to a tier a start-defaults policy selected for that start. The refusal reuses `launcher_not_on_machine` and names the launchers the computer has: `task_plan` fails that task, `agent_start` starts nothing (before the user is asked to confirm), New Agent gets a 400, and a plan whose launcher disappears between the card and `session.start` fails that task at dispatch. When the tier's launcher *is* present, its full preset (launcher, model, effort, speed) reaches the start unchanged. A tier supplied alongside an explicitly named launcher keeps the old precedence: the named launcher wins and the tier contributes nothing.
- **A launcher the caller named** that the computer lacks: refused before any tab opens, naming the ones the computer has: `task_plan` fails that task, `agent_start` starts nothing (before the user is asked to confirm), New Agent gets a 400. A plan card moved to such a computer fails that task at dispatch the same way.
- **A list that can't be read** (computer offline, a 10-second timeout, an older node) counts as having the launcher, as `Component.MainChatFitState` always has: nothing is refused or swapped on a guess.
- **A computer whose start goes to Paseo** (#8140, `docs/integrations/paseo.md` "A launcher Paseo does not have"): Paseo runs only its own providers, so what the computer has is Paseo's list for that host (the node's `launchers.list {host}` answers `host_runtime`), without the managed launchers and plain `claude`, and the rule above changes for it: a launcher the caller named or a default gave that Paseo does not have runs on Paseo's provider of the same kind of agent (its built-in one of that kind first, else the first), the task's `why`, the card, `agent_start`'s confirmation and answer and New Agent's `launcher_note` saying so; the model goes with it only when that provider offers it. With none of that kind it is refused, naming Paseo's providers. What Paseo itself ran in place of what was asked (the session's answer's `instead`: a stand-in, its default model, a lower effort) is said the same way afterwards, and the start's health is recorded under the launcher that ran. Paseo's own refusal (`launcher_kind_missing`) is the request's: it does not count against the launcher.
- The swap comes before the fixed-policy health check, which then concerns the launcher that will actually run; a flexible task's move to another computer (above) is unchanged and the check runs where it lands.

## Automatic repair

- Only launchers covered by the periodic check are eligible for automatic repair. The latest failure must still be in effect. Other listed runtime launchers keep their records for inspection and can be checked with **Test again**.
- One repair round per computer at a time (several launchers on one computer usually share one cause: the gateway config is broken and every launcher returns 400); at most two repairs per round, then it is recorded as `blocked` and waits for a person.
  Blocked launchers are still retested at the normal interval and recover on their own when they pass.
- **Upgrade the CLI**: the node's `launchers.repair {name, action: "upgrade_cli"}` does only a fixed thing: for Claude launchers it runs `claude update` (login shell, 5-minute timeout);
  for anything else it answers "not supported". It does not accept arbitrary commands. Old nodes lack this method, which counts as "cannot upgrade".
- **Repair Agent**: when `agents.launcher_health.repair` in `manager.json` sets `skill`, it starts an Agent with a healthy launcher on `machine` (default: the computer the assistant runs on) in `cwd` (default home).
  The first message (`server/internal/prompts/agents/launcher_repair.md`) says which launchers on which computer are broken, the raw error and category, which skill to use for the repair, and to self-test with `claude -p` afterwards.
  It hangs off a **quiet to-do** (`Quiet`, no source chat): the hub sends no pushes for it, but it is visible on the Agents page and in to-dos. The link keeps the kind reported by the repair Agent's own start answer, or stays empty if the answer omits it. When it stops (neither working nor waiting for you) or after 45 minutes,
  the manager retests this round's launchers: pass means `ok`, fail means `blocked` (the reason includes the repair Agent's last message). Without `skill`, upgrading the CLI is the only repair; everything else goes straight to `blocked`.
  The skill name and the computer used for repair are configuration; the code names no specific tool or gateway.

The configuration, in the manager's `manager.json`:

```json
"agents": {
  "launcher_health": {
    "enabled": true,
    "interval_minutes": 30,
    "repair": { "skill": "<skill that repairs launchers>", "machine": "<machine id>", "cwd": "~", "launcher": "", "permission": "" }
  }
}
```

`enabled` missing or `false`: no periodic checks, no automatic repair (state can still be read; failed `agent_start` calls are still recorded, rechecked once, and routed around).
`permission` is the repair Agent's permission mode; missing means `bypassPermissions` (decided 2026-11-05: it has to run ssh to change config, and any other mode stops at an approval card waiting for a person);
set `default` if you want it to wait for your approval at every step. Member hubs in a mesh do not check (computers belong to the primary hub).

## API for the board

- `GET /api/v1/launchers/health?state=blocked&machine=`: all records (or filtered by state or computer), `{records: [{machine, launcher, state, kind, error, checked_at, source, fails, missing_fails?, repair?, blocked_reason?, resets_at?, limit_models?, limit_resets?}]}`.
- `POST /api/v1/launchers/health/check?machine=&launcher=`: check right now (without parameters, all online computers), returns this run's results. With no record in the answer for the launcher it asked about (the computer is offline, or no longer lists it), the web alert sheet reads `GET /api/v1/launchers/health` again, so it shows what the hub holds now.
- A state change broadcasts a `launcher_health` event (`{type, record}`, only to connected clients, not a push).
  The "decisions / blocked / progress" board reads `state=blocked` records, or subscribes to this event, to list what is blocked.

## In the App

Decided with the user (2026-11-11): the two model lists offer only what works now, so a launcher whose latest check failed is not listed at all (#4437). Earlier (#1643) the clients grayed out a `blocked` launcher with the reason and kept it selectable.
Decided with the owner (2026-11-24, #14535): New Agent still does not offer such a launcher, but no longer leaves it missing. It comes in the answer's `unavailable` (code `launcher_unhealthy`) with a reason in the request's language: the failure's class on that computer (key or sign-in rejected, gateway can't use the model, CLI too old, no answer, usage limit, no gateway account free, first-run setup, else failed its last check) and the record's line, clipped to one short line. The clients already draw `unavailable` after the launchers, grayed with its reason and How to fix (the provider's page, whose Test availability clears the record), and never pick it, so a person can tell a failing launcher from one the computer does not have. Assistant also lists failed compatible launchers as unavailable, with the known reset timestamp.

- **New Agent** (iOS / Mac / visionOS `LauncherPicker` in `NewChatView`, web `NewAgent.tsx`) and the main chat's launcher menu both read `GET /api/v1/machines/{mid}/launchers`, which now leaves out a launcher whose latest check failed on that computer
  (a `failing`, `repairing` or `blocked` record within 6 hours, a usage limit until its reset) — the same records that route starts elsewhere. `failing` and `repairing` used to be offered; they are hidden too now.
  For New Agent (`purpose` empty or `agent.new`) the launchers left out come back in `unavailable` with why (#14535, above), never in both lists; the presets that name them stay out.
  A launcher that was never checked stays: no result is not a failure, and the periodic checks are off unless the manager turns them on.
- It comes back with a passing check on that computer (a periodic round when those are on, or **Test availability**), or when the record stops counting: the failure is older than 6 hours, or a usage limit's reset has passed.
  A successful start does not clear these: `Component.RecordStartSuccess` only clears `not_in_terminal`.
- `not_in_terminal` is the one failure that stays listed (dimmed, with its line, and **Try Anyway** as before): its checks pass — the node's login shell runs the launcher — and only a real start in the terminal clears it, so hiding it would leave no way to make that start.
- The launcher the running configuration names with no pick (the `default` of the purpose the form follows) stays listed too, with its record: the next Start uses it whether or not it is offered, so the form must be able to say why it may fail — the clients mark the default row and show its line.
- A default a sign-in check found signed out (**Signed out** above) is the exception to the exception (#24277, decided
  with the owner 2026-12-06): nothing at the form fixes a sign-in, so it leaves `launchers` for `unavailable` like the
  others, and New Agent's `default` becomes the first usable launcher of the same kind of agent on that computer
  (`SignedInStandIn`, plain `claude` → a signed-in Claude Code wrapper). The person sees it in the form and can change it;
  a New Agent start that keeps the default runs it. So does any other start that names no launcher (a task, the
  assistant's `agent_start`); before #24433 the resolver already moved those to another channel of the same runtime
  without a word. Every such start now says it in its answer and the task's note ("claude isn't signed in on <computer>,
  so this runs on <launcher> …"). A start that names the signed-out launcher is refused with the alternatives
  (`channel_not_logged_in`). With nothing of its kind left the default stays and the start is refused.
- Because the list no longer carries the other failing entries, a client's gray-out with the reason, its **Try Anyway** and the help panel now appear for `not_in_terminal`, for that default, or with an older hub that still sends `health` on a blocked launcher (`LauncherBlockedHelp`, `NewAgent.tsx`). The list itself (iOS / Mac `AppModel.launchersForStart`, the web per dialog) is read fresh each time it opens, so a change behind any cache shows at once.
- The same route feeds **Run Agent here** and the web's hand-off of a to-do to a new agent, so they follow the same rule; the `not_in_terminal` exception is what keeps a launcher those paths must be able to start.
- A model configuration that names a hidden launcher is otherwise left alone: an explicit configuration is never silently changed.
- **Add Provider** in the help is offered only for a computer in the hub group the provider wizard saves to (the hub-level one); on another group's computer the words still say to add a provider there.
- The assistant's launcher menus (headless `claude -p` in the login shell) are unchanged: `not_in_terminal` does not apply there, and the main chat's readiness covers its model.
- A failed start whose session has `start_error_code` (#1642) shows the hub's whole sentence under "Didn't Start" in the chat (iOS `StartingNote`, web chat page) instead of clipping it after three lines; without a code it is shown as before.

## Capacity-aware notes

The health record is per machine; the account-pool gateways know a different, fleet-wide fact: how many subscription accounts of each upstream
provider are schedulable right now and when the nearest one recovers (`docs/server/usage-windows.md` "Account-pool gateways"). The manager derives a
read-only `proto.CapacitySnapshot` (`devices.CapacitySnapshot`, from the gateway inventory and the merged usage windows; no gateway or machine is
asked for it) and uses it only on the detour path (`Component.HealthDetour`, the chokepoint `agent_start` and task plans share):

- A provider whose accounts are all unavailable with **fresh** data is *saturated* (`ProviderCapacity.Saturated`); the detour line then adds
  "no schedulable `<provider>` account in the pool right now" and, when known, "the nearest one recovers …". Stale data or any schedulable account
  says nothing, and no pool configured means the original wording, unchanged.
- The launcher's provider is its health record's `agent`, falling back to a Persona-managed launcher's `agent`; an unknown provider gets no note.
- Capacity never reorders machines or blocks a start: one launcher maps to one provider, so every machine offering it sees the same
  provider-level capacity, and two different providers are not equivalent (an explicit model configuration is never silently changed,
  `docs/assistant/model-config.md`). Per-machine gateway attribution and the App/Lark entries are later work.
- **Choosing among a tier's candidates** (#14701) is where quota does reorder: only among the candidates the user listed on one Agent preset,
  in their order. The pace-based headroom there reads the merged usage accounts (`Devices.UsageAccounts`, the cache this snapshot uses) and
  maps a launcher to a provider the same way, or through its admission group's `quota_pool`; a candidate whose launcher this computer lacks or
  whose health check failed is passed over before any score (`docs/assistant/model-profiles.md` "Choosing a candidate"). A continuation keeps
  its previous candidate while it is healthy; three failed starts in a row on it re-pick (`docs/assistant/model-profiles.md` "Continuations keep the candidate").

## Execution-agent admission gate

Every execution-Agent start goes through manager placement (#13355). Task plans and `agent_start` enforce admission.
Other starts, including dispatch, successors, repair, reviewers, New Agent and resumes, report the applicable lines and
bind to the requested computer. They take no admission claim. Assistant conversations use `assistant.send`.

Available memory (total minus used), load1 and core count come from the retained node sample. The concurrency line
counts working sessions in the latest fleet snapshot on every platform, including a snapshot with zero working sessions.
Only when the manager has no session snapshot does the node's optional `claude_procs` reading stand in.
In-flight claims count toward concurrency. Defaults in `assistant.admission` are 4 GiB free on macOS (`darwin`) when
no explicit memory floor is configured (#22207), 2.5 GiB free on a non-macOS hub computer, 2 GiB free on other
non-macOS computers, 20 working sessions, load1 at most four times the core count on non-macOS computers, and unlimited
running Agents per direction (`direction_cap: 0`). Explicit global, hub, or per-machine `min_memory_bytes` overrides
continue to apply on every OS. On macOS, `vm.loadavg` frequently spikes from background efficiency-core queues,
indexing, and sleep/wake bursts while CPU capacity and memory are healthy, so macOS skips the hard 1-minute load
refusal and uses load per core only as a low-priority tie-breaker during automatic selection. A direction override takes
precedence over a project override. A retained computer with missing or stale metrics
(older than 30 seconds), unknown cores or ambiguous memory fails admission on every OS. Missing optional load or process readings
skip their respective lines. A computer outside the resource layer skips machine checks.

The swap line (#16757, #18742) refuses a computer whose swap reaches `max_swap_percent` (80 by default, settable for
every computer and in `machines.<id>`; a value outside 0–100 keeps the default) while less than a quarter of its memory
is available. Past physical memory a computer falls off a cliff rather than slowing down evenly: each new Agent's
builds swap, and load1 only crosses its line long after. The memory condition keeps a computer whose swap holds stale
pages but whose memory is free admitting, which is common on long-running Linux machines. On fixed-swap platforms
(Linux, Windows), `max_swap_percent` compares `swap_used` against `swap_total`. On macOS (`darwin`), `sysctl vm.swapusage`
reports dynamically sized 1 GiB swapfiles whose `total` tracks `used` closely (so `used / total` routinely exceeds 80%
under normal pressure and can even rise when swap is freed); there, `max_swap_percent` scales a reference swap budget of
40% of physical memory (32% of physical memory at the default 80%, e.g. 5.1 GiB on a 16 GiB Mac or 11.5 GiB on a 36 GiB
Mac), keeping the check monotonic in `swap_used` and responsive to global and per-machine overrides. A sample with no
swap (none configured, or not readable) or a swap reading out of range skips the line; it never refuses. On non-macOS
computers the load multiplier stays four by default (memory is the swap line's job, and a load line scaled by memory
size would hold back CPU-light Agents on a small computer that has room); a non-macOS computer that needs a tighter
load line sets `machines.<id>.load_per_core`. macOS skips the hard 1-minute load refusal (#22207). A configured swap
ceiling at or below the pressure-factor start of 50% is honored literally: the factor stays 1 below the ceiling and
drops to 0 at or above it instead of being rewritten to the 80% default.

The health line (#20496) refuses a computer whose latest sample carries a machine problem that would make every start
fail there ([machines.md](machines.md) "Health problems"): the user's processes or the node's open files at their limit,
or a full disk holding Persona's data or the home directory. The reason names the numbers ("The computer's processes are
at their limit (2666 of 2666)"). Warnings, a full temporary disk, a full disk holding only another Agent's directory, a
kind this manager does not know and an older node's sample (no problems) never refuse; the node itself still checks the
start's own directory and refuses `session.start` with `machine_unhealthy`. The line has no setting: switching the gate
off removes it with the others.

The free-disk line is optional: `min_free_disk_bytes`, for every computer and in `machines.<id>`, with no default (unset or `0` disables the check globally, and `0` in `machines.<id>` opts that computer out of a global line; negative values are rejected, and time windows still require positive values). The
health line above only acts when a disk is all but full (512 MiB), which is too late for work that writes tens of
gigabytes. With a positive effective line, a computer is refused while any writable disk in its latest sample (`disks`: the ones
holding Persona's data, the latest starts' directories, the home and temporary directories and Linux's root) has less
free space than the line; the reason names the disk with the least ("Only 12.0 GiB free on the disk at /data, below its
limit of 50.0 GiB"). If the line is enabled and the sample carries no valid writable disk entry in `disks` (without falling back to `disk_used`/`disk_total`), the computer is also refused fail-closed ("No valid writable disk reading was reported; at least 50.0 GiB free is required."). It is a resource refusal like memory, swap and load: a flexible task moves to another computer, a
pinned one waits in the queue and is retried. It is the measured free space, not a reservation, so starts in flight do
not lower it. Without the line (or on a computer explicitly opted out with `0`), nothing changes, and read-only disks are never listed.

Dedicated-machine capability isolation is also optional (`machines.<id>.dedicated_capabilities`, empty by default; up to 16 trimmed, lowercased, deduplicated tags of at most 64 characters each, rejecting blank entries). A computer with non-empty `dedicated_capabilities` is skipped by automatic placement (including hub fallback), external scheduler assignments (`force_machine` does not bypass this kernel hard constraint), admission reroutes and fixed-refusal recommendations, health detours (including `agent_start`), machine/dispatch recommendations, and channel auto-selection unless the task requests at least one matching capability (case-insensitive intersection unlock) or explicitly targets that computer (directly via `machine` or by listing it in `placement_constraints.candidate_machines`). When no eligible computer remains, tasks stay queued with localized per-computer reasons. Shared computers with empty `dedicated_capabilities` keep their existing behavior.

Automatic placement ranking also accounts for reported free disk headroom alongside available memory and active
workload (deprioritizing computers with tight or low free disk space behind healthy-disk hosts and breaking memory ties
by free disk space before load per core), degrading safely when a node does not report disk metrics. Read-only machine
resource views (`GET /api/v1/assistant/machine-resources` and `machines_list`) expose an additive `recommendations`
array ordered from most recommended eligible computer to least recommended followed by ineligible computers, with
structured headroom metrics, localized summaries, and exclusion reasons. Automatic fallback placements record concrete
headroom-based selection reasons and structured headroom fields.

### Dynamic slots, spill and repository paths

`dynamic_slots` is `off`, `shadow` (the default when omitted) or `on`. The slot estimate combines available memory,
CPU load and cores, free disk, the workload's light/standard/heavy budget, recent-start reservations and swap pressure.
`shadow` only computes and exposes the estimate; it does not refuse a start or change recommendation order, and an
unset `max_claude_procs` keeps the legacy fixed process cap. `on` enforces the slot line and treats an unset process cap
as automatic, while an explicitly configured cap remains a hard line. Machine placement recommendations expose the
resolved estimate as `free_slots` in `headroom`; the legacy ratio used by other placement previews is not published as
`free_slots`. Dispatch capacity can use the same fleet headroom while dynamic slots are on.

`spill` is `off` (the default) or `on_refusal`; `proactive` is reserved and rejected. Spill has no effect unless
`dynamic_slots` is `on`. On refusal, the existing immediate alternative-placement path may move only work that is
otherwise allowed to move: explicit `flexible` tasks and non-local tasks whose stored `machine_policy` is omitted.
Explicit `fixed`, local-bound, Space, prepared and other pinned work never spills. On the spill-only path, a task that
named a dedicated source computer is not moved to an ordinary computer; ordinary explicit-flexible rerouting keeps its
existing rules. Dedicated target isolation, Hub exclusion, OS/capability, launcher, runtime-pool and directory checks still run.

The persistence detail matters for older plans: plans saved before the omitted-policy distinction was introduced have
`machine_policy: "fixed"` and therefore stay on their named machine under `on_refusal`. New non-local plans may store
the field omitted; those plans are still treated as fixed for quota refusal, launcher health and placement health, but
are eligible for refusal spill. Editing a plan's target or choosing explicit `fixed` pins it. This asymmetry is
deliberately conservative: enabling spill does not move historical default tasks.

`repo_paths` maps a normalized repository remote to each computer's checkout path:

```json
{"repo_paths": {"github.com/example/app": {"box": "/srv/repos/app", "laptop": "/Users/me/src/app"}}}
```

Each path must be absolute (POSIX, Windows drive or UNC) and must not contain a `..` segment; `~` is not expanded.
Common HTTPS, SSH and host/path remote spellings normalize to the same key. Matching accepts an exact normalized key,
or lets a key that includes a host match a path-only remote; a short `owner/repo` key never matches a host-qualified
remote, preventing the same path on another host from being selected. The Hub does not resolve symlinks itself: the
target node resolves the path and the existing directory probe verifies it before selection or start. When the source
workspace's Git remote is readable and a mapping exists, that path is tried before ordinary home re-homing for movable work.

### Optional external memory signals

The external signal paths belong to the **node**, not the Hub. A working computer reads its own files during the
regular 10-second resource sample and sends a small summary in `MetricSample.external`; the Hub consumes the already
retained in-memory sample and never opens those paths. Older nodes omit the field and keep the existing fail-open
behavior. No path, host name or producer is built into the server.

On each node, `PERSONA_EXTERNAL_SIGNAL_CONFIG` names a trusted local JSON file (version 1). Inject it through the
node service environment, for example a systemd drop-in (`Environment=`) or launchd `EnvironmentVariables`; it is read when a sample is
collected, so path changes do not require a node restart:

```json
{"version": 1,
 "heavy_jobs_path": "/run/persona/heavy-jobs.json",
 "heavy_jobs_ramp_seconds": 90,
 "host_memory_path": "/run/persona/host-memory.json"}
```

The Hub-side `external_signals` map is keyed by computer id and carries the enable switch, freshness limits and the
host freeze threshold:

```json
{"external_signals": {"machine-id": {
  "enabled": true,
  "heavy_jobs_max_age_seconds": 180,
  "host_memory_min_available_bytes": 3221225472,
  "host_memory_max_age_seconds": 30
}}}
```

A heavy-jobs document has a sample timestamp and a `jobs` array:

```json
{"sample_unix": 1766078400, "jobs": [
  {"id": "external-build-1", "state": "running", "started_unix": 1766078370,
   "peak_bytes": 8589934592, "realized_memory_bytes": 2147483648, "ramp_seconds": 90}
]}
```

`peak_bytes` (or `peak_memory_bytes` / `expected_peak_bytes`) is the expected peak. When a current/realized value is
present (`realized_bytes`, `realized_memory_bytes`, `current_memory_bytes` or `used_memory_bytes`), the un-realized
remainder `peak - realized` is reserved, capped by the same time-based ramp remainder so a static `realized_bytes: 0`
cannot double-count memory already visible to the OS for the whole freshness window. Without a realized value, the
reservation starts at the full peak at `started_unix` (or `started_at`, RFC3339) and decays linearly to zero over
`ramp_seconds`; the job is ignored after that window because the ordinary resource sample should already include it. A per-job `ramp_seconds` overrides the node default. Repeated
job ids are counted once. Only empty, `starting`, `admitted`, `active` and `running` states count; `done: true` and
every unknown/terminal state are ignored. A start more than 60 seconds in the future (for example a millisecond
timestamp in a seconds field) invalidates that job's reservation rather than pinning the full peak; smaller clock
skew is clamped to age zero.

The host-memory document carries `available_bytes` (or `available_memory_bytes` / `mem_available_bytes`) and the same
sample timestamp fields. The Hub freezes new starts when a fresh node summary is strictly below
`host_memory_min_available_bytes`, until a later sample recovers; this applies regardless of `dynamic_slots` mode.
Equality passes and a zero threshold disables the freeze. Sample time comes from `sample_unix`, `timestamp_unix`,
`updated_unix`, `sample_at`, `updated_at`, `timestamp`, or the file's modification time when none is present.

Signal and node-config documents are capped at 1 MiB; signal files must be regular files and node-config paths must be
absolute without `..`. Zero durations select 180 seconds for Hub heavy freshness, 90 seconds for the node ramp and 30
seconds for Hub host freshness; configured ages may be up to 24 hours. Missing, unreadable, malformed, oversized or
future-dated documents produce no node summary. At the Hub, stale summaries add no heavy reservation and never freeze
admission. The admission decision resolves one external reading per fresh metric sample and reuses it for the hard
memory and dynamic-slot lines; no file I/O or signal parsing happens under the admission lock.

### Time windows (#26889)

Off by default. `windows` on the setting (every computer) or in `machines.<id>` (one computer) adds local-time
overrides: each window names `start` and `end` in 24-hour `HH:MM` (a start after the end wraps over midnight),
optional `days` (ISO 1 Monday through 7 Sunday; empty is every day; a wrapping window belongs to the day it starts
on), an optional IANA `timezone`, and any of the same five lines (`min_memory_bytes`, `max_claude_procs`,
`load_per_core`, `max_swap_percent`, `min_free_disk_bytes`). A line the active window does not name keeps its static
value. Each line resolves in this order: the computer's active window, its static line, the global active window, the
global static line (the hub lines on the hub computer), then the OS default. The zone resolves from the window's own,
the computer's configured `timezone`, the zone the node reported (`system.timezone`), the setting's `timezone`, the
assistant's configured zone, then UTC.

A window is a floor for its hours, not a switch. Daytime windows tighten the lines so interactive work stays
responsive; a night window relaxes them while still naming a non-zero floor, so an unattended computer cannot be
driven past its capacity. A line a window leaves nil inherits the static floor in the order above, and an explicit
zero or negative line is refused: no window can turn a protection off. For example, a laptop that should stay
responsive at the desk but still do useful work overnight:

```json
{"min_memory_bytes": 8589934592, "max_claude_procs": 4,
 "machines": {"laptop": {"windows": [
   {"name": "workday", "start": "09:00", "end": "18:00", "days": [1, 2, 3, 4, 5],
    "min_memory_bytes": 12884901888, "max_claude_procs": 2},
   {"name": "night", "start": "18:00", "end": "09:00",
    "min_memory_bytes": 4294967296, "max_claude_procs": 6}
 ]}}}
```

The workday keeps 12 GiB free and at most 2 working Agents; the night keeps 4 GiB free and at most 6, a lower floor
than the day but never no line at all. Load, swap and free disk keep their static lines in both windows because
neither names them.

Validation rejects a malformed time, a start equal to its end, a day outside 1-7, an unknown zone, a non-positive
line (swap outside `(0, 100]`), more than 16 windows at one level, duplicate names and windows that overlap at one
level; adjacent windows are fine. Evaluation is the same everywhere the gate runs - a new start, candidate ranking,
the admission queue's read-only re-check and the autopull headroom check - so when a window relaxes across a boundary
a queued task starts on the next sweep without waiting for its ordinary retry. Without windows behavior is unchanged,
and an older node that reports no zone is covered by the fallback chain.

`GET /api/v1/assistant/admission` reads the setting with its `revision`, the built-in defaults and each computer's
effective lines, active window and zone source; `PUT /api/v1/assistant/admission` replaces it with an
`expected_revision` (409 when stale), validates exactly as the approval card does, refreshes the cache and wakes
queued starts. Neither route carries an extension scope, and the write requires full credentials: the core owns the
schema, evaluation and the API, and a Settings UI only consumes it ([protocol.md](../protocol/protocol.md)).

`persona_settings` changes `assistant.admission` behind an approval card. The card lists each line that changes, one per
row, with the old value and the new one in words: what the number bounds, on which computer, direction, project or
launcher group, and memory in binary units. A value the setting does not carry is shown as the line it falls back to,
marked as the default, the line for every computer or the hub computer's line (`ChangeCard`,
`server/internal/assistant/admissionline/card.go`). A project the setting does not name shows the cap for every direction;
a direction does too unless the setting carries project caps, where its fallback depends on the task and the row says
it has no line of its own. Lines are compared by their stored value, so two memory sizes that round to the same text
both appear with their byte counts, also when one side is the line the value falls back to, and two launcher lists
that read the same appear as stored, quoted, white space included. Names are
written on one line, so a line break inside one cannot start a row. The list is not clipped, and rows are in a fixed
order because the card is built again when it is answered and must match what was shown. The stored JSON stays under
the card's Details, as its Original.

A refused `machine_policy=fixed` task stays on its computer and gets the reason plus the best reachable alternative
with healthy resource readings. A task with a pinned checkout or prepared workspace also stays on its computer.
For portable `flexible` tasks, admission tries the ranked alternatives that meet the task's placement constraints,
have a usable launcher, and can host its workspace. It reserves a slot on the alternative before moving the task.
The check and reservation share one critical section (`claimIfAllowed`), so concurrent starts cannot take the same
last slot. The task holds its claim until its Agent links to the to-do or the start fails. An `agent_start` call holds
its claim across its start attempt. Moving computers does not free a direction or launcher group slot.
If the search runs out of alternatives and a blocked computer satisfies the workspace, launcher and admission checks,
placement rechecks the highest-ranked such computer and returns its active scheduler block as HTTP 422 with one audit entry.
An explicitly justified force can override the block and is audited on the selected computer.

The manager keeps each decision in `agent_placements`, including the requested machine, attempted `target`, candidates,
filter keys and readings, scores used to pick an alternative, lifecycle `status` (`pending`, `chosen`, or `failed`),
confirmed `choice`, failure `error`, and built-in policy version. `choice` and `agent_placements.machine` are only set
once a session starts with a non-empty `session_id`; queued, previewed, assigned, or in-flight attempts stay `pending`,
and refused or errored starts are recorded as `failed` (scheduler verdict audit entries still keep their evaluated
machine). Task and session IDs link the decision to the work, including starts with no plan. The plan also carries its
current decision for the card and receipt.

A refused plan task waits in the admission queue (`server/internal/assistant/task_queue.go`). Its card shows the
reason, and the hub retries after 90 seconds on the next sweep. The stored queue survives a hub restart. Each retry
rechecks flexible alternatives through ordinary placement. After two consecutive memory, swap or load refusals for
a pinned task with a healthy recommended computer, the task's supervisor receives one notice for that wait with the
reason and recommendation. The queue keeps retrying. After 10 refusals or 30 minutes the start fails with the last
reason. A refused `agent_start` tool call is answered immediately.

A start that a runtime refuses because it has no room right now waits in the same queue (#23413,
`server/internal/assistant/runtime_busy_queue.go`). These are the Antigravity companion's `agy_pool_full` (its shared
worker pool is at `PERSONA_AGY_SHARED_MAX`), `agy_upgrading` and `agy_cold_start_timeout`, and any other coded
`session.start` refusal whose data says both `"delivered": "none"` and `"retryable": true` (a cancelled start is not
one). Nothing ran on the computer, so a later start cannot open a second Agent. The task stays open, its card reads
as waiting with the reason, its supervisor is not woken and the stuck watch treats it as starting. The queue loop starts
it again on the next minute sweep until it starts. The admission queue's 10 attempts and 30 minutes do not apply: the
wait is bounded by `runtime_busy_max_wait_minutes` in `assistant.admission` (one hour by default, a positive number of
minutes, changed through the same approval card), counted from the first busy refusal. Only past that bound does the
start fail, with the ordinary receipt, supervisor signal and escalation. A non-retryable refusal such as
`agy_incompatible` still fails at once.

The gate also reads the runtimes' worker pools before it dispatches (#23413). A runtime that runs sessions in a
bounded pool (the Antigravity companion's shared pool) reports its limit, busy and waiting counts to the node
(`runtime.pools`, [protocol.md](../protocol/protocol.md) "Runtime ↔ node"), which sends them in its metrics sample
(`runtime_pools`). A start whose launcher belongs to a pool with `busy + waiting >= limit` is refused at the gate with
"The Agent runtime for launcher … is already running as many tasks as it can": a flexible task may move to another
computer, otherwise it waits in the admission queue and starts on the first sweep after the pool reports a free slot.
That wait shares the busy-runtime budget above (`runtime_busy_max_wait_minutes`, one stretch whether the gate or the
runtime held the task back), not the 10 attempts and 30 minutes. The reading is at most one metrics sample old (10
seconds), so a start can still race the last slot; the runtime's own `agy_pool_full` then queues it as above. An older
node or runtime reports no pools and the line is skipped.

**Launcher groups** (#9674) cap tasks across launchers that draw on one shared resource, such as one subscription account pool behind several
Claude Code compatible launchers, while other launchers stay free. Off by default: without `launcher_groups` no launcher line applies. Each
group names its launchers exactly (an agent kind cannot tell a pooled launcher from a compatible one that is not) and one cap; a launcher
belongs to at most one group:

```json
{"launcher_groups": [{"name": "shared-pool", "launchers": ["launcher-a", "launcher-b"], "cap": 4}]}
```

- **What counts**: open tasks of any direction, on every computer, whose linked execution Agent is working a turn on one of the group's
  launchers (the session's launcher in the fleet's latest snapshot), plus starts admitted and not linked yet. A task counts once however many
  agents it links, and a parked task, one waiting for the owner or one held short of live is left out, as for the direction cap. Tasks on
  other launchers, the assistant's own conversations and Agents started directly with `agent_start` are not counted.
- **When full**: a plan task on a group launcher waits in the admission queue with "Launcher group … already has N tasks running, at its limit
  of M", with no attempt or time limit, and starts on a later retry once a task of the group stops working. The group is checked before the
  machine lines, so a flexible task is not moved and no other computer is recommended. If another line refuses it later, that line's 10
  attempts and 30 minutes count from then. `agent_start` on a group launcher is refused at once with the same reason.
- **Change it** like the other lines: `persona_settings` reads and sets `assistant.admission` with the phone approval card; the next start
  uses the new groups.
- **Usage in scheduled rounds**: when the orchestration policy is `autonomous`, the `<persona-work-queue>` block of a
  scheduled round (`docs/assistant/todos.md`) carries, ahead of its queue lines, the tokens used in the past hour: one line for each of the three groups that used
  the most, then one for the usage outside every group (a launcher no group names, or a session Persona did not start), each with the three
  model names that used the most, then how many groups are not shown. A hidden review's usage counts under its launcher like any other. It
  is one read of the usage table with a two-second limit, and when the read fails the block goes without these lines. It is a patrol
  reading, not a bill: nodes report usage with a delay, so the last minutes may be missing.

### Wait for a gateway's quota recovery

A launcher group can also opt in to a bounded wait before the first background launch of a plan task (#2409).
Set `quota_pool` on that group through the existing `assistant.admission` setting and its approval card.

```json
{
  "launcher_groups": [
    {
      "name": "shared-pool",
      "launchers": ["launcher-a", "launcher-b"],
      "cap": 4,
      "quota_pool": {"source": "gateway-source-id", "provider": "claude"}
    }
  ]
}
```

Use the ID of the configured relay usage source and its provider, `claude` or `codex`. Use this binding only when the
listed launchers use the same account pool that the usage source can observe across every computer where they run. Persona confirms the selected launcher and
provider on the computer before queueing. Removing the binding or switching off admission removes the reason to wait.
A group with no binding only enforces its existing concurrency cap.

The gate uses the latest cached account inventory for that source and provider. It needs a complete read, source and
enabled account observations no more than ten minutes old, and a known future recovery for every account that can
take work. It ignores disabled accounts and model-only windows. When an account has several active quota restrictions,
its latest recovery controls. The pool's estimate is the first account's recovery. Incomplete or stale evidence,
a working account, and a recovery beyond the wait budget leave the start to ordinary admission.

The task card shows the expected recovery while it waits without occupying an admission slot. The manager checks
again after at most 90 seconds or at the estimated recovery, whichever is sooner, on its existing minute sweep.
The 30-minute budget is recorded with the task plan and survives a restart. At the deadline, or sooner if the
evidence no longer warrants waiting, the manager releases the task to its ordinary start gate. A resource or
concurrency refusal can still queue it there. It retains the launch claim rules for later retries. Direct Agent starts, explicit task retries and tasks reusing an existing to-do use their ordinary start paths.

When the manager releases a task, it checks the saved to-do while committing a launch claim and again just before sending the start to the computer. A completed,
cancelled, or already linked task leaves the queue. If a restart or disconnect leaves the launch outcome unknown, the card asks the
owner to check the computer and Persona does not replay the launch automatically.

## Not done

- An Agent that starts but fails on its first turn (the gateway rejecting the model name; `session.start` succeeded) is not recorded from the session; periodic checks find it. Only a usage limit with a known reset is recorded from the session.
- Android does not read `health` yet.
- **New Agent** in the App (`agents.start_params`, on a computer the user picked) does not switch computers; Agents started by the Lark bot are not wired in yet.

Assistant model selection keeps subscription-exhausted launchers visible but unselectable. The unavailable entry carries an optional `resets_at` (RFC3339), formatted in the client's local time; older clients and hubs may omit or ignore it. Health checks and start admission retain their existing rules.

### Model-specific Antigravity quotas

An Antigravity quota failure is evidence about the answering model, not every model on that launcher. Health keeps exact model IDs as `model:<id>` limit keys, preserves each known reset, and never guesses shared tier membership. An older error without a model does not disable the entire Antigravity launcher. Estimated reset timestamps are display metadata only; neither passing that time nor a future estimate determines availability. Authentication and other launcher failures retain their existing behavior.

The model-list response optionally supplies `unavailable_models` (model ID to reset timestamp, or null if unknown). Only those rows are disabled; the launcher and other models remain selectable, and dispatch health folding (`ExecDecl.foldDispatchHealth`) leaves the launcher usable for unaffected models. The same evidence guards model admission. A successful probe or settled idle reply corrects its answering model (and any cached catalog alias of the same model row); it does not erase another model's known quota. Periodic recovery probes request the failed model explicitly. Explicit task starts and main-chat sends that hit an active Antigravity per-model limit run one single-flight, model-targeted on-demand probe (`Component.ModelQuotaUnavailableNow`, #38518) once that model's evidence is at least 30 seconds (`HealthRecheckThrottle`) old, sharing the same 30-second throttle per `(machine, launcher, model)` so concurrent starts coalesce into one probe; a passing probe clears the model and admits the start, a renewed quota failure keeps the block and advances that model's cooldown, and a transient non-quota error keeps the cached block. Sidebar quota defaults and collection are unchanged.

### Antigravity quota cooldown

Each failed model has a persisted cooldown: 5 minutes after its first quota failure, then 10, 20 and at most 30 minutes after subsequent failed probes. General health rounds skip it during cooldown and probe the earliest due model after expiry, even when general scans are disabled. The loop wakes at an earlier model cooldown boundary instead of adding another general five-minute tick. Actual completion still requires the computer to be online and the probe to finish. A successful probe or actual settled reply immediately clears that model's failure and backoff, including before an estimated reset or during cooldown. Other models' successes do not postpone it. Explicit user-requested tests remain available during cooldown.

`resets_at` and per-model reset hints are estimates only: they neither hold a model until that date nor restore it at that date. Even a failure with an already-passed estimate remains evidence until a real success corrects it. Older records without cooldown metadata begin from their recorded check time; reading an old failed session does not restart its cooldown.

A quota belongs to the account that used it up (#36260). The node folds the signed-in account into the native `agy` launcher's `quota_scope` (`server/internal/node/quota_scope.go`), so another OAuth account, or a switch between OAuth and a Gemini API key, changes the scope `launchers.list` reports. Each native Antigravity record remembers three things about the account:

- `account_scope`: the account it last knew. This is the listed scope or, before any listing, the scope of the record's first evidence. A record stored before this field existed takes the native `quota_scope` it already carried. Evidence never moves it, because the node labels a republished old turn with the scope in force when it publishes it.
- `account_seen_at`: the latest moment the hub knows that account was signed in. This is when the hub asked for a listing that named it, or the time of a usage-limit turn the hub read under that label.
- `account_since`: the same moment for the account before. A turn no newer than it belongs to an earlier account, whatever scope it carries now.

When the hub reads a list whose native scope differs from that account (`forgetPreviousAgyAccountQuota`), the switch happened after the previous account's `account_seen_at` and no later than this listing. The record takes the new account and scope, the old `account_seen_at` becomes `account_since`, and the record's revision advances, healthy or not, so a check that began before the switch cannot bring the previous account's answer in. A quota failure's model limits, resets and cooldowns are dropped, unless the new account met the limit itself: its evidence already carries the listed scope and is newer than `account_since`. Each model's success time is kept.

A turn is an earlier account's (`earlierAgyAccountTurn`) when it is no newer than `account_since`, or when it carries another account's label and is no newer than `account_seen_at`. Such a turn neither restores a block nor counts as a live limit for automatic pulls (`QuotaRecoveredForSession`). A newer turn under the new label is the new account's own, even when the hub read it before the listing that showed the switch. A record whose account is unknown only learns the listed one, an unchanged account keeps its failures, and switching back does not bring an earlier account's failures back. Managed `agy@<id>` profiles already have a scope of their own.

Two limits remain, because the node does not say which account ran a turn. When nothing dates the previous account (a record stored before `account_seen_at`, or one a check created since the last listing), `account_since` is the listing that showed the switch, and a limit the new account met before that listing is recorded only when it fails again. A turn of the previous account that the hub first reads after the switch, already relabelled and newer than `account_seen_at`, counts as the new account's.


### Manual quota query and recheck

`POST /api/v1/launchers/health/quota/check` is the explicit user action in the model selector and Settings subscription panel. Optional `machine` and `launcher` query parameters limit its target. It checks every known failed Antigravity model, or the default if none is known. Only reachable, in-scope Antigravity launchers are queried. The separate route safely returns 404 on an older hub instead of accidentally triggering the legacy whole-fleet health check.

Manual actions bypass the automatic cooldown and share one in-flight operation plus a 30-second debounce after completion across clients and surfaces. Their node request sets `refresh_quota`; ordinary health checks do not. Antigravity explicitly reads its native quota summary before the minimal availability probe, publishes the sample and acknowledges `quota_refreshed`. Older nodes/runtimes that cannot acknowledge a quota read are reported as incomplete, while actual successful health evidence is still kept.

If still exhausted, the latest check may replace an older reset estimate with an earlier or unknown one and restarts the initial five-minute cooldown for that model. Other models are unaffected. Both surfaces immediately reload readings and availability. A quota query is not a user Agent task.
