IM (no CLI/ask_user); approval/oc_ grant; verify uncertain. {{template "shared/visible_write_entities" .}} {{template "shared/visible_write_im" .}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "channel": { "type": "string" },
    "target": { "type": "string", "description": "oc_/ou_/feedId" },
    "text": { "type": "string", "minLength": 1 },
    "mentions": { "type": "array", "items": { "type": "object" }, "description": "{user_id,name}" },
    "reply_to": { "type": "string" },
    "reply_in_thread": { "type": "boolean" },
    "source_account": { "type": "string" },
    "idempotency_key": { "type": "string", "minLength": 1, "maxLength": 200 },
    "msg_type": { "type": "string", "enum": ["notify", "ask", "reply", "handoff", "announce"] },
    "single_ask": { "type": "string", "maxLength": 500 },
    "source_facts": { "type": "array", "items": { "type": "string" }, "maxItems": 20 },
    "prior_thread_ref": { "type": "string", "maxLength": 200 },
    "allow_long": { "type": "boolean" },
    "allow_truncated_url": { "type": "boolean" },
    "purpose": { "type": "string", "enum": ["inform", "ask", "review", "signoff"] },
    "verbatim": { "type": "boolean" }
  },
  "required": ["channel", "target", "text", "idempotency_key"],
  "additionalProperties": false
}
```
