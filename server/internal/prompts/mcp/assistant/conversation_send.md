{{if .Sota}}Relay to a chat (wakes idle, queues busy; wake=false FYI). Quote users verbatim; never retry refusals.{{else}}Wakes idle, queues behind busy turns. wake:false never wakes. wake_by sets a deadline. Hop cap: main free; wake resets; 1st reply free. Refused: no retry. quote user words once free; main starts verbatim. Task titles.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "required": ["id", "text"],
  "properties": {
    "id": {
      "type": "string",
      "description": "ID/8-char prefix"
    },
    "text": {
      "type": "string"
    },
    "quote": {
      "type": "string",
      "description": "\"latest\", id, or exact user words"
    },
    "wake": {
      "type": "boolean",
      "description": "Default true. False for ack/FYI only, never for answers."
    },
    "wake_by": {
      "type": "string",
      "description": "30m/4h/1d or RFC3339 (1m-6d)"
    },
    "priority": {
      "type": "string",
      "enum": ["normal", "urgent", "p0"]
    },
    "interrupt": {
      "type": "boolean"
    }
  }
}
```
