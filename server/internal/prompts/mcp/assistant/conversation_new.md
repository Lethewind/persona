Open requested chat. Return ID/preset. Report via conversation_send, notify once on failure/silence. Honor read-only.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "text"
  ],
  "properties": {
    "task": {
      "type": "boolean",
      "description": "Only if requested: bind independent task with shared memory (default false)"
    },
    "text": {
      "type": "string",
      "description": "Standalone first message"
    },
    "machine_id": {
      "type": "string"
    },
    "tags": {
      "type": "array",
      "items": {
        "type": "string"
      },
      "description": "If asked, max 10 of 32 chars"
    },
    "tier": {
      "type": "string",
      "description": "Active preset/alias"
    },
    "pin": {
      "type": "boolean",
      "description": "Seek direction approval after turn one"
    },
    "quote": {
      "type": "string",
      "description": "latest, message ID or exact user quote"
    }
  }
}
```
