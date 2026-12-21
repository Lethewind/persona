{{if .Sota}}Read a task by id (view: summary by default, full for notes and history), or up to 20 ids as compact rows.{{else}}{{if eq .Lang "ja"}}ID で状態・基準・進捗を確認。view は既定 summary、full で完全なメモと履歴。ID 不明は task_list。ids: up to 20 compact rows.{{else if eq .Lang "en"}}Read task state, criteria and progress by ID. view defaults to summary; use full for complete notes or history. ids reads up to 20 tasks as compact rows. Use task_list for IDs.{{else}}按 ID 读任务；默认 summary，full 完整。ids: up to 20 compact rows.{{end}}{{end}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "id": {"type": "string"},
    "ids": {"type": "array", "items": {"type": "string"}, "maxItems": 20},
    "view": {"type": "string", "enum": ["summary", "full"]}
  }
}
```
