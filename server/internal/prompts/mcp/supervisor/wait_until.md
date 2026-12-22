Wait for CI, releases, approvals or batch jobs on your own task, then end the turn. Use changed, match_any or match_regex; avoid Monitor/sleep polling. Monitor only for <=10m with changes-only output. Owner decisions and runnable work stay active. The hub checks without a model and resumes this exact session on a hit, timeout, repeated watch failure or cancellation; timeout also notifies the supervisor. Ordinary stalled nudges are suppressed while active. Give exactly one condition: `watch`, `url` with `pr_event`, `deploy_contains`, or `background_task` (when enabled, a supervised job bound to this task). For `watch`, omit `machine` for this Agent's computer or use its registered id/name/UID; unknown values are refused at admission. Watches keep the existing approval rules and run at least 60 seconds apart. Repeating the call returns the active registration.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["reason"],
  "properties": {
    "reason": {"type": "string", "minLength": 1, "maxLength": 200, "description": "What external result is awaited, in one sentence."},
    "until": {"type": "string", "description": "Duration or RFC3339; default 2h, range 1m–30d."},
    "background_task": {"type": "string", "minLength": 1, "maxLength": 200, "description": "Wait for completion of this task’s supervised job ID."},
    "target": {"type": "string", "maxLength": 200, "description": "Optional name of the person, system or object being awaited."},
    "recheck_url_if_approval_required": {"type": "string", "description": "Job URL for timed recheck if watch needs approval. Give target and until."},
    "watch": {
      "type": "object",
      "description": "A read-only command observation. Its first changed result establishes the baseline; match and exit_code=0 require a successful command.",
      "required": ["command", "trigger"],
      "properties": {
        "machine": {"type": "string", "description": "Optional; defaults to the calling Agent's computer. Registered id, display name or node UID."},
        "command": {"type": "string", "minLength": 1, "maxLength": 4096},
        "interval_s": {"type": "integer", "minimum": 60, "maximum": 2592000, "description": "Defaults to 300."},
        "timeout_s": {"type": "integer", "minimum": 1, "maximum": 120, "description": "Defaults to 30."},
        "max_wait_s": {"type": "integer", "minimum": -1, "maximum": 2592000, "description": "Independent stall bound shorter than until; wake the supervisor if the wait lasts this long without a hit. 0 uses the hub default (4h); -1 disables."},
        "stall_after_s": {"type": "integer", "minimum": -1, "maximum": 2592000, "description": "Wake early when successive readings have the same output hash for this long. 0 uses the hub default (90m); -1 disables."},
        "trigger": {"type": "string", "enum": ["exit_code", "changed", "match", "match_any", "match_regex"]},
        "exit_code": {"type": "integer", "enum": [0, 1], "description": "For exit_code; defaults to 0. Other exit statuses are execution failures."},
        "match": {"type": "string", "minLength": 1, "maxLength": 2048, "description": "{{template "shared/watch_match" .}}"},
        "match_any": {"type":"array","minItems":1,"maxItems":32,"items":{"type":"string","minLength":1,"maxLength":2048},"description":"Any literal substring"},
        "match_regex": {"type":"string","minLength":1,"maxLength":2048,"description":"Go RE2; output <= 1 MiB"}
      },
      "additionalProperties": false
    },
    "url": {"type": "string", "description": "PR/MR URL for pr_event."},
    "pr_event": {"type": "string", "enum": ["merged", "terminal", "terminal_or_review"], "description": "Required with url. Support depends on the existing provider; terminal_or_review requires GitHub."},
    "deploy_contains": {
      "type": "object",
      "description": "{{if .ExternalDeploymentWaits}}Wait until a deployment contains a full commit. Use local_hub with nwverse/persona, or an enabled external deployment verifier's environment and host/path repository.{{else}}Wait until the running local hub build contains a full commit. Only local_hub / nwverse/persona is accepted.{{end}}",
      "required": ["environment", "repository", "commit"],
      "properties": {
        "environment": {"type": "string", {{if .ExternalDeploymentWaits}}"pattern": "^[a-z][a-z0-9_-]{0,63}$"{{else}}"const": "local_hub"{{end}}},
        "repository": {"type": "string", {{if .ExternalDeploymentWaits}}"minLength": 3, "maxLength": 512{{else}}"const": "nwverse/persona"{{end}}},
        "commit": {"type": "string", "minLength": 40, "maxLength": 40, "pattern": "^[0-9a-fA-F]{40}$"}
      },
      "additionalProperties": false
    }
  },
  "additionalProperties": false
}
```
