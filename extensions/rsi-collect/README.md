# Trace Collector

Trace Collector helps operators archive local agent troubleshooting logs from selected group chats. It runs on the Persona manager machine with Python 3.10 or later on Linux and macOS. It uses only the Python standard library.

## Configure collection

Install the packaged extension and open **Settings › Extensions › Trace Collector**. Set an archive destination, enter the exact group IDs to include in **Allowed group chats**, and configure at least one source. The initial settings collect nothing. Chat metadata must explicitly identify a group even when its ID is in the allowlist. Direct chats and records with unknown chat types are skipped.

| Setting | Example or default |
| --- | --- |
| Archive destination | Empty by default. Use `dir:///var/tmp/rsi-archives`, an absolute path, a bucket directory, or a hook command. |
| Bucket uploader (Advanced) | Empty by default. Required only for a bucket directory. |
| Allowed group chats | `["chat_demo_1"]`. The default empty list selects no groups. |
| Archive domain | `default`. A label written in bundle metadata. |
| Archive schedule | `daily` at midnight UTC. `hourly` runs on the hour, `weekly` runs Monday at midnight UTC, and `manual` disables scheduling. |
| Days to include | 14, counting back from the current time. |
| Sources | Case store and BotMux directories are empty by default. larkx is off by default. |

Use the connector's `rsicollect_preview` tool to count eligible bundles and its `rsicollect_archive` action to run a collection through Persona's approval flow. Scheduled collection runs while the extension is active. Check connector status for the last successful run and the most recent failure. Sources and destinations must be accessible to the extension process. For local development, `personad extension dev` can run the source checkout with an owner-supplied configuration.

## Read local sources

- **Case store directory**. Reads bundles in `drops/` or `cases/`. Each bundle directory has `meta.json`, `messages.jsonl`, and optionally `actions.jsonl`. Metadata must contain `chat_id`, `chat_type: "group"` and an ISO 8601 `updated_at` or `created_at`. An optional `event_key` groups records by an external identifier. Each JSONL row is an object.
- **SQLite case store**. Reads an optional `cases.db` in the case store directory. The `cases` table has `case_id`, `chat_id`, `chat_type`, `updated_at`, `messages`, and `actions` columns. Timestamps are ISO 8601 or Unix seconds. The last two columns contain JSON arrays of objects.
- **BotMux trace directory**. Reads dated session directories with `meta.json`, `events.jsonl`, and optional `inputs/` and `tools/`. Use traces with explicit group metadata. The extension skips expired sessions and turns marked as redacted.
- **larkx chat history**. Enable separately to read up to 500 recent messages per allowed group from the local cache. The default database path is `~/.persona/extensions/data/larkx/larkx.db`.

SQLite connections are read-only. Source files above 8 MiB are rejected. Use sources produced by software you trust to label chat types accurately.

## Send archives to a bucket

1. Set **Archive destination** to a fixed directory such as `s3://example-archive/team/traces/` or `tos://example-archive/team/traces/`. Use a bucket name and optional path. Keep credentials, signed links and query parameters out of settings.
2. In **Advanced**, set **Bucket uploader** to the trusted program available to the extension on the manager machine. Configure authentication and the endpoint in that program. The uploader must support the selected scheme and copying a directory. A path alone receives the sanitized source directory and destination as two arguments. Quote a path containing spaces.
3. If your tool needs flags or a subcommand, enter its command with both `{src}` and `{dst}`. For a tool that accepts a recursive copy command, an example is `/opt/tools/uploader copy --recursive {src} {dst}`. The destination ends with the stable bundle key, so each bundle has its own directory. The uploader should allow safe retries at the same key.
4. Start with a test group and a manual schedule. Preview counts bundles without calling the uploader. After approving an archive, verify the three files in the destination. A successful command is the uploader's acknowledgement. The collector cannot verify remote contents independently.

Bucket uploads use the same argument handling, timeout and acknowledgement rules as hooks below. Existing local directories and hook targets ignore the bucket uploader.

## Archive bundles

Each bundle has `meta.json`, `messages.jsonl`, and `actions.jsonl`. The extension hashes top-level chat and event IDs and applies `rsi-redact/v2` to text and structured fields before writing a bundle. A canary check runs before collection. Credential detection is pattern-based. Chat text may still contain sensitive conversation details, so choose a destination appropriate for that content.

Local archives are installed as complete directories keyed by the sanitized content. Unchanged bundles use the same key. A hook target specifies a trusted executable and arguments, for example:

```text
hook://rclone copy {src} remote:troubleshooting/{prefix}
```

Arguments are split once with shell-style quoting, then placeholders are expanded within each argument. The extension launches the executable directly with stdin closed and a 120-second timeout. Shell operators, environment expansion and pipelines have no special meaning. Put workflows that need those features in a script you control.

`{src}` is the temporary sanitized bundle directory, `{prefix}` is the stable bundle key, `{dst}` is `hook://custom/{prefix}`, and `{op}` is `put`. The same values are available as `RSI_SRC`, `RSI_PREFIX`, `RSI_DST`, and `RSI_OP`. Exit successfully with empty stdout or a JSON success object. Make hooks idempotent by key since later scheduled or manual runs can see the same bundle. A hook that times out may have completed its upload. Keep credentials in the uploader's own configuration.

Run the tests from this directory with `python3 -I -B -m unittest discover -s tests`.

## Receiving Feishu On-Call rounds

Set **Case store directory** to the same dedicated, private directory as the producer's trace handoff directory. Both processes must be able to access it. The collector only reads this source. Keep the destination separate. Never point the case source at the producer's private database. Set the exact group IDs independently in both extensions.

Start with a manual schedule and preview. An eligible round is one completed or failed investigation with the three files under a stable case and run key. The collector rechecks the group, hashes case, issue and run IDs, and stages a sanitized bundle. The preview reports pending and acknowledged rounds in the current window and checks destination configuration and uploader visibility without testing a write.

After a successful transport acknowledgement, an extension-private SQLite receipt prevents uploading unchanged content again to the same destination, including after a restart. A failure keeps the same content key for retry. If the process stops after transport success but before writing the receipt, the uploader must handle the same key again. Remote integrity verification remains the uploader's responsibility.

Optionally enable **Collect new On-Call rounds** in Advanced and choose a non-manual schedule. New rounds are then checked every minute. Other sources retain the regular schedule. Manual scheduling suspends all automatic uploads. Keep the lookback window long enough for retries and check pending rounds before the producer's 14-day copy expiry.
