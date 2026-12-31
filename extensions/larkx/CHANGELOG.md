# larkx changelog

## 0.34.1 - 2026-12-31

- Verify the `busy` status returned by `PRAGMA wal_checkpoint(TRUNCATE)` in `store.py`: when a concurrent SQLite reader blocks WAL truncation after pruning, mark the checkpoint pending, log the deferral, and automatically flush it on the next `_prune()` / `close()` once readers release their snapshots so deleted plaintext cannot linger silently in `-wal`.
- Preserve live hook-first precedence during catch-up in `connector.py`: skip `_maybe_agent()` when a missed fresh message matches an enabled command hook prefix (without executing the hook during catch-up).
- Tighten `WalConcurrencyTest` to verify all 1,000 burst catch-up messages persist with exact IDs and positions, and add regressions for busy WAL checkpoint recovery and hook-first catch-up precedence.

## 0.34.0 - 2026-12-31

- Keep post links, quotes, code blocks and visible card fields and actions in archived messages. Expand embedded merged forwards in time order, with limits of four levels, 200 messages and 20,000 characters. Skip removed and hidden children and omit anonymous sender names.

## 0.33.2 - 2026-12-31

- Implement the process extension protocol `drain` method (`drain`, `status`, `resume`) so `extmgr` can gracefully drain in-flight `/agent` handovers during upgrades and shutdowns: new `/agent` triggers pause while draining, in-flight `_hand_over` tasks are waited on up to the drain deadline, and `resume` re-enables triggers and replays any deferred pending handovers.
- Persist pending `/agent` handovers in `larkx.db` (`pending_agent_handovers`) until `channel.receive` succeeds or exhausts retries, and automatically recover still-fresh pending handovers (within the 10-minute freshness window) after restart/sign-in restoration while pruning expired entries and relying on hub-side per-message-ID admission deduplication to avoid duplicate execution.

## 0.33.1 - 2026-12-31

- Switch the local SQLite cache to WAL mode with `busy_timeout=5000` and `synchronous=NORMAL`, so long-connection reads, history/feed catch-up writes and concurrent inbox queries no longer fail with `database is locked`. `secure_delete=ON` stays enabled; pruning runs `VACUUM` followed by `wal_checkpoint(TRUNCATE)`, and closing checkpoints the WAL, so deleted message plaintext is removed from both the main database and the `-wal` sidecar.
- Decouple WebSocket frame reading and immediate ACKs from packet processing: a bounded queue (256) feeds a single ordered consumer that performs Feishu pulls and SQLite writes, so a slow request no longer blocks later frames or their acknowledgements and avoids heartbeat-driven reconnect storms. The connection now reports `up` only after the WebSocket handshake succeeds; failed handshakes emit no link event, and every receive/heartbeat/process task is cancelled and awaited on shutdown with no leaked tasks.
- Re-trigger the owner's own fresh `/agent` command when it was missed by the long connection and first arrives through feed sync, gap backfill, or unpushed-message recovery. Catch-up only accepts own messages sent after the current sign-in, within the 10-minute freshness window, with a timestamp and not recalled/deleted/history-only; visitor, trusted-sender, guest-DM, hook, auto-reaction and bot-mention paths are never replayed. Feed/gap/unpushed recovery carries the current account generation, and a persistent `agent:<message id>` claim makes live versus catch-up races and repeated pulls hand the command to the hub exactly once.

## 0.33.0 - 2026-12-31

- Tell an external sender where an answer goes and whom it mentions by Feishu's numeric ids, which the id exchange of the official API converts exactly, so it needs no permission to read chats or messages. An offer now has `chat_kind`, `mention_targets` (`id` and `name`, `[]` when the answer mentions nobody) and, for an answer that goes into a topic, `reply_to_id`. That covers groups, topic groups and direct chats, quoted requests and long tasks. `open_chat_id` is looked up instead of only read from the cache, for direct chats too, also in the assistant's context. Senders written for an earlier version keep working.
- Confirm an answer only by its own read-back: in the topic it goes to, or in the main stream without a quote or with one of the request. The same words written by the user elsewhere used to end the wait, and the answer was lost. When a read-back fits several answers with the same words, none counts as delivered until a report, a failure or another read-back decides. Messages stored before the offer and messages without a time from Feishu no longer count. Read-backs that catch-up reads after a restart do.
- Compare mentions in a read-back by account and place instead of by label. Feishu often labels a mention with another name or without its `@`, so such an answer could be sent a second time. An `@name` or `<at>` tag that is only typed is no mention.
- Send an answer without offering it when its place or its mentions are not certain: the kind of the chat is contradictory or unknown, the message to answer under is recalled, deleted, missing or in another chat, or the members cannot be looked up. An answer that mentions the user is never offered, nor is one that mentions a bot while `bot_mention_wake` or `mention_hook_targets` is set, because a copy larkx does not recognize would start a new request.
- Always answer inside the topic of the request in a topic group. The offer, its read-back and larkx's own message share one place, also after a restart.
- Give an answer up, so that it can be asked for again, when the session it was asked for with ends before anyone sends it, also when the same account signs in again. Nothing looked up for an ended session is kept.
- Send an answer after a restart when its failure was reported before the hub asked for it again. It used to count as possibly sent and was lost.
- Keep the other mentions of an answer when an `@name` in it stands in code, a link or an address.

