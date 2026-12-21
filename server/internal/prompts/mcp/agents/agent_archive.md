Archive a coding agent's session (from agents_list) when the user asks to archive or tidy agents: it moves to Archived, nothing is deleted, and agent_unarchive restores it (never remove a session otherwise). Its own archive tool, where present (Codex), is called too (native: done/pending/unsupported). Without close it stays open on its computer. With close its agent and terminal tab are closed too (transcript kept; stopped until resumed): an agent in the caller's custody chain (its sub-agent, or the caller is its Space lead, an ancestor or main) closes directly with no phone confirmation, as does one outside it (logged) unless the caller is an unattended, guest, Inbox, side-chat, meeting or Space turn, or one that read outside content, or the agent is in a Space or on an unconfirmed computer: then the phone asks (declined: no change). A busy agent is refused: working, waiting for an answer or background work, and for close also a /loop, queued messages or a serving port. If close fails it stays archived and open: tell the user why, not that it closed. `force: true` (only when the user asks) cancels and closes an Agent stuck on a terminal confirmation before archiving: pending permissions and plans are rejected or cancelled, never approved; busy refusals and subagents still refuse; a failed close leaves it visible; force implies close, no second card. Not for Persona conversations (conversation_archive).{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "the machine's id or name, as agents_list shows it"
    },
    "session_id": {
      "type": "string",
      "description": "the agent's session id, or its first 8 characters"
    },
    "session_ids": {
      "type": "array",
      "items": {"type": "string"},
      "maxItems": 50,
      "description": "instead of session_id: several sessions on this machine, one result line each"
    },
    "force": {
      "type": "boolean",
      "description": "cancel and close a confirmation-blocked Agent; only when the user asks"
    },
    "close": {
      "type": "boolean",
      "description": "close its agent on the computer (custody chain rules above); default false: archive only"
    }
  }
}
```
