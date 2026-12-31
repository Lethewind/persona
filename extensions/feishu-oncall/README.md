# Feishu On-Call

Feishu On-Call routes incident reports from Feishu group chats to the main Persona Agent. Responders can review the evidence in Persona, reply in the original thread and track open cases in Inbox. A short conclusion stays visible on the Feishu card. Readers can expand the supporting evidence.

## Start in a test group

1. Install the extension on the hub machine. Make the public Feishu CLI (`lark-cli`) available to the extension and configure a separate bot profile named `feishu-oncall`. Keep credentials in the CLI's credential store. Do not put them in settings, chat or shell arguments.
2. In Feishu Open Platform, enable the bot and long connections. Subscribe to `im.message.receive_v1`, `im.chat.member.bot.added_v1` and `card.action.trigger`. Grant the bot access to the test group and the message and card operations you use. Contact and membership lookups are needed for verified mentions.
3. Set the app ID, profile and allowed chat IDs in Persona before inviting the bot. Use the sample below as a starting point. Replace the example IDs locally. By default only groups are enabled. A blank allowlist accepts all unblocked groups. A block always wins.
4. Run `feishuoncall_health`. Check the configured identity and the three event channels separately. Mention the bot in the test group, verify the case in Persona and check the reply in the same thread. Keep automatic alert replies off until responders approve them.

```json
{
  "app_id": "cli_example_app_id",
  "lark_profile": "feishu-oncall",
  "bot_owner_open_id": "ou_example_owner",
  "group_messages_only": true,
  "allowed_chat_ids": "oc_example_group",
  "alert_groups_json": "{\"oc_example_group\":[\"ou_example_monitor\"]}",
  "alert_auto_reply": false,
  "mention_watcher_enabled": false
}
```

The extension runs with the access Persona grants it. The CLI, its profile and any authorized readers must be available inside that environment. Do not disable sandboxing to troubleshoot a missing file. The packaged [setup guide](assets/prompts/setup-guide.md) describes identity checks.

## Recognize incidents

Only trust explicitly configured alert senders in each alert group. A card needs one unambiguous instance ID. A rule name or severity alone cannot join unrelated incidents. Supported fields include `incident_id`, `alert_id` and `alarm_id`. Text such as `Alert #1001` and HTTPS links such as `https://monitor.example.com/alerts/1001` also work. Links are parsed locally and never fetched.

Set `alert_url_pattern` to replace the default full-link matcher, or `alert_title_pattern` to recognize additional titles. Both use Go regular expressions with exactly one capture group for the instance ID. For example, enter `https://monitor[.]example[.]com/events/([0-9]+)` or `^Outage #([0-9]+)`. Conflicting identifiers reject the card.

Critical and P0/P1 alerts can start an investigation immediately. Warnings escalate by count or duration. Recovery closes the alert window. Use `incident_groups_json` to map a temporary incident chat to a source chat and incident ID separated by a slash. For example, use `{"oc_example_incident":"oc_example_group/1001"}`.

## Control evidence collection

The default mode lets the main Agent collect evidence and pass a sanitized summary to a read-only task. The dedicated tool mode restricts the task to `feishuoncall_diagnose`. Ordinary tasks use Persona's existing approvals and rely on instructions for read-only behavior. Choose a restricted mode when enforcement matters.

The optional `playbook` setting adds guidance without granting permissions. The [worker guide](assets/prompts/worker-playbook.md) covers missing data and safe conclusions. The extension never accepts a command line from a message or tool call.

