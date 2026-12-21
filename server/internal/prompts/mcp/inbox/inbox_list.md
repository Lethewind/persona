List items in the user's Persona Inbox (read-only). By default returns open items sorted with urgent and newest first. Use `status` (`open`, `done`, or `all`), `source` (for example `lark`, `mail`, `github`, `imessage`), `folder` (a `/`-separated folder path prefix, or `unfiled` for items in no folder), `query` (case-insensitive substring match across title, sender, summary, preview and recap), and `limit` (default 20, max 50) to filter. Each line includes the item `id` you can pass to `inbox_get` for full details. Excluded chats under Inbox visibility settings are omitted.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "status": {
      "type": "string",
      "enum": ["open", "done", "all"],
      "description": "Filter by item state: open (default), done, or all"
    },
    "source": {
      "type": "string",
      "description": "Optional source filter (for example lark, mail, github, imessage)"
    },
    "folder": {
      "type": "string",
      "description": "Optional folder path prefix (matches the folder and its subfolders), or 'unfiled' for items in no folder"
    },
    "query": {
      "type": "string",
      "description": "Optional case-insensitive substring filter across title, sender, summary, preview, and recap"
    },
    "limit": {
      "type": "integer",
      "description": "Maximum number of items to return (default 20, max 50)"
    }
  }
}
```
