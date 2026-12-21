# TRAELiteX (`traelitex`)

Syncs the user's own TRAE Lite (`lite.trae.cn`) into Persona: pinned project groups, Agent 1v1 conversations and
project groups into the knowledge base, Agents waiting on the owner into the Inbox, attachments on demand, and seven
read tools for the assistant. Three writes exist, each confirmed on the phone every time; a `/agent` channel lets the
owner talk to the assistant from a synced TRAE conversation.

- Extension id `traelitex` (`TRAELiteX`), connector `traelite` and channel `traelite`, extension protocol 1, Python
  3.9+ standard library only (`sqlite3`, `urllib`, `socket`/`ssl`); nothing to install.
- Read tools: `traelite_status`, `traelite_groups`, `traelite_messages`, `traelite_get_attachment`,
  `traelite_agents`, `traelite_pending`, `traelite_interrupt_card`.
- Write actions (`confirm_always: traelite_*`): `traelite_send_message`, `traelite_reply_message`,
  `traelite_respond_interrupt`. `actions.describe` reads the local cache only.
- Hub methods: `status`, `tools.*`, `actions.*`, `inbox.collect` / `inbox.settle` / `inbox.reply`,
  `archive.changes`, `thread.page`, `thread.media`, `archive.media`, `login.step` / `logout`, `channel.send` /
  `channel.typing`.
- Network: `config:base_url`, `frontier-lite.trae.cn` (realtime hints), `static.traecn.site` (attachment CDN); exact
  hosts, no wildcard.

## Setup

1. Configure `base_url` = `https://lite.trae.cn` (https only, no path or query).
2. Working in an organization space: set `organization_id` (sent as the `x-coze-account` header) and `enterprise_id`
   (sent in the conversation list). `__personal_account__` counts as empty.
3. Sign in: **Settings → Connectors → TRAELiteX**. `login_method` `auto` (default) and `qr` show a QR code first and
   fall back to the cookie form when it is unavailable or expires twice; `cookie` shows the form directly (paste the
   `Cookie` header of a signed-in `/api/` request). The cookie lives only in the hub's encrypted connector secret
   (v2: cookie, account id, display name, method, saved time); a successful answer that rotates it saves the new one,
   a 401 never does.

Other settings: `realtime_enabled` (Frontier hints, default on), `deeplink_mode` with
`deeplink_message_template` / `deeplink_card_template` (only levels verified on a real device), `agent_trigger_prefix`
(default `/agent`) and `agent_reply_suffix` (the mandatory AI marker), `workspace_id`, `project_group_ids`,
`group_scope`, `inbox_mode`, `history_backfill_days`, `message_retention_days`, `triage_rules`.

## How it syncs

All business calls are `POST` JSON with `agw-js-conv: str` and `x-coze-version: 3.5`, one at a time, 600–1200 ms
apart, redirects never followed. The 60 s polling rounds always remain active as fallback; realtime hints only trigger
targeted catch-up sooner.

| What | Endpoint | Cadence |
| --- | --- | --- |
| Pinned / Agents / projects partitions | `/api/bff/conversation/list_v35` | 60 s, projects 5 min |
| Session status, `at`, unread | `/api/coze_claw/conversation/mget` | 2 min, and per hint |
| Agents and their health | `/api/coze_claw/agent/list`, `agent/get_status` | 3 min |
| New / older messages | `/api/coze_claw/message/list` from the stored watermarks | each round, and per hint |
| Attachment URL (on request only) | `/api/coze_claw/resource/get_url` | per download |
| Writes (confirmed) | `/api/coze_claw/message/chat`, `/api/coze_claw/conversation/resume` | one POST per request id |

- **Realtime.** A pbbp2 WebSocket to `frontier-lite.trae.cn` carries hints only (supporting standard `HTTP_PROXY` /
  `HTTPS_PROXY` HTTP CONNECT tunneling when configured in a sandboxed hub): a whitelisted event for the account wakes a
  targeted round (`mget` + overlap `message/list` of the named conversations + pending snapshot). Three failed
  connections cool down to polling; a WS 401 only refreshes its key, a business 401 signs out and stops it.
  `status` reports `realtime`, `realtime_reason`, `realtime_event` and, after an event, `last_event` (date-time).
- **Identity.** The account id is `<space>|uid:<sha256(uid)[:16]>`; the raw UID is never stored or logged. A message
  sender whose id hashes to it becomes the verified own id for `/agent` and for `mine`; without it only an Agent 1v1
  conversation is trusted, project groups fail closed.
- **Messages and privacy.** Only readable messages are stored (thinking, tool calls and status events are dropped).
  Signed or image URLs and unsafe schemes are scrubbed from text and card questions before they reach SQLite;
  attachments keep a stable `ref` (`m:<message_id>:<key>`) while `file_uri` stays in a private table. A download
  re-signs through `get_url`, checks host, redirects, size and magic bytes, never sends the cookie to the CDN, and
  caches in `0600` files (TTL 24 h, LRU 128→96 MiB).
- **Writes and `/agent`.** Every write is claimed before its POST; an ambiguous result is kept as unknown and never
  sent again. A fresh live `/agent` from the owner (not ending with the AI marker) is handed to the assistant once;
  the answer is a quoted reply in the same conversation. Interrupt cards seen in `message/list` responses are kept as
  their questions and options only.
- **Deep links.** Default `deeplink_mode` is `conversation` (linking to the conversation/session). Message-level and
  card-level links are opt-in via `deeplink_message_template` and `deeplink_card_template` once verified on a real
  client; `url_precision` reports the actual precision.
- **Storage.** Data directory `0700`, SQLite `0600` with WAL and `secure_delete`, `user_version` 2. A 0.1.0 database
  is migrated in place and its old text scrubbed and vacuumed.

## Security and protocol notes

- Uses TRAE Lite's web protocol as the signed-in user rather than a public third-party open API. Review your
  organization's terms before using it with a work account.
- Session cookies stay in the hub's encrypted connector secret store (`connector.secrets.*`), are never written to
  SQLite or stderr logs, and are never forwarded to the attachment CDN host.
- All outbound writes require per-call phone confirmation (`confirm_always: ["traelite_*"]`).

## Tests

```bash
(cd extensions/traelitex && python3 -I -B -m unittest discover -s tests)
scripts/package.sh traelitex
```

The tests run against `tests/mock_server.py` (a synthetic TRAE Lite on `127.0.0.1`), a loopback RFC 6455 Frontier
server and a loopback CDN, all with synthetic data.
