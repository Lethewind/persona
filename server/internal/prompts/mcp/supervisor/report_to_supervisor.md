Report to the supervisor that assigned and reviews it, not the user: `question` (a decision needed), `blocked` (stuck), `done` (finished with evidence per acceptance criterion), or `progress` (a long task). It replies or redirects you within minutes. Only Persona-supervised tasks reach it; otherwise nobody does. Do not report every small step; ask the user what only they can decide. A non-blocking question may set `urgent: false`: no wake, shown in the next briefing under "Can wait" (urgent if none), answered in chat.

Omitted criteria keep their state; `pending` resets one. Updates persist immediately and reach the supervisor for review.

For a to-do handoff, copy `handoff_receipt` and report the checked `head`/`artifact_ref`: `done` with result and evidence, or `blocked` on failure; the report goes to the originating to-do's supervisor.

Use `phase: waiting` with `wait_state` only for unmet criteria awaiting an actor, PR, issue, CI, deployment or a time window. Unobserved external waits default to a 2h recheck; prefer an approved blocked watch. If only manual checks or an unobserved page remain, use `kind: done`, `phase: done`, omit `wait_state`, and put follow-ups in `text`/`evidence`; any non-waiting phase clears the wait. Set `delivery_pr` to the real delivery PR; verify merge and deployment independently.

If the next stretch is genuinely output-free for a bounded time — a long build, test run or migration — set `quiet_until` to the RFC 3339 time you expect to report again. Supervision then holds the working-Agent stalled/no-progress alerts until then; stopped/gone Agents, owner waits, review and overdue signals still speak. One declaration is capped at 2 hours and repeated renewals at 4 hours cumulative per work round, after which real progress is required; a later Agent round or resume resets the budget. An expired or unparseable value is ignored and the report is still accepted. Do not use it to hide real stalls or to wait indefinitely; a decision or answer you need still goes via `question`.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["kind", "text"],
  "properties": {
    "kind": {
      "type": "string",
      "enum": ["progress", "question", "blocked", "done"]
    },
    "text": {
      "type": "string",
      "description": "A few lines: the question with options, the blocker, or what you did."
    },
    "evidence": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "Proof: links, command output or paths (PR, CI, screenshot)."
    },
    "phase": {
      "type": "string",
      "enum": ["preparing", "working", "waiting", "reviewing", "done"]
    },
    "watch": {
      "type": "object",
      "required": ["condition", "until", "target", "wake"],
      "description": "Blocked only: bounded command watch; same approval as task_review.",
      "properties": {
        "condition": {"type": "object", "required": ["machine", "command", "trigger"], "properties": {
          "machine": {"type": "string"}, "command": {"type": "string", "maxLength": 4096},
          "interval_s": {"type": "integer", "minimum": 60, "default": 300},
          "timeout_s": {"type": "integer", "minimum": 1, "maximum": 120, "default": 30},
          "max_wait_s": {"type": "integer", "minimum": -1, "maximum": 2592000, "description": "Stall bound below until: wake the supervisor after this long without a hit (0 = 4h, -1 = off)."},
          "stall_after_s": {"type": "integer", "minimum": -1, "maximum": 2592000, "description": "Wake early once readings keep the same output hash this long (0 = 90m, -1 = off)."},
          "trigger": {"type": "string", "enum": ["exit_code", "changed", "match", "match_any", "match_regex"]},
          "exit_code": {"type": "integer", "enum": [0, 1]}, "match": {"type": "string", "maxLength": 2048, "description": "{{template "shared/watch_match" .}}"},
          "match_any": {"type":"array","items":{"type":"string"}},
          "match_regex": {"type":"string","description":"Go RE2"}
        }},
        "until": {"type": "string"}, "target": {"type": "string"}, "wake": {"type": "string"}
      }
    },
    "wait_state": {
      "type": "object",
      "required": ["waiting_on", "wait_target", "reason"],
      "properties": {
        "waiting_on": { "type": "string", "enum": ["user", "external", "dependency", "date"] },
        "wait_target": {
          "type": "object",
          "required": ["ref"],
          "properties": {
            "kind": { "type": "string", "enum": ["todo", "pr", "issue", "chat", "url", "time"] },
            "ref": { "type": "string", "description": "Exact reference, or name if kind omitted." },
            "summary": { "type": "string" }
          }
        },
        "reason": { "type": "string" },
        "until": { "type": "string", "description": "RFC 3339 time, when known." }
      }
    },
    "delivery_pr": { "type": "string", "description": "Delivery PR's full URL." },
    "head": {
      "type": "string",
      "description": "Pipeline stage only: full 40/64-char SHA produced (implement) or exact commit checked (review)."
    },
    "artifact_ref": {
      "type": "string",
      "description": "Pipeline stage only: verifiable handoff reference (path, PR, issue, document)."
    },
    "verdict": {
      "type": "string",
      "enum": ["pass", "changes"],
      "description": "Review only: pass the exact commit, or changes with blockers in evidence."
    },
    "handoff_receipt": {
      "type": "object",
      "required": ["todo_id", "id", "check"],
      "additionalProperties": false,
      "properties": {
        "todo_id": { "type": "string" },
        "id": { "type": "string" },
        "head": { "type": "string", "description": "Commit head, if any." },
        "artifact_ref": { "type": "string", "description": "Ref for a non-code gate." },
        "check": { "type": "string" }
      }
    },
    "findings": {
      "type":"array",
      "description":"Required on done for read-only or multi-issue tasks ([] if none); keep stable IDs on updates.",
      "maxItems":30,
      "items":{
        "type":"object",
        "required":["id","summary","next","source"],
        "properties":{
          "id":{"type":"string","maxLength":48},
          "summary":{"type":"string","maxLength":200},
          "next":{"type":"string","maxLength":200},
          "source":{"type":"string","maxLength":600}
        }
      }
    },
    "criteria": {
      "type": "array",
      "maxItems": 6,
      "description": "Only done_when entries you update; this does not accept or close the task.",
      "items": {
        "type": "object",
        "required": ["number", "state"],
        "properties": {
          "number": { "type": "integer", "minimum": 1, "description": "One-based done_when position." },
          "state": { "type": "string", "enum": ["pending", "met", "not_met"] },
          "evidence": { "type": "string", "maxLength": 600, "description": "Required for met/not_met: command+output, link, or missing." },
          "artifacts": {"type":"array","maxItems":8,"description":"Optional proof; PR head_oid/deploy build identify the version, live fields server-only.","items":{"type":"object","required":["kind"],"properties":{"kind":{"type":"string","enum":["pr","file","image","url","deploy"]},"url":{"type":"string"},"machine_id":{"type":"string"},"path":{"type":"string"},"label":{"type":"string"},"head_oid":{"type":"string"},"build":{"type":"string"}}}}
        }
      }
    },
    "step": {
      "type": "integer",
      "description": "Current step (progress)."
    },
    "steps": {
      "type": "integer",
      "description": "Total number of steps."
    },
    "quiet_until": {
      "type": "string",
      "description": "Optional RFC 3339 time: the end of a bounded output-free stretch (long build/test); working-Agent stall alerts pause until then. One declaration is capped at 2h and renewals at 4h cumulative per round; expired values are ignored."
    },
    "urgent": {
      "type": "boolean",
      "description": "Question only; default true."
    }
  }
}
```
