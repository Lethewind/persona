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
4. **Automatic Feishu VC Meeting Attendance**: Configure per-bot `meeting_auto_join`, `meeting_accept_invites`, title include/exclude keywords, greeting message, and custom summary prompt. Includes single-bot-per-meeting arbitration (preventing Feishu's `121007` conflict), live caption polling, and automatic post-meeting summary delivery.

## Open Platform Permissions

- Messaging & cards: `im:message`, `im:message:send_as_bot`, `im:message.p2p_msg:readonly`, `im:message.group_at_msg:readonly` (or `im:message.group_msg` for unmentioned proactive rules), `im:chat:readonly`.
- Events (long connection): `im.message.receive_v1`, `im.chat.member.bot.added_v1`, `card.action.trigger`.
- Meetings (optional): `vc:meeting.bot.join:write`, `vc:meeting.meetingevent:read`, `vc:meeting:readonly`, `vc:meeting.message:write`, plus events `vc.bot.meeting_invited_v1` and `vc.bot.meeting_ended_v1`.
