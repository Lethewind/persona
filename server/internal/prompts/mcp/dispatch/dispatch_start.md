Hand a subtask to a new agent on another of the user's connected computers and get its session ID. Call dispatch_read without arguments to see the computers, their home directories and the Agent presets each can start. Give the new agent a self-contained prompt with the goal, paths on that computer, expected result and boundaries. You and the user can follow the session in Persona. Questions and results come back through A2A, so you can finish your turn while it works. Use dispatch_read for a status check, or a2a_get for the task's messages. A dispatched agent cannot dispatch another task. The manager limits how many tasks you can run at once.

Give `worktree.branch` when the work needs a branch and checkout of its own on that computer: Persona makes the worktree through that computer's engine and starts the agent in it. Do not tell the agent to run `git worktree add` itself.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine", "cwd", "prompt"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "the other computer's id or name, or \"auto\" to choose another eligible computer; auto never selects the calling computer and applies placement_constraints, and works in every dynamic_slots mode"
    },
    "cwd": {
      "type": "string",
      "description": "the directory on that computer: an absolute path or ~/…; with worktree, a directory of the repository to branch from"
    },
    "prompt": {
      "type": "string",
      "description": "the whole subtask, self-contained"
    },
    "runtime": {
      "type": "string",
      "description": "runtime (claude, codex, agy, etc.); optional"
    },
    "channel": {
      "type": "string",
      "description": "channel on that computer; optional"
    },
    "launcher": {
      "type": "string",
      "description": "legacy launcher alias that computer has; empty: the tier's, else default"
    },
    "model": {
      "type": "string",
      "description": "explicit model id/alias; overrides tier"
    },
    "effort": {
      "type": "string",
      "description": "explicit effort; overrides tier"
    },
    "speed": {
      "type": "string",
      "enum": ["standard", "fast", "ultrafast"],
      "description": "new-start speed; overrides tier"
    },
    "capability": {
      "type": "string",
      "enum": ["readonly", "plan", "workspace", "full"],
      "description": "capability ceiling (capped at your own level)"
    },
    "tier": {
      "type": "string",
      "description": "an optional Agent preset shortcut that computer can start, by name as dispatch_read lists it; explicit fields override it"
    },
    "placement_constraints": {
      "type": "object",
      "description": "hard limits used only when machine is \"auto\"",
      "properties": {
        "os": {"type": "string", "enum": ["linux", "darwin", "windows"]},
        "capabilities": {"type": "array", "maxItems": 16, "items": {"type": "string"}},
        "require_hub": {"type": "boolean"},
        "workload": {"type": "string", "enum": ["light", "standard", "heavy"]},
        "candidate_machines": {"type": "array", "maxItems": 32, "items": {"type": "string"}},
        "required_clis": {"type": "array", "maxItems": 16, "items": {"type": "string"}},
        "required_repo_origin": {"type": "string"},
        "required_egress_class": {"type": "string"},
        "required_skill_fingerprint": {"type": "string"}
      }
    },
    "message_id": {
      "type": "string",
      "description": "A unique ID for this launch. Reuse it if you retry the same launch."
    },
    "worktree": {
      "type": "object",
      "description": "start the agent in a new worktree of cwd's repository, made by that computer's engine",
      "required": ["branch"],
      "properties": {
        "branch": {
          "type": "string",
          "description": "the branch to check out (made from the workspace's HEAD when it does not exist)"
        }
      }
    }
  }
}
```
