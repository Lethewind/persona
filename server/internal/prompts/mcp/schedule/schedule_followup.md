{{if .Sota}}One wake (RFC3339/1h). Group wake_on needs from. Prefer task watches. Repeat via schedule_routine. Omit thread_id for a new card in an opted-in Feishu group (oc_).

```json
{
  "type": "object",
  "required": ["at", "prompt"],
  "properties": {
    "at": {"type": "string"},
    "prompt": {"type": "string"},
    "title": {"type": "string"},
    "wake_on": {
      "type": "object",
      "required": ["source", "chat"],
      "properties": {
        "source": {"type": "string", "enum": ["lark", "larkx", "larkcli", "whatsapp"]},
        "chat": {"type": "string"},
        "thread": {"type": "string"},
        "from": {"type": "array", "items": {"type": "string"}}
      }
    },
    "push": {"type": "string", "enum": ["every", "asked"]},
    "delivery": {{template "shared/schedule_delivery_schema" "compact"}},
    "user_requested": {"type": "boolean"}
  },
  "additionalProperties": false
}
```{{else}}`at` wakes once; prefer task_review on tasks. Wakes reset hops ≤1/10m. `at`: RFC3339/30m/2h/1d. Repeat via `every` (5m-7d) or 5-field `cron` (user zone, ≥5m; aliases, 0/7=Sun, day OR); never chain. `until`: no bare clock time.

Main model/permissions; overrides need `new_conversation`. `fresh_each_run`: new chat/run + state note.

Link with `todo_id` (omit=keep, ""=clear); recurring runs track its progress and ask on stalls. `stall_policy: keep_waiting` needs external `waiting_kind` (≤72h). Recurring changes need a phone card unless `user_requested` (verified) or `autonomous`; one-offs need none.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["prompt"],
  "properties": {
    "todo_id": { "type": "string" },
    "stall_policy": {
      "type": "string",
      "enum": ["ask", "keep_waiting"],
      "description": "default ask; needs todo_id"
    },
    "fresh_each_run": { "type": "boolean" },
    "user_requested": {
      "type": "boolean",
      "description": "server-verified; owner asked this turn"
    },
    "at": {
      "type": "string",
      "description": "every starts after one interval"
    },
    "every": {
      "type": "string",
      "description": "e.g. 30m"
    },
    "cron": {
      "type": "string",
      "description": "e.g. */30 9-18 * * 1-5"
    },
    "prompt": {
      "type": "string"
    },
    "tags": { "type": "array", "items": { "type": "string", "maxLength": 64 }, "maxItems": 16, "description": "Trim; dedupe in order; omit=keep, []=clear." },
    "title": {
      "type": "string"
    },
    "new_conversation": { "type": "boolean" },
    "wake_on": {
      "type": "object",
      "description": "one-off: wake on a chat reply, else at `at`",
      "required": ["source", "chat"],
      "properties": {
        "source": { "type": "string", "enum": ["lark", "larkx", "larkcli", "whatsapp"] },
        "chat": { "type": "string" },
        "thread": { "type": "string", "description": "larkcli topic id" },
        "from": {
          "type": "array",
          "items": { "type": "string" },
          "description": "user ids/names (required in groups)"
        }
      }
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "asked=watches only (recurring default); every=push/run (one-shot default); omit=keep"
    },
    "inbox": {
      "type": "string",
      "enum": ["off", "worthy", "every"],
      "description": "default off"
    },
    "inbox_source": {
      "type": "string",
      "maxLength": 24,
      "description": "label (\"\"=Scheduled Tasks; omit=keep)"
    },
    "inbox_folder": {
      "type": "string",
      "description": "folder (\"\"=default; omit=keep)"
    },
    "delivery": {{template "shared/schedule_delivery_schema" "followup"}},
    "until": {
      "type": ["string", "null"],
      "description": "RFC3339 or 30m/2h/1d; null clears"
    },
    "catch_up_window_minutes": {
      "type": "integer",
      "minimum": 0,
      "maximum": 1440,
      "description": "daily/cron: max late minutes (0=30m; 30-1440); one latest run only; omit=keep"
    },
    "tier": { "type": "string", "description": "role; replaces launcher/model/effort" },
    "launcher": {
      "type": "string",
      "description": "own launcher; \"\"=Main, omit=keep"
    },
    "model": {
      "type": "string",
      "description": "\"\"=default; omit=keep"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"]
    }
  }
}
```{{end}}