- Leave `diagnostic_commands` empty to disable local queries. To enable one, supply a JSON object such as `{"logs":"/opt/example/bin/read-logs"}`. Supported keys are `logs`, `trace` and `alarm_rule`. Each value is an absolute path to a trusted executable. The health check tests file visibility and execute bits only.
- Install only audited readers with read-only credentials and OS permissions. The extension cannot make an arbitrary executable read-only. It invokes the reader directly with `--source logs --id log_example_1001`, an isolated temporary working directory, a minimal environment, a 50-second timeout and a 64 KiB stdout limit.
- The current trigger must identify the source. Use `log_` or `req_` IDs for logs, `trace_` IDs for traces, or explicit `log_id=`, `trace_id=` or `rule_id=` labels. A prior case or run grants no access. The extension checks the same active run, group, thread and permissions before and after each query.
- Only the dispatching Hub conversation can collect evidence directly. Runs without a Hub caller, including local UI dispatches and older records, cannot use this tool. In dedicated mode, grant only `feishuoncall_diagnose` in the read-only task's `read_scopes.tools` and bind that session first. The Hub omits caller IDs on delegated reads, so pass the returned `grant` privately to that worker. Anyone holding the grant can use it within this run's scope. It expires when the run ends or the process restarts. Repeat the same binding after a restart. Agent tool availability depends on the Hub's package and permission checks. Stop if the tool is unavailable.
- Print one JSON object such as `{"id":"log_example_1001","status":"ok","count":8,"errors":1,"duration_ms":40}`. The ID must match. Status is one of `ok`, `error`, `warning`, `critical`, `firing` or `resolved`. Optional counters are unsigned integers. Raw messages and extra fields are discarded.

## Review and delivery

Case and report queries require a Hub conversation ID outside a bound task. They follow the current group policy. Delegated reads without a caller ID cannot browse history.

The [routing guide](assets/prompts/oncall-router.md) covers dispatch, session binding and completion. For a bound Antigravity session, fetch the draft with `feishuoncall_report(case_ref, run_id)`. Review the full text and metadata, then pass the unchanged `reply_markdown`, `reviewed_hash`, run ID and `use_bound_output=true` together for owner approval. Review again if the draft changes. Other runtimes submit the reviewed Markdown explicitly. A failed query is a blocker, never evidence of a healthy service.

Dispatch, invitation, completion and reply tools require an owner approval card even when internal approvals are skipped. Include the exact thread ID for a topic. The bot must be able to read each message destination before sending, including before an invitation. If it cannot verify an anchor, check the group manually.

SQLite stores cases, run evidence, feedback and pending deliveries. The delivery worker retries recoverable failures after restart. Inspect the run report before resending a message with uncertain delivery. Lightweight replies resolve mentions against group members and exclude mass mentions. To allow downstream handoffs, maintain a private `domain-owners.local.json` in the data directory with a `domains` array of service groups, each containing `services` and `owners` (name and email).

## Storage and optional integrations

Treat the local database, reports and attachments as private. They can contain message text and identifiers. Limit filesystem access and define retention and backup policies before deployment. The extension uses the Persona extension data home when available, with a local user-home fallback for existing unsandboxed extension data. A CLI profile alone does not enable fallback.

| Variable | Purpose |
| --- | --- |
| `FEISHU_ONCALL_DATA_DIR` | Case data, normally `~/.local/share/feishu-oncall-agent` |
| `FEISHU_ONCALL_SOCKET_PATH` | Private Unix socket, normally `~/feishu-oncall.sock` |
| `FEISHU_ONCALL_LARK_CLI_BIN` | Path to the Feishu CLI |
| `FEISHU_ONCALL_DOMAIN_OWNERS_PATH` | Local owner directory file |
| `FEISHU_ONCALL_CARD_LANGUAGE` | Feishu card labels in `en`, `ja` or `zh-Hans` (default) |

The hub exposes the built-in tools directly. For an optional local MCP client, launch the platform binary with `--mcp-stdio` and point it at the same socket using `--socket`. The optional `feishu-oncall-mcp` launcher must invoke that binary with these arguments. Only health and policy queries are available locally. Keep the socket private. In Hub health, check `local_socket` for `ready`, `occupied` (another process) or `not_started`.

