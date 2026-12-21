{{if .Sota}}Delegate one task to a coding Agent.{{if .CollaborationRoles}} Use `role_pipeline` for handoffs/review.{{end}} Discover `task_plan` for multiple tasks, deps, continuation, or approval gates.{{else}}Delegate one task to a coding Agent under Persona supervision.{{if .CollaborationRoles}} Use `role_pipeline` for handoffs/review.{{end}} For owner approvals, dependencies, multiple tasks, or advanced settings, discover `task_plan`.{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["title", "prompt", "readonly", "user_requested"],
  "properties": {
    "title": {"type": "string"},
{{if .Sota}}    "todo_id": {"type": "string", "minLength": 1, "description": "Existing to-do ID."},
{{end}}{{if .CollaborationRoles}}    "prompt": {"type": "string", "description": "Task instructions."},
    "machine": {"type": "string", "description": "Omit=auto."},
    "cwd": {"type": "string", "description": "Project path."},
    "tier": {"type": "string", "description": "Role handle."},
    "role_pipeline": {"type": "object", "description": "{enabled:true,stages:[{role,prompt,kind?,parallel_roles?}]}"},
    "readonly": {"type": "boolean", "description": "Read-only."},
    "workspace": {"type": "string", "enum": ["new", "existing", "none"], "description": "new/existing cwd/none."},
    "done_when": {"type": "array", "maxItems": 6, "items": {"type": "string"}, "description": "Done criteria."},
    "goal": {"type": "string", "description": "Read-only outcome."},
    "user_requested": {"type": "boolean", "description": "User asked this turn."}
{{else}}    "prompt": {"type": "string", "description": "Instructions, context and limits."},
    "machine": {"type": "string", "description": "Omit for automatic placement."},
    "cwd": {"type": "string", "description": "Project path; required for new or existing checkouts."},
    "tier": {"type": "string", "description": "Preset or collaboration role."},
    "readonly": {"type": "boolean", "description": "True for research or review with no shared changes."},
    "workspace": {"type": "string", "enum": ["new", "existing", "none"], "description": "Isolate a checkout, reuse cwd, or skip Git checkout."},
    "done_when": {"type": "array", "maxItems": 6, "items": {"type": "string"}, "description": "Checkable completion criteria."},
    "goal": {"type": "string", "description": "Outcome for read-only work."},
    "user_requested": {"type": "boolean", "description": "The user asked this turn; verified by Persona."}
{{end}}  },
  "additionalProperties": false
}
```
