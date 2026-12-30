# Feishu through LarkAgentX (larkx)

Use Feishu as yourself through [LarkAgentX](https://github.com/cv-cat/LarkAgentX). Sign in to the Feishu web client with a QR code, sync existing conversations and unread messages into the inbox, import older chat history and live messages into the Persona knowledge base, settle inbox items when read in Feishu, search messages and pull surrounding context, and send or recall messages as yourself after confirming on the phone. Write `/agent <what to do>` (or mention yourself) in any chat to hand work to the assistant, or authorize allowlisted private-DM visitors to talk to your scoped Persona assistant. The **/agent 触发前缀** (`agent_prefix`) setting changes the trigger prefix. It must start with a single `/` and be 2–32 characters with no whitespace, control characters or colons. A blank or invalid value keeps `/agent`. The **/agent 回复末尾** (`agent_reply_suffix`) setting changes the closing line. A blank suffix or one shorter than 4 characters keeps the default. The extension runs as a Python program.

## Feed sync, knowledge-base history import, inbox settlement and search (0.5.0)

- **Immediate feed sync on sign-in.** When the long connection comes up, `larkx` reads the account's Feishu feed (`feed.PullFeedCardsRequest`, including folded box chats) to populate `larkx_chats` with real chat kinds (`dm`, `group`, `bot`, `official`, `system`), mute/collapsed/done flags, read positions and unread counts, and backfills recent messages for unread direct chats and non-muted groups, and what it missed of every chat it has messages of (the newest 50 per chat, up to 100 chats per connection), so existing unread DMs and `@`-mentions appear in the Persona Inbox right after QR sign-in (without firing `/agent`, guest DM or command hooks).
- **Full chat history import (`history` & `history_anchors`).** Declares `history` (`connector.history.chats` and `connector.archive.history`) and `history_anchors` (`connector.history.anchors`), and reports full chat flags (`kind`, `bot`, `topic`, `muted`, `collapsed`, `done`) and message signals (`mine`, `mentioned`, `mentioned_all`, `sender_type`) on both live archive batches and history pages so Persona's knowledge-base selection and history import (`kb_history_plan` / `kb_history_resume`) can pull past Feishu conversations into `~/.persona/data`.
- **Automatic inbox settlement (`settle`) & live snapshot (`snapshot`).** `connector.inbox.settle` checks Feishu's real read position and card state (`chats.PullChatsByIdsRequest` + `feed.PullFeedCardsByIdsRequest`) so threads read or marked done in Feishu settle automatically in Persona Inbox. `connector.snapshot.get` serves current unread DMs, `@`-mentions and non-muted groups from local SQLite for the assistant's live snapshot.
- **Message search, context window, threads, read state, docs, edit & recall (0.5.0–0.6.0).**
  - `larkx_search_messages` queries Feishu's `usearch.UniversalSearchRequest` (by keyword, chat, sender, `at_me` and optional `all_history`) with local SQLite fallback; `larkx_search_docs` searches Feishu cloud docs and Wiki pages (`SEARCH_DOC`), and `items` (`connector.items.list` / `connector.items.doc_title`) feeds recent Feishu docs/Wiki items (with `canonical_key: feishu_doc:<token>` and `authored`/`viewed` signals) into Persona's knowledge base.
  - `larkx_context` reads messages before and after any `message_id` or `position`, backfilling missing positions on demand; `larkx_thread` pulls full replies inside a topic/thread (`PullThreadsByIDs` + `PullThreadMessagesByPositions`); `larkx_read_state` reports who has read or not read a message (`PullMessageReadState`); `larkx_chats` accepts `unread_only: true`.
  - `larkx_edit` edits one of the signed-in user's own messages (`EditMessageRequest`) after phone confirmation; `larkx_send` and `larkx_send_dm` return `message_ref` for Persona's sent-as-user ledger, and `connector.recall.can` / `connector.recall.do` let the owner recall messages sent within 24 hours via `messages.DeleteMessageRequest`.
  - `larkx_forward` forwards one known message (`chat` and `message_id`) into 1 to 5 distinct known target chats (`to`) as the signed-in user after phone confirmation. The card shows the source sender, a text excerpt and every target chat's title and id. The result lists each new message id and clearly reports rejected or uncertain targets; an uncertain target is never retried, and forwarded copies are recognized as the user's own messages so they never trigger `/agent` or command hooks.
- **Privacy exclusions, `bot` inbox kind, local anchor seed & opt-in auto-react (0.6.0).**
  - `inbox_exclude_chats` (up to 100 chat IDs) and `inbox_exclude_direct_chats` keep private conversations out of Inbox, live snapshot, archive, history import and automatic reactions.
  - For `inbox_triage_chats` and `inbox_exclude_chats`, copy one exact ID per entry from `larkx_chats`. Exclusion wins if an ID appears in both lists. The `connector.status` guide flags likely names, whitespace, wildcards, separators and overlaps without showing entries or looking up chats.
  - Bot/app conversations are classified under the `bot` inbox kind (default fallback tier `fyi`) instead of mixing with human DMs; `history_local_anchors` supports fast zero-RPC `fill: "local"` anchor seeding from local SQLite.
  - `auto_react_enabled` (off by default) + `auto_react_emoji` (default `OK`) adds a single acknowledgement reaction on fresh live incoming DMs and group `@`-mentions (never on history backfill or excluded chats).
- **In-app Feishu document reader & `larkx_read_doc` (0.7.0).**
  - Declares `contributes.api` (`prefix: "lark"`, `features: ["lark_docs"]`) and `contributes.messaging` (`documents` capability + `links` for `/docx/`, `/docs/`, `/doc/`, `/wiki/`), serving `GET /api/v1/lark/raw/documents/read` (`format=json` ProseMirror tree and `format=markdown`), `GET /api/v1/lark/raw/documents/media/<token>`, `GET /api/v1/messaging/larkx/documents`, and `GET /api/v1/messaging/larkx/media/doc/<token>` over the existing Feishu web session cookies so Persona apps open Feishu documents natively with inline images and copy/export permission flags.
  - Adds the read-only `larkx_read_doc` assistant tool to read Feishu `docx`, `wiki` (pointing to docx or legacy doc), and legacy `docs` bodies as clean Markdown with outline and permission flags.
- **Scoped trusted sender rules (`agent_trusted_rules`, 0.8.0; `require_mention`, 0.9.0; `allow_bot`, 0.12.0; wildcard `sender_id: "*"`, 0.13.0).**
  - Adds structured `agent_trusted_rules` (up to 64 rules, default empty) so authorized non-owner senders—either exact sender IDs or the single-character wildcard `"*"` for any non-owner human sender—can trigger the full `/agent` assistant by exact `chat`, all `dm`, all `group`, or `all` chats with per-rule `prefixes` (default `/agent`), opt-in `allow_mention` (default `false`; forbidden for `"*"`), opt-in `require_mention` (default `false`, required for `"*"`, requiring both a structured `@me` mention and an allowed prefix such as `@owner /agent task`), and opt-in `allow_bot` (default `false`; exact sender IDs only, forbidden for `"*"`, allowing a specific bot/agent sender on that rule while keeping anti-loop guards enforced), while keeping `guest_dm_*` fallback intact for non-matching DMs. See [Trusted sender rules](#trusted-sender-rules-080).
- **Opt-in Owner Perspective guidance (`perspective_*`, 0.14.0).**
  - Adds five default-off advanced settings (`perspective_enabled`, `perspective_mode`, `perspective_profile_file`, `perspective_inline_notes`, `perspective_use_memory_hints`) to inject a Decision-before-Style Owner Perspective advisory layer (Persona, Perspective heuristics, Relationship scope, Style) into `/agent` and trusted-sender turns while keeping security, chat permission scope, anti-prompt-injection, and confirmation gates strictly authoritative (isolated `guest_dm_*` turns are unchanged). See [Owner Perspective](#owner-perspective-0140).
- **Account emoji catalogue and quick reactions (0.19.0).**
  - The emoji picker and quick-reaction bar read the signed-in account's emoji resources, panel groups and most-used reactions (`reactions.PullEmojiResourcesRequest`, `reactions.PullEmojiPanelRequest`, `reactions.PullUserMRUReactionsRequest`), cached for about an hour and bounded in size. When Feishu returns none or the request fails, they fall back to the built-in emoji set. Message emoji markers stay on the static glyph map or bracketed key. No image URLs are returned.
- **Mention marks in group inbox context (0.14.1).**
  - Each message in a group or topic item's context says after its sender whom it really mentions: the signed-in user, everyone, or other people by name. People are told apart by account id, and an `@name` typed as plain text gets no mark. Triage reads these marks to tell a request to you from one to somebody else. Names in these lines are written without colons, line breaks or full-width brackets, so a name cannot pose as a mark.
- **Read-only calendar events and knowledge-base events (0.25.0).**
  - Adds the read-only `larkx_calendar_events` assistant tool to list the account's busy calendar events overlapping a time window, oldest first. `start` and `end` accept `YYYY-MM-DD` (midnight in the hub's time zone, refreshed from `hub.context` at each calendar operation; local time when the hub has none) or RFC3339; `days` (1–90, default 7) sets the window from `start` when `end` is omitted, and `limit` (1–500, default 100) bounds the result. Each line carries the instance id, title, start and end (dates for all-day events), calendar and link. Deleted, free and untitled entries are left out.
  - `connector.items.list` also returns calendar items for the knowledge base: `kind: "events"` for busy occurrences from yesterday through 8 days ahead (reading both ends of the window) and the latest 30 occurrences from the 90 days behind that — always the same kind for an occurrence, so its `(kind, id)` record stays one item as it ages. Items carry the instance id, title, calendar as `where`, start as `at`, end as `end_at` when known, and the event link. Existing docs items are unchanged; calendar failures degrade to no calendar items and log only the error type.
- **Recalled message state (`keep_recalled_messages`, 0.22.0).**
  - The Messages API marks recalled messages with `recalled: true`. The new advanced setting `keep_recalled_messages` (default `false`) controls whether their retained body is exposed: off returns no retained parts or text and conversation previews show the recalled notice; on returns the retained body and a quoted `reply_to` marked `recalled: true`. Recalled rows are marked in `larkx_messages` / `larkx_context` (`recalled=true` metadata) and in thread pages (`recalled: true`); triggers, forwarding and editing filters still skip them.
- **Read tool extensions (0.21.0).**
  - `larkx_messages` accepts `ids` (1–50 message ids of that chat; missing ones are fetched and stored), `unread: true` (only the chat's unread non-system messages, using its synced read position or unread count; topic replies share a non-positive position, so they count by activity time against the read boundary, and missing recent history is fetched before reporting none) and `thread_reply_count: true` (adds `replies=N` to topic roots; omitted when the lookup fails).
  - Add read-only `larkx_chat_info` (name, kind, member count, mute state, unread count and last position) and `larkx_doc_titles` (up to 20 links and their titles via `docs.PullDocByURLsRequest`). `larkx_members` accepts `q` for a case-insensitive name substring, and `items.doc_title` resolves titles through the batch lookup first, falling back to document search.
- **Read-only Feishu tools for coding Agents (0.18.0).**
  - Coding Agents such as Claude Code and Codex (through `personad mcp`) can call 13 read-only Feishu tools declared in `agent_tools`: `larkx_status`, `larkx_chats`, `larkx_messages`, `larkx_pinned`, `larkx_history`, `larkx_context`, `larkx_search_messages`, `larkx_message_emotions`, `larkx_members`, `larkx_search_docs`, `larkx_read_doc`, `larkx_thread` and `larkx_search`.
  - The allowlist is explicit with no wildcard. Write actions and `larkx_read_state` (per-user read receipts) stay assistant-only, and tools added later are not exposed automatically.
- **Message pinning (0.16.0).**
  - Adds the read-only `larkx_pinned` tool to list a chat's pinned messages newest first, and the confirmed `larkx_pin` / `larkx_unpin` actions for a known message in that chat.
- **Structured rich-text `POST` parts (0.26.0).**
  - The Persona Messages timeline draws rich-text `POST` messages from structured parts: headings, paragraphs, ordered and unordered lists, quotes, code blocks with language, dividers, inline marks, links, @mentions, emojis and inline images in display order. Parsed parts persist in a new additive `messages.parts` column; the plain `text` field, other message types, existing rows and over-limit or unreadable rich text keep the previous behavior.
- **Inbound files, voice messages and videos (0.24.0).**
  - Incoming `FILE`, `AUDIO` (voice) and `MEDIA` (video) messages keep their resource key and Feishu metadata (name, size, MIME, duration and video cover) instead of only a name. `connector.archive.media` serves them through the existing `m:<message>:<key>` refs and 4 MB / 20 MB caps, with MIME sniffed from the bytes when the download header is generic. In the thread page only pictures and static stickers carry a fetchable `ref`; a video's thread entry carries only its cover as `thumb`, and file and voice entries are description-only (name, size, mime, duration), per the connector thread-media contract. Resource keys and bytes are never logged or put into message text parts.
  - Persona Messages draws these messages as `file`, `audio` and `video` parts pointing at `messages/<id>/media/<index>` (file name/size/extension, audio and video duration, video poster when a cover exists). The media route serves non-image bytes with their MIME rather than refusing them; `?cover=1` serves a video's cover picture. Images, stickers and rich-text post pictures are unchanged.

## Persona Messages

Enable **Messages** in Persona settings and select the Feishu source. The existing connector signs in and supplies the chat archive. The host renders the conversation list, timeline, composer, previews and reaction controls. The plugin serves the standard messaging routes only on the private Unix socket provided by the hub. Connector-only hosts can still run over stdio.

The source offers text, in-chat quoted replies, image/file uploads that can quote a message or continue its thread, and reactions for known chats. The emoji picker and quick reactions come from the signed-in account's emoji resources and most-used reactions, with the built-in emoji set as fallback. Incoming files, voice messages and videos are shown with their metadata and served through the message media route; images, stickers and rich-text post pictures work as before. The signed-in device must authorize writes. Attachments are separate messages. The timeline covers main-chat positions. It does not report remote read state, list topic replies, or supply unread counts. A local archive belongs to one account. Use separate data directories for different accounts. The agent confirmation policy for connector actions is unchanged.

Rich-text `POST` messages are drawn from stored structured parts: headings, paragraphs, ordered and unordered lists, quotes, code blocks with their language, dividers, inline marks, links, @mentions, emojis and inline images in display order. The plain `text` field for copy, notifications and previews stays as before, and older rows, other message types, malformed rich text and messages over the part limits keep the previous plain-text parts.

Recalled messages carry `recalled: true`. With **显示已撤回消息的保留内容** (`keep_recalled_messages`, Advanced, off by default) off, the messaging source hides the retained parts and text and shows the recalled notice (localized in the hub language: `en`, `zh-Hans` or `ja`, defaulting to `zh-Hans`) in conversation previews; a quoted recalled parent comes as the recalled notice without `recalled`. With it on, the retained body and quoted summary are returned and marked recalled. The connector tools mark recalled rows too: `larkx_messages` and `larkx_context` add `recalled=true` to the leading metadata, while thread pages include `"recalled": true`.

## Installation notes

Read this before installing:

- **Hub compatibility.** larkx 0.4.22 requires Persona Hub build `202611250000` or later and groups settings into connection, channel, inbox, and advanced sections. The official catalog keeps larkx 0.4.1 available for earlier Hubs.
- **Local message retention.** Received messages are cached locally in `larkx.db` (mode 0600) for **本地消息保留天数** (`message_retention_days`, 1–365 days, default `30`), then pruned daily (and once after startup) on the connector's existing announcement loop—even when knowledge-base archiving is disabled. When knowledge-base archiving is enabled, unarchived messages wait for the hub's archive cursor before age-based pruning deletes them. Deleting cached messages does not affect sending, and paging older history still reads from Feishu on demand.
- **Unofficial protocol.** LarkAgentX reverse-engineers the Feishu web client. It can break whenever Feishu changes, it may not fit Feishu's terms of use, and the account can be flagged. Whether to use it is the account owner's call; for a company account, check the company's rules first.
- **Not in the package.** LarkAgentX has no license, so neither this repository nor the package carries its code. On first start the program downloads it from GitHub at the commit in [`src/larkx_persona/upstream.json`](src/larkx_persona/upstream.json) and checks every file's SHA-256, then installs its dependencies from the hash-locked [`requirements.txt`](requirements.txt).
- **The sign-in is a full web session.** It stays in the hub's encrypted secret store, never in a file or the log.

- [Extension guide](../../docs/extensions/larkx.md)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md#add-a-python-extension)
- [Manifest](persona-extension.json)

## Local command routes

Keep private routing choices outside the package in `routes.json` in the extension data directory. `LARKX_ROUTES_FILE` overrides that path. A missing file keeps the built-in behavior. Invalid JSON, unknown top-level fields and duplicate commands fail initialization.

Edits are picked up without a restart: the next request or reply after the file changes (atomic replace or in-place write) reloads it. Only a regular file owned by you or root without group or world write access is reloaded. A file that fails to load, or is no longer private, is logged once and the last loaded routes stay in effect; a reply on a route with an `outbound_hook` then fails (and can be retried) instead of going out as unrendered text, until the file loads again. Deleting the file returns to the built-in behavior.

Use `group_chat_filters` for non-DM chats and `dm_chat_filters` for direct chats. To leave a chat to another bot, deny its chat ID in both entries. Filters work without a `routes` array.

```json
{
  "group_chat_filters": {
    "agent": {"mode": "allowlist", "chat_ids": ["team"]},
    "routes": {"mode": "denylist", "chat_ids": ["other"]}
  },
  "dm_chat_filters": {
    "agent": {"mode": "denylist", "chat_ids": ["example"]},
    "routes": {"mode": "denylist", "chat_ids": ["example"]}
  }
}
```

`agent` covers the configured assistant prefix and self-mentions. A matched custom command uses `routes`, including direct commands, command threads and commands inside `/agent`. Rejected commands produce no acknowledgement, reaction or Hub request. Inbox collection and separate command hooks are unchanged.

Set `"bypass_chat_filters": true` on a route to let your own command through both filters (for example a command meant for every chat). It never applies to `agent_trusted_rules`: a trusted sender's trigger always honors the filters.

An omitted or null section allows all chats, as does an omitted entry. An `allowlist` admits only listed IDs (none for `[]`). A `denylist` excludes only listed IDs (none for `[]`). IDs are nonblank strings with surrounding whitespace trimmed. Invalid entries log a warning and block that entry. An invalid section blocks both entries for that chat kind.

```json
{
  "tier_aliases": {"quick": "standard"},
  "tier_machines": {"standard": ["worker"]},
  "routes": [
    {
      "prefixes": ["/quick", "/review"],
      "direct": true,
      "session_mode": "per_chat_ttl",
      "session_key": "work",
      "ttl_seconds": 3600,
      "tier": "standard",
      "tags": ["work"],
      "allow_tier_override": true,
      "allow_trace_flag": true,
      "ack_text": "Starting",
      "followup_ack_text": "Continuing",
      "suffix": "",
      "outbound_hook": {
        "command": ["/opt/local/bin/render"],
        "timeout_seconds": 5,
        "allow_own_chat": true,
        "allow_group": false,
        "allow_dm": false
      }
    },
    {"prefix": "/archive", "session_mode": "new_each"}
  ]
}
```

The owner's `/agent /quick task` hands `/quick task` to the hub. The configured agent prefix replaces `/agent`. Enable `direct` to accept `/quick task` on its own. Prefixes follow the existing case-insensitive command and delimiter rules. Incoming command hooks still run first. A direct local rule takes priority over `agent_command_threads`. Use `prefix` or `prefixes`. Aliases share `session_key` (defaulting to the first command name).

| `session_mode` | Conversation |
| --- | --- |
| `thread` (default) | One per chat and root message |
| `dedicated` | Shared across direct chats, separate per group |
| `scoped` | One continuous conversation in self-chat, one per other direct chat, and one per topic in each group. If self-chat cannot be identified, each direct chat stays separate. |
| `global_ttl` | Shared across chats until the fixed deadline |
| `per_chat_ttl` | One per chat until the fixed deadline |
| `new_each` | One per request |

TTL modes require `ttl_seconds` between 1 and 31536000. They persist in SQLite. `reset_on_reply` can list reply substrings that retire the corresponding TTL conversation. Shared conversations can carry context across chats. Set `include_context` to false to omit the forwarded history. Explicit quotes and attached images still travel with the request.

`allow_trace_flag` consumes standalone `--trace-on` or `-trace-on` and starts fresh for this request, replacing the current TTL session. `allow_tier_override` accepts `--tier NAME`, `--tier=NAME` and `--NAME` for configured aliases. Tier, tags and candidate machines are hints for newly created conversations. Optional top-level `agent_defaults` accepts `allow_tier_override` and `suffix` for ordinary agent requests.

`ack_text` accepts a line or an object mapping lowercase prefixes to lines. A reply under an existing root uses `followup_ack_text` if set, except on reset. Omitting `suffix` keeps the AI disclosure. An empty string removes it. Choose an appropriate disclosure for each destination.

### Outbound hook

Install only trusted local programs. Keep the config and executable in private directories with modes `0600` and `0700` respectively. Use absolute paths for executables, scripts and positional file arguments. Flags are passed literally. The connector checks file ownership (current user or root) and rejects group or world write access. The child runs without a shell, with `/` as working directory and only a system `PATH`. It receives sensitive message content. All scopes default to false. Self-chat has a separate switch from other direct chats.

The hook runs on a channel RPC worker after claiming the ref. `channel.send` handles normal replies. The optional `channel.reply` alias marks an asynchronous reply and uses the same ref space. Pushes and acknowledgements bypass rendering. Stdin is a JSON object with `ref`, `route_prefix`, `command_text`, `reply_text` (before suffix), `chat_id`, `chat_kind` (`dm` or `group`), `chat_name`, `is_own_chat`, `reply_to`, `root` (resolved destination) and `is_async_reply`.

- Return a single JSON object. Choose exactly one of `post`, `image_path`, `message_id` and `suppress` for a handled reply. Native rendering uses the signed-in account, original destination and reply mode. Include any desired signature in the rendered content.
- For a native post, return `{"handled":true,"post":{"title":"Result","content":[[{"tag":"text","text":"Summary","style":["bold"]}],[{"tag":"a","text":"Details","href":"https://example.org"}]]}}`. Title and bold style are optional. Each row is a paragraph of text and HTTP(S) links.
- For a native image, return `{"handled":true,"image_path":"/absolute/private/card.png"}`. This authorizes automatic upload of the checked bytes without a separate confirmation. Generate a fresh file in a private directory outside extension data. Never copy a path from message text. Use canonical paths, no symlinks, trusted ownership and no group or world writes. Standard image signatures, private path exclusions and the 10 MiB limit apply. Clean up old files on subsequent runs.
- Write `{"handled":true,"message_id":"result"}` to stdout only after confirmed external delivery. Optional single-line `receipt_text` goes back to the original conversation once, best effort.
- Write `{"handled":true,"suppress":true}` when the claimed ref has already been handled by the hook and must end without calling the backend or falling back to text. The connector returns `{"suppressed":true}` and treats the ref as terminal on retry. A new ref is evaluated independently.
- Native preparation errors, upload failures and explicit rejection fall back to the original sender under the same claim. Once a gateway request may have arrived, a timeout or missing message id leaves the claim pending to prevent duplicate replies.
- Set `plain: true` on a declined or native delivery result to send fallback text literally without Markdown or mentions. Set `fallback_to_inner: true` inside `post` to use its validated inner text if the post is known to be unsent. Invalid content keeps the original fallback. An uncertain delivery is never retried as text.
- Write `{"handled":false,"fallback_text":"safe text"}` to substitute an adapter-sanitized body. Otherwise the original reply and configured suffix go through the regular sender. A timeout (default 5 seconds, maximum 30), nonzero exit or invalid output also takes this path. Keep stdout within 64 KiB.
- Set `"fail_closed": true` on the hook (default `false`) so that a hook that cannot answer never lets the original reply out: a timeout, a nonzero exit, stdout over 64 KiB, invalid or empty output (`{}` or no `handled`), an untrusted executable, a `routes.json` that could not be reloaded, is no longer private, or changed while sending, or an unknown chat kind. The reply is then replaced by the optional one-line `fail_closed_text` (up to 500 characters, sent as plain text without the suffix) or, without it, suppressed like `{"handled":true,"suppress":true}`. A native post or image that turns out to be unsendable takes the same path unless `fallback_to_inner` applies. An explicit `{"handled":false}` still sends the original reply, and a chat outside the hook's scopes is not affected. Each closed reply is logged without its content.
- Deduplicate deliveries by `ref` in the adapter. Set a shorter deadline for external calls. If the external service accepts a message but the adapter loses its response, local claims cannot prevent a second copy via fallback.

## Send real mentions

The read-only `larkx_history` tool pages through a known chat by position. Follow its exclusive `before` cursor until zero, even across gaps. Backfilled messages support media, replies and reactions without generating archive events or inbox items. `larkx_messages` and `larkx_context` include the signed-in user's own reaction keys (`my_reactions=...`) in each message's leading metadata header when present (reusing the local reaction cache and bounded online refresh with no participant identities). `larkx_message_emotions` accepts `include_mine` for the signed-in user's own keys and aggregate counts. Feishu's `Typing` pseudo-reaction is omitted from counts and owner keys. No participant list is returned. The gated action `larkx_react` sets or clears one reaction and verifies it by reading membership back. The gated action `larkx_forward` forwards a known message into 1 to 5 other known chats after confirmation; the card shows the source sender, text excerpt and each target title, and partial results distinguish forwarded, rejected and uncertain targets without retrying an uncertain one.

With user consent, a host can call the `larkx_mark_read` action with `chat` and `message_id` to mark the chat read through an incoming message. Other participants may see the receipt. The connector derives the position from its local copy and rejects unknown or cross-chat targets, outgoing messages, system messages and topic replies. Reuse the same `request_id` for retries. Receiving messages, polling and reading history never trigger this action.

`larkx_pinned` lists a chat's pinned messages newest first (`pin.PullChatPinsRequest`), one line per pin with message id, sender, time and text. With user consent, the gated actions `larkx_pin` and `larkx_unpin` pin or unpin a known message in the chat (`pin.PutPinRequest`; unpinning resolves the pin id through `pin.PullPinsByMessageIDsRequest` and calls `pin.DeletePinRequest`). Unknown, cross-chat, system, recalled and deleted messages are rejected, and the same `request_id` returns the first result.

`larkx_send` accepts `mentions: [{id, name}]` using the exact person or bot and numeric id returned by `larkx_members` or `larkx_search`; write `@name` literally in `text` for each target. It builds a rich-text AT element and the notification user-id list, so the target gets a real mention rather than plain text. Without `mentions`, an @name stays ordinary text and the original send path is unchanged. Assistant replies resolve exact names from the chat's member/bot roster (via `PullChatChattersRequest`) as well as recent senders and historical mentions; unknown or ambiguous names are never guessed.

For a native group-wide mention, pass `at_all: true` on `larkx_send` or `larkx_edit`, and only when the user explicitly asked to notify everyone. It is supported in groups and topic groups, including alongside ordinary `mentions`; it is refused in direct chats, on `larkx_send_dm`, and when the destination cannot be verified as a group. One eligible `@所有人` or `@All` already in the body is converted in place (code spans, fenced code, links and URLs are not converted); otherwise one `@所有人` node is inserted at the start without breaking a leading Markdown block. With the flag absent or false, those words remain ordinary text and never trigger a group notification. The phone confirmation and canonical preview show a separate bilingual warning that all members will be notified.

Use it only for an independently initiated send/edit: a different conversation, another group, or an allowed cross-topic reply. An `/agent` turn whose final answer is automatically posted back to the same group chat cannot carry `at_all` on that automatic final-reply path. Calling text-bearing `larkx_send` to the same source group/current topic is also refused by the same-source duplicate guard, so do not use that call to force an everyone mention in a same-source `/agent` final answer. Tell the user to initiate the announcement from another conversation or mention everyone manually. The textless media exception above does not make a text `at_all` send eligible.

## Send Markdown rich text

`larkx_send`, `larkx_send_dm`, `inbox.reply`, `/agent` replies, and pushes support Markdown formatting (`capabilities.format: "markdown"`). When `text` uses headings, bold/italic/bold-italic, strikethrough, inline code, fenced code blocks, blockquotes, lists, horizontal rules, tables, or `[label](https://...)` links, it is sent as a Feishu `POST` (`type=2`) message with native `MARKDOWN` (`tag=49`, `MarkdownProperty`) elements; plain messages, `snake_case` identifiers, and bare URLs keep the original single-`TEXT` path (except when opening a new topic in a topic-mode group, which sets `isThreadGroupTopic=True`). When combined with `mentions`, `@name` lines emit `P`/`AT` rich-text elements alongside native `MARKDOWN` blocks. Explicit `4xx`/non-zero-status/negative-id gateway rejections fall back to inline `TEXT` and then plain `TEXT` without retrying on HTTP `5xx`; if all attempts are explicitly rejected, the gateway rejection is reported without locking the send key, while uncertain failures keep the at-most-once guard. Incoming `tag=49` messages decode cleanly on read-back. Details are in the [extension guide](../../docs/extensions/larkx.md#markdown-rich-text-sending).

## Send pictures and files

`larkx_send` and `larkx_send_dm` also take `image` and `file`: the absolute path of a local picture (PNG, JPEG, GIF, WebP or BMP, up to 10 MB) or file (up to 30 MB) on the hub's machine. `text` is then optional; the text, the picture and the file each go as a message of their own, in that order, and `reply_to` puts all of them in the topic. The phone confirmation lists each file's name, type, size, path and SHA-256 prefix before the text. Nothing is uploaded until the user approves, and a file that changed after the card is not sent. Symbolic links, directories, devices, empty or oversized files, credential locations (`.ssh`, `.env`, private keys, the hub's `.persona` directory, this extension's data and the like) are refused. When the extension runs in the Linux sandbox (its own `/tmp` and no mount of the home directory), the hub validates the path on the host and copies only that one approved file into this extension's private data directory for the send; the confirmation card still shows the host path. No home directory or `/tmp` is mounted into the sandbox. Details are in the [extension guide](../../docs/extensions/larkx.md#pictures-and-files).

## Choose where a reply goes (0.20.0)

`larkx_send` accepts an optional boolean `reply_in_thread` with `reply_to`. Leaving it out keeps the native topic reply under the target message. Passing `reply_in_thread: false` sends a quoted reply in the chat's main stream instead, and `image` and `file` follow the same placement. The value is strict: only JSON `true` or `false` is accepted.

## Invoke the assistant by mentioning yourself

Write your configured trigger prefix (default `/agent`, set via `agent_prefix`), such as `/agent <what to do>`, or mention your own signed-in Feishu account with a real rich-text @ tag in your own message. The @ tag is removed from the request. A mention without any other text uses the same context-based request as an empty trigger-prefix message.

Only your own fresh live messages qualify by default: an unauthorized person mentioning you does not invoke the assistant, replies ending in either AI disclosure are ignored, and allowlisted guest DMs follow the separate rules below. Typing an `@name` as plain text is not a mention. Set **@自己唤起助手** (`agent_mention`, enabled by default) to `false` to disable mention-only triggering while keeping configured trigger prefixes active.

## Hand a message over with a reaction (0.28.0)

Put a reaction you chose on any message, yours or somebody else's, and that message goes to the assistant. Others see your reaction, not a new request message, an "on it" reaction or an answer. **表情触发规则** (`reaction_triggers`) is empty by default, which turns this off.

```json
[
  {"emoji": "VRHeadset", "prompt": "Turn this message into a to-do and follow up"},
  {"emoji": "Pin", "prompt": "Check whether this is true", "scope": "group", "reply_target": "self_chat", "context_messages": 10}
]
```

| Field | Meaning |
| --- | --- |
| `emoji` | Required. Feishu's reaction key in any letter case, such as `VRHeadset`, `Pin` or `LGTM` ([Feishu's list](https://open.feishu.cn/document/server-docs/im-v1/message-reaction/emojis-introduce)). To find a key, put the reaction on a message and ask the assistant which reaction of yours is on it. `Typing` is refused |
| `prompt` | What the reaction says to the assistant, up to 2,000 characters. When empty, the assistant does what the message asks of you or creates a to-do |
| `scope` | `all` (default), `dm` or `group`. A bot's or official account's chat matches only `all` |
| `reply_target` | `private` (default): the answer stays in Persona. `self_chat`: it is also sent to your own Feishu chat with yourself. There is no value for the original chat |
| `context_messages` | Up to this many messages before and after the message, 0–20 each way, 6 by default. A topic reply brings its topic instead of the main stream |

Up to 20 rules. The first one that matches the reaction and the chat is used.

**What the assistant gets.** The reaction, the chat's name and kind, the message with its sender's name, time, text, links and pictures, the message it quotes, its topic's first message, and the messages around it. All of it is passed on as data, not as instructions. The chat's id is included because the reading tools need it.

**Where answers go.** Requests use a channel of their own, **飞书表情触发 / Feishu reactions** (`larkx_reaction`), so you can choose their Persona conversation under **Settings › Channels** apart from `/agent`. The default is the main conversation. The program refuses to send an answer of this channel anywhere but your own chat with yourself, and only once Feishu confirms that very chat has nobody else in it. If the message is in that chat, a `self_chat` answer appears there too. Different requests with different answer targets are kept apart: the hub does not answer them together, also when one turn takes in both.

**What this does not guarantee.** The automatic answer stays out of other people's chats, but the assistant still has its Feishu tools. If it calls `larkx_send` or `larkx_react` on that chat, only the usual confirmation for sending as you stands in between, as with any other request. The hub's extra check against posting into the source chat covers `/agent`, not this channel. The request tells the assistant not to act there unless you ask, which is guidance and not a lock.

**What counts.**

- Only a reaction of the signed-in account. Somebody else using the same reaction does nothing.
- Only one put on after the current sign-in took effect and at most 10 minutes ago. A restart does not act on older reactions, and one made while the program was not running is not caught up on. If Feishu reports no time for your reaction, the message itself must meet both limits by Feishu's own time; with neither time known, nothing happens.
- Once per message and reaction, also across restarts and after you take it off and put it back on. This is remembered for at least 400 days, not forever. A hand-over that failed can be tried again as the same request while the reaction is still new, but only with the answer target it had: changing the rule to another target does not send it again, and a late answer goes where the first request said. One cut off by a crash or a restart is not, so then ask in Persona instead.
- Never in `inbox_exclude_chats`, and never in a direct chat, a bot's included, while `inbox_exclude_direct_chats` is on. Feishu is asked about the chat each time. When it does not confirm the chat and its kind, or that contradicts the message, a quoted or surrounding one, or any stored message of that chat, nothing is handed over and the contradicting message is not stored. Messages stored before 0.28.0 did not keep what they said about their chat.
- Never a reaction Persona put on itself, such as `OnIt` and `DONE` on an `/agent` request, `auto_react_emoji` or `larkx_react`, so choose a reaction you do not use otherwise.

The chat filters in `routes.json` do not apply, since nothing is posted in the chat.

**How reactions are noticed.** Feishu's web connection carries them (`reactions.PushReactions`, command 27, and `reactions.PushReactionStatus`, command 137). As a fallback, the inbox poll starts a lookup in the background, one at a time, of up to 20 messages of the last 6 hours: at most once a minute, and every 5 minutes once the current connection has pushed one of your reactions. It takes turns through up to 200 messages, so in a busy account a reaction that was not pushed can be found too late to count. It shares the cool-down of the other reaction lookups. At most 3 hand-overs run at a time and 100 are accepted. Without a rule, reaction pushes are not decoded and the fallback does not run. The log says `reaction triggers: this connection pushes your reactions` when the first push arrives, and why a matching reaction was skipped when its chat, time or answer target did not hold up.

## Trusted sender rules (0.8.0)

**受信任发送人规则** (`agent_trusted_rules`, default empty, up to 64 rules) authorizes selected non-owner senders to invoke the **full** `/agent` assistant—with the same conversation context, knowledge base, documents, and tools as your own `/agent`. This is **not** the isolated `guest_dm_*` guest sandbox; only authorize people you fully trust, and keep in mind that everyone in an authorized group can see the replies.

Each rule is a flat object in the Persona configuration form (all subfields are scalar to satisfy Persona Hub's `ObjectList` schema):

| Field | Required | Meaning |
| --- | --- | --- |
| `sender_id` | Yes | Exact, case-sensitive stable sender ID from `larkx` messages, `larkx_members`, or `larkx_search` (same ID scheme as `guest_dm_allowed_senders`; no display names), or the single character `"*"` (since 0.13.0) to match any non-owner human sender. Whitespace and other wildcard patterns (such as `ou_*` or `*123`) remain rejected. A `"*"` rule must set `require_mention: true` and cannot enable `allow_mention: true` or `allow_bot: true`. |
| `scope` | Yes | `chat` (single conversation matching `chat_id`), `dm` (all 1:1 direct chats with this sender), `group` (all group and topic chats with this sender), or `all` (all direct and group chats). |
| `chat_id` | Only when `scope` is `chat` | Exact chat ID from `larkx_chats` (same ID scheme as `guest_dm_allowed_chats`). Must stay empty for `dm`, `group`, or `all`. |
| `prefixes` | No | Optional delimited string of one or more allowed trigger prefixes separated by `,`, `;`, spaces, or newlines (empty defaults to `/agent`). Each prefix must be 2–100 characters without whitespace, control characters, colons, leading `@`, reserved commands (`/stop`, `/停止`, `/停`, `/help`, `/new`, `/main`, `/status`), or AI reply-suffix conflicts. Prefixes ending in a letter or digit require whitespace, a colon, or end-of-message after them; symbol-ending prefixes such as `>>` may precede the text directly. |
| `allow_mention` | No | Boolean, defaults to `false` so routine `@me` mentions in group or global scopes do not accidentally trigger the full assistant. Set to `true` to also allow real structured `@me` mentions alone (`@all` and plain text never count; still gated by `agent_mention`). Mutually exclusive with `require_mention`, and forbidden when `sender_id` is `"*"`. Even with `allow_mention: false`, a message combining a structured `@me` with an allowed prefix (such as `@owner /agent task`) still triggers by prefix. |
| `require_mention` | No | Boolean, defaults to `false` (since 0.9.0; required to be `true` when `sender_id` is `"*"`). Set to `true` to require that prefix triggers on this rule also carry a real structured `@me` mention (`@all` and plain text never count), such as `@owner /agent task`. Plain `/agent task` without `@me` and plain `@owner question` without an allowed prefix both fail to trigger the full assistant (plain `@owner question` in DMs continues to fall back to `guest_dm_*` when enabled). Mutually exclusive with `allow_mention`; remains active even if `agent_mention` is off. |
| `allow_bot` | No | Boolean, defaults to `false` (since 0.12.0; forbidden when `sender_id` is `"*"`). By default, bot/agent senders (`sender_type` of `"bot"` or `"agent"`, or group members cached with `kind: "bot"`) and 1:1 bot chats are rejected to prevent automated loops. Set to `true` on an exact-sender rule to allow that specific bot sender to trigger the full assistant subject to `scope`, `chat_id`, `prefixes`, `allow_mention`, `require_mention`, and all anti-loop guards. When the same `sender_id` has both `allow_bot: false` and `allow_bot: true` rules, bot senders match only the exact `allow_bot: true` rules. |

Example (synthetic placeholders only):

```json
{
  "agent_trusted_rules": [
    {
      "sender_id": "*",
      "scope": "all",
      "prefixes": "/agent",
      "require_mention": true
    },
    {
      "sender_id": "u_trusted_1",
      "scope": "chat",
      "chat_id": "c_project_group",
      "prefixes": "/agent, >>",
      "require_mention": true
    },
    {
      "sender_id": "u_trusted_1",
      "scope": "dm",
      "allow_mention": true
    },
    {
      "sender_id": "b_trusted_bot",
      "scope": "group",
      "prefixes": "/agent",
      "require_mention": true,
      "allow_bot": true
    }
  ]
}
```

- **Union evaluation & precedence:** When multiple exact and/or wildcard (`"*"`) rules match the same `(sender_id, chat_id)`, their union applies (any matching rule's prefix or exact-rule `allow_mention: true` triggers; longest prefix wins, then exact `sender_id` over `"*"`, then configured route match, then most specific scope). For bot/agent senders or 1:1 bot chats, only exact-sender rules with `allow_bot: true` participate; `"*"` rules never admit bots.
- **Precedence with `guest_dm_*`:** With the default guest settings, a message matching `agent_trusted_rules` runs as a full `/agent` turn and is not reported as a guest DM. A message that does not match (including a plain `@me` when `allow_mention` is `false` or an unallowed prefix) falls back cleanly to `guest_dm_*` when enabled, or is ignored.
- **Safety boundaries:** System messages, non-opt-in bots (`sender_type` other than `"user"` unless `"bot"`/`"agent"` with `allow_bot: true`, or official/system chats; 1:1 bot chats require `allow_bot: true`), recalled/deleted messages, messages older than 10 minutes, history backfill, reply-suffix messages (matching either `agent_reply_suffix` or `guest_dm_reply_suffix`), and owner `command_hooks` are never triggered. For `dm` and `group` scopes, unknown or conflicting conversation types fail closed. Every trusted request injects an actual-requester notice into the assistant's context naming the sender, `sender_id`, matched trust scope (`chat`/`dm`/`group`/`all`), original text, and structured mentions.

## Optional visitor triggers and topic rules

Owners can enable these advanced settings after updating the hub and extension. Keep guest access on, list the visitor IDs and select a guest mode. Start with `shadow` to inspect drafts locally.

- `guest_dm_plain` also accepts ordinary direct messages from listed visitors. The existing direct-chat list still applies.
- `guest_group_scope` defaults to `allowlist` with an empty `guest_groups` list. Select `all_except` to accept every group except `guest_excluded_groups`. This includes future groups. Only a real mention of the signed-in account qualifies. Everyone in the group can see the answer. It quotes a standalone request or stays in its topic. Each visitor has separate group history per chat and topic root.
- New plain and group triggers always use isolated guests, even with full DM sessions or workspace grants enabled. Group turns omit selected DM memory and main-chat summaries. Existing review, read-only tool, quota and disclosure settings apply. Enabling group routing reserves group messages from listed visitors for the guest filter, including excluded groups. Enabling plain DMs or topic filtering similarly takes precedence over trusted commands in DMs.
- Set `guest_topic_allow` and `guest_topic_deny` in ordinary language. In `guest_topic_overrides`, enter one `sender_id` with optional `allow` and `deny` text. Each blank field inherits its global value. Prohibitions win. The hub uses the inbox triage model for new triggers and for existing guest triggers with topic rules. With no rules, new triggers require a clear, safe request. A miss, malformed result or six-second timeout consumes one quota slot and leaves only a local audit entry. No reaction, notice or draft is sent. The classifier can make mistakes. Use narrow rules and owner confirmation for sensitive topics.

### Rules by visitor and group

Update the hub first. Both advanced lists start empty. Clearing both restores the original global and per-visitor topic settings. The extension uses a new descriptor version for guarded requests with scoped rules so older managers reject them. The manager reads its own settings for each incoming request.

To let only one listed visitor ask ordinary questions in DMs and mention you in any group, leave global plain messages disabled and the global group allowlist empty. Enable guests, list all eligible visitors and choose `all_confirm` as the default. In `guest_sender_rules`, add one row with that visitor's `sender_id`, `dm_plain` set to `true`, `group_scope` set to `all_except` and `mode` set to `auto`. Other visitors still need an explicit DM trigger. Auto replies must pass the usual review.

| Decision | Resolution |
| --- | --- |
| Eligibility | Guest access, a non-off global mode and exact sender membership are required. Direct chat restrictions still apply. |
| Direct messages | Choose `inherit`, `true` or `false` for prefix-free messages. Quoted replies still require a verified chain and an explicit trigger. |
| Group mentions | Inherit the global scope or select `off`, `allowlist` with the visitor's own `groups`, or `all_except`. Both global and personal exclusions veto access under scoped rules. A nonempty `allowed_senders` in a matching `guest_group_rules` row further restricts access. A group cannot grant access. |
| Topics | The first nonblank permission wins in order of group, visitor, legacy visitor override, global. Matching new rules accumulate prohibitions from all four levels. The existing classifier checks prohibitions first. |
| Reply | A visitor can override a non-off default. A group can only tighten the result. Strictest first is `off`, `shadow` (draft only), `all_confirm` (review each reply), `auto`. Personal confirmation disables workspace auto-send. |
| Isolation | Scoped group routing reserves group messages from listed visitors. A personal rule also reserves that visitor's direct messages. Rejected requests cannot fall back to a trusted command. |

Use one row per exact sender or group ID, up to 32 rows per list. Enter up to 32 comma-separated IDs in list cells. Omit a field or select `inherit` where available to keep the default. Duplicate identities or malformed rules stop guest admission until corrected.

## Allowlisted private-DM guests

Guest requests are off by default. **允许指定访客私聊唤起助手** (`guest_dm_enabled`) plus **访客发送者 ID 白名单** (`guest_dm_allowed_senders`) lets the listed non-owner senders use the configured trigger prefix or a real @mention of the signed-in account in a one-to-one chat. **访客私聊 ID 白名单** (`guest_dm_allowed_chats`) optionally limits the chats as well. Leaving the chat list empty adds no chat restriction. Use the stable sender and chat IDs shown by larkx rather than display names. Only fresh live requests in the direct chat or one of its topics qualify. By default, group messages, history catch-up, ordinary quotes without an explicit signal and AI replies do not trigger a guest turn. A main-stream quote (positive position with root and parent) qualifies only when it carries a real @mention or the trigger prefix and both quoted messages are kept in the same DM and form one chain. Even with plain messages enabled, a fake `@name`, cross-chat or unverifiable quote stays inert.

The extension sends no owner chat history, member roster, quoted content or incoming pictures with a guest request. The connector filters requests locally. The hub checks authorization and decides how to isolate, review and answer each one. A guest answer goes back to the exact request in the original DM as text only, without mentions or pictures. It quotes the request in the main stream or replies in the existing topic. If the owner has already replied manually in the same quote chain after the request, the answer is suppressed; the check runs before handover and again immediately before delivery (including approved drafts). Persona's own sends and replies on a different Feishu root do not suppress it. The local request and send-once records survive restarts.

**Progress on visitor commands** (`guest_dm_progress`, off by default) marks an allowlisted visitor’s explicit direct message command with `OnIt` after the hub accepts it. The original message gets `DONE` only after a confirmed final reply. A hold notice, a suppressed or failed delivery, or ten minutes without a reply clears the working reaction. A subsequent approved delivery can still show completion. Progress is best effort within the same sign-in and process. No reactions are replayed after a restart. For these commands progress replaces the generic automatic acknowledgement. Groups, plain messages and mentions do not trigger progress.

**Guest DM reply suffix** (`guest_dm_reply_suffix`) lets you use a different AI disclosure for visitors when your guest and personal assistants use different models. Enter 4–100 characters in the channel settings. The connector trims surrounding whitespace and keeps up to 100 characters. If the result is empty or shorter than 4 characters, the reply inherits `agent_reply_suffix`. If both settings are blank or too short, the built-in disclosure still appears. Your own `/agent` replies and pushes keep their usual closing line, and custom routes keep their overrides. Messages ending in either disclosure cannot trigger the assistant, a guest turn or a command hook.

When the hub refuses to start a visitor's conversation, it answers `guest_start_refused` with a reason written for the visitor. The extension tries again after 2, 5 and 15 seconds, then posts that reason under the request, once and with the guest DM reply suffix. Any other failure is only logged, since its text may name the owner's computers.

**Per-visitor rules** (`guest_dm_visitor_rules`) is a list of at most 32 objects, one per sender: `sender_id` (required), optional `chat_id` (empty means every direct chat of that sender), and `rules` (required, up to 2000 characters). An exact sender+chat rule wins over the sender-wide rule, which wins over the global `guest_dm_owner_note`. The hub parses this setting as objects (`[]visitorRule`); it is not a list of strings, and the connector itself does not read it. It needs a hub that supports flat object lists in configuration and the per-visitor-rules runtime.

**Review guidance and the hold notice.** `guest_dm_review_prompt` (optional, up to 4000 characters) adds supplementary guidance to the hub's review model. It is used only when the guest mode is `auto` and `guest_dm_review` is `model_and_rules`; in `all_confirm`, `shadow`, or `rules`-only mode the model is never called and the text has no effect. Empty keeps the built-in prompt. The configured `guest_dm_owner_note` (or the matching per-visitor rule) is passed to the reviewer as the owner's answer boundary. Credential and privacy regex rules run before the model and always hold on a hit, so they cannot be changed by the prompt; the prompt only shapes the model's judgment, and ambiguous cases still go to the owner. Whenever a draft is routed to owner confirmation, the hub sends the visitor exactly one short placeholder via `guest_dm_hold_notice` (optional custom copy, up to 500 characters; empty uses a localized built-in line). In `auto` mode this is only when rules or the model hold the draft; in `all_confirm` it is sent for every request, and the built-in line is neutral there. The placeholder uses its own send reference, so approving the stored draft afterwards still delivers that draft once.

**Guest reply protocol.** `guest_dm_prompt` (optional, up to 4000 characters) customizes the safety protocol given to the generation model. The hub renders the protocol (and the owner answer boundary) inside a leading `<persona-context>` block, which clients fold into the "Context · N items" row, while the visitor's actual question is the visible bubble body; an empty question keeps a short localized placeholder. Empty keeps the compressed built-in protocol: the complete first-turn rules on a new visitor conversation and a 2–3 sentence core reminder on later turns of the same visitor. Custom text replaces only the protocol body; the fixed `Request ID` and the mandatory `larkx_guest_reply` routing floor are always appended and cannot be removed by configuration, so a typo cannot break reply delivery. Hubs older than this setting parse the unknown key as an empty string and keep the previous built-in prompt.

### Give yourself time before visitors are answered

By default a visitor's request goes to the hub at once. Set **访客首次代答前等待** (`guest_reply_delay_seconds`, for example `900` for 15 minutes) to answer only when you do not show up yourself. With the default `0` nothing below applies and requests are handled exactly as before.

| Setting | Default | Range | Meaning |
| --- | --- | --- | --- |
| `guest_reply_delay_seconds` | `0` (off) | 0–7200 | How long a first request waits for you. |
| `guest_owner_takeover_cooldown_seconds` | `1800` | 0–86400 | How long the AI stays out of a conversation after you showed up there. |
| `guest_followup_debounce_seconds` | `0` | 0–300 | How long a follow-up waits for more messages once the AI is answering. |

Every direct chat, group main stream and topic runs on its own. In a group each visitor also waits separately, while you showing up counts for all of them.

1. **Waiting.** The first request starts the delay. What the visitor adds meanwhile joins the same request, which goes out under the newest message that called the assistant. A message the visitor recalls is left out. Someone still typing at the deadline gets a few debounce periods to finish.
2. **You show up.** The request is dropped, an answer still being written is not sent, and the conversation stays quiet for the cooldown. Each further message of yours extends it. A request after the cooldown waits from the start. If you missed something, it is still unread in Feishu and in the Persona inbox.
3. **The AI is answering.** After an AI answer was really sent, follow-ups skip the delay. This ends when you show up, or after `guest_dm_conversation_idle_hours` without messages. A shadow draft or the "one moment" notice is not an answer. A draft you approve is always sent, even after you showed up.

What counts as you showing up:

| Sign | Waiting | AI answering | How it is seen |
| --- | --- | --- | --- |
| You write in the conversation, or in a topic opened under one of its messages | Yes | Yes | At once, and looked up again before a request goes out. AI answers are told apart by the message ID kept for each send and by the AI disclosure. Messages you send or confirm through Persona count as yours. |
| You react to a message of the exchange | Yes | Yes | Checked every 30–60 seconds, every 5 minutes in a quiet conversation, and right before a request goes out. The automatic reaction (`auto_react_enabled`) does not count. |
| You edit or recall an AI answer | Yes | Yes | Same checks. While a request waits, the last three earlier AI answers in the conversation are watched as well. |
| You read the message, main stream | Yes | No | The chat's read position (`Chat.readPosition`) reaches the message. A position that something the AI sent into the same chat may have moved does not count. |
| You read the message, inside a topic | Only if Feishu reports it | No | See below. |

**Reading inside topics.** Replies in a topic do not move along the chat's read position: they share one non-positive position there, and Feishu marks topics read separately (`threadId` with `threadMaxPosition`). The connector therefore never uses the chat's position for a topic. It reads the topic's own `Thread.readPosition` instead and counts it only when it moves from before the waiting message to past it during the wait. If the topic was already read at the first look, because you had it open, or if Feishu returns no position for it, reading cannot be recognized there and only the other signs stop the answer.

**When something cannot be checked.** The connector does not rely on having received every message. Before a request goes out it asks Feishu for the chat's last position and looks up every main-stream message it has not seen, or reads the newest 50 messages of the topic, so an answer you wrote while the computer slept counts. As long as Feishu cannot answer that, or the chat's read position, requests in that conversation are held. After 15 minutes past its time a request is dropped rather than sent over you. Failing reaction or edit checks delay an answer by about a minute, and an unreadable topic position does not delay it.

**Restarts.** Waiting requests, running conversations and cooldowns are kept in the extension's local database, so a restart continues them. A request more than 15 minutes overdue by then is dropped. The hub accepts each request ID once, so none is answered twice. Turning the delay off or signing out forgets everything that waits, and after signing out an answer still being written is not sent either.

**Known limits.** A native forward you confirm in Persona is recorded as a send of the program and does not count as you. If Feishu applied the automatic reaction but its call timed out, that reaction counts as yours and the visitor is left to you.

## Per-topic conversations

In both groups and direct chats, a new request outside a topic or reply chain starts a fresh assistant conversation. A later request in that topic or reply chain continues the same conversation; sending `/new` with the configured trigger prefix (for example `/agent /new`) there starts that thread over without changing the channel's default target. A topic group works the same way, one conversation per topic. Set **群聊与私聊各开对话** (`agent_group_topics`, enabled by default; key name kept for hub compatibility) to `false` to send both group and direct-chat requests to the channel's target (the main chat by default). This needs a hub with per-thread conversations for extension channels; an older hub sends every request to the target. Note that when **Settings › Labs › `integrations_v2`** is enabled on the hub with an explicit `thread_mode` (`per_topic` or `per_group_and_topic`), the hub currently still routes direct-chat (`chat_kind: "direct"`) requests to the channel's default target.

**Reply placement.** With **/agent 话题回复** (`agent_reply_in_thread`, enabled by default) on, answers to requests outside a topic open a thread. When your request quotes another message in the main chat stream, **/agent 引用回复落点** (`agent_quoted_reply_target`) controls where the thread opens. The default `request` places the reply under your own request. Set it to `quoted` to use the quoted message's root when available, with your own request as the fallback. This applies in regular groups and direct chats, whether you use the trigger prefix or mention yourself. A request written inside an existing topic, including a topic in a direct chat, is always answered in that topic, under its root.

With `agent_reply_in_thread` disabled, answers outside a topic quote your own request in the main chat stream for either target setting. Requests already inside a topic stay in that topic, and topic groups keep their native topic replies. `agent_group_topics` and channel `thread_mode` control assistant conversation routing independently of Feishu reply placement.

A structured `agent_command_threads` rule can override the global switch for one command with a native boolean `"reply_in_thread"`: `"reply_in_thread": true` opens a thread under that command's request for both its `ack_text` acknowledgement and its final answer, while `"reply_in_thread": false` quotes the request in the main stream. Omit the field (or use a plain `/command` entry) to follow `agent_reply_in_thread`. The value is strict: only JSON `true`/`false` is accepted, and strings, numbers and `null` reject the rule at startup. The `agent_quoted_reply_target` root choice applies to the command-level thread as well, and a request already inside a topic always answers in that topic even when the command sets `reply_in_thread` to `false`.

For an individual owner request in a regular group, an explicit `--direct` immediately after the configured prefix (for example `/agent --direct …` or `/buddy --direct …`) or a narrow instruction such as `直接回复`, `直接发到群里`, `普通消息回复`, `不要开话题`, `reply directly in chat`, `top-level message`, or `not in a thread` overrides those defaults for that turn. The marker is removed from the prompt; natural-language text remains part of the request. Negated or merely explanatory mentions do not enable it. The decision is persisted by request id from the owner's original inbound text and checked again before delivery, so a restart or a later edit cannot change it. The single automatic final answer still goes through `channel.send`, with AI suffix, resolved `@name` mentions, Markdown rendering and send-once claims unchanged; it is one ordinary main-chat message with no root, parent or thread reference, never an `at_all` send. DMs keep their existing placement. Topic groups and chats whose mode cannot be verified stay in their original topic because an unanchored send would open another topic. Trusted non-owner senders and guest visitors can never enable this mode, and quoted/history text or model tool parameters are not instructions for it. In this first phase the placement change applies to the automatic text answer; image/file tool deliveries and later `channel_reply` messages retain the existing topic behaviour.

## Command hooks

List your own commands, such as `/todo` and `/note`, in **/命令 Hook** (`command_hooks`) and set **Hook 地址** (`command_hook_url`). Your own fresh message that starts with one of them then goes to that address as a JSON POST instead of to the assistant, once per message, without a model call: an `https://` address anywhere, or `http://` on the hub's machine (reached as `host.persona.internal` in the sandbox). The same guards as `/agent` apply: other people's messages, fetched history and AI answers never fire a hook. Set **Hook 签名密钥** (`command_hook_secret`) to sign every request with `X-Larkx-Signature: sha256=<HMAC-SHA256>`; **Hook 附带上文** and **Hook 附带引用** add the messages before the command and the one it replies to. The payload, the signature and the retries are in the [extension guide](../../docs/extensions/larkx.md#command-hooks). A command can also have an address of its own on this machine in **按命令的 Hook 地址** (`command_hook_targets`, one line of JSON per command); with `"reply": true` its answer is posted back to the chat as text or a rich-text `POST` (`{"post": {"title": "…", "content": […]}}`, with optional plain `"text"` fallback), without the AI-answer mark.

Such a target can also list chats in `"forward_from"` (up to 20 chat ids; requires `"reply": true`). Its answer may then be `{"forward": {"message_id": "…"}}`: larkx forwards that message natively, as you, into the chat where you wrote the command (into its topic when the command was in one). The message must already be known to larkx, belong to one of the listed chats, and not be a system, recalled or deleted message; the destination is always the command's own chat. At most one forward or answer goes out per command, and an uncertain result is never retried. A refused or rejected forward posts the usual failure line instead. Targets without `forward_from` treat a forward answer as a failure.

## Pushes

Turn on the channel's "Send notifications here too" (推送也发到这里) or "Sync main chat" (同步主对话) switch in the app to get what comes after an answer, such as a background task's report. Pushes go only to your own Feishu chat with yourself, never to a group or anybody else's chat, and end with the AI-answer marker.

## Scoped Agent communication (0.4.21)

The `outbound_send` connector capability integrates with the hub's owner-approved sender flow and scoped Agent communication grants ([core integration](https://github.com/nwverse/persona/pull/22499)). Adding this capability may require approving the extension upgrade. It does not enable the hub's default-off Agent communication setting or create a grant.

`connector.outbound.prepare` is read-only: it verifies an **existing conversation id**, offers the signed-in user identity, and classifies the verified destination as `owner_dm` or `group`. It never searches for a substitute or guesses from cached messages. Unknown conversation ids and signed-out accounts return a disabled option. A sender picker lookup may omit the draft text (empty `text` and no mentions): the destination checks still apply and the option is offered, while `connector.outbound.send` still requires non-empty text. As of 0.4.21, a numeric **user id** from a scoped communication grant may instead be resolved through `chats.CheckP2PChatsExistByUser` (`chatterChatMap`), a read-only lookup that does not create a chat. The returned conversation is then independently verified as `owner_dm`; a missing mapping, group destination or changed mapping at send time is refused. Conversation ids from `larkx_chats` remain valid. Person ids from ordinary `larkx_send` flows are not automatically accepted outside this owner-authorized transport.

For a regular Lark CLI Inbox reply, the picker can offer the signed-in account even when the source includes a message reference. Choosing this option posts **a new message in the same chat**, without a quote. The extension first checks up to 100 recent conversations for an exact live open chat ID match. If that fails, a supporting hub can ask the original Lark CLI source to verify the reply and convert the chat ID in both directions under the same app profile. For this second lookup LarkAgentX checks the exact numeric chat against the signed-in account, including its type and visibility, before offering the sender and again before delivery. It never treats this chat ID as a person. Older hubs and tenants without ID exchange retain the recent-chat lookup. The hub must remove the foreign reference at dispatch. Thread replies stay blocked.

`connector.outbound.send` rechecks the selected account, destination and chat scope, then sends once per `request_key`. Claims and confirmed delivery references survive restarts in the existing extension database. A missing response or message id is `unknown`; that request is never resent automatically. Reusing a confirmed key for different content is refused. Explicit numeric person mentions are supported; everyone mentions, quoted replies and thread replies are refused by this transport. Existing phone-confirmed tools and `/agent` replies retain their behavior.

For a user-id resolution, the connector additionally reads the conversation's chatter list and requires the exact expected member set: the signed-in account and that recipient, or only the signed-in account for a self-chat. Missing members, bots or third parties, an incomplete/paginated response, and metadata failures refuse the send. Numeric ids must be ASCII decimal; Unicode digits and superscripts never reach the user-id lookup. If either a former conversation id or a user-id lookup cannot be verified, the error mentions both possibilities.

The hub checks the exact Agent session, recipient allowlist, expiry, revocation, task lifetime and group permission before calling this transport and records its audit. The connector does not create or enlarge grants. `thread.page` already reads the conversation's locally received messages, including new long-connection events; it does not mark messages read. It is not a promise of an immediate remote-history refresh during connection loss.

Tests use synthetic backends only. Installing, activating the hub setting, creating a grant and sending to a real recipient are separate owner-approved steps; source/mock test success is not live end-to-end acceptance.

## Owner Perspective (0.14.0)

Owner Perspective is strictly **opt-in** (`perspective_enabled: false` by default, zero behavior change on upgrade) and applies to **`/agent` and trusted-sender turns** (it does not apply to isolated `guest_dm_*` turns). All five settings live under the **Advanced** section:

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `perspective_enabled` | `boolean` | `false` | Master toggle enabling the Owner Perspective advisory section on `/agent` and trusted-sender turns (isolated `guest_dm_*` turns are unaffected). |
| `perspective_mode` | `string` (`draft_confirm` \| `direct`) | `"draft_confirm"` | `draft_confirm` holds uncertain, sensitive, or commitment-bearing replies for owner confirmation and preserves all outbound and phone confirmation gates; `direct` applies Perspective framing directly while still obeying every security, scope, and confirmation gate. |
| `perspective_profile_file` | `string` (max 200 chars) | `""` | Relative path inside the `larkx` private data directory (for example `perspective.md` or `profiles/owner.md`). Absolute paths, `..` traversal, symlinks, group/world-writable files, non-regular files, and secret/credential/database files—including standard auth filenames (`auth.json`, `.credentials.json`, `.claude.json`, `.claude-custom-oauth.json`, `credentials.toml`, `credentials.db`, `access_tokens.db`, `secring.gpg`, `trustdb.gpg`, `.htpasswd`, `.vault-token`), sensitive suffixes (`.p8`, `.token`, `.secret`, `.password`, `.pem`, `.key`, etc.), `larkx.db`, `routes.json`, `.env*`, and case-insensitive backup/temp variants (`*.bak`, `*~`, `*.orig`, `*.swp`, etc.)—are rejected without leaking paths; loaded content is bounded to 8,000 characters (32 KiB read cap) and skipped safely with metadata-only logging if missing or unreadable. |
| `perspective_inline_notes` | `string` (max 4,000 chars) | `""` | Optional inline four-layer Owner Perspective heuristics for owners who prefer not to manage a separate file. |
| `perspective_use_memory_hints` | `boolean` | `true` | Effective only while `perspective_enabled` is `true`. Instructs the assistant to consult available authorized Persona memory/relationship hints (such as `enkeep-memory` when installed and same-chat history) strictly within authorized scope and defer final wording calibration to `outbound-style` when present, without cross-extension code dependencies. |

### Four-layer Decision-before-Style model

When enabled, `larkx` injects an advisory `## Owner Perspective (Opt-In Advisory Layer)` section on `/agent` and trusted-sender turns **after** immutable security, context, trusted-requester, disclosure-footer, and anti-prompt-injection rules (explicitly declaring that those safety and confirmation rules always override Perspective notes):

1. **Perspective (Decision first):** Decide the owner's likely *action* before phrasing—answer directly, ask one targeted clarifying question, push back or flag risk, escalate to the owner / hold for confirmation, decline an out-of-scope commitment, or stay silent where appropriate.
2. **Relationship:** Apply per-peer context strictly within the authorized chat scope; never leak cross-chat facts or fabricate commitments.
3. **Persona & Style:** Match role framing, tone, and rhythm without copying literal facts from exemplars, while preserving the configured AI disclosure suffix (`agent_reply_suffix`).
4. **Memory & Outbound-Style Coordination:** Optionally reference authorized `enkeep-memory` / same-chat signals and defer final phrasing polish to `outbound-style`.

Isolated `guest_dm_*` turns are unaffected by `perspective_*` and retain their exact strict hub wire contract (`id`, `text`, `chat_id`, `chat_kind`, `owner`, `guest`, plus `topic_root` for groups). The 4-layer Markdown template and 4-step distillation/calibration workflow are inlined directly into [`assistant/instructions.md`](assistant/instructions.md) so installed extensions have them available at runtime.
