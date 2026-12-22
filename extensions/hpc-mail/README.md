# HPC Mail (`hpc-mail`)

Read-only Persona connector extension for [HPC Mail](https://github.com/riba2534/hpc-mail) multi-domain mailboxes.

For architecture, security controls, triage integration, and development notes, see the [HPC Mail extension guide](../../docs/extensions/hpc-mail.md).

## Features

- **Strictly read-only**: Uses HTTP `GET` exclusively and requires `mail.read` (plus `mailbox.read` whenever `include_shared` is `false`, taking strict precedence over `allowed_addresses`). Never exposes compose, send, reply, mark-read, delete, or mailbox-mutation tools.
- **Secure configuration & two-step secret setup**:
  - `base_url`: Requires a non-loopback `https://` origin without userinfo, query string, path suffix, or fragment (`permissions.network: ["config:base_url"]`). Both `http://` and `https://` loopback/localhost targets are rejected in production. Can be saved cleanly without setting `api_key` first.
  - `api_key`: Optional in the manifest schema (not `required`) so `base_url` can be saved first and old keys can be removed before switching sites. Stored in Persona hub's encrypted secret store (`hint: "last4"`). Because Persona `settings.check` verifies `api_key` against the **saved** `base_url` (ignoring unsaved drafts) and initial `needsSetup` may skip pre-save checks, save `base_url` alone -> verify the domain and running state -> save `api_key`; clear `api_key` before changing `base_url`. Scrubbed from all error fields (`code`, `message`, `fix`, `requestId`), tool error exits, and logs.
- **Account, key, and address isolation**: Storage namespaces isolate cursors and caches per site origin, API key SHA-256 digest, user/key IDs, normalized scopes, server key restrictions (`allowedMailboxIds` ∪ `allowedDomains`), and local isolation rules (`allowed_addresses`, `allowed_domains`, `include_shared`). Distinct scope fingerprints never share state; pre-release buckets sharing an identical fingerprint reuse cursors/dedup records, while distinct prior buckets remain non-destructively isolated on disk. Uncollected items losing mailbox ownership move into `ParkedPending` (`4,000` offline cap); excess beyond `4,000` rolls back to per-address recoverable upstream state (`AddrRecovery`, folding any unfinished backfill lower bound, preserving original `Since` window, tracking exact verifiable `idRange` targets, and retrying missing IDs with bounded backoff while assuming upstream `/v1/messages` retention) without occupying active `PendingDelivery` slots or blocking healthy mailboxes.
- **Incremental Inbox sync & pure-memory delivery**: Combines `/v1/messages/wait` long-polling (undisturbed by unchanged metadata refreshes) with persisted paginated `/v1/messages?afterId=...` cursor compensation in background goroutines, while `connector.inbox.collect` and `connector.status` remain pure in-memory (zero network calls, zero disk writes). Because Persona Inbox has no per-message ACK RPC, the extension cannot observe host persistence and history promotion is strictly local bookkeeping offering only a bounded replay opportunity (`2,000` active `PendingDelivery` + `4,000` `ParkedPending` — neither expires before collection — plus `4,000` locally promoted `InboxItems` retained for `8` days after initial promotion `RetainedAt` or until exceeding `4,000` items; per-frame RPC responses are separately capped at `16 MiB` with single-item compaction and periodic history-priority frames after `2` consecutive 0-history turns), pausing cursor advancement on full/byte backpressure with wakeable backoff; promoted items evicted past `8` days or `4,000` items cannot be replayed without a host ACK.
- **Triage & security protection**: Ordinary and clean verified emails leave top-level `Tier` empty, provide non-empty `Context`, attach `triage_rules`, and set fallback `extra.rule_tier`; verification codes and sensitive link tokens are masked across subjects, previews, threads, Inbox titles/contexts, persisted caches, and background catalog calls (`include_verification` is forbidden in `catalog.call`). Missing sender auth (`auth=null`), failed auth, `risk.promptInjection`, or unavailable risk verdicts conservatively pin `fyi`.
- **On-demand attachment downloads**: `hpcmail_download_attachment` streams attachments into the extension's confined `attachments/` directory with filename sanitization, symlink checks, redirect refusal, and hard enforcement of `max_attachment_bytes` (1 KiB–25 MiB, default 10 MiB).

## Tools

| Tool | Description |
| --- | --- |
| `hpcmail_status` | Inspect account connectivity, granted API key scopes, server key restrictions, active isolation bounds, and sync cursor state. |
| `hpcmail_list_mailboxes` | List owned (and optionally shared) mailboxes allowed by the isolation allowlist with local `query`/`domain` filtering when `mailbox.read` is granted. |
| `hpcmail_list_messages` | List message summaries with cursor pagination, direction, date range, `unread_only`/`starred_only`/`has_code`/`has_attachments` filters, redacted subjects/previews, and budget-preserved `nextCursor`. |
| `hpcmail_search_messages` | Search messages by `query` (`/v1/messages?q=...`), `from`, `to`, `address`, `domain`, or `since`/`until` timestamp range within isolation bounds. |
| `hpcmail_read_message` | Read a single message's sanitized `extractedText` or body, authentication checks, risk signals, attachments, and optional thread context (`/v1/messages/{id}/thread`), masking verification secrets by default. |
| `hpcmail_download_attachment` | Download a specific attachment on demand into the extension's sandboxed `attachments/` directory up to `max_attachment_bytes`. |

## Local checks & packaging

From the repository root:

```bash
go -C extensions/hpc-mail test -v -race -count=1 ./...
python3 -I scripts/manifest.py check
scripts/package.sh hpc-mail
```
