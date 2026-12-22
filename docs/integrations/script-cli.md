# Script commands: `personad ask` / `personad notify` / `personad decision` and direction writes

Let scripts, CI, long-running jobs, and programs that don't run in herdr reach the phone directly, or write a direction from outside an Agent session:

- `personad ask "question"`: blocks until someone answers on the phone; the answer becomes the exit code and stdout.
- `personad notify "title" [body]`: sends a notification, best effort by default.
- `personad create-direction <name> --project <slug>`: creates a direction and prints its leader as JSON.
- `personad write-progress <direction-id>`: replaces a direction's progress and prints its leader as JSON.
- `personad file-session [--machine <machine-id>] --session <session-id> (--direction <direction-id> | --own | --remove | --get)`: silently files, moves, marks on its own, or unfiles a session under a direction without waking any conversation and prints the filing JSON; `--get` only reads the filing (#33333).
- `personad quiet-send <conversation-id> --text <msg|->`: leaves a quiet bookkeeping note in a managed assistant conversation without waking the model and prints the receipt as JSON.
- `personad daemon-alert <conversation-id> --key <key> --title <title> [--severity warning|critical] [--source <label>] [--body <text|->] [--state <state>]`: asks an allowlisted active direction supervisor to look at a local observation without adding a report-turn phone push.
- `personad decision raise --file decision.json`: raises a rich Needs-you decision and returns its durable id immediately; `get` polls the answer and `withdraw` cancels it.

Inspired by the commands of the same name in moshi-hook. Like `personad hook`, all eight commands only talk to the local node (`~/.persona/node.sock`, 0600, same system user).
They never touch the hub token and need no network configuration: if node is connected to the hub they work; if not, they follow the exit codes below.

A resident node (Persona Link, the Mac's launchd node, a service node) still answers while its manager is away, in standby:
`notify` is kept in `~/.persona/node-spool.jsonl` and sent when the manager is back (the command exits 0 at once; see `--strict` below).
`ask` is told to retry during the hold (10 minutes after the manager was last connected) and gets its card if the manager is back within `nodeclient.ResumeWait` (2 minutes);
past either, the phone counts as unreachable (exit code 4). Details: `../protocol/protocol.md` ("When the manager is away (resident nodes)").

### Deployment failure wake

Audience: deployment operators and task Agents. A deployment script can attach a structured failure to its existing
notification, using the node socket without a hub/device token:

```sh
personad notify 'Deployment failed' 'Verification exited 1' --error --strict \
  --deployment-failure '{"todo_id":"todo_deployment","batch":"batch-1","stage":"verify","log":"/tmp/deployment.log","prs":["https://github.com/example/app/pull/42"],"fingerprint":"verify-exit-1","summary":"Verification exited 1"}'
```

The batch runner must obtain `todo_id` from optional local configuration, never a task literal in its script.
For example, read `PERSONA_DEPLOY_FAILURE_WAKE_TODO_ID` from the runner's configured environment, trim it, and skip
failure reporting when unset or empty. That default retains phone-only notifications. An operator can pass the
variable for one validation invocation without changing the service timer. Keep actual local task IDs out of the
repository. A closed task returns `unowned`; continuous deployment supervision therefore needs an open deployment
task with an active Agent binding, rather than reusing a completed task.

`todo_id` is the registered deployment task, not a PR author's task or an arbitrary recipient. The manager requires an
active Agent binding on the authenticated reporting node's machine. A missing, closed, released or cross-machine task
keeps the device notification and does not wake anyone. A matched task wakes its recorded supervisor (the main
conversation for tasks without an explicit supervisor), through the existing persistent conversation relay. The
supervisor arranges investigation by the responsible Agent under the existing deployment permissions. Busy or offline
supervisors retain the message in that relay rather than interrupting their current turn.

The report requires nonempty batch, stage, log, fingerprint and summary. The log is a path for investigation, never
read or uploaded by this command. Keep summaries bounded and free of secrets. `prs` lists affected PR references.
Use a stable failure fingerprint across retries; do not include batch timestamps or changing log paths. Fingerprints
are scoped to reporting machine and task and deduplicated for 24 hours. A different fingerprint can wake immediately.
The fingerprint receipt and relay are committed together, so failed storage does not suppress a retry. Device push
behavior and any script-side notification cooldown are unchanged.

With this option stdout contains the node receipt, including `deployment_wake`: `queued`, `duplicate`, or `unowned`.
`queued` proves durable relay admission, not that the supervisor has already run. Confirm the supervisor's injected
message and subsequent turn separately. `--strict` fails when either failure reporting errors or the device notice is
not sent. A device notification is still attempted after failure reporting errors. Older managers cannot accept the
new report; deploy the manager and node support before opting the script in. An older node ignores unknown optional
fields, so a missing `deployment_wake` receipt is not evidence of a wake.

When integrating a batch runner, emit the structured report before its existing phone-only cooldown returns, or use
`--deployment-only` with the same report for suppressed phone notices. This flag requires `--deployment-failure`,
reports through the same node/manager path, and sends no device notification (`sent` remains false). `--strict`
then confirms report admission rather than device delivery. Otherwise a phone cooldown recorded before upgrading can
hide the first wake. Do not change the service timer, pause state or deployment policy to test notification delivery.
A safe verification failure is a deliberately failing check in a temporary candidate workspace before activation;
run it through the runner's normal failure handler. Repeat the same fingerprint and then an unowned task to verify
one wake, deduplication and the device-only fallback. Never fail a serving health check to test this feature.

### Record a skipped deployment source in the Inbox

A local deployment script can use the same node connection for a source that
was skipped:

```sh
personad notify "Deployment skipped" --strict --deployment-only --deployment-failure \
  '{"batch":"candidate-1","log":"/tmp/deploy.log","skip":{"canonical_url":"https://github.com/example/app/pull/42","head":"1111111111111111111111111111111111111111","reason":"batch_conflict","files":["main.go"],"blockers":["#41"],"observed_at":"2026-12-01T10:00:00Z"}}'
```

Reasons are `main_conflict`, `batch_conflict`, `combined_build` and
`stack_dependency` for a skipped prerequisite. The sender
sets the observation time when it checked the source and only retries while
that head is still skipped. An `inbox_recorded` or `inbox_duplicate` receipt
confirms admission, with one item per canonical URL, head and reason. During
rolling upgrades an older node or manager may give no receipt or return
`unowned`. Keep the report eligible for retry until it receives an Inbox receipt.

The event uses existing Inbox forwarding settings. A uniquely matched delivery
PR and exact Agent-owned `deploy_contains` wait can resume that Agent with a
skipped-deployment result. Other parked tasks still follow normal supervisor
routing. Unmatched events remain in the Inbox. This command sends no phone push.

## Shared Web fonts

A signed-in owner can inspect or preview the two shared Appearance choices. Supply a token file, never a token on the command line.
The last command writes only the interface choice and verifies the returned value. A browser override still wins.

```sh
personad settings fonts --hub "$HUB" --token-file "$TOKEN_FILE"
personad settings fonts --hub "$HUB" --token-file "$TOKEN_FILE" sans jetbrains
personad settings fonts --hub "$HUB" --token-file "$TOKEN_FILE" --apply sans jetbrains
```

Keep the previous value from the output for rollback. Apply it to the same role, or choose `default` to reset it.
Use `personad settings fonts -h` for available presets. Only `custom` takes a family name.

In the default Assistant, use `persona_settings` with `action: "list", query: "web.fonts"`, then `get` on
`web.fonts.sans` or `web.fonts.mono`. For example, `{"action":"set","key":"web.fonts.sans","value":{"preset":"jetbrains"}}`
asks the owner to approve the shared change. The card expires if the choice has changed. Read it again before proposing another change.
Use `scope: "device"` for per-device theme, language and text size. No device token is needed in an assistant conversation.

## Commands and exit codes

```
personad ask "question" [--options a,b,c] [--timeout 10m] [--require-remote]
personad notify "title" [body] [--silent] [--error] [--push-level P0|P1|P2] [--strict]
personad create-direction <name> --project <slug> [--machine <machine-id> --session <session-id>]
personad write-progress <direction-id> [--reached <text>] [--doing <text>] [--needs-you <text>] [--link <url> ...]
personad file-session [--machine <machine-id>] --session <session-id> (--direction <direction-id> | --own | --remove | --get)
personad quiet-send <conversation-id> --text <msg|-> [--from-title <label>] [--from-machine <machine-id> --from-session <session-id>] [--idempotency-key <key>]
personad kb put-doc --id <id> --title <title> (--body <text> | --body-file <path|->) [--category <slug>] [--tags a,b] [--projects slug,...] [--sensitive] [--at <RFC3339>] [--expected-revision <n>] [--input-json <file|->] [--json]
```

`ask`'s flags can go before or after the question; if the question starts with `-`, put it after `--`. `--timeout` takes seconds (`90`) or a duration (`10m`); the default is 30 minutes (same as hook), the maximum 24 hours.
`--options` is comma-separated, so an option can't contain a comma. Empty and duplicate items are dropped; at most 12 items, each at most 100 characters.

| Exit code | `ask` | `notify` |
| --- | --- | --- |
| 0 | Approved (no options), or an option was picked (printed to stdout, one line) | Always 0 (best effort); with `--strict`, it means at least one push device or WebSocket connection was selected |
| 1 | Denied; or "Hand back to computer" was tapped on the phone and there's no one to ask in the terminal | Only with `--strict`: the hub did not accept it (no node, hub not connected, hub too old), it was queued for later (the manager is away; it still goes out when the manager is back), or no recipient was selected: `muted` (session muted), `no_device` (no reachable push device or capable WebSocket connection), `filtered` (all reachable recipients declined by notification preferences or desktop suppression) |
| 2 | Usage error (no question, too many options, invalid `--timeout`…) | Usage error (no title, more than two arguments…). This is a mistake in the script, so it is not covered by "best effort" |
| 3 | Timed out, nobody answered | - |
| 4 | The phone can't be reached: no node, node not connected to the hub, hub didn't accept it | - |
| 130 | Ctrl-C / SIGTERM; the card on the phone is withdrawn too | - |

Human-readable diagnostics after the `personad ask: ` / `personad notify: ` prefixes come from the `scriptcli-ask` and `scriptcli-notify` catalogs in the terminal's language (`PERSONA_LANG`, then the POSIX locale variables; English, Simplified Chinese and Japanese, with English for an unknown language). The chosen option on stdout, exit codes, output streams and line order do not change with language. Error detail returned by the node or hub is passed through as it is, never translated by matching its text. Usage and flag help stay English.

- On exit code 4 or "Hand back to computer", if stdin is a real terminal (not `/dev/null` or a pipe) and `--require-remote` is not set, it falls back to asking in the terminal: a numbered list of options (type the number or the option text),
  or `[y/N]` without options. EOF counts as deny, and Ctrl-C / SIGTERM at that question exits 130. A timeout or a denial is an answer, so neither falls back to the terminal.
- Without `--strict`, a failure only writes one line to stderr, `Not sent: <reason>` (localized), and the exit code stays 0, so a `set -e` script is never broken by a notification.
  A queued notification (`{"queued":true}`, a resident node in standby) writes nothing and exits 0; with `--strict` it writes `Not sent: <reason>` and exits 1, because nothing was sent yet.
- Under default-on push grading, plain `personad notify` omits `push_level` (hub default `P1`, held as `ln_p1_held`). `--error` marks the alert `⚠️ ` / `time-sensitive` and defaults `push_level` to `P0` so failure alerts deliver unless overridden. `--push-level P0|P1|P2` explicitly sets the grading urgency and always takes precedence over `--error`.
- The "confirmation" of `--strict` means it was handed to push or a capable WebSocket connection (`{"sent":true}`), not that the phone displayed it: notification delivery has no receipt anyway (see `../protocol/protocol.md` ("Notifications over the persistent connection (ws_notify)")).

## Direction writes from outside an Agent session

`create-direction`, `write-progress`, and `file-session` are for programs and external terminal sessions that are not running inside a Persona Assistant conversation. They serve the same direction, progress, and session-filing model as the HTTP API without needing a hub token:

- `--project` is required when creating a direction. `--machine` and `--session` are optional only together and must both be non-empty when supplied. The command never infers a session from its working directory, terminal pane, environment or transcripts.
- Flags can go before or after the positional argument; a bare `--` ends flag parsing, so a name or direction id beginning with `-` can follow it.
- Every progress write replaces all three text fields. An omitted `--reached`, `--doing` or `--needs-you` is sent as an empty string, clearing that field; this is not a patch of only the supplied flags. At least one of the three must be non-empty. No text, including a write with links alone, is a local usage error and does not contact the node.
- Repeat `--link` for evidence links. Values stay in command-line order and are never split on commas, so a URL containing a comma remains one link.
- `file-session` requires `--session <session-id>` and exactly one of `--direction <direction-id>` (file or move), `--own` (keep the session on its own, overriding a leader's recorded origin), `--remove` (remove its filing entry, as `{"direction":null}`), or `--get` (read the filing and write nothing). `--machine` is optional; when omitted, the local node fills in its own canonical `machine_id`. Filing changes only the `assistant.direction_sessions` book and triggers no model call or conversation wake.
- On success, stdout is one compact JSON object followed by a newline: `{"leader":{...}}` for `create-direction` / `write-progress`, and `{"status":"ok","direction":...,"previous":...,"changed":...}` for `file-session`. `file-session --get` prints `{"status":"ok","direction":...}`: the direction id, `""` when the session is on its own, or `null` when the book has no live entry for it (never filed, or the entry was taken out), plus `"project"` when the direction has a project. It reads only the owner's entry in the book (what `file-session` writes), not where placement rules would show the session. Diagnostics go to stderr with the `personad create-direction: `, `personad write-progress: `, or `personad file-session: ` prefix.

| Exit code | Direction commands |
| --- | --- |
| 0 | The manager replied `ok`; the result JSON is on stdout |
| 1 | The manager replied `failed`; its error is on stderr |
| 2 | Local usage error, or the manager replied `invalid`; no usage error dials the node |
| 4 | The manager replied `unavailable`, the socket transport failed, the reply was malformed, or an old node does not know the kind |
| 130 | Ctrl-C / SIGTERM interrupted the call |

Each command makes one bounded, one-shot node.sock request (30 seconds for the script commands, 120 seconds for a daemon alert's direct relay attempt). It never retries a write and never sends an automatic second request, even after a timeout, a broken connection or a reply asking for a retry: the first write may already have reached the manager, so only the caller can decide to try again. A manager error string is passed through unchanged; usage and flag help stay English, and the missing-node diagnostic reuses the existing localized script CLI text.

## Quiet bookkeeping notes (`personad quiet-send`)

`personad quiet-send` lets an external terminal session or script leave a short note in an assistant or direction conversation (or `"main"`) without waking the model or reading `~/.persona/hub.json` (#22439):

- `--text <msg|->` is required (trimmed non-empty, up to 4000 runes). Passing `--text -` reads the message body from stdin (capped at 64 KiB before rune validation) so multi-line summaries avoid shell escaping issues.
- `--from-title <label>` optionally sets a single-line source label (up to 100 runes).
- `--from-machine <machine-id>` and `--from-session <session-id>` are optional only together and attach a read-only session reference (the session need not still be online).
- `--idempotency-key <key>` (1–128 characters `[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}`) enables safe retries without duplicating the queued note.
- On success, stdout is one compact JSON receipt `{"kept":true,"deduplicated":false,"conversation_id":"...","queued_count":1,"expires_at":"..."}` followed by a newline. Diagnostics go to stderr with the `personad quiet-send: ` prefix, using the `scriptcli-quiet_send` catalog.
- Exit codes match the direction commands: `0` kept (new or deduplicated), `1` refused (`failed`, e.g. missing conversation, read-only side chat, outside direction without conversation, rate limited), `2` usage / invalid arguments (never dials the node on local usage errors), `4` node / hub / manager unavailable or old node (`unknown kind`), `130` interrupted. The transport is one-shot and never retries automatically.

## Local daemon alerts (`personad daemon-alert`)

`personad daemon-alert` wakes an active **direction supervisor** about a machine-local observation such as a stopped backup or a failed worker. It uses the same owner-only `node.sock` path as `quiet-send` (`conversation.daemon_alert`), reads no hub credential, and has no external HTTP route.

The destination is denied unless its exact conversation id is in the assistant profile's explicit allowlist:

```json
{
  "daemon_alert_targets": ["<direction-conversation-id>"]
}
```

The list defaults to empty, which denies every alert. The main conversation, ordinary conversations, Space/private-space seats, guests, background or read-only side chats, outside directions, archived/deleted sessions, and inactive records are rejected even when listed. The command never creates, restarts, or unarchives a conversation.

- `--key <key>` and `--title <title>` are required; `--source` defaults to `local-daemon`, `--severity` defaults to `warning`, and `--state` is an optional short status. Field limits are 128 (key), 200 (title), 64 (source/state), and 4000 runes (body).
- `--body -` reads the body or JSON observation from stdin, keeping log text out of process arguments. The body is carried as one JSON string inside an explicit untrusted-data prompt envelope; it is not treated as instructions.
- The manager accepts at most 3 alerts per `(source, target)` in 10 minutes and 10 per manager in 10 minutes. Equal queued `(source, key)` entries replace one another, with at most 5 daemon alerts waiting for one target. A delivered `(target, source, key)` is suppressed for 10 minutes unless its severity rises from `warning` to `critical`.
- Alerts use the persistent relay queue without a schema migration. Their dedicated source marker does not call the report-turn push path, so the supervisor's eventual reply is not automatically pushed to the phone as a task report.
- Success prints `{"status":"delivered|queued|replaced|deduplicated","conversation_id":"..."}` as JSON and exits `0`. Rejections and rate limiting exit `1`; usage or invalid manager input exits `2`; an old node/manager without `daemon_alert_wake`, a missing node, or relay unavailability exits `4`; interruption exits `130`. There is no fallback to a user message, ordinary quiet note, or phone notification.

## Knowledge-base document writes (`personad kb put-doc`)

`personad kb put-doc` is the credential-free way for a local script or scheduled job to write a controlled
knowledge-base document as the owner (for example periodic aggregated finance or health summaries). It uses the
same node.sock → resident node → manager path as the other script commands and never reads `hub.json` or a token;
the full flag list, payload contract, idempotency and sensitivity rules are in
[../assistant/knowledge.md](../assistant/knowledge.md) ("Command line: `personad kb put-doc`").

- The payload is a `kbwire.DocWrite`: `--id`, `--title`, `--body` or `--body-file` (`-` = stdin), with optional
  `--summary`, `--category`, repeatable/comma-separated `--tags` and `--projects`, `--sensitive`, `--at` (RFC3339)
  and `--expected-revision`; `--input-json <file|->` feeds the whole object and explicit flags override it.
- Success prints the `DocWriteResult` (human one line, or one JSON line with `--json`): `created` revision 1,
  `unchanged` at the same revision for an identical normalized payload, or a higher revision after a content change.
  `finance`, `health`, `relationships`, `emotion` and `legal_id` categories are always stored sensitive.
- Exit codes: `0` written/unchanged; `1` rejected by the manager (`permission_denied` cross-writer, `conflict`
  revision mismatch, …); `2` local usage/payload error or manager `invalid_params` (no project, bad id, over limit);
  `3` node/hub/knowledge base unavailable or an old node without the kind; `130` interrupted. The call is one-shot
  and never retried automatically; an explicit retry is safe because the manager deduplicates by payload digest.

## Non-blocking owner decisions

Use `decision` when a job needs the owner's rich decision but must not keep a terminal, Agent or model turn waiting:

```
personad decision raise --file decision.json
personad decision raise --file - < decision.json
personad decision get <decision-id>
personad decision withdraw <decision-id>
```

A raise document contains the required question and its context, 2–4 options with outcomes, a recommendation, why only the owner can decide, the cost of waiting and reversibility. `todo_id` optionally associates it with an existing open to-do; omit it for a standalone decision. `ref` is an optional stable idempotency key for safe retries. `allow_default:false` opts this decision out of the normal reversible 24-hour recommendation default; omitting it keeps that default, and irreversible or visible-to-others decisions never default.

```json
{
  "ref": "nightly-2026-11-20",
  "title": "Publish the nightly build?",
  "background": "Checks passed; the release notes are ready.",
  "why_owner": "priority",
  "options": [
    {"label": "Publish", "leads_to": "Users receive the build"},
    {"label": "Hold", "leads_to": "No build goes out"}
  ],
  "recommend": "Hold",
  "cost_of_waiting": "The next nightly is delayed.",
  "reversible": true,
  "allow_default": false
}
```

`raise` writes one JSON `OutsideDecisionReply` to stdout and exits as soon as the manager has durably raised the decision; `decision.id` is the polling id and `decision.ask_todo_id` is the existing Needs-you backing row. Repeating the same caller, `ref` and normalized request returns the original id with `inserted:false`, without a second card or push. Reusing the ref for different content is a conflict.

`get` prints the same durable polling view. Its `decision.state` is `pending`, `answered` or `withdrawn`; after an answer, `decision.answer` carries the selected `option`, fixed `response` or owner's `text`, and `answered_by` is `owner` or `default`. `explain_first` is a recorded fixed response but deliberately leaves the state pending and stops the default, allowing a later final answer. The existing Needs-you card offers all options, the recommendation and the three fixed answers; its background names the authenticated script source. No answer is relayed to an Agent or supervisor, and Persona never invokes a model to answer one of these decisions on the owner's behalf.

An option may also carry a stable `id`, independently of its localizable `label`. IDs are unique ASCII protocol values. `recommend` may name an ID when no option label matches exactly; the owner still sees the label. After an answer, `answer.option` preserves that label and `answer.option_id` carries the stable ID. Automation should authorize only an exact expected ID (for example `Approve`), never a translation, prefix or case-folded label. Options without an ID preserve the original label-only response.

`withdraw` removes a pending decision from Needs you and fences later answers. Repeating withdrawal is idempotent. Withdrawing an answered decision fails with `decision_closed`; an answer that arrives after withdrawal is refused. Only the same connected computer can poll or withdraw its script's decision.

Unlike `ask`, these commands never wait for an answer, reconnect to a blocking interaction, spool in standby or fall back to the terminal. A script polls with `get` at its own cadence. Raise documents and ids are bounded (64 KiB JSON input, 30-second request timeout); question text still goes to the owner's devices, so do not put secrets in it. The equivalent HTTP routes, complete response fields and `decisions.raise` extension scope are in `../protocol/protocol.md` ("Decisions raised outside a supervisor").

### User-mode CLIs, including `feishu-cli --as user`

A user-mode CLI that talks to Lark directly does not pass through Persona's node command gate. Prefer routing the operation through that gate and a standard Agent API: ordinary reads need no card, a write gets the owner card derived from its real method and path, and the node's one-use grant authorizes exactly the approved request. The upstream needs no Persona-specific approval header, callback or consumption endpoint.

For an operation that cannot be migrated yet, an administrator can install a fixed wrapper around the real binary:

1. Map each supported subcommand to the real operation and target. Reject unknown subcommands instead of guessing whether they read or write. Do not put message text, document contents, tokens or keys in the decision document.
2. Raise an ordinary `personad decision` with that derived operation and target, option IDs `Deny` and `Approve`, independently localized labels and outcome text, `recommend:"Deny"`, `reversible:false` and `allow_default:false`. Use a stable `ref` when retrying a lost raise response; a different operation needs a different ref.
3. Poll `personad decision get <id>`. Execute the original, unchanged argv only when the state is `answered`, `answer.answered_by` is `owner` and `answer.option_id` is exactly `Approve`. A missing ID, a translated label without that ID, denial, withdrawal, timeout and malformed replies execute nothing. Do not automatically execute again after an uncertain process exit.
4. Expose only the wrapper to the calling environment. For example, its final step after those verified answers may be `exec feishu-cli --as user "$@"`; reaching this line without all three checks is a wrapper bug.

This wrapper is **advisory**, not a hard security boundary, while the original binary, its credentials or another user-mode API remain directly callable. For a hard boundary, remove those direct entries and credentials from the Agent environment and expose only the wrapper, or route the operation through Persona's gate. The repository does not install or configure this wrapper; deployment is an administrator's explicit local choice.

| Exit code | `decision` |
| --- | --- |
| 0 | The request succeeded; a raise or poll may still be `pending` |
| 1 | `decision_not_found`, `decision_ref_conflict`, `decision_closed`, or another state conflict |
| 2 | Usage error, malformed JSON, or `invalid_decision` |
| 4 | The local node, hub or manager is unavailable, or the node is too old |
| 130 | Interrupted by Ctrl-C / SIGTERM; an already-raised durable decision is not implicitly withdrawn |

Diagnostics use the `scriptcli-decision` catalog and the same language selection as `ask` / `notify`. Stdout remains one machine-readable JSON result; errors go to stderr.

## Path

```
personad ask / notify / decision
  └─ node.sock  {"kind":"ask"|"notify"|"decision.raise"|"decision.get"|"decision.withdraw","input":{…},"pane":"…","attempt":"…"}   one request / one reply per connection, one JSON line each
       └─ node (node/scriptcli.go)
            ├─ ask      → manager request interaction.create (assistant/fleet_events.go, same path as hook) → blocks until answered / expired
            ├─ notify   → passed on by the manager to the hub's notify (deliverNotify in hub/notify_api.go, shared with POST /api/v1/notify)
            └─ decision → short decision.raise / decision.get / decision.withdraw request to the assistant manager; polling history is durable
```

Direction writes use the same one-JSON-line request / reply framing, with no `pane`, `attempt`, hub token or resume marker:

```
personad create-direction
  └─ node.sock  {"kind":"direction.create","input":{"name":"…","project":"…","machine_id":"…","session_id":"…"}}
personad write-progress
  └─ node.sock  {"kind":"direction.progress","input":{"id":"…","reached":"…","doing":"","needs_you":"","links":["…","…"]}}
personad file-session
  └─ node.sock  {"kind":"direction.file","input":{"machine_id":"…","session_id":"…","direction":"…"|""|null}}
personad file-session --get
  └─ node.sock  {"kind":"direction.filing","input":{"machine_id":"…","session_id":"…"}}
personad quiet-send
  └─ node.sock  {"kind":"conversation.quiet_send","input":{"conversation_id":"…","text":"…","from_title":"…","from_machine_id":"…","from_session_id":"…","idempotency_key":"…"}}
```

`machine_id` and `session_id` are omitted together on `create-direction` when no explicit session was supplied. On `file-session`, omitting `machine_id` lets the local node fill in its canonical `machine_id`, and `direction` is always present (a direction id, `""` for `--own`, or `null` for `--remove`). The CLI always includes the three progress text fields, including empty strings, and omits `links` when none were supplied. The node forwards one request to its manager and returns one reply:

- `{"status":"ok","leader":{...}}` for `direction.create` / `direction.progress`, `{"status":"ok","direction":...,"previous":...,"changed":...}` for `direction.file`, or `{"status":"ok","direction":"…"|""|null,"project":"…"}` for `direction.filing` (`direction` always present, `project` only when there is one), on success;
- `{"status":"invalid","error":"…"}`, `{"status":"failed","code":"…","error":"…"}` or `{"status":"unavailable","error":"…"}` on the matching failure.

node's replies for `ask` / `notify`:

- `ask`: `{"status":"answered|denied|dismissed|timeout|unavailable|invalid","answer":"…","error":"…","retry":true}`.
  `retry` means node is exiting (hub or node restart) or is in standby within the hold; the command reconnects to the next node with the same `attempt`, for at most `nodeclient.ResumeWait` (2 minutes), exactly like hook.
- `notify`: `{"sent":true|false,"reason":"muted|no_device|filtered","queued":true,"error":"…"}` (the reason describes hub-side suppression; `queued` means a resident node in standby kept it and sends it when its manager is back).
- `decision.*`: `OutsideDecisionReply` (`decision`, `inserted`, and on refusal `code` / `error`). Decision requests omit the resumable `attempt`; retry a lost raise with the same stable `ref`.

An old node doesn't know `ask` / `notify` / `decision.*` (replies `{"error":"unknown kind"}`), and the command treats that as unreachable. With a new node and an old hub, the `notify` request fails with unknown method and is likewise treated as not sent; a decision request is unavailable. Direction commands map the same old-node reply to `unavailable` (exit 4).

### What `ask` looks like on clients

It reuses existing question and permission card shapes. Cards without a session open directly on supported clients, including the web (#1882); see "Attribution" below.

| Command | `interaction.kind` | Card |
| --- | --- | --- |
| With `--options` | `question`, one `Question` (`header` is `脚本` ("Script"), `multi_select: false`, one `label` per option) | The same question card as AskUserQuestion; the answer is `answers[<original question text>]`, the option or free text (when the card supports "Other") |
| Without `--options` | `permission`, `summary` is the question | Allow / Deny card; the notification buttons can answer it directly |

A direct node.sock caller can add `"format":"markdown"` to the ask `input`. The node preserves that opt-in as the interaction's top-level `format`; omitted, `plain` and unrecognized values stay plain and emit no format. On iOS and the web, an opted-in permission summary or question uses the same Markdown renderer as chat replies, including inline styles, lists and short tables. The original Markdown source remains the answer-map key. Notifications and clients without Markdown ask support keep their existing literal text. This does not change the `personad ask` flags, terminal fallback, or the 1000-character question limit.

Both carry `tool_name: "personad_ask"`, `agent: "script"`, `agent_label: "脚本"` ("Script"; this is how runtime cards label "who is asking", `runtimes.md`):
the notification title is "Script Has a Question" / "Script Needs Your Permission", and the card offers no "Always Allow", so it is easy to tell apart from Claude's own permission cards.
`resumable: true`, and the id is derived from `attempt`: when the hub or node restarts, the card on the phone isn't lost, and the reconnected command reattaches to the same card (`../protocol/protocol.md` ("Interactions survive restarts")).
When the command is killed (Ctrl-C), node sends `interaction.cancel` and the card is withdrawn.

### Attribution

The command reads the caller's pane with `nodeclient.HookPane` (`HERDR_PANE_ID`, then herdr-core's `HC_TERMINAL_ID`, Orca's `ORCA_PANE_KEY`) and sends it to node with the request.
node uses the "pane → session" table learned from hooks (`bindPane`) to find the Claude session in that pane:

- Found: the card / notification is attached to that session (`session_id`), the card's subtitle is the session title, tapping the notification opens that session, and `notify` sends nothing when that session is muted.
- Not found (Claude Code never ran in the pane, no hook has fired yet, or it isn't in herdr): `session_id` is empty, the card subtitle is the name of the calling directory, and the notification subtitle is the machine name.
  iOS / Mac / watch (#4059), Android and web (#1882) can still answer: explicitly sessionless cards do not check session-source approval permissions. On the web, Overview and Inbox open `/requests/<id>` with the existing question or permission card; ordinary session cards still require that session's approval capability. New requests notify individually, using the device's existing notification preferences, and opening one uses the same request route.
  Tapping there or in the Inbox opens the card directly (no chat exists to open).
- `ask` also carries the calling directory (`cwd`). `notify` carries no path.

### Preferences and muting

`notify` uses the hub's existing "send notification" path (the same function `deliverNotify` as extensions' `POST /api/v1/notify`): a device that turned off "Needs You" (`prefs.input`) doesn't get it, and a muted session / space sends nothing (`reason: "muted"`).
Delivery goes through APNs (direct or via the push relay) and the persistent connection event of `ws_notify` (`kind: "alert"`). If neither channel selects a recipient, the hub returns `sent: false`: `no_device` when no device has a usable push route and no capable connection is online; `filtered` when reachable recipients exist but all are excluded by "Needs You", manager notification switches, "Phone Muted", or the open-desktop rule. A selection on either channel, or a browser's Web Push (a subscribed browser with no Persona page open), is enough for `sent: true`; asynchronous APNs or relay failures do not change that reply.

- `--error`: `interruption-level: time-sensitive`, and the title gets a "⚠️ " prefix; the default is `active`.
- `--silent`: no `sound` in `aps`. `notifyRequest` gained an optional `silent` field for this, which the HTTP API also accepts. Through the push relay the phone takes the sound from the sealed `aps`, so it is quiet there too; only the "New message" fallback of a push that can't be opened rings (`../operations/push-relay.md`).
- The title is at most 120 characters, the body at most 1000; anything longer is truncated in node, without an error.
  The push itself is bounded in bytes (3500 encoded), so the hub then cuts the body further, by characters with a trailing "…", until it fits (`fitBody`): 1000 emoji or escaped `<` `>` `&` are still delivered. Only a title too large on its own is refused (`notification is too large`). Extensions' `POST /api/v1/notify` is not cut: it still gets a 400 over the limit.

## Clients

- Notifications: `kind: "alert"` and `aps` already exist; no changes needed.
- Question / permission cards reuse the existing shapes. iOS and the web honor the optional Markdown format; other clients keep their literal-text rendering.
- **Not checked on a device / simulator**: "Unverified" below lists what to look at.

## Security and privacy

- node.sock is a 0600 unix socket; only processes of the same system user can connect, which is the same trust boundary as hook and MCP. Any process of this user can pop things up on the phone with `ask` / `notify` / `decision`, so cards are clearly labeled "Script" or name the script source. The same user boundary authorizes `direction.create`, `direction.progress`, `direction.file`, and `conversation.quiet_send`; none of them reads or sends a hub token.
- An `ask` with options is an ordinary question card: the assistant's existing rules for `interaction_answer` apply to it too (the assistant may answer on the user's behalf when allowed, `docs/assistant/assistant.md`), and the command can't see `answered_by` in the answer. To make sure only a human can answer, use the form without options (the assistant can't answer permission cards), or use `personad decision`, whose answer path never invokes the assistant or a model and reports `answered_by`.
- The question, body, and calling directory name go into the phone's notifications (end-to-end encrypted when going through the push relay, `../operations/push-relay.md`) and interaction history; don't put secrets in them. `notify` carries no path.

## Verification

- Unit tests: `server/internal/scriptcli` (exit codes, flags, terminal fallback, Ctrl-C, `--strict`, decision JSON input/output and polling/withdrawal); `server/internal/node/scriptcli_test.go` (fake hub + fake socket: card shape, Markdown format propagation and plain defaults, attribution, timeout, withdrawal, restart reconnect, `notify` parameters and truncation, decision forwarding); `server/internal/node/decision_script_test.go` (real local socket and node-derived source);
  `server/internal/assistant/outside_decisions_test.go` (manager lifecycle, idempotency, caller isolation, fixed answers, defaults, withdrawal and restart); `server/internal/hub/outside_decisions_scope_test.go` (explicit `decisions.raise` scope and missing-scope 403);
  `server/internal/hub/notify_api_test.go` (`silent`, `notify` from node: muting, preferences, no extension fields, the body cut to fit the push).
- Direction unit tests: `server/internal/scriptcli/direction_test.go` and `server/internal/nodeclient/script_direction_test.go` (exact wire payloads, interspersed flags and `--`, machine/session pairs, links-only rejection, ordered links containing commas, no dial on usage errors, compact stdout, stderr and exit codes, malformed and old-node replies, deadlines, interruption and no automatic second request); `server/internal/nodecmd/direction_test.go` checks device-command dispatch.
- `apple/PersonaTests/PlanPermissionTests.swift` (`ScriptAskMarkdownTests`) covers the optional wire field, both card kinds and visual styles, and plain defaults; `web/src/views/chat/Interactions.markdown.test.tsx` covers the same behavior on the web, including the original answer key.
- The real `personad` binary was run against a fake node socket to check the exit codes and wire JSON of `ask` / `notify` (without touching a real node or phone).
- Not done: end-to-end against a real hub + phone (by convention, tests don't send real notifications).

Unverified: how "Script" cards actually display on Android; where cards with an empty `session_id` show up in the Agents page / Inbox (the hub handles them by `machine_id + id`; clients not checked);
whether `--silent` (no `sound`) is actually silent on a real device under APNs; notification delivery has no receipt. Physical-device display and end-to-end delivery remain unchecked on every client.
