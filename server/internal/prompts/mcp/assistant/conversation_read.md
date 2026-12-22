Read or search.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id"],
  "properties": {
    "id": {
      "type": "string"
    },
    "turns": {
      "type": "integer"
    },
    "mode": {
      "type": "string",
      "enum": ["full", "summary", "final_only"]
    },
    "include_tools": {
      "type": "boolean"
    },
    "include_segments": {
      "type": "boolean"
    },
    "segment": {
      "type": "string"
    },
    "query": {
      "type": "string"
    },
    "max_bytes": {
      "type": "integer"
    },
    "offset": {
      "type": "integer"
    }
  }
}
```