## 0.32.1 - 2026-12-30

- Update existing cached Feishu messages in place when bots or users edit them (including `POST` rich text, `markdown`, `parts`, `media`, `mentions`, and `type`) across live pushes and history sync, marking `_dirty` so Persona refreshes views without re-triggering new-message hooks, `/agent`, unread increments, or archive duplicates.

## 0.32.0 - 2026-12-30

- Add opt-in group wake for structured mentions of the paired Feishu bot. `bot_mention_wake` defaults to `false`. When enabled, the connector can invite the bot or request approval under the group's rules.
- Recover the original mention even when Feishu does not return an open chat ID. The hub correlates official events and authorized group history, then uses the existing direct reply path.
- Add signed external mention hooks through `mention_hook_targets`, independently of paired-bot wake.

## 0.31.1 - 2026-12-30

- Restore Feishu's standard `Typing` emoji key across reaction counts, owner reactions, `my_reactions`, `guest_pace` owner-reaction checks, and `reaction_triggers` instead of dropping it as a pseudo-reaction. Bot or other-user `Typing` reactions remain excluded from owner-scoped paths (`user == me`), pull-path membership checks now reuse strict wire ID/user validation (`_wire_id` / `_wire_users`), and `guest_pace` excludes auto-react/progress markers case-insensitively while preserving original reaction keys.
- Isolate the local SQLite `reactions` cache by `(account, id)` with an automatic migration that drops unowned legacy rows, clear cached owner reactions on logout, and fence in-flight reaction refreshes by session generation and account so account switches never leak another account's reactions.
- Degrade gracefully at startup when `reaction_triggers` contains invalid rule entries (including falsy non-string `scope`/`reply_target` values), exceeds 20 rules, is not a list, or is explicitly `null`: skip invalid/excess items while keeping remaining valid rules active, log only rule indices and fixed error categories (never echoing raw input), and surface a localized (`zh-Hans`, `en`, `ja`) connector status guide that distinguishes invalid and excess counts instead of failing `initialize` with `invalid_params`.

## 0.31.0 - 2026-12-30

- Unify Feishu reaction triggers (`reaction_triggers`) with the `/agent` trigger, chat filters (`routes.json` `group_chat_filters.agent` / `dm_chat_filters.agent`), `agent_defaults.suffix`, and reply pipeline on the main `larkx` channel once a rule explicitly sets `reply_target` to `source_chat`: putting on a configured reaction replaces typing a command prefix, sends the rule's `prompt` (or a default context-based instruction when left blank), re-verifies target liveness, chat-kind consistency, exclusions, and chat filters under the session lock before claiming and adding `OnIt` (rolling back `OnIt` on hand-over failure, including ordinary `/agent` hand-over failures), and reuses `_channel_routing`, thread routing, `chat_members`, target/parent/topic-root images, Owner Perspective guidance, and `/agent`-aligned chat context (`open_chat_id`, `topic_id`, cached group members and bots for real `@` mentions). Top-level group reply overrides (`--direct`) remain disabled for reaction triggers.
- Remove the separate `larkx_reaction` channel while keeping `reply_target` in the rule schema with `source_chat` (active) plus legacy `private` and `self_chat` choices so Hub `CheckSaved` upgrades succeed for every saved `0.28.0–0.30.0` config. Legacy rules (omitted `reply_target`, `private`, or `self_chat`) are automatically paused on startup with a log and localized (`zh-Hans`, `en`, `ja`) connector status guide rather than silently replying into original chats.
- Persist the verified `chat_id` on `reaction_triggers` (with an idempotent SQLite `ALTER TABLE` migration) and share chat-kind consistency validation between hand-over and pre-send checks; re-verify signed-in account, bound `chat_id`, recall/delete state, chat-kind consistency, exclusions, and `/agent` chat filters before `channel.send`, right before registering an `outbound_sender` offer (after `_external_body_blocked()`), and right before uploading media in `larkx_send` (releasing the claim and returning the confirmation card with zero upload on failure). Legacy rows without a bound `chat_id` fail closed.
- Persist active progress reactions (`active_reactions`) alongside per-request `pending_reactions` (`target` column migration) so progress survives restarts, intermediate `note`/`ask` messages keep `OnIt`, hub-folded same-thread reactions settle cleanly on the final anchor without clearing independent `work_receipt` rows, and `OnIt` swaps to `DONE` only once every active and deferred request on that message has finished. All existing safety guards remain intact.

## 0.30.2 - 2026-12-30

- Keep explicit top-level delivery instructions effective when the following task text contains explanatory words or a question, while still treating questions about the delivery setting itself as informational.
- Preserve `agent_command_threads` session-reset behavior when a command rule configures `reset_flag: "--direct"`; the token is consumed by that command route instead of also changing the reply placement.
- Require interrogative context before treating post-separator configuration or rule text as a delivery-setting question, preserve terminal question marks when no task separator follows the instruction, and recognize postposed enablement questions.

## 0.30.1 - 2026-12-30

