# Feishu Multi-Bot (`feishu-bots`)

Publish and manage multiple independent Feishu / Lark custom-app bots inside a single Persona installation without routing their conversations into Persona's main chat.

## Features

1. **Multiple Independent Feishu Bots**: Add any number of Feishu/Lark Open Platform bot apps (`app_id` + `app_secret`), each running its own persistent WebSocket long connection (no public IP required).
2. **Per-Bot Dedicated System Prompt & Non-Main Isolation**: Every bot has its own `system_prompt`, optional Persona `space`, `launcher`, and `machine_id`. Conversations always open with `main: false` under `per_thread` (default), `per_chat`, or `new_each` routing so they never pollute the owner's main chat.
3. **Passive & Semi-Proactive Group Engine (Inspired by `self-agent`)**:
   - **L1 `shadow`**: Silent background investigation on unmentioned group messages (with anti-chatter filtering and cooldowns), caching structured briefs for 3-layer recall (exact quoted/root message, same thread, recent chat window) when someone later `@`-mentions the bot.
   - **L2 `confirm`**: Silent background investigation followed by an owner DM confirmation card (`Send to group` / `Dismiss`).
   - **L2.5 `triage`**: Silent triage with `NO_REPLY` zero-trace suppression when no intervention is needed; posts clean cards directly into the main group stream (or thread in topic groups) when actionable findings exist.
   - **L3 `reply`**: Direct auto-reply on matched regex rules.
   - **Wildcard Dynamic Groups (`chat_id: "*"`)**: Match dynamic oncall/incident groups by `chat_name_pattern`, `chat_desc_pattern`, and `chat_exclude_pattern` (e.g. `[solved]`), with `trigger_on_join` via `im.chat.member.bot.added_v1` plus incremental chat-list polling (seeding existing chats on first boot so old groups are never replayed).
   - **Non-Owner Permit Flow**: Choose `owner_only`, `ask_owner` (sends an interactive DM approval card with Once / Always User / Always Chat / Deny), or `allow_all`, paired with outbound secret and local-path redaction.
4. **Automatic Feishu VC Meeting Attendance & Wake-Triggered Read-Only In-Meeting Q&A**:
   - Configure per-bot `meeting_auto_join`, `meeting_accept_invites`, title include/exclude keywords, greeting message, and custom summary prompt. Includes single-bot-per-meeting arbitration (preventing Feishu's `121007` conflict), real-time `vc.bot.meeting_activity_v1` ingestion with deduplicated 5-second polling fallback, and automatic post-meeting summary delivery.
   - **Opt-In Wake-Triggered In-Meeting Q&A (`meeting_qa_enabled`, default `false`)**: Strictly never interrupts ordinary captions or unrelated chat. Triggers only when an in-meeting chat message explicitly `@`-mentions/addresses the bot or matches `meeting_wake_keywords` (falling back to bot name/app name when empty), or when a live caption explicitly matches `meeting_wake_keywords`. Enforces multi-layer self-echo suppression, push+poll deduplication, per-meeting cooldown (`meeting_qa_cooldown_sec`, default `10`s), and single in-flight turn serialization.
   - **Per-Meeting Isolated Read-Only Conversation**: Binds at most one dedicated non-main Persona conversation (`main: false`) per `meeting_id` (never shared across meetings and never entering the main chat), optionally configured via `meeting_space`, `meeting_launcher`, `meeting_model`, and `meeting_effort`. Sends a bounded rolling transcript window on the first question and only incremental transcript updates on follow-up questions, runs in Persona's read-only permission mode (`plan`) plus strict read-only system-prompt guardrails, and posts concise, plain-text, outbound-redacted replies back to the meeting chat via `BotMeetingMessage`.

## Open Platform Permissions

- Messaging & cards: `im:message`, `im:message:send_as_bot`, `im:message.p2p_msg:readonly`, `im:message.group_at_msg:readonly` (or `im:message.group_msg` for unmentioned proactive rules), `im:chat:readonly`.
- Events (long connection): `im.message.receive_v1`, `im.chat.member.bot.added_v1`, `card.action.trigger`.
- Meetings (optional): `vc:meeting.bot.join:write`, `vc:meeting.meetingevent:read`, `vc:meeting:readonly`, `vc:meeting.message:write`, plus events `vc.bot.meeting_invited_v1`, `vc.bot.meeting_ended_v1`, and `vc.bot.meeting_activity_v1`.
