# Google Tasks Extension for Persona (v0.5.3)

Minimal, natively secure Persona extension for Google Tasks (`plugin_protocol v1`) with pure **Google Auth Platform Personal Mode** onboarding, generic **Loopback OAuth** (`auth.flows: ["steps", "loopback_oauth"]`) with 100% graceful fallback to manual callback paste, native **`routine_facts`** briefing integration (`en`/`zh-Hans`/`ja`), and zero-token background **proactive reminders** via native `hub.AssistantEvent`.

## Tools & Actions (5 total, connectorID `gtasks`)
- `gtasks_list` (`tools.list`, read-only): list tasklists and tasks by list, view (`all`, `today`, `overdue`, `upcoming`), status, or keyword.
- `gtasks_create` (`actions.list`, Hub write confirmation + persistent receipt): create a task (`due` is date-only `YYYY-MM-DD`).
- `gtasks_update` (`actions.list`, Hub write confirmation + persistent receipt): update title, notes, due date, status, or move order/list (with partial-update protection when `patch` succeeds and `move` fails).
- `gtasks_complete` (`actions.list`, Hub write confirmation + persistent receipt): mark completed or reopen.
- `gtasks_delete` (`actions.list` + `confirm_always`, persistent receipt): permanently delete a task (always requires native confirmation).
- `tools.call` is strictly read-only and explicitly rejects all write actions (`gtasks_create`, `gtasks_update`, `gtasks_complete`, `gtasks_delete`); `agent_tools` is restricted to `["gtasks_list"]`.

## Key Features
- **Generic Loopback OAuth (`loopback_oauth`)**: Declares `auth.flows: ["steps", "loopback_oauth"]` and implements `ext.AuthWithParams` / `ext.AuthCallbackURL(ctx)`.
- **Native `routine_facts`**: Declares `permissions.routine_facts: true` and `contributes.routine_facts: [{"id": "tasks", "title": "Google Tasks"}]`.
- **Zero-Token Background Proactive Reminders (`hub.AssistantEvent`)**: Declares `permissions.hub: ["assistant.events"]` with `proactive_reminders`, `poll_interval_minutes`, and `quiet_hours`; strictly notify-only (never modifies tasks automatically), persists reminder claims before emitting, and preserves known tasks when list/page caps truncate a scan.
- **UI Baseline**: Keeps `placement: "plugin_page"` (never adds `nav_page`) and declares the attributed Simple Icons vector mark (`assets/icon.png` rasterized from `assets/icon-source.svg`, CC0-1.0).

## Security
- Network egress strictly restricted to 2 domains: `tasks.googleapis.com` and `oauth2.googleapis.com`.
- Application-layer OAuth endpoint validation: pasted `client_secret_*.json` strictly restricts `auth_uri` to `https://accounts.google.com/o/oauth2/{auth,v2/auth}`, `token_uri` to `https://oauth2.googleapis.com/token`, and `redirect_uris` to loopback hosts (`http://localhost`, `http://127.0.0.1`, `http://[::1]`).
- Pure Personal Mode: `client_secret_*.json` encrypted at rest in `oauth-client.enc` (AES-256-GCM, `0600`) with `.oauth-client.key` (`0600`); `refresh_token` encrypted at rest in `oauth-token.enc` (AES-256-GCM, `0600`).
- OAuth 2.0 + PKCE (S256) with single-use constant-time verified random `state` anti-CSRF/anti-replay.
- Connector read/write separation: `tools` is strictly read-only (`gtasks_list`), while all mutations (`gtasks_create`, `gtasks_update`, `gtasks_complete`, `gtasks_delete`) go through `actions.list`/`actions.describe`/`actions.do` with Hub write confirmation and persistent `request_id` receipts (`gtasks_delete` additionally enforces `confirm_always`).