- Never take an older message with the same words for the echo of an externally delivered reply. Reading history while an extension was still sending could confirm the delivery with a message from before the request, so the reply was neither sent by larkx nor accepted as reported. A message now counts only when Feishu dates it no earlier than the request, and it confirms at most one delivery.

## 0.30.0 - 2026-12-30

- Open the `outbound_sender` extension point: an installed, enabled extension that registers at it can claim `/agent` answers through the extension HTTP API and deliver them externally without the AI-answer suffix. With zero or more than one registrant, no live claim, an `outbound_hook` route, or a body that would trigger `/agent`, a route, a command hook or a self-mention, larkx sends the reply itself with the existing suffix.
- Persist an echo fingerprint before handing a reply over, recognize the unsuffixed text or rich-text read-back at every outgoing-message entry (cards are confirmed only by the sender's report), and remember the received message id durably. Each reply is handed over at most once, across retries and restarts; an explicit failure or a missed deadline falls back to one regular suffix send, and a second call for a reply still in flight sends nothing.

## 0.29.1 - 2026-12-30

- Accept a draft-less `connector.outbound.prepare` lookup (empty text, no mentions) for any verified numeric chat destination, so the owner sender is offered again in the Messages page and Inbox Feishu thread composers. `connector.outbound.send` still requires non-empty text; mentions, invalid text and unverified destinations still return a disabled option.

## 0.29.0 - 2026-12-30

- Add opt-in progress reactions for accepted visitor DM commands. A hold notice does not mark a reply as done.

## 0.28.1 - 2026-12-30

- Treat Feishu large-group auto-mute (`Chat.userAutoMuteSetting.largeChatAutoMute.isMute`, also `chatAutoMuteSetting`) as whole-chat `"muted"` in `feed.mute_of` and `real.mute_state` even when legacy `isRemind` stays `True`, while continuing to ignore `isMuteAtAll`, `botAutoMutes`, and `noticeType`.
- Fix `feed.classify_chat` to recognize `Chat.ChatMode.THREAD_V2` (`3`) alongside `THREAD` (`2`), reconcile `THREAD_V2` unread counters (`lastThreadPositionBadgeCount`/`readThreadPositionBadgeCount`, `newThreadCount`/`noBadgedNewThreadCount`, and thread positions) in `feed.unread_count`, expose live remote `unread` in `real._chat_info` / `larkx_chat_info` when counters are present, and avoid overwriting cached `unread` when a feed card carries no `Chat` entity.

## 0.28.0 - 2026-12-30

- Hand a message to the assistant privately by putting a chosen reaction on it (`reaction_triggers`, empty and off by default). Rules set the reaction, prompt, chat scope, answer target and number of surrounding messages. Only the signed-in account's own reactions after sign-in and at most 10 minutes old count, at most once per message and reaction, and never in excluded chats, ones Feishu does not confirm, or ones whose stored, quoted or surrounding messages contradict the kind of chat. A failed hand-over is only tried again with the answer target it had.
- Add the `larkx_reaction` channel for these requests. Its answers stay in the chosen Persona conversation or also go to your own Feishu chat with yourself, and are never posted in the original chat. The upgrade asks you to confirm the added channel, and **Settings › Channels** lists it even without a rule.
- Read reaction pushes (commands 27 and 137, also compacted into 6000) from the long connection while a rule is set, with a bounded background lookup of recent messages as the fallback.
- Send pushes and other answers for your own chat only when Feishu's proof names the very chat id they go to. A missing or different id is refused and not remembered.
- Keep with each stored message which kind of chat it said it is in, and whether Feishu gave its time.

## 0.27.2 - 2026-12-30

- Carry callback session generation and original account identity through `_on_live`, trusted lookup, `_hand_over`, `_hand_over_guest`, and `GuestPace` handover retries so mid-flight logouts or account switches abort handover and registration immediately.
- Enforce fail-closed account ownership checks on `guest_requests` and `trusted_requests` (rejecting blank ownership for all accounts), backfill legacy migrated rows only when per-row durable state proves one unambiguous owner, and prevent conflict upserts from reassigning an owned row.
- Add bounded seeded state-machine model verification (`test_session_guest_pace_model.py`) covering session generation fencing, catch-up coalescing, handover switches, and multi-visitor guest-pace readiness interleavings.

## 0.27.1 - 2026-12-30

- Fence long-connection listener (`_on_link` / `_on_live`) and catch-up workers by session generation so stale callbacks from a signed-out or superseded account cannot overwrite a new session's link state, mark it expired, deliver messages across accounts, or drop the new session's catch-up.
- Bind `guest_requests` and `trusted_requests` to the owning account so delayed `channel.send` answers cannot reply under a different signed-in account; serialize `larkx_send`, `larkx_send_dm`, `inbox.reply` and `recall.do` under `_session_lock`; release the send claim and return the confirmation card if `larkx_send_dm` fails in `create_chat`.
- Scope confirmation quote previews, `_send` topic-root resolution, hook quote payloads and thread-page replies to same-chat messages only, and verify pin chat/message ownership in `pin_remove` before deleting a pin.
- Fail closed for `agent_trusted_rules` `scope="all"` when conversation type is unknown or conflicting, and probe multi-visitor group conversations per ready sender in `guest_pace` so newly arrived visitors wait for their own owner-activity check.
- Guard `wire.Peer.serve()` against non-object JSON frames, wake pending RPC callers immediately on hub stream EOF, map invalid reaction targets in `messaging.py` to HTTP 400 `invalid_params`, and cap in-memory member and chat metadata caches.

## 0.27.0 - 2026-12-30

- Add `guest_reply_delay_seconds` (advanced, 0–7200, default `0` = off, nothing changes) to give the owner time before a visitor gets a first AI answer. Messages a visitor sends while waiting become one request. If the owner writes, reacts, edits or recalls an AI answer, or reads the waiting message, that answer is not given and the conversation stays quiet for `guest_owner_takeover_cooldown_seconds` (default 1800).
- Once an AI answer was really sent, follow-ups in the same direct chat, group main stream or topic skip the delay and only wait out `guest_followup_debounce_seconds` (default 0), until the owner steps in or the conversation is idle for `guest_dm_conversation_idle_hours`. An answer still being written when the owner steps in is not sent; a draft the owner approves still is.
- Waiting requests, hosted conversations and cooldowns survive a restart. Before a request goes out Feishu is asked for messages of the owner that were never pushed. While that or the chat's read position cannot be read the request is held, and once long overdue it is left to the owner.
- Reading is recognized in the main stream of direct chats and groups through the chat's read position. A topic has its own read position in Feishu's protocol, so there it counts only when that position is seen moving past the waiting message; the README lists what is and is not observable.

## 0.26.1 - 2026-12-30

- Keep the in-progress reaction on an `/agent` request while its conversation supervises open tasks. A compatible manager can finish the reaction after the last task closes without sending another message.

## 0.26.0 - 2026-12-29

- Render Feishu rich-text `POST` messages in Persona Messages with structured parts: headings, paragraphs, lists, quotes, code blocks with language, dividers, inline marks, links, @mentions, emojis and inline images in their original order. The plain `text` field for copy and notifications is unchanged.
- Persist parsed parts in a new additive `messages.parts` column (`'[]'` for existing rows) and fall back to the previous plain-text parts for unknown, malformed, too-deep or over-limit rich text.

## 0.25.0 - 2026-12-29

- Add the read-only `larkx_calendar_events` tool to list the account's busy calendar events overlapping a window (`start` / `end` as `YYYY-MM-DD` or RFC3339, `days` 1–90 default 7, `limit` 1–500 default 100), oldest first, with id, title, start/end, calendar and link.
- Feed calendar items into `connector.items.list` under the stable kind `events`: busy occurrences from yesterday through 8 days ahead and the latest 30 occurrences from the 90 days behind that. Every occurrence keeps the same `(kind, id)` as it ages. Existing docs items are unchanged, and calendar failures leave the docs items intact while logging only the error type.
- Date-only `start`/`end` values and displayed times follow the hub's current time zone (`hub.timezone`, refreshed via `hub.context` at each calendar operation, falling back to local time); knowledge-base calendar items now also persist changed end times, calendars and links.

## 0.24.1 - 2026-12-29

- Restrict thread-page media refs to pictures and static stickers: file and voice entries are description-only (name, size, mime, duration) and a video keeps only its cover `thumb`, matching the connector thread-media contract (archive media refs are unchanged).

## 0.24.0 - 2026-12-29

- Keep the resource key and Feishu metadata (name, size, MIME, duration and video cover) for inbound `FILE`, `AUDIO` and `MEDIA` messages in `normalize()`; pictures, stickers and rich-text post images are unchanged.
- Serve file, voice and video media through `connector.thread.media` and `connector.archive.media` with the existing `m:<message>:<key>` refs and 4 MB / 20 MB caps, sniffing MIME from the bytes when needed. Resource keys stay out of logs and message parts.
- Emit `file`, `audio` and `video` parts in Persona Messages (with name/size/ext, duration and a video poster where known), and let the message media route serve non-image bytes with a sensible MIME instead of 415; video posters are served with `?cover=1`.

## 0.23.1 - 2026-12-29

- Replace hardcoded light-mode inline-code RGB colors (`#eff0f1` / `#1f2329`) in `@mention` and rich-text `POST` rendering with native `CODE` (`tag=30`, `CodeProperty`) elements wrapping `TEXT(1)` children, keep code-formatted links on theme-safe `A(6)` elements, emit native `QUOTE` (`tag=29`, `QuoteProperty`) blocks for `@mention` quote lines, and decode `CODE(30)` child text on Markdown read-back.

## 0.23.0 - 2026-12-29

- Add explicit `at_all: true` to group and topic-group `larkx_send` and `larkx_edit` actions. It emits one native everyone AT node alongside named mentions, is refused for direct or unverified destinations, and leaves literal `@所有人` / `@All` text inert unless explicitly enabled.
- Show a prominent Chinese/English/Japanese all-member notification warning on send and edit confirmation cards, and document the opt-in and same-source `/agent` boundary in the assistant guide.

## 0.22.0 - 2026-12-29

- Expose recalled message state in the messaging API with `recalled: true` and `reply_to.recalled` for quoted recalled parents. The new advanced setting `keep_recalled_messages` (default `false`) controls whether the retained body and quoted summary are returned; when off, recalled messages carry no retained parts or text and conversation previews show the recalled notice in the hub language (`en`, `zh-Hans` or `ja`, defaulting to `zh-Hans`).
- Mark recalled rows in `larkx_messages` and `larkx_context` lines with `recalled=true` metadata and in thread pages with `recalled: true`. When `keep_recalled_messages` is off, media downloads for recalled messages are refused. Existing filters that skip recalled messages for triggers, forwarding and editing are unchanged.
- Add `keep_recalled_messages` (advanced, default `false`) with English, Simplified Chinese and Japanese labels, and document it in the README.

## 0.21.0 - 2026-12-29

- Extend `larkx_messages` with `ids` (1–50 specific message ids of that chat; missing ones are fetched from Feishu and stored), `unread: true` (only the chat's unread non-system messages, using its synced read position or unread count) and `thread_reply_count: true` (adds `replies=N` to topic roots, omitted when the lookup fails).
- Add read-only `larkx_chat_info` (name, kind, member count, mute state, unread count and last position) and `larkx_doc_titles` (up to 20 links and their titles via `docs.PullDocByURLsRequest`).
- Add an optional `q` filter to `larkx_members` for a case-insensitive member-name substring.
- Resolve `items.doc_title` through the batch document-title lookup first, falling back to document search.

## 0.20.1 - 2026-12-29

- Harden the Owner Perspective profile and outbound secret-file filters using shared helpers in `outbound.py` aligned with `transfer_secrets.go`: reject standard auth filenames (`auth.json`, `.credentials.json`, `.claude.json`, `.claude-custom-oauth.json`, `credentials.toml`, `credentials.db`, `access_tokens.db`, `secring.gpg`, `trustdb.gpg`, `.htpasswd`, `.vault-token`), Persona data credential files, sensitive suffixes (`.p8`, `.token`, `.secret`, `.password`), and iteratively stripped case-insensitive backup/temp variants (`*.bak`, `*~`, `*.orig`, `*.swp`, etc.) without leaking rejected paths in logs or errors.
- Inline the 4-layer Owner Perspective template and 4-step distillation/calibration workflow directly into `assistant/instructions.md` and remove the missing runtime reference to `assistant/perspective-guide.md`.
- Remove unwired guest-mode dead methods (`GuestRules.effective_mode_for` and `Connector.compose_guest_perspective_prompt`) and align manifest, localization (`en`, `zh-Hans`, `ja`), and README copy so Owner Perspective accurately describes its `/agent` and trusted-sender scope without claiming guest-DM execution.

## 0.20.0 - 2026-12-29

- Add an optional boolean `reply_in_thread` to `larkx_send`. Omitting it keeps today's native topic reply behavior; `false` sends a quoted reply in the main chat stream instead, with `image` and `file` following the same placement. Non-boolean values are rejected as `invalid_params`.

## 0.19.1 - 2026-12-29

- Report the original topic root for guest requests inside a private chat topic when the root is stored in that chat. This lets the owner continue the same conversation after a visitor follows up. Main-stream quotes keep their own request IDs.

## 0.19.0 - 2026-12-29

- Serve `GET /emojis` and `GET /reactions/quick` from the signed-in account's emoji resources, panel groups and most-used reactions (`reactions.PullEmojiResourcesRequest`, `reactions.PullEmojiPanelRequest`, `reactions.PullUserMRUReactionsRequest`), cached for about an hour and bounded in size. Errors and empty answers fall back to the static emoji map.
- Keep message emoji marker text on the static glyph map or bracketed key; localized labels stay in the emoji catalogue. No image URLs are returned.

## 0.18.0 - 2026-12-29

- Declare an explicit `agent_tools` allowlist so coding Agents can use 12 read-only Feishu tools: `larkx_status`, `larkx_chats`, `larkx_messages`, `larkx_history`, `larkx_context`, `larkx_search_messages`, `larkx_message_emotions`, `larkx_members`, `larkx_search_docs`, `larkx_read_doc`, `larkx_thread` and `larkx_search`. Write actions and `larkx_read_state` are excluded, and no wildcard is used.
## 0.17.0 - 2026-12-29

- Add the confirmed `larkx_forward` action to forward one known Feishu message as the signed-in user into 1 to 5 distinct known target chats (`chat`, `message_id`, `to`) after phone confirmation. The confirmation card shows the source sender, text excerpt and every target chat's title and id. The result reports each new message id and names rejected or uncertain targets; an uncertain target is never retried, and when every target is certainly rejected the request id is released for a later retry.
- Recognize echoed copies of forwarded messages by their returned id or by chat and text, like hook forwards, so they stay the user's own messages and never trigger `/agent` or command hooks.

## 0.16.0 - 2026-12-29

- Add the read-only `larkx_pinned` tool to list a chat's pinned messages, newest first, with each message's id, sender, time and text.
- Add confirmed `larkx_pin` and `larkx_unpin` actions for known messages in a chat. Unpinning looks up the pin id by message id before deleting it; the connector rejects unknown, cross-chat, system, recalled and deleted targets and keeps the same `request_id` idempotent.

## 0.15.1 - 2026-12-29

- Omit Feishu's `Typing` pseudo-reaction from reaction counts and the signed-in user's own reaction keys, so it never appears as an emoji reaction in message lists, context or emotion results.

## 0.15.0 - 2026-12-29

- Persona Messages attachments can quote a message or reply inside its thread: image and file uploads accept `reply_to` with the same checks as text replies and `thread=true` to continue that message's thread. The manifest now declares `attachment_replies`. Uploads without `reply_to` are sent as before.

## 0.14.2 - 2026-12-29

- Offer the signed-in account for ordinary Lark CLI Inbox replies when Feishu confirms the exact conversation. The sender hint explains that the reply posts as a new message. Threads and unverified destinations stay unavailable.

## 0.14.1 - 2026-12-29

- Mark whom each group message in an inbox item's context mentions, right after its sender: the signed-in user, everyone, or other people by name. The marks for the user and for everyone are the ones the hub's tier criteria already read. Before, a topic or opted-in group listed every mention on one neutral line, so a request to somebody else could be sorted as needing you.
- Add the same marks to a group's main chat, where a message that mentions you carried none. Direct chats and a bot chat's main view are unchanged.
- Tell the user from other people by account id, not by display name, so somebody with the same name is not taken for the user.
- Keep a name in these lines, a sender's or a mentioned person's, from breaking the line or posing as a mark: colons and line breaks become spaces, full-width brackets become plain ones, and an `@` that would spell a mark is dropped. The names themselves are unchanged everywhere else.
- Do not mark the user when Feishu flags a message as one that mentions you but its own mentions name everyone and not you. Such a message carries only the mark for everyone.

## 0.14.0 - 2026-12-29

- Add opt-in Owner Perspective guidance (`perspective_enabled`, default `false`) to `larkx` advanced settings so owners can model Decision-before-Style replies across four layers (`Persona`, `Perspective`, `Relationship`, `Style`) with zero behavior change when disabled.
- Add `perspective_mode` (`draft_confirm` default / `direct`), `perspective_profile_file` (bounded safe relative Markdown file loader under the extension data directory with traversal, symlink, permission, and secret-file rejection, capped at 8,000 characters), `perspective_inline_notes` (bounded inline notes up to 4,000 characters), and `perspective_use_memory_hints` (default `true` when enabled, coordinating cleanly with available `enkeep-memory` and `outbound-style` capabilities without cross-extension imports).
- Inject the Owner Perspective advisory block strictly after immutable security, context, and trusted-requester notices on `/agent` turns while preserving guest-DM wire airlock invariants, `guest_dm_review` / confirmation gates, and configured AI disclosure suffixes.
- Add `en`, `zh-Hans`, and `ja` localization entries, `assistant/perspective-guide.md`, and `README.md` documentation for the 4-layer Perspective format, history distillation, blind testing, and draft-edit calibration.

## 0.13.3 - 2026-12-29

- Treat the `"0"` root sentinel as no root when routing live topic-group messages, so topic-group roots still query `is_thread_chat` and keep their topic scope; clean `rootId`, `parentId` and `threadId` sentinels in decoded messages.
- Recognize JSON control frames by `Frame.payloadType` (`"json"`) as well as `payloadEncoding`, skipping them without an ACK or a bad-frame warning.
- Propagate heartbeat failures and `AuthExpired` from the WebSocket heartbeat task, cancel both receive and heartbeat tasks on every exit path, and add a deterministic seeded state-machine model test for the long-connection lifecycle.

## 0.13.2 - 2026-12-28

- Declare `image` and `file` in `local_file_args` so a sandboxed hub relays one approved host file into the extension data directory; the card still shows the original host path. Requires the hub build that supports `local_file_args`.

## 0.13.1 - 2026-12-28

- Decode long-connection WebSocket frames reliably: decompress gzip payloads (including unlabeled gzip magic headers), deflate/zlib payloads, skip JSON control frames without acknowledging them, pass identity/pb frames through, reject unknown encodings, and bound decompressed size against compression bombs.
- Dispatch push commands beyond cmd=6: pull compacted sid packets (cmd=6000) via `PullPacketsBySidsRequest`, hydrate batch-copied messages (cmd=134) via `PullMessagesByIdsRequest` with per-message chat/channel decoding, deduplicate ids, and deliver by position while keeping one bad frame from stopping the connection.
- Replace silent frame drops with rate-limited, metadata-only stderr warnings (stage, exception class, counts; never frame bytes, message text, user/chat ids, or links), and cancel the heartbeat cleanly on stop or session expiry.

## 0.13.0 - 2026-12-26

- Support the exact single-character wildcard `sender_id: "*"` in `agent_trusted_rules` so any non-owner human sender can invoke the full `/agent` assistant with explicit mention + prefix guardrails (e.g. `@owner /agent <task>`).
- Enforce fail-closed validation and runtime guards for wildcard rules: only exact `"*"` is accepted in addition to exact sender IDs (patterns such as `ou_*`, `*123`, `**`, or whitespace remain rejected); `"*"` rules must set `require_mention: true`, cannot enable `allow_mention: true` or `allow_bot: true`, and never match bot/agent/system/official senders or 1:1 bot chats.
- Evaluate exact and wildcard rules by union while giving exact `sender_id` rules precedence over `"*"` when prefixes tie in length; non-matching non-owner DMs continue falling back to `guest_dm_*` unchanged.
- Update `persona-extension.json` (`sender_id` pattern `^(\*|[A-Za-z0-9_.:-]+)$`), `l10n/{zh-Hans,en,ja}.json`, and `README.md`.

## 0.12.0 - 2026-12-26

- Add optional `allow_bot` boolean (default `false`) to `agent_trusted_rules` so an explicitly opted-in rule can authorize a specific bot/agent sender (`sender_type` `"bot"`/`"agent"` or a group member marked as `bot`)—including in a 1:1 bot chat—to trigger the full `/agent` assistant.
- Keep `allow_bot` fail-closed by default: non-opt-in rules continue rejecting bot/agent senders and bot chats, unknown non-`user` sender types and `official`/`system` chats stay blocked, mixed rules for the same `sender_id` match bot senders against `allow_bot: true` rules only, and all anti-loop guards (AI reply suffixes, recalled/deleted/system/old/hook/outgoing messages, chat filters, `scope`, `chat_id`, `prefixes`, `allow_mention`, and `require_mention`) remain strictly enforced.
- Add `en`, `zh-Hans`, and `ja` localization entries for `agent_trusted_rules.allow_bot`.

## 0.11.0 - 2026-12-25

- Set guest triggers, topics and replies per visitor and restrict them by group. Update the hub before adding rules. Both lists start empty.

## 0.10.3 - 2026-12-25

- Retry a visitor request whose first receipt was lost with idempotent success, so the answer target is still registered without starting a second turn.
- Declare the `plain` guest trigger and `topic_root` field in the public channel contract.

## 0.10.2 - 2026-12-25

- Catch up on what came in while disconnected instead of only the newest message of each chat (#41600). The feed sync kept the newest message of every chat before it looked for gaps, and the newest kept position is what tells a gap, so only that one message came in and the ones before it were lost for good, also in chats heard from before. Gaps are now closed first, and a chat whose gap could not be fetched keeps it for the next connection.
- Close the gap of every chat the feed shows behind, up to 100 per connection with direct chats first, instead of the 30 newest unread ones. Muted groups heard from before are included, so a mention there is not missed.

## 0.10.1 - 2026-12-25

- Include the indexed topic lookup and guarded inbox settlement from 0.9.8 in the visitor release.

## 0.10.0 - 2026-12-25

- Add optional plain direct messages, scoped group mentions and silent topic filtering for allowlisted guests. Update the hub before enabling the new triggers.
- Require an explicit prefix or a real mention and a verified same-chat chain for direct-message quotes, even when ordinary direct messages are enabled. Keep replies under the visitor's message and suppress them if the owner has already replied in the same chain.

## 0.9.8 - 2026-12-25

- Optimize `Store.topic_messages` to use the existing `messages_topic (chat, root)` and `messages(id)` indexes instead of scanning every message in a chat via `messages_chat`, eliminating multi-minute `connector.inbox.settle` timeouts and sustained worker-thread CPU/read-syscall storms on large chats with many topics.
- Batch feed/read-state chat upserts (`Store.upsert_feed_chats`) into a single SQLite transaction, deduplicate threads and cache per-chat lookups inside `inbox_settle`, and guard `inbox_settle` against concurrent pile-up across the RPC worker pool when an earlier settle call is still in flight.

## 0.9.7 - 2026-12-25

- Deduplicate trailing standalone reply suffix lines in `channel.send`, push messages, guest DM replies and guest refusal notices so replies that already end with `agent_reply_suffix` (or `guest_dm_reply_suffix` / route `suffix`) are not emitted with a doubled footer.

## 0.9.6 - 2026-12-24

- Add an optional per-command `"reply_in_thread": true|false` field to structured `agent_command_threads` rules. When set, it overrides the global `agent_reply_in_thread` switch for that command's acknowledgement (`ack_text`) and final answer, including the `agent_quoted_reply_target` root choice; when omitted, the global setting applies. The value must be a native JSON boolean (strings, numbers and `null` are rejected at startup). A request already written inside a topic always answers in that same topic regardless of the command value, preserving the existing invariant. Plain `/command` entries and rules without the field are unchanged. Add `en`, `zh-Hans` and `ja` localization for the setting.

## 0.9.5 - 2026-12-24

- Surface the signed-in user's own emoji reactions (`my_reactions=...`) in the leading metadata header of `larkx_messages` and `larkx_context` lines while leaving messages without reactions unchanged and exposing no other participant identities.
- Reuse the local SQLite `reactions` cache and refresh stale or missing entries when signed in under the existing `REACTION_LOOKUP_MOST` cap, freshness intervals, error classification, backoff/cooldown, and log coalescing, degrading gracefully when offline or when upstream lookups fail.
- Update `larkx_messages`/`larkx_context` tool descriptions and `assistant/instructions.md` to document owner reaction display and `larkx_message_emotions` for aggregate counts or older messages.

## 0.9.4 - 2026-12-24

- Add `fail_closed` (default `false`) and an optional one-line `fail_closed_text` to a route's `outbound_hook`. With `fail_closed`, a hook that times out, exits nonzero, writes more than 64 KiB, answers invalid or empty output, fails the trust checks, was loaded from a `routes.json` that could not be reloaded, is no longer private, or changed while sending, or meets an unknown chat kind no longer lets the original reply out: the reply becomes `fail_closed_text` (plain, without the suffix) or is suppressed. An unsendable native post or image takes the same path unless `fallback_to_inner` applies. Without the option nothing changes.
- Let a `command_hook_targets` entry with `"reply": true` list `forward_from` chat ids. Its answer `{"forward": {"message_id": "…"}}` then forwards that known message natively (Feishu's single-message forward) into the command's own chat or topic, once per command. Only messages of the listed chats qualify, never system, recalled or deleted ones, and the destination cannot be chosen.

## 0.9.3 - 2026-12-24

- Reload `routes.json` when it changes, without restarting the extension. Only a private regular file (owned by you or root, no group or world write) is reloaded. A file that fails to load or is no longer private is logged once and the last loaded routes stay; a reply on a route whose `outbound_hook` came from the older file then fails and can be retried, instead of going out as unrendered text. A pending reply whose route was reloaded uses the reloaded hook.
- Add the route option `bypass_chat_filters` (default `false`) so an owner's own command can pass `group_chat_filters` / `dm_chat_filters`. `agent_trusted_rules` triggers never inherit it and always honor the filters.
- Add the group's verified `open_chat_id` (`oc_…`) to the assistant's conversation context when Feishu reports it.

## 0.9.2 - 2026-12-24

- Tell a visitor in their private chat why their conversation was not started when the hub refuses it (`guest_start_refused`): the hub's reason goes under their request once the retries are spent, with the guest DM reply suffix. Other failures are still only logged.

## 0.9.1 - 2026-12-23

- Merge `persona-extensions` `0.7.3`–`0.9.0` increments (reaction lookup error classification/backoff/log coalescing, `agent_trusted_rules`, and `require_mention`) into the monorepo while preserving monorepo `0.7.3` `PERSONA_EXTENSION_SANDBOXED` loopback routing (`#38826`) and `0.7.4` `guest_dm_reply_suffix` (`#39779`), ensuring both reply suffixes block trusted-sender triggers as well.

## 0.9.0 - 2026-12-23

- Add optional `require_mention` boolean (default `false`) to `agent_trusted_rules` so a trusted-sender rule can require both a structured `@me` mention (real Feishu AT element for the signed-in account; `@all` and plain text never count) and an allowed trigger prefix (such as `@owner /agent task`) to invoke the full `/agent` assistant. Plain prefix-only messages without `@me` do not trigger (and skip on-demand `chat_info` lookups for `dm`/`group` rules), while plain `@me` messages without an allowed prefix continue falling back to `guest_dm_*` when enabled.
- Enforce mutual exclusion between `allow_mention: true` and `require_mention: true` during configuration validation and deduplication, keep `require_mention` active regardless of the global `agent_mention` mention-only toggle, and add `zh-Hans`, `en`, and `ja` localization entries.

## 0.8.0 - 2026-12-23

- Add structured `agent_trusted_rules` (Persona ObjectList schema, up to 64 rules, default empty) so trusted non-owner senders can trigger the full `/agent` assistant with:
  - Configurable `scope`: `chat` (exact `chat_id`), `dm` (all 1:1 direct chats), `group` (all group and topic chats), or `all` (both direct and group chats), with fail-closed conversation type verification.
  - Per-rule `prefixes` (optional delimited string; empty defaults to `/agent`; supports one or more prefixes separated by commas, semicolons, spaces, or newlines with strict validation forbidding whitespace, control characters, colons, leading `@`, reserved commands such as `/stop`, `/help`, `/new`, `/main`, `/status`, and AI reply-suffix conflicts).
  - Opt-in `allow_mention` boolean (default `false` so routine `@me` mentions in group or global scopes do not trigger the full assistant; messages combining a structured `@me` with an allowed prefix such as `@me /agent ...` still trigger by prefix).
- Evaluate multiple rules matching the same `(sender_id, chat_id)` by union (longest matching prefix wins, then route match, then most specific scope), strictly filter system, bot, recalled, deleted, old, historical, hook, and reply-suffix messages, and inject an actual-requester notice (sender name, `sender_id`, matched trust scope, original text, and structured mentions) into the assistant's context.
- Preserve existing owner `/agent`, self-mention, `agent_command_threads`, `routes.json`, `command_hooks`, and `guest_dm_*` behavior: matching trusted requests take the full `/agent` path (and never fire owner command hooks), while non-matching DMs (including `@me` when `allow_mention` is `false`) fall back cleanly to `guest_dm_*`.
- Persist triggered trusted request records in `larkx.db` (`trusted_requests`) so `channel.send` authorizes answers to triggered trusted requests (including across restarts) while rejecting untriggered or recalled non-owner messages, and use the signed-in owner account for command acknowledgements.
- Add `en`, `zh-Hans`, and `ja` localization entries for `agent_trusted_rules`.
