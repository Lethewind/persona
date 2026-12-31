# Feishu On-Call setup

Run feishuoncall_health. Use the returned setup_guide_path and fix missing settings one at a time. Register a bot with the public Feishu Open Platform, enable long connections for message receipt, bot joins and card actions, and authorize only the required chats. Configure the bot profile locally with lark-cli. Never paste credentials into chat, arguments or logs. Use a protected input prompt such as read -rs for interactive entry and clear the value afterwards.

Set app_id and lark_profile. Keep mention_watcher_enabled=false unless an operator has configured an authorized local message archive. Limit allowed_chat_ids to a test group. Confirm group membership before feishuoncall_policy_update. For owner recognition, use owner_union_id from an authorized /open-apis/authen/v1/user_info response or bot_owner_open_id from the bot's own app. Verify is_owner with a test message.

Only configure audited read-only adapters. Test a synthetic alert with automatic replies disabled. Check setup_status=ready and the individual event channels before enabling real traffic. A visible executable does not prove data access.

For a non-sending setup check, set the test group separately from the allowlist and use Run diagnostics next to Refresh. A selected diagnostic computer runs the scoped readers via Persona Link. Verify reader paths there. For a trace handoff, choose an existing private directory visible to both extensions and allow the group on both sides. Begin with manual preview. For membership observation, use a listener already in the group and verify its operator and owner IDs. Leave invitations off unless the owner explicitly enables them.
