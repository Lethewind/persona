{{if .Sota}}Send to an Agent (`effort` sets running effort; `resume`+`resume_why` resumes); `agent_send_advanced` for tasks/handoffs/waits.

```json
{
  "type": "object",
  "required": ["machine", "session_id", "text"],
  "properties": {
    "machine": {"type": "string"},
    "session_id": {"type": "string"},
    "text": {"type": "string"},
    "effort": {"type": "string", "enum": ["auto", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"]},
    "resume": {"type": "boolean"},
    "resume_why": {"type": "string"},
    "attachments": {"type": "array", "maxItems": 8, "items": {"type": "string"}, "description": "Absolute paths of conversation attachments."}
  },
  "additionalProperties": false
}
```{{else}}Send the request; busy Agents may queue it. Give task with done_when for new work, or again on your open task (keeps title, updates criteria). For part_of/after use task_plan. Omit task for replies; same-feature follow-ups reuse this Agent. Failed sends create no task. /exit or /quit stops and keeps the tab.

dialog_open: retry with dismiss_notice only when Enter alone closes it; permissions/pickers: tell the user or use interaction_answer.

Resume stopped Agents with resume+resume_why (owner/exit stops need the owner; todo_id returns it to its own to-do). For `handoff`, give commit `head` or non-code `artifact_ref` (receiver confirms). Node ack starts result wait.

`wait_seconds` observes ≤50s after dispatch, inline: completed(this input's reply), question(pending interaction_id), timeout/cancelled/unavailable/interrupted/failed, input/session ids. Never answers questions, accepts tasks, resends, cancels. task_review still supervises. Older nodes time out, no wrong reply.

For ordinary non-handoff sends, `reply_wake` selects `immediate` (default), `deferred` (`interval_seconds`, default 600), or `none` (replies stay readable with agent_read; no reply-only wake). `interval_seconds` is deferred-only; `immediate` or `none` with it is refused before sending. Completion, review, failure, blocked, question and decision signals are unchanged.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine", "session_id", "text"],
  "properties": {
    "communication_scope": {"type":"object","description":"Main-only approval request; no dispatch"},
    "communication_authorization_id": {"type":"string"},
    "wait_seconds": {
      "type": "integer",
      "minimum": 0,
      "description": "0/omitted: normal receipt"
    },
    "reply_wake": {"type":"object","required":["mode"],"additionalProperties":false,"properties":{"mode":{"type":"string","enum":["immediate","deferred","none"]},"interval_seconds":{"type":"integer","minimum":1,"maximum":21600,"description":"deferred only; immediate/none: error; default 600"}}},
    "machine": {
      "type": "string"
    },
    "session_id": {
      "type": "string"
    },
    "text": {
      "type": "string"
    },
    "effort": {
      "type": "string",
      "enum": ["auto", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"],
      "description": "Set running Agent's effort before sending (persists on session; e.g. max plan, high code, low diff/rebase)"
    },
    "inbox_item": {
      "type": "string",
      "description": "Inbox ID to link to the task"
    },
    "resume": {
      "type": "boolean",
      "description": "resume with its context; text is its first message"
    },
    "resume_why": {
      "type": "string",
      "description": "shown to the user"
    },
    "todo_id": {
      "type": "string",
      "description": "with resume: re-link the stopped Agent's open/done to-do (done needs owner confirmation); omit to adopt"
    },
    "dismiss_notice": {
      "type": "boolean",
      "description": "Press Enter first to close an \"Enter to continue\" notice; other dialogs still refuse"
    },
    "attachments": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "absolute paths of files/images from this conversation; copied and appended; others refused"
    },
    "handoff": {
      "type": "object",
      "required": ["todo_id", "receiving_todo_id", "check", "until"],
      "additionalProperties": false,
      "properties": {
        "todo_id": { "type": "string" },
        "receiving_todo_id": { "type": "string" },
        "head": { "type": "string", "description": "Full candidate commit ID" },
        "artifact_ref": { "type": "string", "description": "URL or path of the verified artifact; non-code stages, instead of head" },
        "stage": { "type": "string", "description": "research, proposal, docs, review, configuration, ..." },
        "summary": { "type": "string", "description": "what the gate covers, briefly" },
        "deliverables": { "type": "array", "maxItems": 8, "items": { "type": "string" } },
        "open_risks": { "type": "array", "maxItems": 8, "items": { "type": "string" } },
        "check": { "type": "string" },
        "until": { "type": "string", "description": "Duration or RFC 3339 deadline" }
      }
    },
    "task": {
      "type": ["object", "null"],
      "description": "new work: make it your supervised task first (main or a lead); null for a reply",
      "additionalProperties": false,
      "properties": {
        "title": {
          "type": "string",
          "description": "{{if eq .Lang "en"}}the task in a short line (English, under 20 characters){{else if eq .Lang "ja"}}短いタスク名（日本語、20文字未満）{{else}}the task in a short line (Chinese, under 20 characters){{end}}"
        },
        "done_when": {
          "type": "array",
          "maxItems": 6,
          "items": { "type": "string" },
          "description": "checkable results (a merged PR, a sheet's link, the live system's answer)"
        },
        "expect_minutes": {
          "type": "integer",
          "description": "minutes from now; longer without progress counts as stuck"
        }
      }
    }
  }
}
```{{end}}
