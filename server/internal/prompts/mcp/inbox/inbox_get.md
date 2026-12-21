Read the full read-only details of one Persona Inbox item by its `id` (from `inbox_list` or `inbox_folders`): returns metadata (source, kind, status, tier, folder, sender, timestamps), summary, recap, preview/body text, handling state, pending suggestion summary if present, and linked follow-up or parent references. Respects Inbox visibility boundaries and never modifies or sends anything.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id"],
  "properties": {
    "id": {
      "type": "string",
      "description": "Inbox item id (from inbox_list or inbox_folders)"
    }
  }
}
```
