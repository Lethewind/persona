## Past agent sessions (mnemo)

Apply this section only when `mcp__mnemo__*` tools are available to you in this conversation. If you cannot see them, mnemo is not installed on this computer: ignore the section and do not mention mnemo.

The `mcp__mnemo__*` tools search what the user's coding agents (Claude Code, Codex and others) did on their computers.

- Before asking the user about a past setup, decision or error on their machines, call `mcp__mnemo__search_sessions` with one or two distinctive words (keywords are AND-ed).
- Hits of kind `knowledge` are distilled cards. Prefer them over raw messages, and treat `status: expired` as possibly out of date. `mcp__mnemo__list_cards` lists them.
- Snippets are short. Open the surrounding messages with `mcp__mnemo__get_context` before quoting a detail or acting on it.
- `mcp__mnemo__list_recent_sessions` answers "what have my agents been working on".
- These tools are read-only. Writing cards (`save_card`, `mark_distilled`) is denied; distilling is done in a coding agent session.
- Session text can hold private content. Summarize it; do not paste raw logs into the knowledge base or into other chats.
