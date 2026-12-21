Create/edit routine (`id`: list_followups). `time` (HH:MM 24h)+`weekdays` (1=Mon-7=Sun; omit=daily) or `cron` (5-field or @hourly/@daily/@weekly/@monthly/@yearly) in the user's zone (≥5m; 0/7=Sun; Vixie OR; no seconds/@every/TZ=; check next runs).{{if .Sota}}

Use `every` (5m–7d) for interval follow-ups or `at` for a one-off with advanced options. `stall_policy`, `new_conversation` and `wake_on` select that path, which needs a prompt and time, interval or cron rule. Edit by `id` or set a clock time with `time` and optional `weekdays`.

{{else}} {{end}}Inherits Main launcher/model/effort (`launcher` empty=Main; `model` id, empty=default); `tier` (role) replaces them. `fresh_each_run`: separate run chat + note. `todo_id`: supervised to-do (""=clear; tracks progress/stalls). `page_id` (pg_): immutable dashboard; options enforced. `report`: daily north-star lines. `until`: RFC3339 or 30m/2h/1d; null clears. `run_if`: owner-approved pre-run shell check (0 runs/1 skips; null removes). Recurring writes need a card unless `user_requested` or `autonomous`; pause/delete need none. Clear a resolved current radar alert: only `id`, `ack_alert` (row's alert_id), optional audit `ack_note`; responsible supervisor only; later occurrences alert again.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": { {{- if .Sota}}
    "at": { "type": "string", "description": "RFC3339 or a delay such as 30m; can set the first run of an interval" },
    "every": { "type": "string", "description": "Interval 5m–7d; the first wake is after one interval" },
    "stall_policy": { "type": "string", "enum": ["ask", "keep_waiting"], "description": "Keep waiting only on an external dependency for at most 72h; requires todo_id" },
    "new_conversation": { "type": "boolean", "description": "Run the follow-up in its own conversation" },
    "wake_on": {
      "type": "object",
      "description": "One-off: wake on a chat reply or at the fallback time",
      "required": ["source", "chat"],
      "properties": {
        "source": {"type": "string", "enum": ["lark", "larkx", "larkcli", "whatsapp"]},
        "chat": {"type": "string"},
        "thread": {"type": "string"},
        "from": {"type": "array", "items": {"type": "string"}, "description": "Senders; required for groups"}
      }
    },{{end}}
    "todo_id": {
      "type": "string"
    },
    "page_id": {
      "type": "string"
    },
    "fresh_each_run": { "type": "boolean" },
    "user_requested": {
      "type": "boolean",
      "description": "server-verified; owner asked this turn"
    },
    "id": {
      "type": "string"
    },
    "tags": { "type": "array", "items": { "type": "string", "maxLength": 64 }, "maxItems": 16, "description": "Trim; dedupe in order; omit=keep, []=clear." },
    "title": {
      "type": "string"
    },
    "prompt": {
      "type": "string"
    },
    "time": {
      "type": "string"
    },
    "weekdays": {
      "type": "array",
      "items": {
        "type": "integer",
        "minimum": 1,
        "maximum": 7
      }
    },
    "cron": {
      "type": "string"
    },
    "enabled": {
      "type": "boolean"
    },
    "report": {
      "type": "boolean"
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "asked=watches only (default); every=push/run"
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
      "description": "\"\"=default; omit=keep"
    },
    "delivery": {
      "type": ["object", "null"],
      "description": "Feishu result thread from context (oc_ chat_id; omt_ or om_ root thread_id); omit=DM",
      "required": ["channel", "chat_id", "thread_id"],
      "properties": {
        "channel": { "type": "string", "enum": ["feishu"] },
        "chat_id": { "type": "string" },
        "thread_id": { "type": "string" }
      }
    },
    "run_if": {
      "type": ["object", "null"],
      "properties": {
        "command": {"type": "string", "maxLength": 4096},
        "timeout_s": {"type": "integer", "minimum": 1, "maximum": 60, "default": 30},
        "on_error": {"type": "string", "enum": ["run", "skip"], "default": "run"}
      },
      "required": ["command"],
      "additionalProperties": false
    },
    "until": {
      "type": ["string", "null"]
    },
    "catch_up_window_minutes": {
      "type": "integer",
      "minimum": 0,
      "maximum": 1440,
      "description": "daily/cron: max late minutes (0=30m; 30-1440); latest run only; omit=keep"
    },
    "launcher": {
      "type": "string"
    },
    "model": {
      "type": "string"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"]
    },
    "tier": {
      "type": "string"
    },
    "ack_alert": {
      "type": "string"
    },
    "ack_note": {
      "type": "string",
      "maxLength": 300
    }
  }
}
```