The optional owner-mention watcher is off by default. It requires Python 3.11 or newer, an authorized local SQLite archive and a user profile for verifying group membership. Set `archive_db_path` to a read-only source exposing the `messages` and `chats` columns in [the archive reader](mention_watcher.go). Group rows use chat type 2 and `content_data` carries an `_archive_mention_ids` list. Only exact open chat and message IDs with a uniquely verified source message may supply context. Numeric-only or ambiguous rows generate a private review notice. Configure the owner's numeric and open IDs and review group limits before enabling invitations.

## Local verification

From the repository root, run `go -C extensions/feishu-oncall test -race -count=1 ./...` and `bash scripts/extensions/package.sh feishu-oncall`. Tests use synthetic messages, temporary databases and local fake readers. They do not verify live Feishu permissions.

## Checking setup and routing investigations

For responders setting up a test group, start with the bot profile, application ID, allowed groups and test group. The test group controls the check only. Set the allowed groups too. Open **Run diagnostics** next to **Refresh**. It reads the selected group's visibility, membership and one page of message history without retaining the response. It never sends a card, invites a bot, starts an investigation or writes a test archive. Retry failed checks after changing permissions. Reader visibility does not prove access to a data source.

Under **Advanced**, optionally select **one** Linux or macOS computer with Persona Link for evidence. This installs the same extension's reader program there with your user permissions. Use only trusted executables with read-only credentials. Configure absolute reader paths on the selected computer. The main Agent can still answer from existing evidence or delegate analysis. With a selection, both evidence modes use only the scoped diagnostic tool. Ordinary permission mode is incompatible with pinning. The reader receives a source and identifier, never chat history or an executable supplied by a caller.

A pending dispatch waits for that computer and resumes with the same run ID after reconnection. The case page allows a retry, cancellation or an explicit move after selecting another computer. Once dispatched, an interrupted query must be retried on the same computer. The diagnostic RPC enforces the destination. For delegated analysis, the supervisor selects the actual machine in Persona and supplies its ID when binding the session. This checks the reported ID and does not independently attest where an external runtime ran.

## Exporting reviewed rounds

1. Create a dedicated private directory (mode 0700) on the hub machine. Both extensions must already have access, with write access only needed by Feishu On-Call. An isolated sandbox can prevent sharing. Keep the sandbox enabled and leave export off if the directory is unavailable.
2. Set **Trace handoff directory** to its absolute path and **Groups to export** to the exact test group ID. Set the same case store directory and group ID in Trace Collector. A blank export list disables new exports. The normal group exclusions still apply.
3. Finish a case round, then check the case page. Each eligible completed or failed run queues one folder under `cases/`. The final rename is atomic. Only the trigger tied to that run, reviewed outcome, tool summaries, timing and case identifiers are eligible. There is no transcript, attachment or raw command output. Treat this private copy as sensitive. The collector performs a second group check and credential redaction before archiving.
4. Preview and approve the first archive in Trace Collector. The export state tracks local handoff. Only the collector has destination receipts. Pending exports retry after restart. A failed or expired export can be requested again. Local copies expire after 14 days while this directory remains active. When retiring a directory or disabling the extension, remove any remaining private copies under your own retention policy.

## Watching owner membership changes

This optional workflow needs an existing listener bot already in the relevant groups. Subscribe its CLI profile to [users joining a group](https://open.feishu.cn/document/server-docs/group/chat-member/event/added) and grant group member read access. A bot outside the group cannot receive that event. Without a listener, invite the diagnostic bot manually.

- Set the listener profile, your Union ID, exact group IDs and trusted operator Union IDs. Authorize your own default user CLI profile for identity verification, group and bot listing and inviting the diagnostic app. The listener, owner and diagnostic app must see matching identities. The event supplies an operator, which may differ from an original inviter.
- Start with `observe` and inspect **My group joins** in the existing policy tab. Switch to `confirm` for individual confirmations or explicitly choose `auto` for those groups and operators only. The default is `off`. Existing exclusions, group size limits, external visibility and missing identities take precedence.
- Invitations recheck the owner and group, check bot presence and verify the result as the bot. A lost acknowledgement permits verification only. No case is created from the invitation. Sending messages and archiving remain separate permissions.
