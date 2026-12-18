Start a dev Agent with cwd and prompt; returns session ID and machine. Launcher failure may relocate Agent and ~/ path. Caller ceiling and runtime limit permissions. Presets only pick launcher/model/effort/speed, never raise permissions.

Reuse the Agent or replace via task_plan `continues`. Separate work needs distinct_from. Link supervised work by todo_id or one accessible todo_… in the prompt.

{{if .CollaborationRoles}}Choose a worker role handle in `tier`, or omit it to use the default role. Persona tries its ordered fallbacks on the selected computer. Set `model`, `effort` or `speed` only for an explicit user request.{{else}}Pick `runtime`/`channel` with optional model, effort, speed, capability or `tier` shortcut; Persona resolves against that computer's catalog and refuses mismatches with alternatives.{{end}}

Parallel work uses worktree.branch from workspace HEAD or a free branch. Never run git worktree add. Busy branches fail.

Claude Code: secret_env maps names to owner-approved references (op://vault/item/field), never values. Only this Agent gets them. Check receipt and never print them. Values under 16 bytes fail.

For large tasks set ultracode: true (costlier multi-agent work), never in the prompt. Requires Claude Code 2.1.284+ and node support. Check receipt or agents_list for fallback. Respect org readonly. Do not retry refusals.

wait_seconds observes ≤50s after dispatch; inline observation JSON has known input/session IDs and completed (this input's reply), question (pending interaction_id), timeout/cancelled/unavailable/interrupted/failed. Never answers questions, accepts tasks, resends, or cancels. Normal task_review supervision applies. Older nodes time out (no unrelated reply).{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "cwd",
    "prompt"
  ],
  "properties": {
    "read_scopes": {{template "shared/read_scopes_schema" .}},
    "distinct_from": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["todo_id", "reason"],
        "additionalProperties": false,
        "properties": {
          "todo_id": {"type": "string"},
          "reason": {"type": "string"}
        }
      }
    },
    "wait_seconds": {
      "type": "integer",
      "minimum": 0,
      "description": "0/omitted: normal receipt"
    },
    "pool": {
      "type": "string",
      "description": "id or alias; picks the computer; a named machine must be in it"
    },
    "machine": {
      "type": "string",
      "description": "required without pool"
    },
    "cwd": {
      "type": "string",
      "description": "abs path or ~/…; with worktree, a directory of the repo to branch from"
    },
    "prompt": {
      "type": "string"
    },
    "todo_id": {
      "type": "string",
      "description": "existing supervised todo"
    },
    "agent_notes": {{template "shared/agent_notes_schema" .}},
    "skip_project_memory": {
      "type": "boolean",
      "description": "default false; true skips project/direction memory in prompt"
    },
    "attachments": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "abs paths of chat files/images; copied and appended with mentions updated; others refused"
    },
{{if not .CollaborationRoles}}    "runtime": {
      "type": "string",
      "description": "claude, codex, agy, etc."
    },
{{end}}{{if not .CollaborationRoles}}    "channel": {
      "type": "string"
    },
{{end}}    "capability": {
      "type": "string",
      "enum": ["readonly", "plan", "workspace", "full"]
    },
{{if not .CollaborationRoles}}    "launcher": {
      "type": "string",
      "description": "legacy alias"
    },
{{end}}    "secret_env": {
      "type": "object",
      "maxProperties": 8,
      "additionalProperties": { "type": "string" }
    },
    "ultracode": {
      "type": "boolean"
    },
    "agy_mode": {
      "type": "string",
      "enum": ["boost", "goal", "teamwork"],
      "description": "agy only; empty: none"
    },
    "worktree": {
      "type": "object",
      "description": "engine-made worktree of cwd's repo",
      "required": [
        "branch"
      ],
      "properties": {
        "branch": {
          "type": "string",
          "description": "branch to check out"
        }
      }
    },
{{if .CollaborationRoles}}
    "role_pipeline": {"type": "object", "description": "enabled, stages[{role,prompt}]"},
{{end}}
    "tier": {
      "type": "string",
      "description": "{{if .CollaborationRoles}}{{if eq .Lang "ja"}}派遣する協力ロールのハンドル。省略すると既定のロールを使う。{{else if eq .Lang "en"}}Worker collaboration role handle. Omit to use the default role.{{else}}派发角色的句柄，省略时使用默认角色。{{end}}{{else}}preset shortcut; explicit launcher/model/effort/speed override{{end}}"
    },
    "host": {
      "type": "string",
      "description": "agy (companion) or enabled engine"
    },
    "speed": {
      "type": "string",
      "enum": ["standard", "fast", "ultrafast"],
      "description": "standard default; Codex fast/ultrafast, Claude fast"
    },
    "effort": {
      "type": "string"
    },
    "model_aliases": {"type":"object","description":"New Claude Code terminal session only: sonnet_model, haiku_model, opus_model, fable_model, subagent_model → concrete IDs; omitted inherit.","additionalProperties":{"type":"string"}},
    "model": {
      "type": "string",
      "description": "id or alias"
    }
  }
}
```
