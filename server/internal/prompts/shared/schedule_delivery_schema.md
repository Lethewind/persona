{
  "type": {{if eq . "routine"}}["object", "null"]{{else}}"object"{{end}},
  {{if ne . "compact"}}"description": "Opted-in Feishu group (oc_). Omit thread_id for a new card or reply to an omt_ thread or om_ root.",{{end}}
  "required": ["channel", "chat_id"],
  "properties": {
    "channel": {"type": "string", "enum": ["feishu"]},
    "chat_id": {"type": "string"},
    "thread_id": {"type": "string"}
  }
}
