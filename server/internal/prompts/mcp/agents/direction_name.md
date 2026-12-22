Main only: name a current or ended direction for the app and work log. Use the owner’s short name without date or kind. Last edit wins. Clear to show the project name or cleaned chat title.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id", "name"],
  "properties": {
    "id": {
      "type": "string",
      "description": "the leader conversation's id (persona_settings get assistant.leaders, conversations_list)"
    },
    "name": {
      "type": "string",
      "description": "the direction's name, at most 40 characters; empty to clear it"
    }
  }
}
```
