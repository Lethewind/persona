Search the local WhatsApp SQLite index, across all chats or within one chat. Matches message text and sender names (Latin full-text terms and CJK substrings, newest first) and, separately, chat names and the names of linked contacts (saved full/first name, push name, business name, phone number; case-insensitive substrings, every word must match). Returns JSON {query, results: [{chat, message}], matched_chats: [{chat, matched_by, local_messages, may_need_backfill}], backfill_hint}. Each chat carries local_messages, the number of its messages stored locally. The local index often holds only the last one or two messages of a chat (for example a single attachment with no text): may_need_backfill is true when a chat has at most 5 local messages, and backfill_hint names those chats. When a chat you are looking for has may_need_backfill, call whatsapp_history_backfill for it and search again before saying there is no record. Name matches ignore since/until. Read-only; never contacts the phone.

```json
{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "Search keywords"},
    "chat": {"type": "string", "description": "Optional chat JID, phone number, or exact chat name to restrict search"},
    "limit": {"type": "integer", "minimum": 1, "maximum": 50, "description": "Maximum number of matches to return (default 20)"},
    "since": {"type": "string", "description": "Only messages at or after this time (RFC 3339 or YYYY-MM-DD)"},
    "until": {"type": "string", "description": "Only messages before this time (RFC 3339 or YYYY-MM-DD)"}
  },
  "required": ["query"],
  "additionalProperties": false
}
```
