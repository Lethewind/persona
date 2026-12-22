# Managed rulebooks

**Who it serves.** The owner, through the Agents side and advanced settings: a managed rulebook is a small, named set of
rules (how replies are written, what a direction always checks) that the owner's conversations follow and a memory
extension curates. Nothing here appears in Assistant's everyday screens; the owner edits rules on the curating
extension's own screen, or asks the assistant to.

## Where the rules live

There is no table of its own. Each rule is a `type: "rule"` entry of the unified ledger (`assistant_entries.body`,
`docs/extensions/extensions.md` "Unified entries ledger") with a structured `rule` part:

| Field | Meaning |
| --- | --- |
| `rulebook` | The rulebook's slug; mirrored as the tag `rulebook:<slug>` so the ledger's tag filter and its jsonb index find the rulebook's entries |
| `key` | Stable key, `^[a-z0-9][a-z0-9._-]{1,79}$`; at most one active entry per key in a rulebook |
| `group` | The heading the rule is shown under |
| `priority` | 0 to 100, higher first within a group |
| `compact_text` | The short form shown instead of `text` when present |
| `review_by` | `YYYY-MM-DD`: the rule is due for review on and after that day |
| `until_condition`, `supersede_note`, `provenance_note` | Free notes: when it stops holding, why it was retired, where it came from |

Lifecycle is the ledger's: a change appends a successor (`supersedes`), a withdrawal appends a `superseded` or `wrong`
record, and expiry is derived from `expires_at`. Nothing is updated in place or deleted.

## Setting them up

The assistant setting `assistant.rulebooks` (default `[]`) is the list of rulebooks, changed through `persona_settings`
with the usual approval card. Each is `{slug, title, description, groups, max_lines, max_bytes, snapshot_max_bytes,
scope, audience {roles, project, inject_snapshot}, writers {roles, app_ui}, header_notice, materialize {enabled,
machine_id, target_slug}}`. Roles are `main`, `leader` or `leader:<slug>` (a leader whose conversation id or direction
project is the slug). `materialize` names a computer and a slug, never a file path. The hub keeps no rule of its own:
every rulebook, group and rule comes from the owner's settings and ledger.

## Who may write

`assistant.entries.write` is granted by name only (the legacy full-hub grant never covers it) and reaches only rules
of a rulebook in the setting: any other entry type, a rule of an unknown rulebook, or superseding or
replacing an entry outside the rulebook is refused.

- **The owner on the extension's screen.** When the owner acts on the extension's app screen (a `ui.action` from a
  full-access device), the extension manager hands the extension a one-use `owner_ui_token`, good for 30 seconds
  (`server/internal/extmgr/rulebook_tokens.go`). A write carrying it, to a rulebook whose `writers.app_ui` is on, is
  stored as `by: "user"`, `trust: "user_verbatim"`, `source.ui` the extension. The assistant never reads the token: the
  extension manager spends it and passes only "owner" on, out of band (`assistantwire.WithEntriesWriter`).
- **A conversation of the writer roles.** Otherwise `caller_session` must be the main conversation or a leader the
  roles name; the entry is stored as `by: "enkeep"`, `trust: "agent"`, whatever the request claimed. The session is the
  extension's statement, so it decides who may write, never whose words the rule is.

## Writes through a connector action

A memory extension usually writes rules through one of its own connector actions, which the assistant calls; that
action passes the connector write gate before the extension relays `assistant.entries.write`. When the action declares
`write_policies: [{action, reversible: true, resource_arg, ledger: "rulebook"}]`, the gate asks the hub whether the
calling conversation holds one of the named rulebook's `writers.roles` (`rulebooks.writer_check`, an internal manager
call) and runs it with no card when it does (`docs/extensions/connectors.md` "Write policies"). A conversation outside
the roles, a rulebook that is not set up, an extension without the grant or a remote one, and an explicit
`connector_gate` rule all keep the card. The relayed write is checked again, and a role writer's entry keeps the
conversation the hub checked as its `source.session`.

## One write, one transaction

`db.WriteAssistantManagedEntry` runs under the ledger's advisory lock: the idempotent replay (the id is derived from the
extension and its `idempotency_key`), the head checks (`expected_head_id` and `supersedes` must still be the newest
entry of their chain), the one-active-entry-per-key rule (not counting the entry superseded or the `replace_ids`), the
`superseded` records for `replace_ids`, and the insert. A lost race or a held key answers `conflict` with
`{current_head_id, existing_id}`; the extension reads again and retries. Each committed change publishes
`assistant.entries.changed` with the rulebook.

## Reading and rendering

`assistant.rulebooks.list` (`assistant.entries.read`) returns the setting. The built-in tool `rulebook_read` lets every
owner conversation (main, leaders, side chats; not guests or outward-writing conversations) read a rulebook as
Markdown or as entries, by group, words, review due, with history or one entry by id. It is the hub's own tool, so a
memory extension's `memory_sources` does not withhold it.

`rulebooks.Render(cfg, entries, now)` (`assistant/rulebooks/rulebooks.go`) is the one renderer: active rules (status
active, not expired at `now`) by `cfg.Groups` order, then unlisted groups by name, then ungrouped ones under "Other";
within a group by priority (highest first), key, id; each rule its `compact_text` or `text` on one line. Everything else
is the history, oldest first. It returns the Markdown, its line and byte counts and SHA-256, the active count, and the
ids expiring within a week or due for review. The same entries render the same bytes in any order.

## In a leader's context

