Main/lead, readonly, user_requested, preapproved start now. Others/owner steps need 开始. Queued≠started. Edits: readonly=false. Honor org readonly. Explicit repo URL/path wins. Optional lookup only for repo work. See persona-work references/task-plan.md.{{if .CollaborationRoles}} Use a worker role in `tier` or omit for default. Persona tries its ordered fallbacks on the chosen computer. Set `model`, `effort` or `speed` only on explicit request. For a review or verify stage that needs independent checks, set stages[].parallel_roles to 2-4 unique @roles; every seat checks the same commit read-only, and one merged rework returns to the writer.{{end}}

wait_seconds only observes one immediate task dispatch inline ≤50s: completed(this input's reply), question(pending interaction_id), timeout/cancelled/unavailable/interrupted/failed, known input/session IDs. 0/omit: normal receipt. Never answers questions, accepts tasks, resends/cancels. task_review still supervises. Older nodes time out, no wrong reply.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "tasks"
  ],
  "properties": {
    "wait_seconds": {
      "type": "integer",
      "minimum": 0
    },
    "supervisor": {
      "type": "string",
      "description": "leader; omit=self"
    },
    "preview_parents": {
      "type": "boolean",
      "description": "candidates+evidence"
    },
    "tasks": {
      "type": "array",
      "minItems": 1,
      "maxItems": 8,
      "items": {
        "type": "object",
        "required": [
          "title",
          "prompt",
          "role",
          "readonly",
          "user_requested",
          "why"
        ],
        "properties": {
          "read_scopes": {{template "shared/read_scopes_schema" .}},
          "title": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}English ≤19 chars{{else if eq .Lang "ja"}}カードに表示する日本語のタイトル（20文字未満）。{{else}}Chinese ≤19 chars{{end}}"
          },
          "context": {"type": "string"},
          "prompt": {
            "type": "string"
          },
          "agent_notes": {{template "shared/agent_notes_schema" .}},
          "skip_project_memory": {
            "type": "boolean",
            "description": "default false; no project/direction memory in prompt"
          },
{{if .ExecutionPools}}          "pool": {
            "type": "string",
            "description": "id/alias"
          },
{{end}}          "machine": {
            "type": "string",
            "description": "omit=auto"
          },
          "machine_policy": {
            "type": "string",
            "enum": ["fixed", "flexible"],
            "description": "default fixed; flexible=overflow"
          },
          "placement_constraints": {
            "type": "object",
            "additionalProperties": false,
            "properties": {
              "os": {"type": "string", "enum": ["linux", "darwin", "windows"]},
              "capabilities": {"type": "array", "maxItems": 16, "items": {"type": "string"}},
              "require_hub": {"type": "boolean"},
              "workload": {"type": "string", "enum": ["light", "standard", "heavy"]},
              "candidate_machines": {"type": "array", "maxItems": 32, "items": {"type": "string"}}
            }
          },
          "cwd": {
            "type": "string",
            "description": "{{if eq .Lang "ja"}}絶対パスか ~/（Space は省略可）{{else}}abs/~/; Space opt.{{end}}"
          },
          "workspace": {
            "type": ["string", "object"],
            "oneOf": [
              { "type": "string", "enum": ["new", "none", "scratch"] },
              { "type": "object", "required": ["none"], "additionalProperties": false, "properties": { "none": { "type": "boolean", "const": true } } },
              { "type": "object", "required": ["scratch"], "additionalProperties": false, "properties": { "scratch": { "type": "boolean", "const": true } } },
              { "type": "object", "required": ["backend"], "additionalProperties": false, "properties": { "backend": { "type": "object", "required": ["operation_id"], "additionalProperties": false, "properties": { "operation_id": { "type": "string", "minLength": 1 }, "host": { "type": "string" } } } } },
              { "type": "object", "required": ["container"], "additionalProperties": false, "properties": { "container": { "type": "object", "additionalProperties": false, "properties": { "selected_repo_ids": { "type": "array", "minItems": 1, "items": { "type": "string", "minLength": 1 } }, "operation_id": { "type": "string", "minLength": 1 }, "host": { "type": "string" } } } } },
              { "type": "object", "required": ["existing"], "additionalProperties": false, "properties": { "existing": { "type": "string", "minLength": 1 }, "queue": { "type": "boolean" } } },
              { "type": "object", "required": ["new"], "additionalProperties": false, "properties": { "new": { "type": "object", "additionalProperties": false, "properties": { "branch": { "type": "string" } } } } }
            ]
          },
{{if not .CollaborationRoles}}          "runtime": {"type": "string"},
{{end}}{{if not .CollaborationRoles}}          "channel": {"type": "string"},
{{end}}          "capability": {"type": "string", "enum": ["readonly", "plan", "workspace", "full"]},
{{if not .CollaborationRoles}}          "launcher": {
            "type": "string"
          },
{{end}}          "host": {
            "type": "string"
          },
          "model": {
            "type": "string"
          },
          "model_aliases": {"type":"object","description":"Claude Code ids","additionalProperties":{"type":"string"}},
          "permission": {
            "type": "string",
            "enum": [
              "default",
              "acceptEdits",
              "plan",
              "auto",
              "bypassPermissions"
            ]
          },
          "role": {
            "type": "string",
            "enum": ["worker", "leader"],
            "description": "leader starts/reviews workers"
          },
{{if .CollaborationRoles}}
          "role_pipeline": {"type": "object", "description": "enabled, stages[{role,prompt,kind?,parallel_roles?}] (parallel_roles: 2-4 unique read-only @roles for review/verify)"},
{{end}}
          "ultracode": {
            "type": "boolean",
            "description": "large tasks; not in prompt"
          },
          "agy_mode": {
            "type": "string",
            "enum": ["boost", "goal", "teamwork"]
          },
          "multi_issue_report": {"type":"boolean","description":"needs findings"},
          "readonly": {
            "type": "boolean"
          },
          "work_mode": {
            "type": "string",
            "enum": ["execute", "research", "coordinate"],
            "description": "How the task is carried out. You MUST set \"research\" for every writable acceptance, review, investigation or research ticket that tests or references another PR (such work must not report a delivery_pr); set \"coordinate\" for coordination. Omitted defaults to \"execute\", which is correct only for an implementation ticket that produces this task's own delivery PR. The server does not infer the role from the prompt, so an undeclared acceptance ticket keeps the legacy execute behaviour and may still be asked for delivery_pr."
          },
          "completion_mode": {
            "type": "string",
            "enum": ["inherit", "draft", "ready", "landed", "verified"]
          },
          "user_requested": {
            "type": "boolean",
            "description": "if user's last message asked"
          },
          "owner_step": {"type": "string", "enum": ["money", "outward", "irreversible"]},
          "why": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}English: dir/model{{else if eq .Lang "ja"}}ディレクトリ・モデルの理由（日本語）。{{else}}Chinese: dir/model{{end}}"
          },
          "done_when": {
            "type": "array",
            "maxItems": 6,
            "items": {
              "type": "string"
            },
            "description": "{{if eq .Lang "ja"}}検証可能な完了条件（日本語）。{{else}}Checkable ({{if eq .Lang "en"}}English{{else}}Chinese{{end}});{{end}} only guided writes require"
          },
          "goal": {
            "type": "string",
            "description": "{{if eq .Lang "en"}}English outcome; readonly{{else if eq .Lang "ja"}}得られる結果（日本語）。読み取り専用タスクは必須。{{else}}Chinese outcome; readonly{{end}}"
          },
          "out_of_bounds": {
            "type": "array",
            "maxItems": 6,
            "items": {
              "type": "string"
            },
            "description": "{{if eq .Lang "en"}}Forbidden (English){{else if eq .Lang "ja"}}禁止事項・対象外（日本語）。{{else}}Forbidden (Chinese){{end}}"
          },
          "due": {"type": "string", "description": "RFC3339/2h/3d"},
          "continues": {
            "type": "string",
            "description": "prior todo+continues_why"
          },
          "scope_revision": {
            "type": "string",
            "description": "scope rev"
          },
          "continues_why": {
            "type": "string"
          },
          "distinct_from": {
            "type": "array",
            "items": {
              "type": "object",
              "required": [
                "todo_id",
                "reason"
              ],
              "additionalProperties": false,
              "properties": {
                "todo_id": {
                  "type": "string"
                },
                "reason": {
                  "type": "string",
                  "minLength": 1
                }
              }
            },
            "description": "per open todo: why"
          },
          "started_why": {
            "type": "string",
            "description": "why unrequested"
          },
          "attachments": {
            "type": "array",
            "maxItems": 8,
            "items": {
              "type": "string"
            }
          },
          "expect_minutes": {
            "type": "integer",
            "minimum": 0
          },
          "project": {
            "type": "string",
            "description": "existing kb project"
          },
          "audience": {
            "type": "string",
            "description": "autonomous: caller; human: owner",
            "enum": [
              "human",
              "autonomous"
            ]
          },
          "direction_id": {
            "type": "string"
          },
          "part_of": {
            "type": "string",
            "description": "matter root; own acceptance"
          },
          "after": {
            "type": "array",
            "items": {
              "type": "string"
            },
            "description": "start prereqs only"
          },
          "todo_id": {
            "type": "string",
            "description": "own todo, no live Agent"
          },
          "inbox_item": {
            "type": "string",
            "description": "Inbox id/none"
          },
          "tier": {
            "type": "string",
            "description": "{{if .CollaborationRoles}}{{if eq .Lang "ja"}}派遣する協力ロールのハンドル。省略すると既定のロールを使う。{{else if eq .Lang "en"}}Worker collaboration role handle. Omit to use the default role.{{else}}派发角色的句柄，省略时使用默认角色。{{end}}{{else}}preset; launcher/model/effort/speed win{{end}}"
          },
          "speed": {
            "type": "string",
            "enum": ["standard", "fast", "ultrafast"],
            "description": "standard/fast/ultrafast speed"
          },
          "effort": {
            "type": "string"
          }
        }
      }
    }
  }
}
```
