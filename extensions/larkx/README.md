# Feishu through LarkAgentX (larkx)

Use Feishu as yourself through [LarkAgentX](https://github.com/cv-cat/LarkAgentX). Sign in to the Feishu web client with a QR code, sync existing conversations and unread messages into the inbox, import older chat history and live messages into the Persona knowledge base, settle inbox items when read in Feishu, search messages and pull surrounding context, and send or recall messages as yourself after confirming on the phone. Write `/agent <what to do>` (or mention yourself) in any chat to hand work to the assistant, or authorize allowlisted private-DM visitors to talk to your scoped Persona assistant. The **/agent 触发前缀** (`agent_prefix`) setting changes the trigger prefix. It must start with a single `/` and be 2–32 characters with no whitespace, control characters or colons. A blank or invalid value keeps `/agent`. The **/agent 回复末尾** (`agent_reply_suffix`) setting changes the closing line. A blank suffix or one shorter than 4 characters keeps the default. The extension runs as a Python program.

## Feed sync, knowledge-base history import, inbox settlement and search (0.5.0)

- **Immediate feed sync on sign-in.** When the long connection comes up, `larkx` reads the account's Feishu feed (`feed.PullFeedCardsRequest`, including folded box chats) to populate `larkx_chats` with real chat kinds (`dm`, `group`, `bot`, `official`, `system`), mute/collapsed/done flags, read positions and unread counts, and backfills recent messages for unread direct chats and non-muted groups so existing unread DMs and `@`-mentions appear in the Persona Inbox right after QR sign-in (without firing `/agent`, guest DM or command hooks).
- **Full chat history import (`history` & `history_anchors`).** Declares `history` (`connector.history.chats` and `connector.archive.history`) and `history_anchors` (`connector.history.anchors`), and reports full chat flags (`kind`, `bot`, `topic`, `muted`, `collapsed`, `done`) and message signals (`mine`, `mentioned`, `mentioned_all`, `sender_type`) on both live archive batches and history pages so Persona's knowledge-base selection and history import (`kb_history_plan` / `kb_history_resume`) can pull past Feishu conversations into `~/.persona/data`.
- **Automatic inbox settlement (`settle`) & live snapshot (`snapshot`).** `connector.inbox.settle` checks Feishu's real read position and card state (`chats.PullChatsByIdsRequest` + `feed.PullFeedCardsByIdsRequest`) so threads read or marked done in Feishu settle automatically in Persona Inbox. `connector.snapshot.get` serves current unread DMs, `@`-mentions and non-muted groups from local SQLite for the assistant's live snapshot.
- **Message search, context window, threads, read state, docs, edit & recall (0.5.0–0.6.0).**
  - `larkx_search_messages` queries Feishu's `usearch.UniversalSearchRequest` (by keyword, chat, sender, `at_me` and optional `all_history`) with local SQLite fallback; `larkx_search_docs` searches Feishu cloud docs and Wiki pages (`SEARCH_DOC`), and `items` (`connector.items.list` / `connector.items.doc_title`) feeds recent Feishu docs/Wiki items (with `canonical_key: feishu_doc:<token>` and `authored`/`viewed` signals) into Persona's knowledge base.
  - `larkx_context` reads messages before and after any `message_id` or `position`, backfilling missing positions on demand; `larkx_thread` pulls full replies inside a topic/thread (`PullThreadsByIDs` + `PullThreadMessagesByPositions`); `larkx_read_state` reports who has read or not read a message (`PullMessageReadState`); `larkx_chats` accepts `unread_only: true`.
  - `larkx_edit` edits one of the signed-in user's own messages (`EditMessageRequest`) after phone confirmation; `larkx_send` and `larkx_send_dm` return `message_ref` for Persona's sent-as-user ledger, and `connector.recall.can` / `connector.recall.do` let the owner recall messages sent within 24 hours via `messages.DeleteMessageRequest`.
- **Privacy exclusions, `bot` inbox kind, local anchor seed & opt-in auto-react (0.6.0).**
  - `inbox_exclude_chats` (up to 100 chat IDs) and `inbox_exclude_direct_chats` keep private conversations out of Inbox, live snapshot, archive, history import and automatic reactions.
  - Bot/app conversations are classified under the `bot` inbox kind (default fallback tier `fyi`) instead of mixing with human DMs; `history_local_anchors` supports fast zero-RPC `fill: "local"` anchor seeding from local SQLite.
  - `auto_react_enabled` (off by default) + `auto_react_emoji` (default `OK`) adds a single acknowledgement reaction on fresh live incoming DMs and group `@`-mentions (never on history backfill or excluded chats).
- **In-app Feishu document reader & `larkx_read_doc` (0.7.0).**
  - Declares `contributes.api` (`prefix: "lark"`, `features: ["lark_docs"]`) and `contributes.messaging` (`documents` capability + `links` for `/docx/`, `/docs/`, `/doc/`, `/wiki/`), serving `GET /api/v1/lark/raw/documents/read` (`format=json` ProseMirror tree and `format=markdown`), `GET /api/v1/lark/raw/documents/media/<token>`, `GET /api/v1/messaging/larkx/documents`, and `GET /api/v1/messaging/larkx/media/doc/<token>` over the existing Feishu web session cookies so Persona apps open Feishu documents natively with inline images and copy/export permission flags.
  - Adds the read-only `larkx_read_doc` assistant tool to read Feishu `docx`, `wiki` (pointing to docx or legacy doc), and legacy `docs` bodies as clean Markdown with outline and permission flags.

## Persona Messages

Enable **Messages** in Persona settings and select the Feishu source. The existing connector signs in and supplies the chat archive. The host renders the conversation list, timeline, composer, previews and reaction controls. The plugin serves the standard messaging routes only on the private Unix socket provided by the hub. Connector-only hosts can still run over stdio.

The source offers text, in-chat quoted replies, image/file uploads and reactions for known chats. The signed-in device must authorize writes. Attachments are separate messages. The timeline covers main-chat positions. It does not report remote read state, list topic replies, or supply unread counts. A local archive belongs to one account. Use separate data directories for different accounts. The agent confirmation policy for connector actions is unchanged.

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

Keep private routing choices outside the package in `routes.json` in the extension data directory. `LARKX_ROUTES_FILE` overrides that path. Restart the extension after changes. A missing file keeps the built-in behavior. Invalid JSON, unknown top-level fields and duplicate commands fail initialization.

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
- Deduplicate deliveries by `ref` in the adapter. Set a shorter deadline for external calls. If the external service accepts a message but the adapter loses its response, local claims cannot prevent a second copy via fallback.

## Send real mentions

The read-only `larkx_history` tool pages through a known chat by position. Follow its exclusive `before` cursor until zero, even across gaps. Backfilled messages support media, replies and reactions without generating archive events or inbox items. `larkx_message_emotions` accepts `include_mine` for the signed-in user's own keys. No participant list is returned. The gated action `larkx_react` sets or clears one reaction and verifies it by reading membership back.

With user consent, a host can call the `larkx_mark_read` action with `chat` and `message_id` to mark the chat read through an incoming message. Other participants may see the receipt. The connector derives the position from its local copy and rejects unknown or cross-chat targets, outgoing messages, system messages and topic replies. Reuse the same `request_id` for retries. Receiving messages, polling and reading history never trigger this action.

`larkx_send` accepts `mentions: [{id, name}]` using the exact person or bot and numeric id returned by `larkx_members` or `larkx_search`; write `@name` literally in `text` for each target. It builds a rich-text AT element and the notification user-id list, so the target gets a real mention rather than plain text. Without `mentions`, an @name stays ordinary text and the original send path is unchanged. Assistant replies resolve exact names from the chat's member/bot roster (via `PullChatChattersRequest`) as well as recent senders and historical mentions; unknown or ambiguous names are never guessed.

## Send Markdown rich text

`larkx_send`, `larkx_send_dm`, `inbox.reply`, `/agent` replies, and pushes support Markdown formatting (`capabilities.format: "markdown"`). When `text` uses headings, bold/italic/bold-italic, strikethrough, inline code, fenced code blocks, blockquotes, lists, horizontal rules, tables, or `[label](https://...)` links, it is sent as a Feishu `POST` (`type=2`) message with native `MARKDOWN` (`tag=49`, `MarkdownProperty`) elements; plain messages, `snake_case` identifiers, and bare URLs keep the original single-`TEXT` path (except when opening a new topic in a topic-mode group, which sets `isThreadGroupTopic=True`). When combined with `mentions`, `@name` lines emit `P`/`AT` rich-text elements alongside native `MARKDOWN` blocks. Explicit `4xx`/non-zero-status/negative-id gateway rejections fall back to inline `TEXT` and then plain `TEXT` without retrying on HTTP `5xx`; if all attempts are explicitly rejected, the gateway rejection is reported without locking the send key, while uncertain failures keep the at-most-once guard. Incoming `tag=49` messages decode cleanly on read-back. Details are in the [extension guide](../../docs/extensions/larkx.md#markdown-rich-text-sending).

## Send pictures and files

`larkx_send` and `larkx_send_dm` also take `image` and `file`: the absolute path of a local picture (PNG, JPEG, GIF, WebP or BMP, up to 10 MB) or file (up to 30 MB) on the hub's machine. `text` is then optional; the text, the picture and the file each go as a message of their own, in that order, and `reply_to` puts all of them in the topic. The phone confirmation lists each file's name, type, size, path and SHA-256 prefix before the text. Nothing is uploaded until the user approves, and a file that changed after the card is not sent. Symbolic links, directories, devices, empty or oversized files, credential locations (`.ssh`, `.env`, private keys, the hub's `.persona` directory, this extension's data and the like) are refused. Details are in the [extension guide](../../docs/extensions/larkx.md#pictures-and-files).

## Invoke the assistant by mentioning yourself

Write your configured trigger prefix (default `/agent`, set via `agent_prefix`), such as `/agent <what to do>`, or mention your own signed-in Feishu account with a real rich-text @ tag in your own message. The @ tag is removed from the request. A mention without any other text uses the same context-based request as an empty trigger-prefix message.

Only your own fresh live messages qualify: another person mentioning you does not invoke the assistant, and a reply ending with the configured AI-answer marker is ignored. Typing an `@name` as plain text is not a mention. Set **@自己唤起助手** (`agent_mention`, enabled by default) to `false` to allow only the configured trigger prefix (`agent_prefix`, `/agent` by default).

## Allowlisted private-DM guests

Guest requests are off by default. **允许指定访客私聊唤起助手** (`guest_dm_enabled`) plus **访客发送者 ID 白名单** (`guest_dm_allowed_senders`) lets the listed non-owner senders use the configured trigger prefix or a real @mention of the signed-in account in a one-to-one chat. **访客私聊 ID 白名单** (`guest_dm_allowed_chats`) optionally limits the chats as well; an empty chat list adds no chat restriction. Use the stable sender and chat IDs shown by larkx, not display names. Only fresh live main-message-stream requests qualify: groups, history catch-up, topics, quotes, ordinary messages and AI-answer markers do not.

The extension sends no owner chat history, member roster, quoted content or incoming pictures with a guest request. The hub still decides whether to admit it and how to isolate, review and answer it. A guest answer must be a text answer to that exact request and chat; it is quoted under the request in the main stream, never starts a topic or adds mentions/pictures, and always gets the same mandatory AI-answer suffix. The local request and send-once records survive restarts. This setting only reduces reports of obviously ineligible messages; it is not the hub's authorization boundary.

**Per-visitor rules** (`guest_dm_visitor_rules`) is a list of at most 32 objects, one per sender: `sender_id` (required), optional `chat_id` (empty means every direct chat of that sender), and `rules` (required, up to 2000 characters). An exact sender+chat rule wins over the sender-wide rule, which wins over the global `guest_dm_owner_note`. The hub parses this setting as objects (`[]visitorRule`); it is not a list of strings, and the connector itself does not read it. It needs a hub that supports flat object lists in configuration and the per-visitor-rules runtime.

**Review guidance and the hold notice.** `guest_dm_review_prompt` (optional, up to 4000 characters) adds supplementary guidance to the hub's review model. It is used only when the guest mode is `auto` and `guest_dm_review` is `model_and_rules`; in `all_confirm`, `shadow`, or `rules`-only mode the model is never called and the text has no effect. Empty keeps the built-in prompt. The configured `guest_dm_owner_note` (or the matching per-visitor rule) is passed to the reviewer as the owner's answer boundary. Credential and privacy regex rules run before the model and always hold on a hit, so they cannot be changed by the prompt; the prompt only shapes the model's judgment, and ambiguous cases still go to the owner. Whenever a draft is routed to owner confirmation, the hub sends the visitor exactly one short placeholder via `guest_dm_hold_notice` (optional custom copy, up to 500 characters; empty uses a localized built-in line). In `auto` mode this is only when rules or the model hold the draft; in `all_confirm` it is sent for every request, and the built-in line is neutral there. The placeholder uses its own send reference, so approving the stored draft afterwards still delivers that draft once.

**Guest reply protocol.** `guest_dm_prompt` (optional, up to 4000 characters) customizes the safety protocol given to the generation model. The hub renders the protocol (and the owner answer boundary) inside a leading `<persona-context>` block, which clients fold into the "Context · N items" row, while the visitor's actual question is the visible bubble body; an empty question keeps a short localized placeholder. Empty keeps the compressed built-in protocol: the complete first-turn rules on a new visitor conversation and a 2–3 sentence core reminder on later turns of the same visitor. Custom text replaces only the protocol body; the fixed `Request ID` and the mandatory `larkx_guest_reply` routing floor are always appended and cannot be removed by configuration, so a typo cannot break reply delivery. Hubs older than this setting parse the unknown key as an empty string and keep the previous built-in prompt.

## Per-topic conversations

In both groups and direct chats, a new request outside a topic or reply chain starts a fresh assistant conversation. A later request in that topic or reply chain continues the same conversation; sending `/new` with the configured trigger prefix (for example `/agent /new`) there starts that thread over without changing the channel's default target. A topic group works the same way, one conversation per topic. Set **群聊与私聊各开对话** (`agent_group_topics`, enabled by default; key name kept for hub compatibility) to `false` to send both group and direct-chat requests to the channel's target (the main chat by default). This needs a hub with per-thread conversations for extension channels; an older hub sends every request to the target. Note that when **Settings › Labs › `integrations_v2`** is enabled on the hub with an explicit `thread_mode` (`per_topic` or `per_group_and_topic`), the hub currently still routes direct-chat (`chat_kind: "direct"`) requests to the channel's default target.

**Reply placement.** With **/agent 话题回复** (`agent_reply_in_thread`, enabled by default) on, answers to requests outside a topic open a thread. When your request quotes another message in the main chat stream, **/agent 引用回复落点** (`agent_quoted_reply_target`) controls where the thread opens. The default `request` places the reply under your own request. Set it to `quoted` to use the quoted message's root when available, with your own request as the fallback. This applies in regular groups and direct chats, whether you use the trigger prefix or mention yourself. A request written inside an existing topic, including a topic in a direct chat, is always answered in that topic, under its root.

With `agent_reply_in_thread` disabled, answers outside a topic quote your own request in the main chat stream for either target setting. Requests already inside a topic stay in that topic, and topic groups keep their native topic replies. `agent_group_topics` and channel `thread_mode` control assistant conversation routing independently of Feishu reply placement.

## Command hooks

List your own commands, such as `/todo` and `/note`, in **/命令 Hook** (`command_hooks`) and set **Hook 地址** (`command_hook_url`). Your own fresh message that starts with one of them then goes to that address as a JSON POST instead of to the assistant, once per message, without a model call: an `https://` address anywhere, or `http://` on the hub's machine (reached as `host.persona.internal` in the sandbox). The same guards as `/agent` apply: other people's messages, fetched history and AI answers never fire a hook. Set **Hook 签名密钥** (`command_hook_secret`) to sign every request with `X-Larkx-Signature: sha256=<HMAC-SHA256>`; **Hook 附带上文** and **Hook 附带引用** add the messages before the command and the one it replies to. The payload, the signature and the retries are in the [extension guide](../../docs/extensions/larkx.md#command-hooks). A command can also have an address of its own on this machine in **按命令的 Hook 地址** (`command_hook_targets`, one line of JSON per command); with `"reply": true` its answer is posted back to the chat as text or a rich-text `POST` (`{"post": {"title": "…", "content": […]}}`, with optional plain `"text"` fallback), without the AI-answer mark.

## Pushes

Turn on the channel's "Send notifications here too" (推送也发到这里) or "Sync main chat" (同步主对话) switch in the app to get what comes after an answer, such as a background task's report. Pushes go only to your own Feishu chat with yourself, never to a group or anybody else's chat, and end with the AI-answer marker.

## Scoped Agent communication (0.4.21)

The `outbound_send` connector capability integrates with the hub's owner-approved sender flow and scoped Agent communication grants ([core integration](https://github.com/nwverse/persona/pull/22499)). Adding this capability may require approving the extension upgrade. It does not enable the hub's default-off Agent communication setting or create a grant.

`connector.outbound.prepare` is read-only: it verifies an **existing conversation id**, offers the signed-in user identity, and classifies the verified destination as `owner_dm` or `group`. It never searches for a substitute or guesses from cached messages. Unknown conversation ids and signed-out accounts return a disabled option. As of 0.4.21, a numeric **user id** from a scoped communication grant may instead be resolved through `chats.CheckP2PChatsExistByUser` (`chatterChatMap`), a read-only lookup that does not create a chat. The returned conversation is then independently verified as `owner_dm`; a missing mapping, group destination or changed mapping at send time is refused. Conversation ids from `larkx_chats` remain valid. Person ids from ordinary `larkx_send` flows are not automatically accepted outside this owner-authorized transport.

`connector.outbound.send` rechecks the selected account, destination and chat scope, then sends once per `request_key`. Claims and confirmed delivery references survive restarts in the existing extension database. A missing response or message id is `unknown`; that request is never resent automatically. Reusing a confirmed key for different content is refused. Explicit numeric person mentions are supported; everyone mentions, quoted replies and thread replies are refused by this transport. Existing phone-confirmed tools and `/agent` replies retain their behavior.

For a user-id resolution, the connector additionally reads the conversation's chatter list and requires the exact expected member set: the signed-in account and that recipient, or only the signed-in account for a self-chat. Missing members, bots or third parties, an incomplete/paginated response, and metadata failures refuse the send. Numeric ids must be ASCII decimal; Unicode digits and superscripts never reach the user-id lookup. If either a former conversation id or a user-id lookup cannot be verified, the error mentions both possibilities.

The hub checks the exact Agent session, recipient allowlist, expiry, revocation, task lifetime and group permission before calling this transport and records its audit. The connector does not create or enlarge grants. `thread.page` already reads the conversation's locally received messages, including new long-connection events; it does not mark messages read. It is not a promise of an immediate remote-history refresh during connection loss.

Tests use synthetic backends only. Installing, activating the hub setting, creating a grant and sending to a real recipient are separate owner-approved steps; source/mock test success is not live end-to-end acceptance.