A rulebook whose `audience.inject_snapshot` is on and whose `audience.roles` name a leader (`leader`, or
`leader:<conversation id or direction project>`), with `audience.project`, when set, equal to the direction's project,
goes into that leader's `<persona-context>` snapshot (`assistant/rulebooks/leader_rulebooks.go`, called from
`withLeaderMemoryWith` through the root's `leader_rulebooks.go`; template `prompts/assistant/snapshot_rulebooks.md`). Each
rulebook is one top-level snapshot line whose heading never changes, its active rules indented under it, so the node's
section diff (`node/assistant_context.go`) sends nothing for an unchanged rulebook and only the changed one otherwise,
without restarting the leader or breaking its cached prefix. Past `snapshot_max_bytes` (default 12288) every rule with
priority 90 or more stays, even past the size; the others join by priority while they fit, and a line under the rules
says how many were left out and that `rulebook_read` has them all. Personal rules go in only where the owner's personal
memory may.

## A read-only copy on a computer

With `materialize.enabled`, the hub has the node of `materialize.machine_id` write the rendered rulebook with
`assistant.view_materialize` (`docs/protocol/protocol.md`, "hub ↔ node RPC";
`assistant/rulebooks/rulebook_materialize.go`, `node/view_materialize.go`). The request names only
`materialize.target_slug`; which files it writes is that computer's own `view-targets.json` in its data folder, and a
slug not listed there is refused:

```json
{"view_targets": {"team-rules": {"active_path": "/path/to/RULES.md", "history_path": "/path/to/HISTORY.md", "git_commit": true}}}
```

- **When**: 2 seconds after the last write or withdrawal (a burst is one push), after the setting changes, and every
  15 minutes when the rendering's digest moved (a rule expired); no model is called. A computer that is offline gets
  the push when its node connects again.
- **Safely**: each file is opened through an `os.Root` on its folder; a target that is a symbolic link, or a link out
  of the folder, is refused. A file someone edited since the node last wrote it is kept as
  `<name>.manual-conflict-<time>.bak` (the newest three stay) before it is replaced; the write is atomic and skipped
  when the file already holds the digest (`.persona-view-state.json` in the folder records it).
- **History**: only the region between `<!-- managed-history-start -->` and `<!-- managed-history-end -->` is
  replaced; every byte outside it stays. A file without the region gets one on top, its content kept below
  `<!-- legacy-history-archive -->`.
- **Git**: with `git_commit`, when the folder is in a work tree and the files changed, only those files are committed
  (`chore(view): sync <slug> rev <rev> (<reason>)`, with `git commit --only`); nothing else is staged or committed.
  `rev` is the number of ledger records of the rulebook, which only grows.

## Not yet

Enforcing `max_lines` / `max_bytes` on writes belongs to a follow-up.

## Related

Managed factbooks (`docs/assistant/factbooks.md`) are the sibling managed-book model for typed `type: "fact"` mirror
entries (`fact` part, `factbook:<slug>` tag, the `assistant.factbooks` setting with an extension self-write switch).
They reuse the same ledger transaction, idempotency, head checks and change events but have no rendering,
`rulebook_read` tool, writer-role flow or computer materialization; rulebook behavior and wire bytes are unchanged.

## Optional conversation audits

Owners who want feedback on repeated lapses can set `PERSONA_RULE_ADVISOR` in the assistant
manager environment and restart the manager. Leave it unset to keep audits off. Choose a
trusted, separately budgeted API provider and a model that can judge the rules. This example
uses a synthetic saved provider name.

```json
{"enabled":true,"provider":"launcher.audit","model":"review","interval_minutes":60,"threshold":2,"cooldown_hours":24}
```

The provider and model are required. The last three values show the defaults. Intervals range
from 15 to 1440 minutes, thresholds from 1 to 3360 findings, and cooldowns from 1 to 168 hours.
Remove the variable or set `enabled` to false and restart to stop sampling and reminders.
No change to the main conversation model is needed. The evaluator uses the saved provider's
credentials and normal spend accounting. An unavailable route skips the sample. CLI routes
are excluded. Choose a dedicated provider to isolate quota.

Each interval rotates to one main or open direction conversation. Guest and outward-writing
conversations are excluded. The manager sends the evaluator up to 64 applicable active rules
(24,000 bytes of rule text, in book order and highest priority first within each book),
the latest eligible visible reply from the last 24 hours (12,000 bytes), and the preceding
visible user request when available (4,096 bytes). The evaluator can see private content.
Use a provider authorized to receive it. Tool results and hidden context are excluded.

An atomic manager setting keeps up to 3,360 samples for 35 days, pruned on audit ticks.
It stores hashed message keys, conversation and direction references, verdicts, short
model-generated descriptions and counts. Each reply counts once per violated ledger entry.
A changed rule with a new entry ID starts its own count. Uncertain judgments are separate
from compliance and violations. They leave pending reminders intact. A compliant reply
clears pending advice. A threshold crossing gives the responsible conversation one
private reminder on its next context read within 24 hours, including after a restart.
The highest-count rule that still applies to the sampled reply takes precedence. A new lapse after cooldown can
qualify again. The reminder includes only the entry ID and count. It opens no approval card.

The existing self-check response includes `rule_audit` when enabled and sampled. The
`assistant north-star --weekly` command reads retained history in its usual local calendar
windows, even after sampling stops. Its optional `rule_violations` row counts samples and
violations by audit time, ranks up to five repeated rules and shows up to three examples.
Missing cells mean there were no samples. Findings are model judgments for review.
