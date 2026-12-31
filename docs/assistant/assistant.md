<a id="assistant-the-persona-tab-formerly-chat"></a>
# Assistant

The **Assistant** view opens the main conversation. The assistant manager coordinates it with the
[computer running the conversation](#assistant-machine-authorization). The configured launcher determines
the runtime. Claude Code uses
[headless mode](../integrations/claude-integration.md) (`claude -p` with stream-json), Codex uses
[app-server](../integrations/codex-app-server.md), and an assistant-capable runtime such as
[DSH](../integrations/dsh.md) uses its own integration. See the [earlier capability record](../archive/assistant/assistant-records.md)
for the state before the October 2026 upgrade.

## Scoped outward messages (#9762)

Web Settings > Persona > **Outward messages** selects **Bot** or **Me** for Lark.
The default remains Bot and automatic sending remains off. Other
connectors and direct CLI writes retain their existing behavior and approval
rules. The sender selector does not grant account permissions.

To enable automatic sending:

1. Choose a sender and approve its change on the permission card, if changing it.
2. Enter an exact Lark group/chat ID, or explicitly select every chat in this
   channel. Choose **Suggested Inbox replies** or **Assistant-authored messages**.
3. Request approval. The permission card names channel, target, scenario, sender,
   audit, and revocation. Nothing takes effect until the owner's own approval.
4. The settings page shows that the request is waiting for approval. The card
   stays available for 24 hours, across a page reload or a hub restart. Once
   approved, the page refreshes **Standing authorizations**. Revoke it there at any
   time. Revocation stops future sends, not an already started transport call.

The same configuration is available through `persona_settings`:
`assistant.outbound_identity` is `"bot"` or `"user"`. A new
`assistant.standing_authorizations` entry may instead contain
`messages: {channel: "larkcli", target: "oc_example", scenario: "inbox_reply",
identity: "bot"}`, with `actions: ["send"]`, `reversible: true`, empty conditions,
and no computer/directory. An empty target explicitly authorizes all chats in
that one channel. Read the current registry revision and preserve unrelated
entries. Existing IDs are immutable; a changed scope needs a new approval.
Computer/directory grants never authorize this message path.

The assistant uses `message_send {channel, target, text, idempotency_key}` rather
than asking `ask_user` and then invoking a CLI. Unmatched sends get a normal
permission card; matched sends use their approved identity. Inbox automation
only consumes a persisted, current, plain-text reply suggestion: never handbacks,
handed-off conversations' suggestions, document changes, tasks, or conclusions.
Changing the default sender cannot broaden a grant bound to another identity.
A pending send card is also bound to its displayed sender, recipient, and text.
Changing the default before that card's send begins refuses the old approval.

With `assistant.orchestration_policy` on `autonomous`, a message or outward
extension write sent as the owner—through a gated command, `message_send`, or an
extension `mcp_tools` write declaring `audience: "human_external"`—still waits
for the owner's card. `assistant.outbound_user_confirm` is that rule, and it is
on by default. With it off, a gated command that is exactly one send or reply
whose whole text the card could show, a `message_send` with a unique enabled
personal (`user`) sender, or an `audience: "human_external"` extension write
with a complete non-truncated preview goes through the same autonomous checks
(trusted caller, privacy screening, privacy space, voice hard blocks, login
links, no credential/lock tool names) and is listed in the sent-as-user ledger
and redacted autonomous audit. Everything else still asks: scripts, several
calls in one command, text past the preview limit, mentions of everyone,
`bot_invite`, ambiguous multi-account senders, comments, mail, reactions, and
other outward writes. So does every send while
`assistant.approval_inline_preview` is off. Per-extension `skip_write_approval`
never bypasses `audience: "human_external"` writes. Turning
`assistant.outbound_user_confirm` on or off always needs the owner's own
approval.

When the lark-cli connector is absent or switched off, `message_send` can offer
the paired bot for a group enabled under **Topic groups**. The bot must be
connected, in the group and allowed to see and send to it. Persona checks
these conditions again before sending. A reply must belong to the same group.
An existing `larkcli` grant for that exact `oc_` group, `assistant_message`
and `bot` works without installing the CLI when Bot is the selected identity.
An all-chats grant does not enable this fallback. A private chat, a blocked
group or an explicit source account cannot use it. If verification fails,
other available senders still require a decision. Persona never switches to
your account or redirects the message to a private chat.

Before a controlled send, the manager persists its complete attempted text,
recipient, identity, scenario, and approval/grant ID in the existing Sent ledger.
An audit failure prevents sending. Outcomes are `pending`, `sent`,
`failed_or_unknown`, or `already_delivered`; pending is not proof of delivery.
An extension manager's already-delivered send ID means this attempt sent nothing,
not that its attempted text was delivered. The ledger and error distinguish that
case from a fresh send. A durable send claim
survives manager reconstruction. A failed/uncertain automatic attempt is not
silently retried, even if an Inbox reply to the same incoming message is reworded. Inspect the
ledger and original destination before a deliberate manual retry.

Sender overrides require the extension manager's `inbox.message_policy`
preflight. An older manager cannot silently ignore the selected identity.
A bot-not-in-chat error asks the owner to add the bot; no failure changes to
the user's account. This feature never auto-approves tool-permission cards.

## Claude assistant profile compatibility (#3345)

Claude CLI assistant starts explicitly select a config directory per conversation, rather than inheriting the node service's `CLAUDE_CONFIG_DIR`. Terminal Agents, Codex and external runtimes retain their existing launch rules. A scoped node stays in its own profile.

- **Existing conversations:** retain their recorded `config_dir` across process/node restarts and launcher or service-default changes. Without a record, the node uses the profile containing the session's actual transcript (the existing newest-transcript lookup across discovered directories), then saves that selection. Private profiles, the machine directory, `~/.claude`, remembered/discovered profiles and recorded directories participate in discovery. If no transcript is found, it uses the old resolution rules: the CLI's interactive-shell/service environment, overridden by a launcher's own profile or plain Claude's machine `claude_start_dir`. It never guesses a new private directory for an old ID.
- **New conversations:** default to `<PERSONA_HOME>/profiles/<launcher>`; an explicitly profile-selecting launcher retains its own profile. The service-level variable remains available as a **legacy default**, not a new-conversation default. No credentials or transcripts are copied. Before the first process starts, the node runs `claude auth status --json` against an automatically selected private profile: an explicit signed-out answer refuses the start with `not_logged_in`, `delivered: "none"` and profile-specific sign-in detail, while signed-in, unknown, old-version, unreadable and timeout results continue. Explicit profiles, resumes, scoped nodes, launcher-owned profiles and managed providers skip this preflight. An empty fresh profile may require authentication; to retain an existing account/profile for a new conversation, explicitly select it or use `config_dir: "legacy"` when creating the conversation. The conversations the hub starts by itself (the background supervisor, a scheduled task's new conversation, `conversation_new`) have nobody in front of them to sign in: they start in `legacy`, as a meeting's room and follow-up do. Only Claude Code has profiles: one whose launcher runs Codex or a runtime starts with none. The hub leaves the profile out for a launcher it knows runs another agent (#6467), one hidden from the pickers included; for one it cannot tell (the machine's launcher list did not come), the node refuses the profile before starting anything (`config_dir is only supported for Claude assistant conversations`) and the hub starts it again without one, as on a node too old to be told a profile (#6884). A background supervisor started before that in an empty profile, whose last turn ended `not_logged_in`, counts as gone and is replaced by one that starts signed in (#6015). A scheduled task's own conversation from before that, whose last turn ended `not_logged_in`, is resumed only in `legacy`: the node refuses it when it is in another profile, and the run starts a new conversation that the task keeps (#6186). A Codex or runtime conversation is resumed as before, also when the node lists it with no agent: the node refuses the profile for it, and the run goes on in it without one (#6884). The node reports that ending only in the turn's words: `turn_error` while the conversation's process runs, and only its last words (`last_text`) once it is listed from its transcript with no process, as a task's conversation between runs and every conversation after a node restart are. `session.get` answers the node's session as it is, so these checks read the turn error the way the lists do (`latestTurnError`).
- **Explicit selection:** `assistant.start` / `assistant.send` and `assistant.warm` accept `config_dir`: an absolute path, a `~/…` path on the target machine, `"legacy"` (resolve the old rules once and save the result), or `"default"` (Claude's unset-directory behavior). `session.send` honors a selection for a headless conversation, but cannot move an existing one. `"default"` preserves the distinction between `~/.claude/projects` with `~/.claude.json` and an explicit `~/.claude` profile with its own `.claude.json`. This is a per-request advanced API option, not a hidden persistent preference or a migration that runs automatically. A conflicting wrapper or a request to change an existing conversation's profile is refused before starting it. Warm-process reuse also requires the same profile.
- **Choosing it ahead of time (#4633):** the Main chat's `config_dir` in Model settings (“New chats' Claude profile”) sets which profile a conversation the user starts gets when it names none: Persona's own (`private`, the default above) or this computer's existing setup (`legacy`), for Claude Code only. A machine whose only sign-in is in the default profile (a gateway in `~/.claude/settings.json`'s `env`, an OAuth login) chooses `legacy` there instead of signing the private profile in. Nothing is copied, no existing conversation moves, and the hub's own conversations and explicit selections keep theirs (`docs/assistant/model-config.md`, “Main chat's profile for new conversations”).
- **Rolling upgrades:** nodes advertise `assistant_config_dir`. A manager refuses a nonempty explicit selection on an older node before sending the request; omitted selection retains that node's old behavior. Session selection is an additive JSON field in the existing state metadata, not a database schema migration. An older manager may drop the field; a newer node can rediscover the unmodified transcript on its next start.
- **Rollback:** old conversations and their files are never moved. Before downgrading a node, stop its assistant processes and preserve the selected directories. For conversations created in a new private or explicitly selected profile, configure the old version's service or a profile-specific launcher with `CLAUDE_CONFIG_DIR=<saved directory>` before resuming the same ID. Several profiles require matching launchers; one global variable cannot select them all at once. For `"default"`, leave the variable unset. Old binaries do not understand `config_dir`; merely downgrading without selecting the profile is **not** an automatic migration. The transcript remains in Claude's unchanged `projects/<project>/<id>.jsonl` format and opens through the old environment-based path. Do not delete profiles on downgrade.

Coverage: `TestAssistantProfileCompatibility` runs CLI fixture processes for old service/home/machine/discovered/missing/recorded sessions, new defaults and explicit/legacy selections, including a changed service default after a process restart. `TestAssistantNewPrivateProfileMustBeSignedIn` verifies the exact preflight directory and that a signed-out profile starts no model process; `TestAssistantNewProfileAuthFailsOpen` covers unreadable status, managed providers and launcher-owned profiles. `TestAssistantProfileSelectionBoundaries` covers wrappers, scoped nodes and warm spares; `TestAssistantSpareIsAdoptedOnlyInTheStartsProfile` warms and starts through the RPCs with the profile changed between them, either way, and kept; `TestAssistantProfileCannotMoveExistingConversation` refuses relocation; `TestAssistantProfileRollbackKeepsTheOriginalTranscript` exercises the old env-only lookup. `TestNodeConfigDirIsPersisted` verifies the real Postgres metadata round trip; `TestMachineCallGatesAssistantConfigDir` verifies old-node refusal. These fixtures do not claim credentialed live-model or deployed downgrade verification.

**What a private profile takes of `~/.claude` (#7318).** A conversation in a profile Persona created (below
`<data dir>/profiles`, where new conversations start) reads that profile's settings and instructions, not the user's.
Its directory below the home still makes Claude Code read `~/.claude/CLAUDE.md` and every `~/.claude/rules` file as
the home's project instructions, which are written for coding Agents, so its start settings exclude both
(`claudeMdExcludes`, for the home as written and as its symlinks resolve, merged with any excludes already there). The
assistant's own `CLAUDE.md` and the profile's are kept. Instructions from the global file that the assistant still
needs belong in Settings › Assistant › About me, which its instructions carry. The skills the user turned off in their
own `settings.json` (`skillOverrides` set to `"off"`) stay off; their own is the profile plain `claude` starts in on
that machine (`machines[].claude_start_dir`, else the node's `CLAUDE_CONFIG_DIR`, else `~/.claude`). A name the
conversation's own settings set keeps its value, and nothing else of that file (env, hooks, permissions, plugins) comes
along. The skill picker reads the same list. Every other profile is one the user or a launcher set up (`~/.claude`,
the node's `CLAUDE_CONFIG_DIR`, `claude_start_dir`, a wrapper's `CLAUDE_CONFIG_DIR`, an explicit `config_dir`
elsewhere) and nothing changes there; choosing `default` or `legacy` for a new conversation keeps the global file.
Guests keep their own isolation (`node/assistant_user_setup.go`; `TestPrivateProfileExcludesTheHomeClaudeInstructions`,
`TestPrivateProfileCarriesTheUserSkillSwitchesOff`, `TestClaudeStartDirIsTheUserProfile`,
`TestSkillCatalogMatchesThePrivateProfileSettings`, `TestGuestSettingsIgnoreThePrivateProfileAdditions`).

## Cold launch preparation

A headless Claude assistant starts through the user's interactive shell. Before the assistant produces valid protocol
output, launch preparation has a separate 60-second allowance from process creation. The first protocol output starts
an ordinary 15-second settings acknowledgment budget; shell banners and stderr diagnostics do not count as readiness.
Controls are written immediately because some CLI versions produce no output until they read one.

A startup control timeout is retried up to three times before failure, within the caller's cancellation/deadline.
Retries happen before any user input is written. Explicit settings refusals and caller cancellation are not retried.
An empty conversation allocation follows the same preparation rule without sending a model turn. Effort remains
unconfirmed until a control ACK: `--effort` cannot express automatic effort, and launcher environment or policy can
override a startup flag. Initializing the in-memory field alone would silently skip that check.

Logs record shell initialization completion and elapsed milliseconds. Timeouts distinguish shell initialization,
assistant startup output, blocked settings writes and missing settings acknowledgments, and identify node-initiated
termination. Exhausted startup attempts report their count, elapsed wait and final cause rather than presenting the
node's termination as an assistant crash. Failed-message persistence and later redelivery are separate concerns.

## Assistant machine authorization

The manager verifies the calling machine for `mcp.tools`, `mcp.call`, `assistant.context`, and `assistant.model`. The node's `assistant` flag only requests the assistant tool set. The configured assistant computer and Inbox twin computer can bootstrap sessions before runtime session IDs are available; a known ordinary Agent or host pane does not acquire assistant privileges. A conversation explicitly started by the manager on another computer is authorized during startup and then by its recorded machine and session. Runtime tool discovery without a session ID can rediscover the tool schemas on that computer after startup; execution still requires its recorded session. Guest conversations retain their restricted tool whitelist and receive no live context. `assistant.lark` gives ordinary command-gate credentials and the extensions' MCP servers only to the configured assistant computer. Another computer gets the gate rules and lark-cli's name without its profile, so a conversation the manager starts there (a Lark `/agent`) has its lark-cli calls classified by risk level instead of all confirmed. It also gets credential-free metadata for relay-capable command gates (`socket_env`): the local node generates their wrappers and proxy, while the manager retrieves the credentials and socket when it answers `gate.relay`. Direct command gates and their credentials stay off that computer. Legacy `machines[].trust: "work"` entries in `hub.json` are ignored and treated identically to confirmed personal computers (see [config.md](../operations/config.md)).

A new conversation can discover its tools while `assistant.send` is still in flight. A matched start supplies the origin for listing, so the owner's dashboard and publishing tools can appear on the first list and an Inbox start omits `inbox_reconcile`. Space tools require directory evidence, and a space start on a secondary machine can gain them once its origin is saved. Calls use their existing authorization checks, including the outward-reader check for private data and writes.

## MCP tool visibility for operators

Persona exposes the tools each conversation already has permission to use by default. A full-access device can use
`GET /api/v1/assistant/tool-visibility` to read the selected manager's policy and `PUT` to replace it. This operator
setting lives in the Assistant API. Ordinary conversations require no setup.

```json
{
  "tool_visibility": {
    "roles": {
      "ordinary": {"denylist": ["file_transfer"]}
    },
    "sessions": [
      {
        "machine": "example-computer",
        "session": "example-session",
        "allowlist": ["resource_status"],
        "expires_at": "2035-02-01T12:00:00Z"
      }
    ]
  }
}
```

Roles are `main`, `leader` (a direction's lead conversation), `background` (the background supervisor and its
rounds), and `ordinary` (the remaining attributed sessions, including coding Agents). A session rule names both
its machine and session. If both scopes apply, a tool must appear in every specified allowlist and in no denylist.
Omitting an allowlist adds no allowlist restriction. An empty allowlist allows zero tools. An exact Persona legacy
alias and its current name are the same tool for these checks. An expiry uses RFC 3339 and takes effect at the named
instant. Send `{"tool_visibility":{}}` to remove the policy.

The same rule covers discovery and calls, including local command gates, Work Guide search, and Persona's tool hooks.
Session-less runtime discovery can register schemas early. An attributed invocation then checks its own session.
Existing tool permissions and approvals still apply.

The manager waits for active nodes to invalidate their decisions before saving changes. A failed invalidation
returns 503 and leaves the previous policy in effect. Older nodes that report an unknown method keep their legacy
local-tool behavior until upgraded. The manager enforces the policy on calls it handles throughout the upgrade.

## Current structure

| Capability | Implementation |
| --- | --- |
| Ask on the phone | MCP `ask_user` → hub creates a `question` interaction (`tool_name: ask_user`, session is this chat) → existing App question card + push ("Persona Has a Question") → answer returned as tool result. The card waits up to 2 hours (`askUserWait` in `assistant/tools.go`, #9), longer than the Lark nudge's default 60 minutes, so an owner who is away is nudged while it still waits. The turn that asked is blocked on the answer (a message the user sends meanwhile would wait behind it), so when the user writes in the conversation (`UserSpoke`) the question is withdrawn at once: the tool returns "the user wrote a new message instead; it is delivered when you end this turn, so end it", and, with the interaction queue, the card closes as dismissed with `reason: "replied_in_chat"` (Lark: "Replied in the chat"; what the user types next is a message, not a late answer to it). Without the queue (the hub keeps the cards) the question just disappears from the snapshot. The take-back happens when the message is received, before it is sent: if the send then fails, the question is already gone. Only the conversation's own `ask_user` is taken back, not an Agent's card or a permission. The question is not resumable: a manager restart ends it, tells the hub each card it ended (`fleet.interaction_resolved`, `restoreInteractions`), and sends the originating conversation one invalidation notice with the interaction ID, a minimal safe summary of the original question, confirmation that nothing was applied, and instructions to create a fresh `ask_user` card if still needed (#4568, #13159). An originating conversation can also withdraw its own pending `ask_user` card when obsolete via `ask_user_withdraw` (with an optional short reason); cross-origin cards and user-owned approval/plan/screen interactions are strictly rejected, and repeated withdrawal of an already-terminal card is idempotent (#13159). A card that expires unanswered becomes a to-do waiting for the owner's call (in the to-do list, the live snapshot and the briefing's "Can wait"); the tool says so, and the owner's later decision on it comes to the asking conversation as a new message (`docs/assistant/todos.md`, "Questions nobody answered", #1617). With `wait: false` the tool does not wait: the card is raised, the turn ends, and the answer comes as a message ("Asking without holding the turn" below, #4928). A waiting question that a message from elsewhere is queued behind lets go of the turn after two minutes and becomes such a question, its card unchanged (same section, #7392) |
| Push | `notify_user` → APNs (arrives with the App closed), tapping opens this chat; no duplicate "completion" push at the end of the same turn. Also sends to Lark if the Lark bot's "Send notifications to Lark too" is on, and to plugin channels with "Push" on (sent by the assistant itself, `docs/extensions/bots.md`, `docs/extensions/channels.md`). The completion push body is the turn's answer from its first words on, cut to 200 characters: every text of the turn in order, except a passing line of at most two sentences said right before a tool call (`transcript.AnswerParts`, the same rule as the Lark answer), so a report written before a tool call leads the push rather than the short line after it (node `assistantAnswer`, the conversation row's `last_text`) |
| Chat in Lark | Private chat with the Lark bot = talking in main chat; answers return to Lark, questions / approvals use Lark card buttons (`docs/extensions/bots.md`) |
| Return on a schedule | `schedule_followup` (`at` once; `every: "30m"` repeats by interval) / `list_followups` / `cancel_followup`; when due, hub sends the prompt (starting with "⏰") into the original chat (`assistant.send` uses `--resume`), or starts a new one on failure |
| Scheduled tasks | One table ("Scheduled tasks" below), default "Morning briefing" on weekdays 09:00 enabled, "Evening review" weekdays 21:30 disabled; normal "completion" push afterward (with the task's `facts` on, as `docs/extensions/bots.md` "Morning and evening briefings" says, Persona computes what waits and what failed, and the push is the counts). When told "every day / on weekday X at…", the assistant creates one with `schedule_routine` (marked "Created by Persona" in the App), deletes with `delete_routine`. With `facts` on, the briefing is also the daily digest of handed-out work, told from each task's brief (#3822, `docs/assistant/unified-entry.md`, "Briefs"): "On <date> you said: <their words>" (or who started it and its goal), where it stands in a line, what is needed from the owner, overdue and scope changes since the last briefing; what ended since is listed once with each criterion's result, and work that needs nothing and has not changed is left out. The mark of the last briefing is the setting `assistant.brief_digest_at`; a list has at most 8 rows |
| Run history | Every run (chat started successfully / failed to start / skipped because downtime missed it) is stored in settings `assistant.runs` (latest 200), `GET /api/v1/assistant/runs[?ref=]`; scheduled tasks include `last_status` |
| Due time | Scheduling sets a timer for the next due time (sleeps at most 30 seconds, recalculates on list changes), not 20-second polling. Follow-ups missed during hub downtime run once on return, with lateness stated in the prompt. A run into a conversation the owner is talking in waits for them, 5 minutes past its time at most ("Messages from the system wait for the owner") |
| Background tasks / Monitor | The assistant can use Bash `run_in_background` and Monitor to watch events, then end its turn; command completion / events make claude start another turn itself (node considers it working, with normal push on completion). node learns running tasks from stream-json `system/background_tasks_changed`: don't reclaim the process while tasks exist (up to 12 hours); task lists live in `node_sessions.tasks`. personad restart (deployment) kills tasks with the process; on startup node sends these chats an explanation so the assistant decides whether to restart them; the task list is cleared only once that message went, so a failed one is sent again by the next connection (#6306) |
| Tools without approval | The assistant process allows Persona's MCP tools (notify_user, schedule_followup, agents_list, kb_*…) without phone approval each time; the registered and allowed namespaces follow the hub capability and resume policy in "Built-in MCP namespaces" below. Actions representing the user (mail_send, phone writes) are confirmed by hub itself; Lark writes are confirmed by a Bash gate ("Lark: skill supplied by the Lark extension" below). Other Bash / Monitor calls follow the session permission mode; assistant conversations default to `bypassPermissions` when no manager or conversation mode is selected |
| Exact owner-action batch approval | Opt-in `owner_action_prepare` shows complete canonical connector calls and managed built-in before/after changes as durable batch and item cards. An authenticated exact reply or direct Allow grants only those original payloads once. Built-in `persona_settings` writes and profile switch/rollback execute in order at their approved revisions; the first failure stops later grants and reports the partial point. Edited connector text/recipients, relayed claims and wrong locations execute nothing before a fresh ordinary card. Denied or consumed exact built-in calls cannot bypass their durable decision. Optional persistent proposals survive deadline/caller/restart until Allow or Deny. Both switches are off by default; no Always or standing grant is created. See [Approval clarification](approval-clarification.md#exact-replies-for-an-owner-action-batch) |
| Agents | `agents_list` / `agent_read` / `agent_send` / `agent_start`: use hub session state (`decorated`) and node `session.items` / `session.send` / `session.start` directly, not ssh. With `worktree.branch`, `agent_start` first has the computer's engine make the worktree through node `worktree.prepare` / `worktree.create` (the workspace found by `cwd`; herdr's or Orca's own, so Orca and the app list it), then starts the Agent in it, instead of the Agent running `git worktree add` itself (#5325, `assistant/agent_worktree.go`) |
| Answer questions on the user's behalf | `interaction_answer`: when the owner says "answer that question for me, choose A", the assistant answers other Agents' **question-type** interactions. The assistant never answers its own or a non-routed assistant conversation's card; a routed internal assistant card is answerable by its designated reviewer. A supervising conversation's permission that is still on that route stays answerable while pending, including after its latest turn re-reads as the owner's: an Allow of that owner-started card stays the owner's, and a denial executes nothing. A card the user has already resolved says the user handled it and whether they allowed or denied it. `permission` / `plan` / `screen` cards require a routed supervisor; owner-only cards remain the user's alone (no proxy approvals is a hard boundary). A routed permission or plan whose source the Agent list does not show (a desktop runtime's headless child) is answered from the card itself when the call names its source: `machine` is required there (the card's computer id, or a name or ssh alias naming that one computer; the card's own machine id is never looked up by name), and `session_id` is the session id or its 8-character prefix. A call that omits `machine` or names another or ambiguous computer gets the Agent lookup's refusal. A private, Just me, unattended or hidden-folder source keeps the Agent lookup and its refusal; while the computer's folder rules are on, a card without a folder counts as hidden unless its session is supervised. A conversation this manager started is an assistant conversation whatever its folder (#20844): its permission goes to the user even before a computer lists it, and a reviewer's answer is refused as the user's. Prefer structured `answer_items` (`[{question, options}]`, one option for single-choice/terminal cards, several for multi-select); the legacy question-keyed `answers` object remains accepted, but non-null `answers` and `answer_items` are mutually exclusive. Duplicate questions and empty options are rejected. Validate every question: all must be answered, question values (and legacy keys) must be exact question text, choices must be listed (an answer that writes out exactly one option, its label then its own description as `label：description`, with `:`, a dash or the description in brackets, quotes or spaces around it, counts as that label, #3929), single-select exactly one, multi-select joined as `A, B` like the App; reject free text (answer in the App or use `agent_send`). Expired, answered, dismissed, cancelled, and nonexistent interactions each return their own error (the latter four consult history, including when the raising conversation is an assistant conversation). `Resolution.AnsweredBy = "assistant"` accompanies interaction history (`GET /api/v1/interactions/history`) and `interaction_resolved` broadcasts; the App marks "Answered by Persona". On Agent questions, the assistant first decides whether to answer, see "Assistant answers questions first" below. `agents_list`'s waiting rows include `interaction_id` and options for every question, avoiding another lookup (tools and rules all belong to the assistant: `toolInteractionAnswer` in `assistant/tools_apps.go`, tests `assistant/tools_apps_test.go`, `assistant/interaction_answer_items_test.go`; the interaction queue also lives in the manager: `interactions.get` returns the interaction or its historical outcome if no longer waiting; `interactions.answer` records validated answers as assistant answers, directly in-process, `assistant/fleet_routes.go`) |
| Interrupt, adopt, report | `agent_interrupt`: stop an Agent's current turn immediately, optionally followed by a new instruction (`agent_send` queues behind the turn); `agent_switch`: when the user asks (a subscription's usage limit stopped Agents, say), move a running Claude Code Agent to another launcher on its computer and go on with it, now or not at all (a busy Agent is refused with nothing typed, #5973, `docs/assistant/agent-work.md` "Usage limits"); `agents_switch`: when the user asks, move many running Claude Code Agents to another launcher at once (a preview first, one confirmation; usage-limited ones continue, idle ones wait there, busy ones are queued until their turn ends, stopped ones resume there, #6008); `agent_supervise`: bring an Agent on no open task under the caller's supervision (the main chat, a direction's lead within its bounds, or a live side conversation for an Agent it started or a task it already supervises; not an Agent waiting for the user, on another conversation's open task, or busy on work Persona did not start; #12953, #13657); the Agents' `report_to_supervisor`: an Agent on a supervised task reports a needed decision, blocker, completion with evidence, or progress into the supervision message. See `docs/assistant/unified-entry.md` ("Supervision", #5112) |
| Archive Agent sessions | `agent_archive` / `agent_unarchive`: when the user asks, archive or restore a coding Agent's session with the same manager-owned, reversible archive the apps use (`setAgentArchive`, `docs/protocol/protocol.md` ("Agent session archives")); nothing is ever deleted. Archive and restore change nothing on the computer and need no confirmation (like `conversation_archive`). `agent_archive` with `close: true` is "Archive and close" (`archiveAndCloseTool` → `custody.Release(close)`): a busy Agent is refused before anything is asked. Closing an agent the calling conversation dispatched or supervises (its own sub-agent, the Space lead, a custody ancestor, or the main conversation) stops it directly with no phone card. Closing an idle agent outside the caller's custody chain does too, for a trusted internal caller, after a write-ahead `interactions/history` record with an `agent_unarchive` restore (`docs/operations/config.md`, `assistant.internal_fleet_autonomy`: no switch needed), unless the caller is unattended, a scheduled, watch, meeting, guest, Inbox, side-chat or Space turn, a turn that read outside content (a Just me turn counts) or a conversation an extension opened, the agent's computer is not a confirmed paired one, or the agent is in a Space: then a phone permission card says it is not an Agent the caller dispatched, and a declined card changes nothing. `force: true` outside the chain always asks. The result states what happened for the assistant to repeat: archived or not, the native archive (`native: done / pending / unsupported`), and the close outcome (`closed`, `not_running`, or `refused` / `offline` / `failed` with the localized reason: the session stays archived and still open). Busy Agents are refused with nothing changed; an Agent awaiting the user's reply is not busy. `agents_list` leaves archived sessions out unless `state` is `archived` (only those) or `all` (marked `archived`). Persona conversations are refused (`conversation_archive`). `assistant/agent_archive_tools.go` |
| Dispatch tasks | `task_plan`: hand Agent work to the user, one task per to-do (`origin` = this chat). Read-only and user-remembered tasks start directly; others become plan cards awaiting "Start" without blocking the turn. Progress appears in the live snapshot's "Tasks started from chat"; completion receipts, answered questions, and direct task messages enter chat activity ([unified-entry.md](unified-entry.md), `assistant/tasks.go`) |
| Telegram | Available only with the Telegram extension (extension market `nwverse/persona-extensions`, #1704, #2057): read-only MCP `telegram_chats` / `telegram_messages` / `telegram_search`; more flexible reads and writes use the bundled telegram skill (Bash `tg …`, i.e. `personad tool --cli telegram`, through hub, writes confirmed on the phone). `tg` is on PATH only while Telegram is logged in (`docs/protocol/connector-protocol.md` ("Command line")) |
| Lark | The open-source version uses official lark-cli ("Lark: lark-cli" below). With a Lark-gateway extension installed, mainly use its skill (extension commands in Bash, both reads and writes), see "Lark: skill supplied by the Lark extension"; MCP `lark_chats` / `lark_messages` / `lark_search` also come from the extension (since #1571 no Lark gateway client in hub, `docs/plans/plan-extensions.md` ("Step 3")). The old read-only `lark_api` and `lark_send` were removed as duplicates of the skill |
| Control Persona itself | `persona_settings` (`list` first, an assistant tool, `assistant/settings_tool.go`: About Me, direction notes, default launcher, and `main_tasks_quiet` are assistant-owned settings, read / written by it with its own phone confirmation cards (under `guided` a trusted caller's strictly internal, reversible change skips the card, `docs/operations/config.md` `assistant.internal_fleet_autonomy`); other settings belong to hub, listed through `app.call settings.list`, read / written through `app.tool persona_settings`, with hub confirmation): read / write triage rules (global `inbox.rules` and per-plugin-source `inbox.rules.<plugin>` for sources declaring `triage_rules`, overriding global when present), every configurable extension's form settings (`extension.<id>`: `get` lists each field, `set` changes only the fields given, each shown before → after on the card, #2385), its on / off switch (`extension.<id>.enabled`, always a phone card, never auto-approved), and for extensions with non-outward write tools its write-tool approval-skip switch (`extension.<id>.skip_write_approval`, owner-only `in_person` / `Tier3HardRedLine` confirmation card even in `autonomous` mode; outward tools still ask every time), inbox task-linking rules (`inbox.agent_rules`: which running task a needs-you item belongs to; what the AI twin takes on is inbox policies. Reading or changing it says when the AI twin is off, #5865), About Me, direction notes (`direction.<id>.prompt`: readable in any assistant conversation, set only by the main conversation as a whole string or a unique `old` / `new` fragment replacement; `docs/assistant/unified-entry.md` "Direction notes"), default launcher, "Main chat tasks notify only in main chat" (`assistant.main_tasks_quiet`), per-machine muted Claude config directories (`agents.blocked_claude_dirs`), per-machine blocked Codex home directories (`agents.blocked_codex_dirs`, #24650), push grading for every device (`notifications.low_distraction`, the compatibility key for the hub's push grading switch, #8157; `docs/server/server.md` "Push grading (push urgency filtering, `hub/push/push_grading.go`)"), and add / remove mail accounts. Changes first show a phone confirmation card; added-account passwords / authorization codes are entered on the phone card, never through the model or chat / interaction history. After approval, hub tests IMAP / SMTP and encrypts / saves only if both work. Gmail requires Google sign-in in the App; launchers are written to unified model configuration while retaining existing model and effort |
| Live snapshot | Each ordinary message to the assistant carries `<persona-context>` (see "Live snapshots and prefix caching"): time (phone timezone), online computers, the Agents that need the user plus the counts of finished-unread and working ones (`agents_list` lists them on demand, #11261, #16606), the unread connector chats that @ the user and the count of the others, today's upcoming meetings, scheduled follow-ups, the last few notifications sent to the owner (title only, "Recently notified in the snapshot" below), and up to five open Inbox matters being followed by check time. Agents and tasks include web links: hub `public_url` (default `http://<hostname>:18660` when unset) plus `/s/<machine>/<session id>`, `/todos?id=<to-do id>`; the assistant uses Markdown links when mentioning them. Omit if hub can't supply the address (#2194). The main conversation's task lists (task details, open-task index, waiting to be verified or approved) hold every task; a leader's or side conversation's hold only the ones it handed out or supervises (#8666, `docs/assistant/todos.md`). Include only changes since this chat's previous snapshot (time always included): changed sections, and inside the task details, the Agents section and the unread chats only the rows that changed (#9078). hub gives each source 3 seconds, reuses reads for 45 seconds, and messages wait at most 1.5 seconds for fresh data, not at all while reads take longer than that (#8948) |
| Faster | When the App displays a new-chat page, `POST /api/v1/assistant/warm` starts a spare node process (`spare`, valid for 10 minutes), used directly by new chats. `personad mcp` marks the Persona tools assistant conversations use often `anthropic/alwaysLoad`; the rest, and other MCP servers' tools, keep Claude Code's ordinary ToolSearch deferral (#5838, #7317): the manager picks them (`toolfold.LegacyCoreTools`, `toolfold/core.go`, plus `LegacyLeaderCoreTools` for current leader conversations from their session id); the always-on Task Kernel adjustment in `toolfold.Decide` then loads `task_list`, `task_get`, `task_create` and `task_update` up front and defers the legacy to-do tools `todo_create`, `todo_get`, `todo_list` and `todo_update`, along with `agent_archive`, `agent_supervise`, `agent_transfer`, `task_scope` and `direction_name`; tool loading does not expand caller permissions. `assistant.load_all_tools` (`persona_settings`, off by default) loads every Persona tool up front again, in running conversations too: the change wakes each `personad mcp`'s tool watch (`assistant/mcp_tools_changes.go`), which sends the new list (`notifications/tools/list_changed`); a `personad mcp` older than tool refresh keeps its list until its process restarts. The unified folding work (#23568) moves the loading tables and the `withToolLoading` rule into the pure `server/internal/toolfold` package (scene cores, deterministic search, the exact-name high-sensitivity table) and adds `assistant.tool_folding` (on by default; an explicit `false` is the byte-identical rollback to the legacy marks and full advertisement): when on, the manager decides per Scene (Main/Leader/Ordinary/Space/Agent/AgentLeader) with pinned byte budgets, marks Agents too, and sets `folding: true` on the `mcp.tools` reply; with it off the marks are byte-identical to the legacy rule (golden tests in `server/internal/toolfold`). `personad mcp` advertises the stable scene core plus the `persona_tools_search` / `persona_tool_call` meta-tools (the `work_tools_search` and `persona_call` names stay as input aliases), so every runtime and model gets the same protocol-layer reduction without client-private switches. `assistant.tool_folding_sensitive` (`exclude` default, `fold`) selects the high-sensitivity treatment: in `exclude` mode the reviewed built-in high-sensitivity tools and extension tools declaring `contributes.mcp_tools[].sensitivity: "high"` are removed from list/search/call by default in Ordinary/Space/Agent/AgentLeader/Aside unless an explicit `assistant.tool_visibility` allowlist grants the name (the granted tool still never enters the core set); Main/Leader keep high-sensitivity tools folded and discoverable; `fold` keeps high-sensitivity tools fold-only in every scene. On Anthropic's own API the assistant's processes carry `ENABLE_TOOL_SEARCH=true`, so a conversation that once ran without ToolSearch defers too instead of loading every tool until its next compaction; behind a gateway they carry `false` and load every tool, and a gateway's refusal of tool search is resent once that way and remembered (#10365, `docs/integrations/claude-integration.md` "Tool search behind a gateway (#10365)") . Since #41245 the folded `tools/list` is fully static after session start for every runtime: task/note/role toggles never change names, schemas, loading marks or order and emit no `notifications/tools/list_changed`; the former dynamic supervision supplement (`SupervisingCoreTools`/`SupervisingSupplement`) is gone, so Ordinary/Space cores are never budget-raised to expose the six supervision tools, which remain fold-callable. `persona_tools_search` reads the fold table without mutating the list, and `persona_tool_call` re-enters the same live authorization as a direct call. Catalog-only probes hash the advertised eager surface (`catalog_digest`): extension/device/permission updates that touch only deferred tools refresh the in-memory fold table and per-call authorization without restarting an idle worker via `mcp_schema` staleness, while a tightening that removes or changes an advertised tool still moves the digest; `categoriesStricter` is unchanged. The only list re-discovery after start is the #35070 first-empty-list bootstrap recovery. The lifecycle regression `TestStaticToolsAndPolicyAcrossSupervisionLifecycle` pins the stable surface, digest and policy fingerprint across the lifecycle of no task, first task, second task, closing one, transferring the remaining task, re-supervising and closing all tasks, and the fail-closed calls after close/transfer |
| Memory | Claude Code auto memory (`~/.claude/projects/<encoded directory>/memory/*.md`); App Settings can view / edit / delete it (node `assistant.memory`). Codex and DSH read / write the same memory ("Codex", "Agent runtime (DSH)" below), so changing launchers doesn't lose it, and a Claude conversation in any profile is told to use it too ("One memory" below). Health chats have a separate health space and separate memory (`docs/assistant/health.md`) |
| About Me | App edits go to settings `assistant.notes`, override `assistant.notes` in the manager's `manager.json`, and append to CLAUDE.md |
| Phone not in foreground | No phone connected during a `phone_*` call → hub sends a silent push (`content-available`, `persona_wake`) → App connects WS in the background to execute, disconnects after 25 seconds; wait up to 20 seconds. The App proactively disconnects WS on backgrounding, or a suspended socket makes hub think it is online and calls wait 2 minutes. Once disconnected, nothing else in the background reopens it (network recovery, refresh completion, reconnect backoff, `LiveConnection.suspended`, 2026-11-02); only this silent push (`wake()`) connects. The same push with `persona_wake: "widgets"` wakes a phone whose Home Screen widgets show other agent counts than the hub's (`server/internal/hub/widget_wake.go`, #5721): the app connects, writes the widgets again and disconnects |

`agent_start`, `agent_send` and an immediately dispatchable single-task `task_plan` accept optional integer `wait_seconds` (0 by default, capped at 50). This observation budget begins after the existing launch/send receipt: dispatch and owner feedback run first. Approval cards, multi-task plans and task-leader worker plans keep their immediate receipts. Negative and non-integer values are rejected before dispatch.

A wait appends an `Inline observation` JSON record with `input_id`, known machine/session/link, the last observed `agent_state` when available, and one state: `completed` with this input's final `reply`, `question` with the existing question and `interaction_id`, or `timeout`, `cancelled`, `unavailable`, `interrupted`, `failed`. An exact input echo and fresh idle/done snapshot are required. Historical text and old idle snapshots cannot satisfy it. Missing echo support, a large exchange outside the bounded recent window, or later ambiguous input can time out. A question remains unanswered. Expiry, cancellation and a lost connection never resend input or cancel dispatched work. Supervision, conclusion delivery and `task_review` continue unchanged; an inline reply does not accept the task.


The "their computers" section in the instructions (`~/.persona/assistant/CLAUDE.md`) reflects the assistant's **actual machine** (fixed 2026-10-31; previously recognized only kind local):
- For the assistant's own computer, regardless of kind: "This is the machine you are on; run commands directly."
- `ssh_host` is an ssh alias on the hub machine, so commands `ssh <alias> '<command>'` for other ssh computers are supplied only when the assistant runs locally on hub (kind local).
- Otherwise (assistant on another computer, or a link target without ssh), don't provide unusable commands; explain that direct execution isn't possible and use `agent_start` / `agent_send` for work.

These instructions are written on that computer when the assistant prepares its directory (`assistant.prepare`: new chats, App new-chat prewarming, AI twin; `claudeMD` / `prepare` in `assistant/start.go`),
based on hub facts: `devices.list` (machine kind, ssh alias, home, data directory), knowledge base and other note directories (since 2026-11-04 the knowledge base belongs to the assistant, previously hub `kb.dirs`), `connectors.signed_in` (signed-in connectors, their CLIs, whether the manager's manager.json configures lark-cli), and `plugins.assistant` (plugin instructions and skills). A running claude process
uses what it read at startup; new instructions take effect on its next start: after idle reclamation (20 minutes; the main chat's follows `assistant.idle_release_minutes`), or rebuilding that node connection, the next message starts a fresh process.

The manager also checks them right after it starts and every minute (`refreshInstructions`), and writes what differs from what it last gave that computer's directory, so an edit of About me reaches conversations that stay open. On the assistant's computer it checks the assistant's, the health space's and the tracks' directories. On every other online computer it checks only the assistant's own directory, and only while an unarchived conversation runs in it (a direction's lead, for example): a computer without one is never written to. Computers are checked side by side, so one that is slow or fails holds back no other; one that is offline or failed is written on the first round that reaches it. A health or track directory on another computer is still written only when a conversation starts there.

The node keeps the signed-in connector list and CLI mappings from `assistant.prepare` **per assistant directory** (#5831), resolving symlinks so prepare and the running session use the same key.
Preparing another directory, or signing a connector out there, leaves this directory's connector permissions and command wrappers intact. Skill synchronization uses the destination directory's list;
connector CLI calls first identify the assistant process and then check its session directory's list. An unprepared directory has no connector permissions.
The default assistant keeps `assistant-bin/` under the node's data directory; other assistant directories use `assistant-bins/<directory hash>/`, with that directory first on their process PATH.
The node's `skills.list` accepts an optional `cwd`. Without it, the node uses the default assistant directory if it has been prepared; otherwise, if exactly one directory has been prepared, it uses that directory. With no prepared directories or several non-default ones, it still uses the default directory's empty connector list. No new configuration is required.

Only the assistant gets these tools: node's inline-JSON MCP configuration includes `PERSONA_ASSISTANT=1`, `PERSONA_SESSION_ID=<chat id>`, and `personad mcp` carries both to node.
node does not take the flag on the server's word, because every process started with the assistant's environment repeats it. It forwards assistant=true only when
the socket's peer process or one of its ancestors is an assistant process node runs (a chat, the warm spare, a Codex process before its thread exists), with that chat's session id,
or a connected runtime that declared `caps.assistant`, with the session the request names when it can be one of that runtime's assistant chats ([runtimes.md](../integrations/runtimes.md) ("Assistant (optional)")).
Where the system does not tell the peer process (Windows), the request must name a session node runs for the assistant, or an assistant chat of a connected runtime that declared `caps.assistant`;
those ids cannot be guessed, but any process of the same user can read them from the assistant's command lines, so there the check stops only inherited environments. Any other request goes as an Agent's (`node/clicall.go` `mcpAssistantOf`).
hub lists these tools only for assistant=true and forwards calls to the assistant (`assistant/tools.go`). Ordinary Agents in herdr can't see them, even with the assistant's environment;
a program run under the assistant's own process (its Bash tool) counts as the assistant, as for `personad tool`, and so does an Agent in an engine whose server that shell started without detaching it.

## Role-scoped supervision instructions (#8251)

**Audience: assistant supervisors.** All ordinary assistant conversations share a working directory and the generated `CLAUDE.md` / `AGENTS.md`. Those files contain common interaction and task-planning instructions, not a role-specific supervision manual. Never rewrite them per conversation; switching the main/background supervision mode leaves their bytes unchanged.

The manager derives `supervision_instructions` from settings and the task ledger, overwriting caller-supplied values on `assistant.send`, internal `session.send`, warm starts and model resolution (`SendParams`, including `assistant.model`). Its nonempty value is the exact rendering of `prompts/assistant/supervision_instructions.md`, with no time, session, title, task or event interpolation; the one addition is a current leader's own direction notes (#10086, `docs/assistant/unified-entry.md` "Direction notes"): what the owner wrote for that direction and its kb project's name and goal, appended after the fragment from `prompts/assistant/direction_notes.md`, only while the notes are not empty. Direction notes are frozen into the leader's opening record at conversation creation (and refreshed after context compaction); editing or clearing them reaches the running leader immediately through the live `<persona-context>` direction-notes section (which stays present for leaders and emits an explicit cleared notice when empty so removals supersede earlier frozen notes even after a node restart) without restarting that process:

- Main receives it on the main route’s computer to supervise its own work and handle leads’ owner-decision escalations. The legacy `main_supervises_own_tasks` switch no longer changes new-task ownership. Main does not directly drive another lead’s Agents.
- Current `assistant.leaders` receive it on the assistant's computer. The persisted background supervisor receives it there too, even after a setting switch, so it can finish already-delivered work.
- An ordinary new conversation on the assistant's computer receives the fixed, short safety fragment `prompts/assistant/supervision_safety.md` (577 bytes) at creation unless it is a guest, visitor, Inbox chat, scheduled task execution, or router session (#42159); legacy conversations without a frozen opening record receive it once they become a supervisor candidate (an open task's ledger names them, they have active conversation notes, or a supervision role is already registered for them, #41245). The fragment is deliberately constant: becoming a supervisor for the first time or closing/transferring the last task never changes the conversation's opening bytes or swaps in the full 13 KB role manual; task and Agent facts still arrive through the dynamic context. A former direction with such tasks retains the fragment for that actual responsibility, and a registered role keeps it stable after close or transfer. A missing inventory is not proof that an authoritative ledger assignment disappeared. Known non-assistant, health and guest conversations receive none. If eligibility cannot be read, dispatch fails rather than silently removing the side chat's required rules. The six supervision tools (`agent_read`, `agent_send`, `agents_list`, `ask_escalate`, `interaction_answer`, `supervision_finish`) stay fold-deferred in the fixed catalog; their authority is checked on every call by the server regardless of what text the conversation holds. After a task closes or is transferred away, the former supervisor's direct and folded (`persona_tool_call`) `agent_read`/`agent_send` calls fail closed, while main, the current supervisor, the background supervisor and the space lead keep their existing access; `supervision_finish` keeps its hold-ledger settlement path.
- A new main and its warm spare receive the main role before an id exists. The first background start is explicitly marked by `startBackground`; requesting model purpose `assistant.supervise` alone is not authorization. The first identity-carrying send after a process starts with an empty role baseline (`"" → main` / `"" → leader`) is the initial registration: while the turn runs it is delivered into that process on its running policy rather than refused as a role change; after a genuine Main↔Leader↔Ordinary change from a role the process already runs, an ordinary message goes in the same way while a manager-generated one stays queued for the idle retry, so no message is dropped.

Node applies the bytes with Claude CLI `--append-system-prompt` (`--append-system-prompt-file` above 64 KiB on Unix or 2 KiB on Windows) or Codex `developerInstructions` on both `thread/start` and `thread/resume` (after its existing memory instructions). The policy belongs to the execution fingerprint, so identical policy with new task facts reuses a process, a different role resumes in a fresh process, and a warm spare cannot cross role boundaries. While a turn or background work is active, an ordinary message after a role change goes into the running Claude process on its old policy, and the process is replaced once it settled. A manager-generated message meant for the new role is refused as busy and stays queued for an idle retry. Other model-only changes keep their existing busy-turn behavior. Tool authorization remains manager-enforced throughout. Per-session state retains the policy for node-local resume; explicit empty manager metadata clears it even without a model fingerprint. Compacting a stopped conversation refreshes it from the manager when available.

Custom assistant runtimes expose user-message context only unless they explicitly opt into a dedicated policy channel via `caps.supervision_policy: true` (reflected on non-sub-Agent session rows as `capabilities.supervision_policy: true`, #11173). Absent or unknown capability is treated conservatively as unsupported:

- **Runtimes without `supervision_policy`** (such as DSH and older runtimes) keep the exact fail-closed boundary from [#10338](https://github.com/nwverse/persona/issues/10338) and [#11121](https://github.com/nwverse/persona/issues/11121). A runtime-backed conversation without `supervision_policy` takes ordinary replies on its own runtime, even if it appears in `assistant.leaders` or owns a task from an earlier release. A new plan or explicit transfer to such a direction lead is refused until its runtime supports supervision policy; it must not silently hand the lead's work to main. Other incompatible side-conversation plans retain the compatible main route. The planning conversation keeps its task card. If that route has no compatible reviewer, the plan stays available to start after the supervision setup is corrected. A legacy unmarked task such a conversation already supervises (handed out by an earlier release) is followed up by that same route: its supervision messages, live and already queued, go to the background supervisor while it is on, else to the main conversation (`digestTarget`). A current persisted plan/transfer assignment instead waits for its assigned lead to become compatible. Because such a runtime has no separate policy channel, the node refuses the manager's own supervision message sent through one (`assistant_supervision_runtime`), drops a policy that arrives with any other message (an owner's reply the hub could not tell was for a runtime conversation) and delivers the message without it, and never sends `supervision_instructions` over the wire. The hub retires a supervision message refused with `assistant_supervision_runtime`, as it does one refused for good with any other code ("Between conversations" below), after that one try, tells the owner how to follow up using the saved task and worker reports, and does not move the message to another conversation (#11393).
- **Runtimes declaring `supervision_policy`** (such as the Antigravity CLI and Kiro CLI companions) receive manager-derived `supervision_instructions` explicitly on `session.start` (when nonempty) and `session.send` (including explicit `""` on demotion). The hub allows capable runtime sessions to act as main, side-chat, leader or background supervisors; the node tracks persisted `SupervisionInstructions`, refuses a supervision message with `busy` before dispatching while the role change waits for running work, and preserves coded runtime refusals (`assistant_supervision_runtime`). Capable runtimes must apply `supervision_instructions` out of band (never concatenated into user message text and never rewriting the shared `~/.persona/assistant/AGENTS.md`) and fail closed with `assistant_supervision_runtime` if the policy cannot be applied. Antigravity implements this by atomically writing per-session isolated rule files under `<agyDir>/persona-supervision/<rawId>` (splitting across `AGENTS.md` and `GEMINI.md`, and overflowing into `p2/`, `p3/`, ... up to 16 part directories / 768 KB with each file `<= 24,000` bytes) and attaching those directories exclusively to the session via ACP `additionalDirectories` (`integrations/antigravity/lib/policy.js`). Kiro, whose ACP reads agent configs only when the process starts, gives each supervised conversation its own agent `~/.kiro/agents/persona-sup-<native id>.json` (a full copy of the user's `chat.defaultAgent`, tool settings included, with the policy appended to its prompt), starts that conversation's dedicated worker with `--agent` (moving a session saved on another agent there with `session/set_mode`), and replaces an idle worker and reloads the session when the policy changes (`integrations/kiro/lib/policy.js`).

Supervision event bodies contain facts only, including the signal kind and any question-routing timeout/mode. Direction/background role context and the background startup notice likewise contain role facts, not another supervision manual. All fixed and kind-conditioned handling lives in the static fragment, not in each event. `TestSupervisionInstructionsDispatchIsolation`, `TestSupervisionInstructionsFirstStartAndWarm`, `TestAssistantSupervisionStartupResumeIsolation`, `TestCodexSupervisionDeveloperInstructionsStartResume`, `TestSupervisionWarmSpareIsolation`, `TestSupervisionCapableRuntimePolicyLifecycleAndFailClosed`, `TestCapableRuntimeSideChatSupervisesOwnTasks`, `TestCapableRuntimeLeaderAndBackgroundSupervisor` and `TestCapableRuntimeFailClosedRefusalStopsRelay` exercise dispatch, startup/resume, and capable vs. non-capable runtime isolation. `TestStaticToolsAndPolicyAcrossSupervisionLifecycle` drives the full no-task → first task → second task → close one → transfer the remainder → re-supervise → close all lifecycle and pins identical advertised catalog, catalog digest and policy fingerprint, plus fail-closed direct and folded calls after close/transfer; `TestRuntimeFirstIdentityRegistrationWhileWorking` and `TestAssistantSupervisionFirstIdentityRegistrationWhileActive` cover the empty-baseline Main/Leader first registration while a turn works and the busy refusal of a genuine registered-role change. The instruction and event goldens pin the bytes; the size ratchet measures the fragment once along with shared instructions and event payloads, and also counts the fixed 577-byte `supervision_safety.md` fragment.

## Tone cards

**Audience: the owner; details for extension authors.** A tone card changes only the wording of what Persona writes
(tone, length, address, phrasing, emoji), chosen per place by bindings on surface, audience, channel, a derived
setting (`familiar`, `large_group`, `public_professional`) and conversation or contact; the full design is
[tone cards](tone-cards.md). For assistant conversations:

- The manager sends the resolved card as its own node parameter `style_instructions`, set at the same choke point as
  `supervision_instructions` (above) but never inside it: the node joins the two only when it builds the one
  system-layer text, so the policy's bytes, its busy rule and every supervision relay stay as they were, and a card
  change alone never refuses a send. With no cards stored the key is never sent; once a set was saved, a conversation
  the manager knows never carries a card gets `""`, which clears one it kept (a demoted direction chat), and one it
  cannot classify keeps what it had.
- The background supervisor and its rounds, briefs for Agents, Agent-to-Agent messages, spawned, sub-agent and meeting
  conversations, Agent sessions and guests never get a card; the shared `CLAUDE.md` / `AGENTS.md` is identical with
  and without cards.
- Owner-facing conversations also get the card as a "Tone card" section of the live snapshot, because a resumed Claude
  conversation keeps its system prompt until compaction ("Live snapshots and prefix caching" below): a saved card then
  applies from the next message.
- A scheduled task run into an existing conversation uses that conversation's card; a task's own conversation resolves
  the `briefing` surface ("Scheduled tasks" below).
- The name the owner gave the assistant replaces the hard-coded "Persona" in the prompts that state the assistant's
  identity, through the manager's hello, with or without a card (the design asks for the name in every prompt); the
  default name and look keep them byte-identical ([tone cards](tone-cards.md), "The assistant's name").

### Prompt-slimming switches (independent of permission and orchestration tiers)

Three prompt-slimming switches keep their own stored settings in the catalog, `persona_settings` and `GET`/`PUT /api/v1/assistant`: `assistant.prompt_runtime_slim` (#24135), `assistant.prompt_context_dedup` (#24136) and `assistant.prompt_worker_slim` (#24151). Each switch is completely decoupled from `assistant.permission_tier` and `assistant.orchestration_policy` (#51238): switching permission or orchestration tiers never turns a prompt switch on, off or overrides its stored value.

- `assistant.prompt_runtime_slim` and `assistant.prompt_context_dedup` default to `true` when unset (`promptprofile.Settings.RuntimeSlim`, `promptprofile.Settings.ContextDedup`); storing `false` opts out in every tier (`guided` and `autonomous` alike).
- `assistant.prompt_worker_slim` defaults to `false` when unset (`promptprofile.Settings.WorkerSlim`); storing `true` enables it in every tier (`guided` and `autonomous` alike).

They are read by the main conversation's instructions (`start.go`), the supervision wakeup and compaction recovery (`supervise_queue.go`, `compact_recovery.go`), a task worker's first instruction (`tasks_placement.go`, `task_handoff.go`, `todo_outcome.go`, `agents_closeout_brief.go`) and the `GET /api/v1/assistant` view. Storing `false` for all three restores the pre-slimming output in any tier (`TestPromptSlimTierByteParityAndOr`).

`persona_settings` `get` on one of them answers with the effective value first, then where it comes from (`default` or `setting`) and what is stored (`promptprofile.Settings.Status`), for example `true (effective: true, source: default, stored: unset)` when unset or `false (effective: false, source: setting, stored: false)` when explicitly stored. `set` compares and writes the stored value directly (`TestPromptSlimPersonaSettingsAndStoredValues`).

### Prompt profiles

In guided mode with slim runtime instructions enabled, the manager still sends the full main supervision policy
and prepares the same text in `.persona-supervision.md`. Native Codex, Claude and local Antigravity use a short
reminder when the prepared policy, role and file match. It keeps the authority boundary inline and requires reading
the file before supervising work. Older nodes and other runtimes keep the full policy. A missing or changed file
also keeps it inline at launch. This does not change the tool set, the live snapshot or any approval rule.
Turning off slim instructions restores the inline policy for newly created conversations (and after compaction), while `.persona-supervision.md` stays on disk and up to date so already-frozen main conversations remain readable.

**Audience: owners who explicitly opt into the minimal direct prompt** (RFC #30022, decoupled from tier in #51238). `assistant.prompt_direct` is an independent boolean setting that defaults to `false` (`promptprofile.Settings.Direct`) under every permission and orchestration tier: neither `permission_tier = bypassPermissions` nor `orchestration_policy = autonomous` enables it automatically, and storing `true` activates the direct profile in both `guided` and `autonomous` tiers. Persona is then only the medium between the model and the owner's phone, computers and data, and leaves how to handle a request to the model. When unset or stored `false`, every conversation keeps the standard profile (`TestStandardPromptProfileParity` against `assistant/testdata/prompt_profile`, plus the untouched standard goldens). `persona_settings` `get` reports the independent source (`false (effective: false, source: default, stored: unset)` or `true (effective: true, source: setting, stored: true)`), and `set` changes the stored value directly. The model still cannot raise `assistant.orchestration_policy` or `assistant.permission_tier` cardlessly (`SettingRiskTier` keeps both at `Tier3HardRedLine` and `autonomy/gate.go` blocks cardless escalation).

Under the direct profile the main conversation gets:

- **Instructions.** The assistant directory's `CLAUDE.md` and `AGENTS.md` are `prompts/assistant/direct_claude_md.md`, the same file for every runtime: identity and the autonomy boundary, answer language, phone-friendly layout and clickable `[Title](link)` rendering rules for snapshot tasks/Agents and read messages, where the knowledge base, working directory and computers are, the owner's About me text verbatim, and the extensions' instruction sections. It stays under 3 KB without About me; the rest of the guidance is in the `persona-work` skill (prepared even when the work guide is off) and the tools' own descriptions. It supersedes `assistant.prompt_runtime_slim` for this file; with the direct profile off, runtime slim applies exactly as before. Side chats share the directory, so they read the same file; their supervision, context and tools are unchanged.
- **Supervision.** The main conversation's `supervision_instructions` are `prompts/assistant/supervision_pointer.md` (under 600 characters) instead of the complete policy. The complete policy (`RenderSupervisionReference`, the same bytes the standard profile sends) rides on `assistant.prepare` as `supervision_reference` with `prompt_profile: "direct"`, for the node to keep beside the instructions as `.persona-supervision.md`. Dispatched tasks are supervised exactly as before: the same wakeups, `task_review` and `supervision_finish`. Leaders, the background supervisor and side chats keep their complete policies. `assistant.prompt_context_dedup` still governs the supervision wakeup and compaction recovery; `assistant.prompt_worker_slim` is unaffected (task workers are out of scope).
- **Per-turn context.** The main conversation's `<persona-context>` is `prompts/assistant/context_direct.md` over `snapshot_direct.md`: the current time, the main-conversation marker, the live tone-card section (including its cleared notice when removed), and what needs the owner now (source sync and sign-in items, Agents asking, questions waiting for an answer, approvals and plans). Tasks, acceptance, follow-ups, knowledge, memory and topics are left to the tools. The owner's general rulebooks stay in the snapshot (`docs/assistant/rulebooks.md` "In the direct main conversation").
- **On the node** (`node/direct_prompt.go`). The node keeps the profile in memory from the last `assistant.prepare`, so a directory not prepared since the node started is standard, and nothing the model writes can turn it on. It writes `supervision_reference` to `.persona-supervision.md` beside the instructions whenever the manager supplies a reference and keeps that file on disk rather than removing it when the profile changes or a reference is omitted, so already-frozen main conversations whose opening points to `.persona-supervision.md` stay readable across setting toggles and restarts. The main conversation's Claude process runs with `--tools default` (every built-in tool) and keeps Claude Code's bundled skills (no `CLAUDE_CODE_DISABLE_BUNDLED_SKILLS`, no skill overrides). Its hooks (permission requests, elicitation, `AskUserQuestion`), MCP servers, allow rules and the health directory's read and edit denials are the standard ones. A guest, an Inbox conversation and a supervision round keep their own tool lists.
- **Command gate** (`directDynamicName`, `node/direct_prompt.go`). In a process started with the direct launch (the main conversation, or a direction leader the manager names) a command whose only reason for a card is a bare program name a parameter expansion supplies (`$TOOL --summary`) takes the usual permission flow, like a script whose code it does not show. A command that names lark-cli or a gate, holds a gated call, writes through a gate, holds a command or process substitution (`$(…)`, backquotes, `<(…)`, `>(…)`), runs expanded code or names indirectly through `eval`, `source`/`.`, a shell `-c` script, `ssh`, `time` or a command wrapper (`env`, `sudo`, `exec`, `xargs`, `timeout`, `command`, `builtin`, `nohup`, `nice`, `stdbuf`, `setsid`, `busybox`), or sets an executable-loading variable (`PATH`, `LD_PRELOAD` and the like) still asks, and so does one from the Inbox, a space, a remote runtime or a guest; password, credential and privacy refusals are unchanged. Every other conversation and the `guided` tier keep the standard gate.

**Direction leaders.** The conversations in `assistant.leaders` follow the same profile, except a scheduled task's own conversation and an Inbox conversation made a leader, which stay standard (`leaderDirectOn`, `assistant/context.go`):

- Their system prompt is unchanged: the complete role policy (`RenderSupervisionReference` for the leader role, never the pointer and never a file) followed by the direction's notes, byte for byte as under the standard profile. A leader's job is supervision, so its rules stay where it always reads them.
- Their per-turn `<persona-context>` is `context_direct.md` with the leader line (direction name and project status), `snapshot_direct.md` over the leader's own scope (every task while there is no main conversation, as `snapshotScope` gives it), and the owner's rulebooks and decisions for the direction (`leaderRulebooksSection`, `leaderDecisionsSection`). Standing and entity memory, the direction's project and knowledge-base memory and conversation topics are left to the tools.
- Their instruction file is the assistant directory's, which is already the direct one (they share the directory).
- A leader that runs on Claude gets the main conversation's direct launch (`DirectRole`, `node/nodekit/guided_supervision.go`) when the manager names the supervision role `leader` and marks the send or start `direct_leader` from the same `leaderDirectOn`. The node also keeps an Inbox-origin leader on the standard launch, and without the mark (an older manager included) a leader's launch is standard.

Scheduled runs, the background supervisor, guests, Inbox conversations and space and remote conversations are not affected: a scheduled run is a side chat that reads the shared instruction file, and its context stays standard.

Changing `assistant.prompt_direct` changes the prepared instructions, so the node's instruction digest moves and an idle main conversation restarts with the other profile at its next message; a leader's context changes with its next message, and its launch at its next idle restart. The manager logs `assistant: <session> prompt profile <direct|standard> (<main|leader>)` the first time the main conversation's or a leader's context is built after a start and whenever it changes (`notePromptProfile`). `TestDirectPromptProfileMainSupervisionFlow`, `TestDirectPromptProfilePrepareAndContext`, `TestPromptDirectSetting`, `TestDirectLeaderProfile`, `TestDirectLeaderProfileCoversOnlyOrdinaryLeaders`, `TestContextDirectLeaderGoldens`, the node's `TestDirectPrompt*` and the `direct_claude_md.*`, `context_direct.*`, `context_direct_leader.*` and `snapshot_direct.*` goldens pin this.

## Per-criterion acceptance progress (#3635)

`todo_supervision.done_when` remains the ordered list of criterion text. The additive
`criteria` JSON field stores the latest state of each entry: `criterion`,
`state` (`pending`, `met`, `not_met`), `evidence`, `at` (UTC RFC 3339), and `by`
(`agent:<machine>/<session>`, `supervisor:<conversation>`, or `judge`).
An old row with only `done_when` reads as all pending, without invented timestamps
or confirmers; reviews and other ledger fields are not rewritten. Reordering
unchanged text keeps its evidence; adding or changing text starts pending.

An Agent uses the existing `report_to_supervisor`, authenticated as the working
Agent of that task, to report one or more entries by their **one-based** position:

```json
{
  "kind": "progress",
  "text": "The tests pass; the PR is still pending.",
  "criteria": [
    {"number": 2, "state": "met", "evidence": "go test ./internal/db: PASS"}
  ]
}
```

`met` and `not_met` require nonempty evidence (up to 600 characters); `pending`
resets the entry. Out-of-range or duplicate numbers, invalid states, and missing
evidence reject the whole batch. Omitted entries keep their state. The ledger is
persisted before the tool succeeds and the normal to-do change event refreshes
the web count immediately. A progress report still does not wake the assistant;
the recorded states and evidence accompany the next supervision event. A
question, blocker or completion report follows its existing delivery rules.

The supervisor's `task_review.checks` writes each matching `done_when` entry back
as `met` / `not_met`, with the review time and actual reviewing conversation.
Unchecked entries are preserved; unmatched checks stay in the review history.
Existing accepted reviews from the done judge also record their checks.
These reports are evidence, not acceptance: no count closes a task, changes
dispatch, runs tests, or substitutes for the supervisor's own review.

To-do API responses include `supervision.criteria` for all clients. The web task
cards and to-do list keep their existing N/M badge. The task detail's existing
`review-checklist` renders persisted criteria through the same `checklist()` and
`MARK` states and existing translations; older hubs fall back to review checks.
Evidence, timestamp and the recorded reporter stay in that existing detail
section. No new component, panel, disclosure or translation is added, and the
existing checklist and marks live with the lazy to-do page rather than the
first-screen card badges. The first-screen byte budget stays unchanged. Mobile UI changes,
automatic CI observation, and criterion dependency gates are outside this change.

## Boundary with hub (2026-11-04, #1446)

hub is only a conduit: the assistant runs as its own process (`personad assistant`), connected by the bus (`docs/protocol/protocol.md` ("Bus")). hub forwards App requests, caches assistant snapshots, delivers pushes and App messages, and doesn't run assistant code:
`go list -deps ./internal/hub` excludes `internal/assistant`; shared code is only message types, method names, error codes, and the assistant route table (`server/internal/assistantwire`), plus small text helpers (`server/internal/textfmt`).

All assistant business logic lives in `server/internal/assistant`, which doesn't import hub: its settings (machine, launcher, timezone, About Me, `main_tasks_quiet`, `GET/PUT /api/v1/assistant`, those `persona_settings` entries); main chat (creation, compaction, retained background from older chats, title "Persona", no renaming); chat creation (directory preparation, CLAUDE.md, prewarming, memory API, `POST /api/v1/assistant/conversations`); launcher and model per message; chats (archive, inter-chat messaging, `conversation*` tools); chat titles; scheduled tasks (scheduler, run history, `schedule_*`, `/api/v1/assistant/tasks` and related routes); dispatched tasks (plan cards, chat activity, receipts, auto-completion decisions, closing finished Agents, "Today" card, `/api/v1/task-plans`, `/api/v1/task-trust`); to-dos (moved from hub 2026-11-04: storage, all `/api/v1/todos…` routes, automatic project links and derived following, herdr markers, decision records; `docs/assistant/todos.md` ("Who owns what")); Agent management (moved from hub 2026-11-04: stopped-turn triage, auto-continue, wakeups, its cards and answers, four switches, two `session_work` tables, statistics; new Agent tab names, launcher and model for new / resumed Agents, `assistant/agents_*.go`; `docs/assistant/agent-work.md` ("Responsibilities")); all its MCP tools (`ask_user`, `notify_user`, `agents_*`, `task_plan`… including `interaction_answer` using hub's interaction queue and Inbox `inbox_draft`: parameters, rules, and model-visible text belong to the assistant, hub supplies only data, `assistant/tools_apps.go`); message-prefix live snapshots; model configuration (moved from hub 2026-11-05: records for four categories, Persona-added providers and keys, presets, rate-limit pauses, `/api/v1/model-config…` and `/api/v1/launchers…`, every model call, `assistant/models*.go`; `docs/assistant/model-config.md` ("Who owns models")); channels (moved from hub 2026-11-04: the chat half of Lark bot and plugin channels, target chats, turn tracking, answers and questions sent back, commands, push and sync, `/api/v1/channels*`, `assistant/channels*.go`, `feishu*.go`; hub retains only transport, see "Channels" below and `docs/extensions/channels.md` ("Responsibilities")),
Inbox (moved from hub 2026-11-04: items and states, triage, event synthesis, muting, AI twin, item translation and generic translation API, all `/api/v1/inbox…` and `/api/v1/translate*` routes; hub handles only sources, `docs/assistant/inbox.md` ("Ownership: the manager owns the Inbox")),
and knowledge base (moved from hub 2026-11-04: engine, loops, files in the data directory and index tables, `kb_*`, all `/api/v1/kb…` routes; hub handles only sources, `docs/assistant/knowledge.md` ("Who owns what")).

**The assistant accesses hub through one interface**, `assistant.Hub` (`ports.Hub` in `assistant/ports/ports.go`, which `assistant/hub.go` aliases), implemented by bus client `assistant.BusHub` (`assistant/bus.go`). Every method corresponds to a bus method:

| Method | Parameters → result | How hub answers (`assistantLink` in `hub/assistant_link.go`) |
| --- | --- | --- |
| `manager.hello` | `{id, host?, os?, arch?, deploy?, version?, capabilities}` → `{assistant:{machine_id, machines, standby?}, done_delay_ms, persona_view?, html_views?, models?, notify?, locale?, public_url?, mutes?, legacy_config?}` (`owner`, `owner_notes` empty; `legacy_config` only to a built-in manager the hub did not start, [managers.md](managers.md) ("Configuration")) | What the hub knows that the assistant needs: `machines` are the computers this manager owns, `assistant.machine_id` the hub's default machine (its own, else the first, `defaultAssistantMachine`) when this manager owns it, else its first own one (`placedFor`; don't use a stored assistant machine absent from the list), `standby` is `isMember` (member hub in a linked group; primary runs scheduled tasks), `done_delay_ms` is hub.json notify completion delay (how long a task Agent must stop to count as stopped) and `notify` its push timings; `persona_view` and `html_views` are always true, for a manager from before #5509 that still reads them (the cards are always on; a current manager reads neither); `models.launchers` come from this manager's machines' `machines[].launchers`; `public_url` is the hub's web address as it runs with it now, which the assistant's links to tasks and conversations start with (its own start-time copy only for an older hub, #36081). `capabilities` names `config.own`: the assistant reads its own sections from its `manager.json` (`docs/operations/config.md` ("manager.json")) and lays them over the answer, as the defaults for its settings: `assistant.owner`, `assistant.notes`, `assistant.machine` (used when it is one of this manager's machines), `assistant.launcher`; `kb` (knowledge storage, `docs/assistant/knowledge.md` ("Who owns what")); `agents` (triage limits and initial switches, `docs/assistant/agent-work.md`); the models `ai`, `inbox.triage_ai` / `judge_ai`, `kb.ai`, `inbox.agent.machine` (legacy model baseline, `docs/assistant/model-config.md` ("Who owns models")); `hook_timeout_minutes`. An older hub still sends these from its hub.json, and a section of `manager.json` replaces them. The assistant remembers answers; changes send `manager.updated`, and every answer has it read its `manager.json` again |
| `device.call` | `{device, method, params}` → that computer's result | node methods (`session.items`, `session.rename`, `session.send`, `session.start`, `session.retire`, `todo.sync_session_tokens`, `assistant.prepare`, `assistant.send`, `assistant.warm`, `assistant.memory`, `assistant.compact`, `assistant.handoff`, `launchers.list`, `launchers.probe`) forwarded unchanged to its node (`Machine.call`). hub answers `devices.list` (`device` is `*`: machines' id, name, kind, ssh alias, home, data directory, online state; phone online, `machinesNow`, `phoneClient`) and `interactions.list` (`device` is `*` for all of the manager's pending cards, or a machine id for that machine's plus machineless global cards; answered in-process by `localFleetDeviceCall` when the manager owns the fleet, else by the hub from `pendingInteractions`, never forwarded to a node), `sessions.list` is the App's session list (`decorated`) plus `muted` (sessions with push disabled, which triage won't open cards for); `session.get` is node's listed entry (`Machine.session`). Missing machine returns `assistant.ErrNoDevice` |
| `app.call` | `{app_id, method, params, timeout_ms?}` → application result (`timeout_ms`: assistant wait, also stopped by hub when due, e.g. a model call) | `interactions` (queue in the manager since 2026-11-05, answered directly in-process, `assistant/fleet_routes.go`; `interactions.owner_action` still belongs to hub, redeeming owner actions before channel answers): `interactions.get {interaction_id}` → `{interaction, ok}` (`ok` is false when no longer waiting, `status` is historical resolved / dismissed / expired / cancelled, empty if nonexistent); `interactions.answer {machine_id, session_id, interaction_id, answers}` → `{ok, status}` (answer still-pending questions for that session from `answers`, recorded as assistant answers; `ok` is false if no longer waiting; errors for non-question or wrong session). `connectors`: `connectors.snapshots` (live signed-in connector state: waiting chats, today's meetings, for snapshots and Today cards, `connectorSnapshots`), `connectors.signed_in` (enabled, signed-in connectors, CLIs, manager.json lark-cli configuration); knowledge sources (2026-11-04, `kbSourcesCall` in `extmgr/kb_sources.go`, types from `internal/kb`, `internal/connector`): `connectors.archives {}` → `{archives:[{id, poll_ms?, sources?, media?, history?, history_anchors?}], items:[id]}` (connectors to read now: signed in, knowledge ingestion on, with docs / meetings / calendars), `connectors.changes {id, cursor, limit}` → `{batches, next, more?}`, `connectors.archive_media {id, ref}` → `{media:{mime, data}}` (up to 20 MB), `connectors.items {id}` → `{items}`, `connectors.doc_title {id, url}` → `{title}`; importing older history, read-only, for a connector declaring it (`docs/protocol/connector-protocol.md` "History"): `connectors.history_chats {id}` → `{chats}`, `connectors.history {id, query}` → `{messages?, older?, newer?, more?, unreadable?, pace?}`, `connectors.history_anchors {id, query}` → `{anchors?, next?, more?, pace?}`. `plugins`: `plugins.assistant` (instructions and machine-specific skills; already-installed skills include only name and summary), `plugins.skills_need` (node reports missing skills, include files next time); model-config plugin calls (2026-11-05, `hub/assistant_models.go`, removed when plugin management moved into a manager): `plugins.presets` → `{presets}` (provider presets), `plugins.voice` → `{plugins:[{id, name, models, default, error?}]}`, `plugins.need_triage` → `{names}` (enabled plugins needing information filtering). `settings`: `settings.list` (hub-owned settings readable / writable through `persona_settings`). `inbox` (hub sources, `inboxAppCall` in hub `inbox.go`; items belong to assistant): `inbox.collect {round?, lark_replay?: {chat_id, start, end, message_ids}}` (pull-to-refresh: hub reads sources immediately, delivers via `inbox.collected`, then answers), `inbox.kick` (request a round soon), `inbox.config` → `{rules, agent_rules, agent, lark_account, translate, extensions}` (triage / AI twin config, `lark.account`, requested translation languages, plugin connectors; assistant computes the translation-model fingerprint); `inbox.mail_body {account_id, uid, mailbox, readable?}` → `{from, to, cc, date, subject, text}` (full mail, no read marking; `readable` preserves paragraphs / links for HTML-only translation); `inbox.mail_flags {account_id, mailbox, uids}` → `{seen, unseen}` (which of at most 200 mails are still in the mailbox, read or not; one in neither is gone; nothing is marked; the Inbox's mail off the latest page, #5993); `inbox.reply_mail {account_id, uid, mailbox, text, send_id}` → `{already?}` (reply using the receiving account); `inbox.reply {source, reply, send_id}` → `{already?}` (connector / Lark plugin replies or doc-status changes, "Can't reply" if connector absent). The same `send_id` sends only once (App-shared `sent_messages`; the records do not expire); repeats return `already`, interrupted partial sends return `assistant_in_doubt` and aren't resent. `inbox.settle {source, threads}` → `{over}`, `inbox.group_tool {source, call}` → `{result}` (avatars removed, truncated to 8 KB; connector `unknown_method` preserved), `inbox.group_fallback {source, fallback}`, `inbox.group_append {source, append, append_id}` → `{thing}` (repeated `append_id` uses the plugin's previous answer without another write); `inbox.thread_page {source, thread, limit?}` → a connector's thread page (the newest messages of an enabled connector with conversations, read-only, no media or avatars; for follow-ups that wait for a reply, "Waiting for a reply"). `app.tool {name, arguments, machine_id, session_id}` → `{content, is_error}`: only settings `persona_settings` remains, handling hub-owned settings (triage rules, muted config directories, mail); assistant-owned entries live in `assistant/settings_tool.go` |
| `notify.request` | `{notification:{id, kind:"assistant", title, body, subtitle, device_id, session_id, asked?}}` → `{ok, devices?, kept?, held?, reason?}` (where it went: `docs/protocol/protocol.md` "Bus"; `notify_user` tells the model whether a device took it) | Push, same per-device settings as Agents (`notifyDone`); `asked` means `notify_user` explicitly requested it, so this chat's turn won't also push "completion" (`notified`). The assistant sends to the Lark bot and plugin channels itself (`channelsPushed` in `assistant/channels_handler.go`); the hub does not |
| `inbox.changed` | `{items:[{id, source, kind, title}]}`, one-way | Items changed and were saved (up to 50 per report): hub sends plugins `inbox.changed` and App `{"type":"inbox"}` (even without items, for triage-state changes). Runs outside the bus read loop (slow plugins don't block other assistant messages); if backlog exceeds 256, skip plugin delivery for that batch but still push to the App |
| `ws.broadcast` | `{message}`, one-way | Live App updates, `message` sent unchanged through `broadcast`: `assistant_schedule`, `assistant_feed`, `task_plan` |
| `manager.snapshot` | `{epoch, seq, at, partial?, sessions:[{machine_id, session_id, title?, archived?, tags?, queued?}], interactions:[…], tasks:[…], work:{on, sessions:[{machine_id, session_id, work}]}, profile:{machine_id, main?, launcher, timezone?, keep:[{machine_id, session_id}]}, todos:{links:[{machine_id, session_id, todo_id, title, task?}], quiet:[{machine_id, session_id}]}}` → `{ok, seq}` | hub retains only the newest (within an epoch, non-increasing seq returns `stale_snapshot`). `decorated` fills session titles (main chat "Persona"), archives, tags, queued messages, a chat's model pick (`model_pick`, [model-config.md](model-config.md) "A conversation's own model"); changes push that machine's session list once. `interactions` are assistant phone questions (`ask_user`, `persona_settings` for its own settings; headless Claude lacks AskUserQuestion), displayed / pushed / expired as normal cards (`waitInteraction`); answers return via `manager.action`, missing entries are withdrawn. `tasks` is `null` if unreadable; the hub no longer keeps it (the model configuration that read it is the manager's now). `profile` contains assistant settings needed by hub features (if unreadable, `null`, retaining the previous copy), below. `todos` (`assistantwire.TodoReport`) maps Agents to unfinished to-dos (`task` means chat-dispatched task) and quiet Agents; `decorated` fills `todo`, `quiet`, `withTask` labels cards, `quietSession` suppresses push (`hub/assistant_todos.go`); unreadable means `null` / incomplete snapshot and retains prior state. Changes push that machine's list. `work` is each Agent's latest-turn work state (`docs/assistant/agent-work.md`); `decorated` applies `work` and derived `state` only to sessions still on that turn; unreadable `null` retains prior state. `interactions` also includes triage cards (`tool_name: persona_triage`, asking about that Agent session; if disconnected, hub stores the answer and delivers after reconnect) |

**Computers belong to the assistant** (2026-11-04, [machines.md](../server/machines.md) ("Who connects to computers")): the assistant process also manages all computers, with `internal/devices` connecting each (hub no longer does).
Messages with hub live in `server/internal/devicewire`, over the same bus (`docs/protocol/protocol.md` ("Computers (devices.*)")); `assistant/devices.go` hands hub `devices.*` calls and events to it. `BusHub` has only a few calls:
node-owned methods in the table's `device.call` go directly in-process to that computer's node, without hub (errors remain `apierr.ErrOffline`, `rpc.ErrClosed`, node `rpc.Error`); hub-owned methods (`assistantwire.HubDeviceMethods`: `devices.list`, `interactions.list`, `sessions.list`, `session.get`, channel `session.follow` / `session.unfollow` / `session.send_once`, and guarded `assistant.answer_again`) still ask hub.
node requests `assistant.model` and `assistant.context` are also answered directly in-process (`Service.NodeAnswer`), not forwarded by hub; the manager tells nodes the snapshot's `profile.keep` (above).

**hub accesses the assistant only through** `assistant.Handler` (`assistant/handler.go`; hub's `assistantRemote`, same messages), one message per method: App requests (assistant `assistantwire.Routes`, bus `http.request`, forwarded unchanged; caller role in `X-Persona-Role`, overriding any client-supplied value),
`assistant.tools` (hub lists them alongside its own tools for assistant chats), `assistant.tool`, `assistant.context` (node's pre-message live snapshot), `manager.action` (user answered an assistant question), `assistant.todo_handoff` (`POST /api/v1/sessions` or `…/messages` with `todo_id`: it decides whether the to-do exists, is done, and can be handed over; prepends effective decisions when handing to an Agent), `assistant.todo_link` (link the Agent to the to-do after handoff, taking a title from the initial prompt if absent),
`assistant.start` (hub features starting an assistant chat; AI twin, Lark bot, and channels start their own since 2026-11-04, so hub no longer uses it; `{text, images?, launcher?, permission_mode?, effort?, purpose?, machine_id?, main?, untitled?}` → `{session}`; AI twin uses `untitled`, avoiding assistant-style titles),
`assistant.send_params` (`{machine_id, session_id, params}` → `{params}`: launcher and model for a message to an assistant chat, the chat's own pick when the message has none (a pick that can't run refuses it with `launcher_out_of_scope` / `launcher_own_service` / `launcher_missing`, passed on as they are); a new main chat starts empty and its first message includes the old main chat's handoff. Phone and node-generated messages (`assistant.model`) ask it; Lark bot / channels compute internally. For an unlisted machine that isn't main chat, return unchanged; malformed requests return `bad_request`, mapped by hub to 400),
`assistant.rename` (`{machine_id, session_id, params}` → node result: App renames assistant chats, main chat rejects with `bad_request`; Codex uses the saved Assistant title and the guarded native update under “Chat titles”),
`models.usable` (`{purpose}` → `{usable}`: hub plugins ask whether information filtering can be called), `models.launchers` (`{}` → `{launchers: [{name, base_url}]}`: gateway-address launchers for extension `gateway.launchers`, no keys), `models.launcher_http` (`{name, machine?, http?}`: authenticated requests for usage plugins and launcher panels, `docs/integrations/launchers.md` ("Quota"); absent launcher `no_launcher`, absent gateway `no_gateway`), `agents.start_params` (`{machine_id, params, name_from?}` → `{params}`: launcher, model, tab name for App-created Agents; unusable configuration `bad_request`, hub 400), `agents.resume_params` (`{machine_id, session_id, params}` → `{params}`: launcher / model when resuming sessions with unknown launcher), `agents.tab_name` (`{prompt}` → `{name}`),
knowledge base (2026-11-04, `assistant/knowledge/kb_bus.go`): `kb.context {chat_id}` → `{context}` (AI twin chat context, `null` if absent), `kb.projects {machine_id, cwd}` → `{projects:[{slug, name}]}` (projects whose directories hold cwd on that machine; it and `kb.context` still answer, but nothing calls them now), `kb.forget {source}` → `{chats, people}` (delete source data, indexes, project references, cursors); plugin posts handed to hub (after checking knowledge ingestion is on, forwarded with connector name): `kb.posts_put {connector, sources, posts}` → `{statuses}`, `kb.posts_comments {connector, id, count, comments}` → `{}`, `kb.posts_pending {connector, limit}` → `{posts}`, `kb.archived_chats {connector, sources, source}` → `{chats}`,
one-way `kb.kick {connector?, scope?}` (source changed: run a round after 5 seconds and read that connector's chats, or the items, at that round even before their poll, at most once a minute; a manager before #1562 sends `{}`: only the round), `kb.agent_turn {machine_id, session_id, cwd, title?, line}` (Agent turn completed, append to its cwd project's timeline; hub queues while assistant disconnected and delivers on reconnect),
hub-observed events: `session.user_spoke`, `session.user_stopped` (user stopped an assistant chat in the App: Lark /agent chats stop their dispatched tasks too, #3308), `session.turn_started`, `session.turn_ended`, `sessions.changed` (a machine's session list drives inter-chat messages, automatic project / derived to-do links, herdr markers, Agent titles), `interaction.resolved` (user handled an Agent card; record in task chat, and linked Agent choice questions become decisions), `todos.space_renamed` (hub renamed a workspace), `interaction.raised` (quiet task Agent asks, #1731), `session.seen` (user viewed a session, for triage statistics), `manager.updated` (handshake answers changed); removed on 2026-11-04: `assistant.tasks`, `assistant.card_sent`, `assistant.cards_sent`, `inbox.message`, because Inbox moved into the assistant,
and `manager.resync` (a request for a full snapshot; the assistant still answers it, but the hub no longer sends it).
Inbox (`assistant/inbox_hub.go`): `inbox.collected` (hub hands over a source round: `{epoch, seq, round, replay?, sources:[{id, name, off?, extension?, migrated?, group?, meta?, meta_description?, settles?, kinds?, things, read_error?}], mail?: {accounts, failed?: [{id, email, read_error}]}, names}`; assistant synthesizes / triages items then answers; `epoch` identifies this hub run, `seq` the round, discard older already-used rounds; unreadable stored Inbox returns `inbox_unavailable`, retried next round), `inbox.item {id}` → `{item, ok}` (stored JSON for plugin detail slots), `inbox.forget {source}` → `{deleted}`, `inbox.repo_mutes {source, set?, add?, repos?}` → `{repos}` (GitHub settings "Muted repositories"); `inbox.mutes {source?}` → `{mutes}` and `inbox.unmute {id}` → `{}` (the Inbox Sources pages' Muted list, #5278); `inbox.post {on?}` → `{on}` (the Assistant source's switch on those pages, #6430: whether the assistant may put its conversations into the Inbox; on unless turned off); `inbox.triage_preview {source, name, kinds?, things}` → `{verdicts: [{tier?, summary?, reason?, urgent?, state?, why?}]}` (the pages' Try Triage with the Model: at most 3 things, each asked about once as a round's item would be, nothing kept). Snapshots add `inbox: {agents:[{machine_id, session_id}]}` for AI twin chats, suppressing hub completion push (`null` if unreadable, retain previous).
Hub errors cross the bus with codes (`no_device`, `machine_offline`, `node_closed`, `stale_snapshot`, `assistant_in_doubt` for interrupted partial Inbox replies), restored by the assistant to original errors with unchanged decisions. App routes, events, fields, and pushes are unchanged.

**State** uses the assistant's `assistant.Store` (`assistant/platform/store.go`, aliased in the root): settings `assistant` (its own profile, below), model config `model_config.*`, `launchers.managed`, `launchers.removed`, `launchers.hidden`, `launchers.zshrc` (`docs/assistant/model-config.md` ("Who owns models")), `assistant.main_handoff`, `assistant.titles`, `assistant.archived`, `assistant.conversation_tags`, `assistant.direction_sessions` (the owner's per-computer/session direction filing book, including explicit on-its-own entries, #11391), `assistant.model_picks`, `assistant.relay`, `assistant.quotes`, `assistant.handovers`, `assistant.tasks`, `assistant.runs`, `tasks.trust`, Inbox `inbox_mutes` (legacy `assistant.routines` / `assistant.followups` still migrate only on first read), channel `channels`, `channels.state`, `bots.feishu.state` (since 2026-11-04; `bots.feishu` credentials, pairing, and switches still belong to hub); tables `task_plans`, `assistant_feed`, `todos`, `todo_spaces`, `todo_agents`, `todo_decisions`, `inbox_items`.
Knowledge state is files in `~/.persona/data`, the manager's `handles.key` (`~/.persona/managers/assistant/`), and `kb_entities` (`docs/assistant/knowledge.md`).
This is hub's same Postgres, with unchanged keys / tables and no data migration; the assistant connects itself using the same `database_url`. Only it reads / writes these keys and tables; hub doesn't touch them.
Scheduled-task and finished-task Agent-closing loops belong to the assistant (`Service.Run`, beginning only after first hub connection and handshake).

The default-on `assistant.promise_check` setting (through `persona_settings`, with the usual change approval)
checks settled main and direction-lead replies for narrow explicit first-person follow-up promises in English and Chinese.
Chinese deferred promises also cover daytime, tomorrow-morning and later prefixes followed by an explicit owner update
(send/tell you) or a concrete later arrangement. Quoted titles may describe the work; quoted user statements remain excluded.
Promises to review at a stated time today, tomorrow or in casual later phrasing are also recognized, including after
Markdown/list or short narration prefixes; open-ended result updates are not. A successful to-do create, task plan/dispatch,
follow-up/routine schedule or question card in that same turn suppresses it, including when the tool was invoked through
the folded `persona_tool_call` / `persona_call` envelope: inspect the inner name and arguments with `compat.FoldInnerCall`,
while keeping the outer call/result IDs for success pairing. A `todo_update` counts only when it carries a
non-empty `remind`: changing only another to-do's due date, title, notes or priority does not record the new promise.
A successful `task_review` with verdict `needs_user`, or `parked` with a non-empty `until`, also counts as a recorded
decision/follow-up; undated or failed parking does not. Plain `agent_send` without a task does not count.
Otherwise it queues an advisory asking the assistant to record the work or explicitly decline follow-up; it does not block
or rewrite the original reply and grants no scheduling or execution permission. Quoted examples, code, questions and
conditional offers are excluded. Per-conversation promise fingerprints in Postgres suppress repeats across turns,
compaction and restart. Paraphrases can still receive another reminder; this is a conservative heuristic, not a semantic judge.
The matcher, receipts and settled-turn component live in `server/internal/assistant/promisecheck`; the root adapter keeps
the existing settings approval, main/direction scope and durable relay, and final-turn/session-row reads are shared through
`server/internal/assistant/turnread`.

**Assistant settings** (settings `assistant`, exclusively read / written by the assistant since 2026-11-04, `assistant/profile.go`): chat machine, launcher, user timezone (phone `PUT /api/v1/assistant`; `timezone_picked` when a client says the user picked it by hand, which devices then leave alone, #1855), About Me, main chat, replaced old main chats, `main_tasks_quiet`, `approval_mirror_main` (on by default for new cards: non-private write-operation permissions from other Assistant conversations also appear in the main conversation, `docs/assistant/approval-clarification.md` "Main-conversation and direct-chat copies"), `approval_mirror_tools` (the configurable write allowlist for those main and direct-bot copies, with read confirmations excluded by default), `agent_tasks` (off by default, `docs/assistant/unified-entry.md` "Agent tasks"), `inbox_signals` (off by default: new Inbox messages on a supervised task reach its supervisor, `docs/assistant/unified-entry.md` "Supervision (#3124)"), `main_supervises_own_tasks` (a compatibility switch, off by default: new tasks belong to the planning lead or main, and `background_supervisor` names only a legacy conversation finishing older work, `docs/assistant/unified-entry.md` "Background supervisor"), `background_supervisor_keeps_context` (off by default: each of the background supervisor's rounds starts from its first turn with only that round's facts and tools; on, it is one long conversation as before #7315; `persona_settings` only for now, `docs/assistant/unified-entry.md` "Each round starts clean"), `limit_fallbacks` (empty by default: the launchers a conversation the owner relies on moves to when a usage limit stops it, and back from after the reset; `persona_settings` only, `docs/assistant/agent-work.md` "Usage limits: a backup launcher"), `machine_fallbacks` and `machine_fallback_minutes` (empty by default = off, threshold 10 minutes: ordered backup computers that the main conversation, direction leaders and unbound default scheduled routines fail over to when the primary computer stays offline past the threshold; `persona_settings` only, `docs/assistant/agent-work.md` "Offline computer: automatic machine failover").
`assistant.owner` / `notes` / `machine` / `launcher` in the manager's `manager.json` supply the defaults (laid over the hub's handshake answer); JSON matches the old hub-written form without migration. `assistant.supervision_batch_minutes` is an administrator pin instead: when present, including explicit `0`, it overrides the saved supervision interval; when omitted, the saved setting is unchanged. Reads are cached for 5 seconds (only it writes; `manager.updated` triggers immediate reread).
`GET/PUT /api/v1/assistant` also reads and saves `default_permission_mode` in this manager’s settings. Reads identify the answering manager with `manager`. New non-guest conversations without an explicit `permission_mode` inherit it, including new main chats, scheduled new conversations and side chats. A stopped Claude Code process resumes with the current default unless the conversation has an explicit mode; a live process keeps its current mode. An explicit session mode, including `default`, always wins over the manager default. Legacy Claude state and transcript modes without that explicit marker are inherited values, not a pin. Non-Claude launchers keep their legacy `AppMode` / in-memory / transcript precedence and do not receive the manager's resume default, even when their declared modes include it. An unset preference selects the built-in `bypassPermissions` default. Web Settings › Persona and Android's native Assistant settings expose the control; on the web, Direction notes links to the same control and Settings search finds it by either the permission or direction name.

The same endpoint exposes `readonly_mode`, also available in Web Settings and `persona_settings` as
`assistant.readonly_mode`. It applies when a read-only task starts, retries or is continued, and to each read-only stage of
a pipeline. Work that began with protection keeps it until the assistant dispatches it again, and whoever goes on with a
task the owner started from its card is always protected ([to-dos](todos.md), "Read-only planned tasks").

- `sandbox` (default) enforces read-only access on supported launchers. Codex uses a read-only sandbox, Claude Code uses
  read-only hooks, and Antigravity uses a sandbox where supported.
- `prompt` turns off enforced read-only protection for Claude Code and Codex. The task receives a read-only instruction
  and runs with the launcher's usual permissions, which may allow writes. Other supported launchers keep hard protection.

Both modes refuse launchers that cannot enforce read-only access. To change the setting, the request must name a matching
manager and have the full role. Agent-initiated changes require owner confirmation. See `docs/assistant/todos.md` for rollback.

With no operator configuration, read-only dispatch includes two built-in CLI rules. They allow `yct-developer review`
and `post --skip-exec --no-state`. Both flags on `post` are required. Operators can add verified queries under
`assistant.command_gate.readonly_cli_prefixes` or `assistant.command_gate.readonly_cli_rules` in `manager.json`.
The execution hook and permission check accept a bare name or the exact path the node finds on `PATH`.
By default, `env` accepts only `LANG`, standard `LC_*` locale variables, `TZ`, `NO_COLOR` and `TERM`.
A structured rule can allow specific global flags and additional environment selectors. Shell, credential-path
and write-flag checks still apply. See [manager configuration](../operations/config.md#managerjson) for details.

It also exposes a two-tier `orchestration_policy`: `guided` (Default) and opt-in `autonomous` (full autonomy), available in Web Settings › Automation, Android Settings (Glass, Brief, and Board styles) and the iOS Agent Follow-Up page, and readable/writable via `persona_settings` as `assistant.orchestration_policy`. `guided` keeps the step-by-step workflow instructions and strict ceremony checks; a trusted caller still makes strictly internal, reversible changes there without a card, each recorded first: the settings, model presets, and plan starts listed under `assistant.internal_fleet_autonomy` in `docs/operations/config.md`, a plain `todo_reopen` (`docs/assistant/todos.md`), and an extension's declared scalar settings (`docs/extensions/extensions.md`). `autonomous` keeps every safety, approval, ownership, delivery-gate, and anti-runaway guardrail intact while replacing tactical supervision scripts with concise principles, turning non-safety plan/review ceremony refusals into structured advisories, surfacing open unstarted backlog and direction capacity on task closeout, and attaching a bounded read-only `<persona-work-queue>` block to scheduled rounds. Enabling `autonomous` always requires explicit owner confirmation: either `confirm_autonomous: true` on authenticated full-role `PUT`/`PATCH /api/v1/assistant` with an explicit matching manager (returning HTTP `400` with code `autonomous_confirmation_required` when omitted or false), or an explicit owner-only confirmation card (`DecisionInPerson`, `Tier3HardRedLine`) via `persona_settings` (single `set` or `batch`). No AI or MCP tool — including `persona_settings` (single or batch), an assistant already in `autonomous` mode, or audit rollback — can cardlessly self-escalate `orchestration_policy` to `autonomous`. Stepping down to `guided` via REST succeeds immediately without confirmation. `assistant.autopull_idle_directions` and `assistant.autopull_replenish_idle_directions` stay opt-in switches that take effect only under `autonomous`; their stored values are never rewritten. Details: `docs/assistant/todos.md`.

The former balanced tier `model_led` is retired (RFC #29028): its behaviour is part of `autonomous`. A stored `model_led` (any case or spacing) reads as `guided` at once, and on start the manager rewrites it to `guided` once, changing only `orchestration_policy` and recording the move in the decision history (operation `migration.retire_model_led`); a second start changes nothing, and an older build reads the result as a valid `guided`. Until the next restart, `GET /api/v1/assistant` then carries `orchestration_policy_notice: "model_led_retired"`. A `PUT`/`PATCH` that writes `model_led` answers `200` with `orchestration_policy: "guided"` and the same notice; a `persona_settings` write of `model_led` is saved as `guided` with a note saying so, not refused. The former `/api/v1/assistant/settings/model-led-bundle` preview/apply routes and the `assistant.model_led_bundle` setting key were removed in `v0.28.0`; older clients that still call them are below the client protocol floor and are rejected before the route, and a deleted route answers the same `404` the GET always used.

To change the default, name the target explicitly with `X-Persona-Manager: <manager id>` or `?manager=<manager id>`, including the built-in `assistant`. Capture that id when opening the settings and use it for every read and save; do not read a later global page selection. Conflicting header and query targets, an omitted target, an unknown target, an invalid mode, an empty string or `null` are refused without saving mixed fields. Omitting the field preserves it; sending `default` restores ordinary approval mode. Existing role checks apply. Web and Android assistant/model configuration pages show the selected assistant and keep requests and responses scoped to it. Native runtime policy remains subject to node version and managed restrictions; a saved preference alone does not prove the next turn accepted it.

The answering manager also exposes Persona's single authoritative four-tier global permission configuration (`permission_tier`, `server/internal/assistant/dispatchcap/tier_policy.go`, #41305 / #41534) across `GET`/`PUT`/`PATCH /api/v1/assistant`, `GET /api/v1/model-config`, and `persona_settings` (`assistant.permission_tier`), matching Claude Code's four execution modes 1:1:

- `default` (Ask per request): Agents ask before editing files or running commands; Assistant uses `guided` orchestration and confirms sensitive, reversible-setting, outward, and irreversible actions.
- `acceptEdits` (Auto accept edits): Agents automatically allow file edits while still asking before running commands (engines without native `acceptEdits` deterministically fall back to `default` via `dispatchcap.MapTierForAgent`, never escalating to `bypassPermissions`); Assistant keeps `guided` orchestration and still confirms reversible-setting, outward, and irreversible actions.
- `auto` (Auto): Agents evaluate risk and auto-approve safe operations (engines without native `auto` deterministically fall back to `default` via `dispatchcap.MapTierForAgent`, never escalating to `bypassPermissions`); Assistant keeps `guided` orchestration while auto-approving low-risk internal reversible settings and still confirming outward, irreversible, and credential/login actions.
- `bypassPermissions` (Full access): Agents edit files and run commands without confirmation prompts, and Assistant enters `autonomous` orchestration (including permitted non-forbidden command watches), while preserving every hard boundary (passwords/login/2FA/forms/physical locks, read-only tasks, guest/inbox/taint isolation, and anti-self-escalation). Escalating `permission_tier` to `bypassPermissions` always requires explicit owner confirmation (`confirm_autonomous: true` on REST, returning HTTP `400` `full_access_confirmation_required` otherwise; `Tier3HardRedLine` + `DecisionInPerson` on `persona_settings`, blocked cardlessly in both manager `autonomy/gate.go` and hub `hub/prepared_settings.go`). Legacy global mode/policy strings (`plan`, `guided`, `model_led`) normalize deterministically to `default`, and `autonomous` normalizes to `bypassPermissions`. Per-session temporary mode switches (such as temporary `plan` mode and `ExitPlanMode`) remain independent of the global tier.

The answering manager includes `permission_defaults: {"version":1,"manager":"<manager id>","modes":["default","acceptEdits","plan","auto","bypassPermissions"]}` in its configuration response. This describes its implemented scoped persistence and new-session inheritance; the Hub forwards it without synthesizing capabilities for older managers. Android enables the permission control only for version 1, a matching nonempty owner, and all five supported modes. Absent, partial, mismatched or unknown-version contracts leave it unavailable. Neither a manager identity nor an omitted optional setting proves support. Its save path validates the PUT owner and value, then separately reads GET and validates both again; responses from an earlier settings load cannot replace the current state. Other manager-scoped settings and navigation remain available.

Every snapshot includes `profile`, the subset hub needs. hub retains the latest (`assistantProfile` in `assistant_profile.go`) and persists changes under its own `hub.assistant_profile` key (hub-only):

- Identify phone messages to main chat (`isMainOn`), machine for model configuration's "Main chat" purpose, default launcher (`launcher`: assistant setting, else `manager.json`'s `assistant.launcher`, else claude), AI twin default machine, machine selection for `/api/v1/skills`, launcher tests and usage, and `assistant.lark` only for the assistant machine.
- User timezone (`userLocation`, `hub/usertz.go`): all hub time reads use it.
- `keep`: sessions nodes must list regardless of inactivity (main chat, replaced old main chats, scheduled-task chats, Agents linked to unfinished to-dos, #4510; the background supervisor; current directions' lead conversations, on the computer their direction record names, else the assistant's, #11392; the task leaders' Agents that opened or supervise unfinished tasks, and, 50 at a time until each is noted or given up, the chats to-dos name whose space was never noted, #10941, [extensions.md](../extensions/extensions.md) "Never shown to extensions" (while such a chat is kept, the assistant's conversation list has it too, quiet as it is); the sessions placed under current directions, #11515: per direction the owner's live filings, newest filing first, then the conversations its lead conversation opened, newest first, at most 50, on the computer each names; [unified-entry.md](unified-entry.md) ("The direction tree")). The part placed under directions is sorted by computer and session, so an unchanged list is not sent again. A listed row does not keep its transcript file. `keep` is left out (`null`: the nodes keep the list they were last given) when the scheduled tasks, the to-dos, the direction filing book, the recorded conversation openers, the conversation deletion record or the direction records cannot be read. `keep` does not change the age window of Codex Agent threads (a node lists them from rollouts written in the last 14 days; a kept one only gets past its agent filter, `server/internal/node/codex_registry.go`) or how other runtimes list their sessions. Since 2026-11-04 the assistant process connects computers ([machines.md](../server/machines.md) ("Who connects to computers")):
  on snapshot reporting, its device layer (`internal/devices` `SetKeep`) sends `node.configure keep_sessions` once to changed machines, all machines on the first snapshot; also supplied on node connection (`configureNode`). hub only retains this copy.
- **The first second or two after hub restart, before the assistant reports**: hub uses its persisted copy (`loadAssistantProfile`, before plugins and connectors start). Startup plugins need user timezone;
  an in-memory-only copy means they get hub timezone during these seconds and keep it until their own restart.
  (Knowledge base and Lark bot formerly depended on it too: the knowledge base reordered everything in hub timezone on each restart, then back two minutes later; Lark messages arriving then created a new main chat replacing the original. Since 2026-11-04 both belong to the assistant; knowledge startup reads its timezone directly and the assistant chooses Lark chats.)
  The first startup after moving settings lacks this copy: read once from assistant settings (machine, main chat, timezone in settings `assistant`) and save a hub-owned copy, never reading it again. `keep` is unknown then, so node connections omit `keep_sessions` (nodes retain their prior value).
  With no copy at all (fresh hub): the hub's own machine (else the first), no main chat, hub timezone, launcher `claude` (the hub no longer reads `assistant.machine` / `assistant.launcher`: they are the manager's).

**Channels** (moved from hub 2026-11-04, `docs/extensions/channels.md` ("Responsibilities")): the assistant owns the "chat with Persona" half of Lark bot and plugin channels—target chat, commands, sending into chats, turn tracking,
progress cards / answers, questions / approvals (cards, text) and answers, push / sync, source markers, and `/api/v1/channels*`. hub handles only transport: Lark's developer-platform persistent connection, credentials, pairing, owner checks, plugin `channel` programs.
The bus adds these (`assistantwire` channel types):

| Direction | Method / event | Purpose |
| --- | --- | --- |
| hub → assistant, call | `channels.receive {channel, message, action}`, `feishu.message {event}` → `{}` | Owner message (plugin channel; raw Lark private-chat event). Assistant returns once accepted / deduplicated by id, then processes internally. If disconnected, hub waits up to 60 seconds and retries dropped / timed-out calls; only then tells the owner "Assistant temporarily unreachable". A temporary dependency failure returns `try_again`, and hub redelivers |
| | `feishu.card_action {event, action}` → card callback answer | Owner tapped a bot card (verified by hub), Lark waits 3 seconds: if unfinished after 1.5 seconds, assistant first replies "Processing…", then edits the card on completion. `action` is one-time owner authorization for this card only |
| | `feishu.view {}` → `{target, agents}` | "Send to now" and bound Agent in `GET /api/v1/bots/feishu` |
| hub → assistant, event | `interaction.announced {interaction}`, `interaction.ended {interaction, resolution?}` | New cards (except quiet tasks), ended cards (answers included if answered): Lark cards and text questions |
| | `session.items`, `session.delta` | New items and streaming text for followed chats (`session.follow`): progress cards |
| | `feishu.owner {paired, greeted?}`, `channels.noted {channel, machine_id, session_id}` | Bot paired / unpaired; channel-origin message entered a chat through App API (voice `voice-…`) |
| Assistant → hub, `device.call` | `session.follow` / `session.unfollow {session_id}`, `session.send_once {…session.send parameters}` | Follow a chat (hub releases all on disconnect, assistant re-follows on reconnect); send with App-shared send-once protection (`sent_messages`) |
| Assistant → hub, `app.call` | `feishu.status`, `feishu.post`, `feishu.text`, `feishu.update_card`, `feishu.react`, `feishu.unreact`, `feishu.messages`, `feishu.resource`, `feishu.save`, `feishu.user_name`, `feishu.configure`, `feishu.test` | Lark transport: send / reply / edit cards and text (owner private chat only), reactions, read messages, download images, save files on the computer, switches and features |
| | `channels.list`, `channels.send`, `channels.typing`, `channels.enable`, `channels.unbind`, `interactions.resolve {interaction_id, resolution, action, channel}` | Plugin transport and channel list (no targets or plugin feature switches); answer cards from channel replies with owner actions issued by hub in this channel (no proxy approvals); reject missing actions or actions from another channel. Credential-bearing binding is hub's route, bypassing assistant |
| Snapshot | `channels: {marks:[{machine_id, session_id, channels}], turns:[{machine_id, session_id, answered?}]}` | Per-chat source channels (session-list `channels`), turns being / just answered in channels (hub suppresses completion push); `null` retains previous |

**Why model it around the bus**: interfaces are wire messages; hub's `assistantLink` is the only implementation, with just encoding / decoding added on the bus. hub no longer computes assistant state (titles, archives, queues, questions display exactly as reported), or understands assistant semantics (tool lists, prompts, question meanings belong to the assistant).
Benefits: clear ownership; assistant crashes / hangs don't bring down hub, and vice versa; independent restart / upgrade; the assistant can run elsewhere, eventually more than one; hub no longer gains state with every assistant feature.

**Extensions, connectors, and bots also belong to the assistant process** (2026-11-05, [extensions.md](../extensions/extensions.md) ("Responsibilities")): `internal/extmgr` runs extensions, connectors, mail, Lark and WeChat bots in-process;
`assistant/extensions.go` hands over hub `extensions.*` calls / events. Assistant `app.call` to `inbox`, `feishu`, `channels`, `connectors`, `plugins` (Inbox / knowledge sources, channel transport, connector CLIs and extension skills) is answered directly in-process, not via hub;
`inbox.changed`, `kb.changed`, `kb.forgotten`, `todo.changed`, `todo.decision` destined for hub first go there for extension subscriptions. Its hub needs (cards, push, model-config queries) use `app.call` app `hub`. Channel messages described above as "hub forwards to assistant" (`channels.receive`, `feishu.message`, `feishu.card_action`) and Inbox `inbox.collected` now arrive from it in-process, with unchanged methods / parameters.

**Still in hub** (move later):

- App rename API (`renameSession`): assistant chats go to `assistant.rename`, others unchanged.
- Assistant-only tools doing hub work: hub-owned `persona_settings` entries (triage rules, muted config directories) return through `app.tool` (mail and source-specific triage rules belong to the manager's extensions; hub forwards `extensions.hub_call settings.*`). Lark tools belong to its connector plugin, never the assistant.

**No longer in hub**: `findAgent` / `machineByName`. The assistant resolves Agents and machines over the bus (`devices.list` / `sessions.list`) and keeps `conversationName` after moving the Lark bot; extmgr keeps its own `machineByName` (`extmgr/machines.go`).
The text helpers have one implementation (`server/internal/textfmt`): the hub aliases `clip`, `oneLine`, `planTitle` (`hub/tools_shared.go`), the assistant also `firstLine`, `ago`, `short`, `agentLabel`, `stateNames` (`assistant/text.go`); `kb`, `extmgr` and `usagesource` alias `Clip`, `Cut` (no ellipsis) and `Short` the same way.

Observable differences:

- When a queued message enters a running chat after its turn ends, immediately push the session list (queued entry disappears), rather than waiting for the next working-state push.
- While assistant is disconnected (hub startup, assistant restart), APIs / tools fail with `503 assistant_offline`, "The assistant is temporarily unreachable, try again later". Lists retain its last snapshot; during the first second or two after hub startup, assistant chats lack titles.
- `ws.broadcast` is re-encoded by the hub: it drops `manager` and any `event_seq` the assistant set (the event log assigns its own; an `extension_operation` skips the log and carries none), so keys go out in alphabetical order rather than in the assistant's field order.
- After settings / main chat moved on 2026-11-04, these also return `503 assistant_offline` while disconnected: `GET/PUT /api/v1/assistant`, prewarming, memory, new chat, compaction, new main chat, phone sends and renames for assistant chats;
  Lark bot / channel main-chat sends and new chats reply "Assistant temporarily unreachable" in-channel; the AI twin item fails with the same error. node-generated messages fall back to the chat's own launcher if it can't ask (same as asking an old hub).
- If Android creates an empty main chat and the first message comes from Lark / a channel, include the old main chat's handoff too (formerly only phone sends did; Lark missed it, leaving background pending until the next phone message).
- After scheduled tasks get their own chats, replaced old main chats stay listed by node too (the assistant's old `keep_sessions` omitted them until node reconnect).
- After Agent management moved to assistant (2026-11-04, `docs/assistant/agent-work.md` ("Responsibilities")): creation waits up to 60 seconds only on hub startup before the assistant has ever connected. If unavailable then, or disconnected after connecting, create / resume returns `503 assistant_offline` (it connects computers, [machines.md](../server/machines.md) ("Who connects to computers")). hub stores card answers and delivers after a new snapshot; triage pauses, then the next check within 15 seconds catches turns finished but unread during absence. Triage switches, statistics, `POST /api/v1/tabs/autoname` return 503; lists retain the last work state. In the first second or two after hub restart, triaged sessions lack `work` and display Unread.
- After knowledge base moved (2026-11-04): disconnected assistant means `/api/v1/kb…` 503, `kb_*` failures, delete-source API 503 with no deletion. Archiving waits without loss (its cursors, plugin redelivery next round, Agent timeline lines queued by hub); `docs/assistant/knowledge.md` ("Who owns what").
- After to-dos moved (2026-11-04): disconnected assistant means to-do APIs and create / send with `todo_id` return 503; automatically project-linked / derived-following Agents gain to-do fields in the next push, not the same one. `docs/assistant/todos.md` ("Who owns what").
- After Inbox moved (2026-11-04): disconnected assistant means `/api/v1/inbox…` and `/api/v1/translate*` return 503 `assistant_offline` (rejected replies write no receipt, can retry later). hub keeps reading sources on schedule and buffering for assistant (merged, bounded, memory-only); reconnect triggers a complete collection including buffered data, preserving items that slide out of windows like latest 40 mail / latest 30 iMessages.
  Disconnected / timed-out in-flight replies return 502 `assistant_in_doubt`, `delivered: "unknown"`: they may have sent. No receipt is written; retries use the same `send_id`, so hub doesn't resend completed sends.
  Plugin Inbox detail slots can't render then; GitHub Inbox settings (CI, muted repositories) are entirely hidden (providing settings without muted repositories would clear them on save); connector-data deletion reports an Inbox error. `docs/assistant/inbox.md` ("Ownership: the manager owns the Inbox").
  Previously hub collected immediately on startup; now it waits for assistant connection (hub starts its child, usually a second or two).
- After channels moved (2026-11-04): disconnected assistant means `/api/v1/channels*` 503 except hub-owned `POST …/bind`; Lark bot / plugin receivers keep receiving, owner messages wait up to 60 seconds before "Assistant temporarily unreachable" (plugins: "Not sent: the assistant is temporarily unreachable, try again later"),
  and Lark buttons get the same toast. Lark bot settings (`/api/v1/bots/feishu*`) still work except target / bound Agent. Questions appear only in the App during absence and catch up in channels on return; first startup seconds lack session `channels` (completion push waits up to 10 extra seconds for the first report). The assistant sends the successful "Paired" card with help; hub sends a short version if absent. Images / files handed to assistant total at most 40 MB per message (bus limit, formerly 50 MB per file). `docs/extensions/channels.md` ("When the assistant is away").

## Process (2026-11-04, #1446)

`personad assistant` is the assistant: it reads hub.json (`~/.persona/hub.json`, same environment as hub: `PERSONA_DATABASE_URL`, `PERSONA_LISTEN`) and its own sections from `~/.persona/managers/assistant/manager.json` (`docs/operations/config.md` ("manager.json")), connects to the same Postgres and hub `/api/v1/bus` with a bus token,
handshakes, reports a full snapshot, then starts scheduled tasks. On disconnect it reconnects (1 second, doubling to 1 minute), reporting a full snapshot on every connection.

- **Default (no user changes)**: `personad hub` generates a fresh assistant token with `createBusToken`, starts `personad assistant` as a child from its own binary, and writes the token to stdin (not argv, invisible to `ps`);
  a hub run as `persona-hub` starts `persona-manager assistant` beside it instead, when that is the same build (`version -v`), else the `personad` beside it (`hub.managerBinary`, [../server/server.md](../server/server.md) ("Programs"));
  `PERSONA_ASSISTANT_HUB` is hub's local address. Child output joins hub stderr logs with `assistant:` prefix. On exit, hub restarts it with backoff from 1 second to 1 minute, resetting to 1 second after a run of at least 1 minute.
  On hub shutdown, SIGTERM first, kill after 10 seconds. If hub disappears (including crashes), stdin closes and the assistant exits too, leaving no unreachable orphan. No systemd, Docker image, or `deploy.sh` changes needed.
- **Run elsewhere**: set `"assistant": {"external": true}` in hub.json to stop hub spawning it (`docs/operations/config.md`); on the machine where it will run, generate a token with `personad hub assistant-token`,
  then `PERSONA_ASSISTANT_TOKEN=<token> PERSONA_ASSISTANT_HUB=<hub address> personad assistant`. It must reach hub's Postgres.
  For an `https` hub with its own self-signed certificate, add `PERSONA_ASSISTANT_FINGERPRINT=<fp>` (the fingerprint `personad hub pair` prints): the assistant pins it instead of checking the system's CAs (`docs/operations/config.md`).
  The knowledge base follows it, in that computer's data directory (copy the hub machine's old `data/` into its data directory and `managers/assistant/handles.key` and `secret.key` into its `managers/assistant/`, before the manager first starts there, to retain them; [managers.md](managers.md) ("The built-in manager's own files")); `docs/assistant/knowledge.md` ("Who owns what").
  So does its configuration: `~/.persona/managers/assistant/manager.json` on that computer. The connector, extension, bot, Lark and Inbox sections move into it once from the hub.json there; the owner, notes, Agents, `kb`, `ai`, the Inbox's models and a card's wait come from the hub's `hub.json`, which the hub hands over at the handshake for it to take over once (that computer's own `hub.json` copies of these are not used) ([managers.md](managers.md) ("Configuration"), `docs/operations/config.md` ("manager.json")).
- Disconnected-assistant hub behavior is at the end of the previous section. In child mode the hub changes the token at each startup, so an assistant elsewhere needs `external`; a service of its own on the hub's machine is bound once instead (`assistant.mode` `service`, [managers.md](managers.md) ("The built-in manager as its own service")).
- It also manages all computers (2026-11-04, [machines.md](../server/machines.md) ("Who connects to computers")): after receiving handshake `devices`, connect hub.json machines (hub-local `node --stdio` is now its child),
  and a second WebSocket `GET /api/v1/bus/relay` with the same token receives Persona Link and other-hub node streams forwarded by hub. On shutdown, hand online machines to the successor (warm start), then disconnect.
  While absent, computers show offline and machine APIs return `503 assistant_offline`; on return it reconnects them itself.

- **Other managers** (2026-11-06): managers created in the App run the same program as `personad manager run --dir <its directory>`. Identity, hub address, and token live in `manager.json` in that directory;
  the knowledge base, `secret.key`, and extensions also live there, with its own database (a Postgres of its own that install makes in Docker, never the hub's). The handshake reports its own id. Installation, directories, database, and revocation: [managers.md](managers.md) ("A second manager").
- **Single-writer epoch lease, CAS replay, and bounded shutdown drain** (#22437): before starting background loops or writing state, a manager acquires `assistant.writer_lease` in its dedicated `manager_writer_leases` table with a strictly monotonic `epoch` and Postgres-clock TTL (15 seconds, renewed every 5 seconds; the row stays on release so `epoch` never resets, and acquire/takeover/release mirror a fail-closed sentinel to `settings` for N-1 compatibility while renewals and write fences never touch `settings`). While active, every manager setting write checks the held `(holder, token, epoch)` under a `FOR KEY SHARE` row lock inside the write transaction (allowing same-holder `FOR NO KEY UPDATE` renewals concurrently while serializing `FOR UPDATE` takeovers/releases), fencing any superseded or expired manager with `db.ErrWriterLeaseLost` and stopping its run loop. Schedule and relay settings (`assistant.tasks`, `assistant.runs`, `assistant.relay`, `assistant.failure_notices`, `assistant.brief_fallbacks`) also use row-revision compare-and-set (`settings.revision`, migration `server/internal/db/migrations/manager/20261204081500_settings_revision.sql`), re-reading and replaying per-entity deltas on revision conflict instead of blindly overwriting the whole JSON document. The relay state can also be kept as one row per conversation, so a save writes only the rows it changes and the owner-message and `conversation_send` paths write theirs, serialized per conversation, without holding the relay mutex (`server/internal/assistant/reconcile/relayrows`; enabled by the two-step cutover in `docs/operations/n1-compatibility.md`, "Relay row cutover"). On `SIGTERM` / cancellation, the manager stops admitting new scheduled runs and relay drains, cancels pending relay hold timers, and waits up to 5 seconds (inside the 9–10 second hub/Docker stop budget) for in-flight scheduled dispatches and relay handlers to finish while keeping device connections, extensions, the writer lease, and the database open, logging any remaining counts honestly on timeout before releasing the writer lease and closing the database.

## Lark: skill supplied by the Lark extension

> History: this route began with hub directly connecting the Lark gateway, with an unchanged upstream skill copy (`SKILL.md`, `references/`, command scripts) and an upstream sync script in the repo.
> On 2026-11-04 (#1468), the gate became a generic "command gate". Since #1571 / 3c (#1520), the copy, sync script, and hub-generated gate are removed; skills, instructions, gate rules, and credentials come only from extensions.
> Since 2026-11-05 (#1317), credentials don't enter the assistant process either ("Credentials" below).

Requested: the assistant must not be limited to MCP `lark_*` tools (too restrictive), but directly read / write with the gateway's bundled skill; copy just the skill, not the entire upstream repo.

The current mechanisms are generic; specific commands, routes, and variables are in each extension's instructions (such as the Lark extension):

- **Delivery to the assistant**: extension contribution `assistant` (`docs/extensions/extensions.md` ("Assistant")) supplies a skill directory and instructions. Skills **aren't in personad** (upstream redistribution isn't allowed, `docs/operations/hub-update.md` ("1. Skills move out of the binary"));
  node places them on the assistant machine and links them into `~/.persona/assistant/.claude/skills/` at each process start. User skills of the same name in `~/.persona/skills/` take precedence.
  Gated commands get a one-line wrapper in the assistant directory's command bin (the default assistant uses `~/.persona/assistant-bin/<command>`), first on the process PATH. Without the skill there is no command, and assistant CLAUDE.md mentions only MCP `lark_*`.
- **Credentials**: hub gives them only to the assistant node (RPC `assistant.lark`), from extension `assistant.credentials`. They stay in node's local proxy (`node/larkgate/gate_proxy.go`);
  the assistant gets only a local-only address that still requires write confirmation. `env` / `printenv` can't expose credentials.
- **Gate** (`node/larkgate.go`): the assistant uses separate hooks (plugin `assistant-hooks`, or `assistant-settings.json` for older Claude Code, `docs/integrations/claude-integration.md` ("Hooks")), with an extra Bash PreToolUse hook (herdr Agents unaffected).
  It reads the whole command:
  - With only gated commands (and output-only commands such as jq / head / grep / echo / cd / `timeout N`), check each: reads allowed directly; self-only actions (mark read, complete own to-dos) allowed;
    other writes (send / reply / recall / forward, reactions, docs, schedules, approvals, mail, group settings…) show a phone "Lark" approval card with action, chat name (extension `assistant.summary`),
    method, path, and body to send (reads `@file`). Denial returns user feedback as the reason; "Always allow in this session" remembers this route type with ids stripped.
    For a gate without `Auth` in default mode, an `@file` body never selects a body-scoped `allow` (and cannot silently clear an earlier body-scoped restriction): the call is confirmed or denied by fallback rules because no proxy can verify the eventual request body at send time. Inline bodies, body-independent rules without an earlier body-scoped restriction, authenticated proxy gates (where the proxy enforces rules on the received body), and bypass mode are unchanged (#8413).
    `@file` body and `--url-query @file` reads pin the resolved parent directory with `os.OpenRoot`, open without blocking or following a final symlink, accept only regular files up to 1 MiB (with `os.DevNull` kept as an empty `--url-query` sentinel), reject lexical and resolved `/proc`, `/dev` and `/sys` paths, and keep the 4000-character whole-character clip for bodies.
    `sort -o` / `--output` / `--compress-program`, `date -s` / `--set` / positional clock-setting operands, and `uniq` with a second output-file operand are not treated as output-only filters.
    On Claude Code, local `assistant_environment` runtimes (such as Antigravity), and the node's MCP command-gate tool (`assistantGateTool`), one static authenticated send/reply with a top-level text body declares `editable_text`: the web may replace that text on a plain Allow or attach a denial note. When the text changes, the node skips granting the original call, validates the edited body against the current gate and rules, and grants only the edited call once with all other fields and call identity unchanged (rebuilding `updatedInput.command` on Claude Code, or rewriting the JSON body inside the gate proxy on local `assistant_environment` runtimes and `assistantGateTool`). Codex, remote/non-`assistant_environment` Bash runtimes, lark-cli, dynamic/file bodies and other routes keep ordinary Allow/Deny.
  - A write that went out through the proxy (the API answered 2xx) is kept in the sent-as-user ledger (`docs/extensions/connectors.md` "Sent as the user"): the node tells the manager (`lark.sent`) how the gate let it through. Not in it: lark-cli writes and gates without `auth`.
  - A health conversation's writes are confirmed each time, rules' allow included (`docs/assistant/health.md` "Outbound"), at both entrances: `larkCheck` turns an allow into a card, and the proxy address opened for a process started in the health space
    lets a write through only by taking the grant that card left (a conversation's own: a new Codex conversation's addresses are given its id once its thread starts, and take nothing before). Both decide the space from a record made when
    the process is started, not from the directory a hook reports (the model's `cd` moves it); a hook directory that is a health space's counts too, so a mix-up can only ask more. Reads go as everywhere.
  - Credential variables, `/proc/*/environ`, direct gateway curl, or flags exposing headers such as `-v` / `--trace` / `-w`: reject directly.
  - Other commands (piped to python, `$(…)`) bypass this gate and follow ordinary Bash approval in the permission mode; local redirect targets do not change a call's classification. Any gated write inside is rejected with instructions to send it separately:
    the proxy allows only the exact call read and confirmed by the gate, so whole-command approval still can't send it (before #1317, the whole command showed a card).
  - Rules are configuration: `connector_gate` in the manager's manager.json, same format as other connector writes; `connector` is `lark`, `action` is "METHOD path" (`*` one path segment, `**` all remaining,
    `"*"` any call), `match` against top-level body fields, `decision` is `allow|confirm|deny`. They precede extension rules; first match wins.
    For example, stop confirming sends: `{"connector":"lark","action":"POST /conversations/*/messages","decision":"allow"}`.
    Legacy `lark_gate` (`{method, path, body?, action}`) still works after `connector_gate` Lark rules; hub combines both for node (`connector.LarkRules`, 2026-11-03 migration M5).

## Lark: lark-cli (L2 of #273)

A hub without a Lark gateway can still let the assistant read / write Lark through official developer-platform lark-cli (`@larksuite/cli`); plan and later steps: `docs/plans/plan-lark-cli.md`.
The assistant and the L2 read-only connector are available; Inbox, knowledge base, and `/agent` still require the Lark gateway.

- **Enable**: `lark.cli` in the manager's manager.json (`docs/operations/config.md` ("manager.json")), lark-cli installed on the assistant machine; the user runs `lark-cli auth login --domain all` once, or `lark-cli --profile <profile> auth login --domain all` when a profile is configured.
  A gateway can coexist; `lark.prefer` sets prompt precedence.
- **Command lookup and profile** (#33480). Assistant uses the `lark-cli` on the user's PATH. When the
  `assistant.lark` configuration includes `cli`, the node resolves the binary, consulting a login shell if needed.
  It appends the resolved directory to PATH only if missing. This lets non-login shells find npm installs and
  their `node` interpreter while preserving the user's command order.
  A configured `lark.cli.profile` supplies the default through `LARKSUITE_CLI_PROFILE`. A script can set or unset
  that variable, or pass `--profile <name>` for one call. The CLI manages its credentials in `~/.lark-cli`.
  On another personal computer, the manager sends only the command name and leaves the profile to that computer (#5479).
- **Instructions**: no skill copied into the assistant directory. CLAUDE.md (`prompts/assistant/claude_md.md`) adds a section directing `lark-cli skills read lark-<domain>` first for bundled,
  version-matched domain instructions, with parameters from `--help` / `lark-cli schema`. CLI-only explains no unread / Moments; when the built-in connector is signed in, its read-only `larkcli_*` tools are also available. Find actionable messages with
  `im +messages-search --is-at-me / --chat-type p2p`. With both sources, divide according to `lark.prefer` (goldens `assistant_claude_md.lark_cli`, `.both`).
  Send / reply through the app bot (`--as bot`): user identity requires app permissions `im:message.send_as_user` and `im:message`, absent in the default app (measured 2026-11-04); other reads / writes use user identity.
  In CLI-only setups, a leftover gateway skill (copied by old personad) doesn't count: no gateway is available, so CLAUDE.md must not mention its commands
  (encountered deploying to the hub machine 2026-11-03: instructions recommended gateway commands then said no gateway existed).
- **Gate** (`larkgate/larkcligate.go`, integrated with the `ol` gate in the same `larkCheck`, also used by Codex): lark-cli knows write commands; each `--help` prints
  `Risk: read / write / high-risk-write`. node asks once on first seeing a command (cached per command, about 50 ms):
  - `read` allowed directly; outside assistant bypass, `write`, `high-risk-write`, and unknown risk show a phone "Lark" card explaining actor (`--as bot`: "as the bot", otherwise "as you"), action (send, reply, react, recall…), and full command;
    high / unknown risk is separately marked. Denial returns user feedback; "Always allow in this session" remembers the command.
  - A command lark-cli does not have runs without a card, so lark-cli itself answers "unknown subcommand" (#10845). lark-cli prints the parent group's help for it: no `Risk:` line, a `Usage:` naming exactly the command without its last word, and an `Available Commands:` list without that word; all three must hold. That answer is cached like a risk level. A command that exists but prints no `Risk:` line, and a lark-cli that cannot run or fails, still get the card (not cached).
  - Output-only allowed directly: `--help`, `--version`, `--dry-run`, `schema`, `skills`, `whoami`, `doctor`, `auth status / check / scopes / list`, `event list / schema / status`;
    `lark-cli api` uses HTTP methods: GET / HEAD allowed, other methods follow the permission mode and action classification (method, path, `--data` on a confirmation card).
  - For a gated message send or reply, the approval summary shows the conversation name (id when unavailable), the original sender and a short excerpt for a reply, topic status, and the outgoing text, rather than internal JSON fields such as `clientId` or `expectedSenderId`. `larkgate/larkgate_card_context.go` reads that metadata with read-only Lark CLI calls (1.5 s per call); if it cannot be read, the old method / path / body summary is kept, and no gate decision changes (#5776).
  - `auth qrcode <url>` only draws the URL as a QR code on the machine (lark-cli's own skills ask for one beside an authorization URL; #23263): `--ascii` runs directly, and so does `--output` when every output is a `.png` directly in `/tmp` (a new file or one of this user's) or in a private directory there, or a path `allow_local_download_paths` admits; any other output, an unknown flag, more than one URL or a remote runtime gets the card.
  - The gate still refuses login, logout and other authorization changes, the `config`, `profile` and `update` subcommands, and access to `~/.lark-cli/`. Selecting a profile with `--profile` leaves the command's read or write classification intact.
  - The gate classifies individual calls in loops and literal shell scripts where it can. Presentation-only environment assignments such as `NO_COLOR=1` and `NO_PROGRESS=1`, local output redirection to any target and read-only filters (`jq`, `grep`, `head`) preserve a classified read. When the command names the CLI, executable-loading environment variables such as `BASH_ENV`, `NODE_OPTIONS` and `PATH`, unresolved CLI arguments and command substitutions in those arguments require whole-command confirmation. Exception: a read's argument substituted from filters alone (`$(jq …)`, `$(head …)`) or, in lark-cli's arguments only, from a file read (`$(cat file)`, `$(< file)`, #9101; in another command's argument, curl's, it stays unsure). A write with such an argument is still confirmed whole. `docs +fetch` remains a known read even without configured CLI risk discovery, and when the lookup gives no level a command named as a read (shortcuts such as `+agenda`, `+fetch`, `+search`, `+…-list`, `+get-…`; generated `list` / `get` / `search` methods) is one too, while every other name stays a write (#11193). A `$?` in a literal loop's body does not stop the loop's values from being bound into its lark-cli calls.
  - Literal scalar assignments can supply a command name or a multiword interpreter prefix for classification (#11307). Only literal fields are substituted; shell punctuation, substitutions, globs and values the node cannot prove stay unknown. The same bindings are followed through literal `bash -c` / `sh -c` scripts, literal for-list iterations and command groups, with every compound statement classified separately so a later write still asks. A literal GET / HEAD route's unmatched query-string glob remains a read only as the final argument; contact user search and chat-message listing are known reads when CLI risk metadata is unavailable, while reported write risk always wins.
  - Full access means no approval cards (#25228): a local, non-space, non-remote, non-guest, non-Inbox assistant in `bypassPermissions` gets no card from this gate. Whatever would ask is let through, with one-use bypass grants for parsed proxied calls; explicit `deny` rules, credential and secret denials, Inbox limits and requests the gate cannot bind (proxied writes inside compound commands, unknown queries) still refuse. The rest of this paragraph describes what asks in the other modes. The gate protects Lark outbound sends as the user (messages, replies, comments and mail) and deletion, including inside compound commands. Ordinary non-Lark commands such as `rm`, `git push` and `tee` remain outside this gate. Unclassifiable execution requires confirmation when the command text names `lark-cli` (including an absolute path or interpreter, `sh -c` or `eval` code), or a variable, command substitution or other expansion supplies a command name. This also covers unresolved CLI arguments. Text naming `lark-cli` where nothing can run it is not a call (#8119): here-documents written to a file (also after a literal `cd`, in `&&` / `||` lists and with `~` targets), filter patterns such as `grep`'s, a `perl -pi -e 's/…/…/'` substitution that evaluates no code, and a `for` list's values. It still counts in a program's own code, when piped through filters into a program, when written to a file while another program runs, and when the command uses the CLI and also runs a program whose code it does not show (a script, a shell or interpreter reading its input, inline code that starts programs or loads code); inline `python -c`, `node -e`, `awk` and `sed` code that does none of that is judged by its own text, so `lark-cli api GET … | python3 -c '…json…'` runs. The gate also reads what a command shows where its splitter used to stop (#8148): a `python3 -` or `node -` program in a here-document with a quoted delimiter is read as the same code given with `-c` / `-e`; inline Python that imports only pure standard modules (`json`, `re`, `sys`…), calls by bare name only safe builtins or what it defines or imports itself, and names no process, dynamic-lookup or private attribute holds `lark-cli` as data in its strings (it may still write them to a file); a `( … )` or `{ …; }` group of one command that assigns nothing and names neither `lark-cli` nor a gate is judged as that command; `$((…))` is arithmetic, not a subshell (it stays unsure; its own `$(…)` are classified); a command path assigned with `~/` or `$HOME/` resolves like an absolute one, also when that command's output is piped. In a plain `;` / `&&` / `||` list only a program after a file was written can run it, and a note (`.md`, `.txt`, `.log`, `.csv`, `.tsv`) only a program that names it. `ssh [options] host 'command'` is classified as that command: lark-cli reads there run, and its writes and anything unclassifiable are confirmed; options that run commands (`ProxyCommand` and the like), `-F` and login shells are not followed. Literal assignments earlier in the command resolve a lark-cli route (also across pipes), and a variable left in a read's flag value keeps it a read, except after `--dry-run` or `--help`, which an unquoted variable could turn off. Outside straight-line code (a loop, an `&&` list, `cd`), a variable in a gated call's route resolves only when it is constant over the whole command (#16491): assigned once, as `name=value` in a top-level statement that always runs (first, or after `cd /tmp &&` as the command's first statement), to a literal of `[A-Za-z0-9_-]` under an ordinary name (lowercase, or one capital letter, and not one bash or zsh sets itself), and used only as `$name` / `${name}` (not `$name:…` or `$name[…]`). Every command must be a gated one, `lark-cli`, or a known program or inert builtin, every assignment must be to an ordinary name, and nothing may evaluate arithmetic, a subscript or a test other than a string or file test; otherwise the route stays unresolved and the whole command is confirmed. Variables bash or zsh maintain (`PWD`, `OLDPWD`, `BASH_REMATCH`, `match`, `_`, …) are not bound by literal loop expansion either. A `PATH` made only of directories already on the node's `PATH`, the login shell's `PATH` (where the assistant's Bash resolves programs, asked once and cached) or the usual system ones does not count as replacing the executable. Such a whole-command card names Lark or a gate only when the command shows it (it names `lark-cli`, even as a variable's value, or calls the gate); a command named only by an expansion, such as a local script's `$ADMIN POST /api/…`, is asked as an ordinary Bash card showing the whole command, and declining it does not tell the model it was a Lark write (#4890). When every identified call is an ordinary read, a whole-command card says read rather than write even when an opaque non-Lark part still needs confirmation; mixed, unknown, outbound and deletion cases keep the existing wording (#10229). Local redirect targets do not change call classification. Command substitutions in redirect targets are classified recursively. A literal formatter stays outside the gate, while a dynamic command or Lark send still requires confirmation. The literal test commands `[` and `[[` are not expansions. Wrapper prefixes and their option values are parsed recursively from a shared table, including nested `env`, `sudo`, `nice`, `timeout`, `xargs` and `exec` calls. Unknown wrapper options require confirmation if remaining words contain expansions or a CLI name. Shell `-c` scripts (including combined options such as `-lc`, common shell names such as `ash`, `mksh`, `csh` and `rbash`, their path and numeric-version forms, and busybox shell applets) and literal `eval` arguments are classified recursively; dynamic shell scripts and dynamic `eval`, `source` or `.` arguments require confirmation. Ordinary interpreter calls, `awk`, `sed`, `find`, wrappers with ordinary executable names, script files, argument substitutions such as `echo $(date)` and brace arguments such as `echo {a,b}` return no gate decision when they do not name the CLI; the conversation permission mode handles them. Script-file contents are not inspected: a script invoked without a CLI name in the command text can still call the CLI internally. This is an accepted residual risk of this gate's scope. The action and bot-exemption tables in `larkgate/larkgate_rules.go` classify these boundaries; only the documented message send/reply shortcuts may use the bot exemption, with the last `--as` value taking effect. Raw API sends, mail, comments and deletion still require confirmation with `--as bot`. Explicit deny rules still refuse them. Proxy-authenticated writes inside compound commands are refused and must be sent as standalone calls. In `bypassPermissions` only, two more shapes are read (#15860): a `for` loop over a file's words (`$(cat file…)`, `$(< file)`, either piped only through output filters) whose body runs nothing but known lark-cli reads, alone or under `timeout`, piped only into output filters or a `sed` that only prints and redirected only to files outside `/dev`, `/proc` and `/sys` whose path no variable starts, with every expansion the whole double-quoted value of a long flag other than `--as`, `--method`, `--request`, `--output`, `--jq` and `--format`; and a here-document or note written through a variable assigned a literal earlier in a plain list (`d=~/notes; cat > $d/note.md <<'EOF'`), also into a directory `mkdir` makes first. Any other loop over a substitution, a nested one, a variable in a command word, a flag name or `--as`, and running the written file keep the whole-command card (`larkgate/larkgate_loops.go`, `larkFileReadLoops`). Other permission modes and health conversations retain their confirmation rules.
  - Known residual execution risks: `find -exec`, `find -execdir`, `find -ok`, `su -c`, `runuser`, `setpriv` and `unshare` are not parsed as command wrappers. Dynamic commands in those positions can pass without a card when the command text does not name the CLI. These shapes remain outside the shell-name correction; script-file contents also remain uninspected.
  - Match manager.json rules first (deny remains final; allow does not waive the bypass boundary checks above): `connector_gate` `{"connector":"lark","action":"CLI /im/+messages-send","decision":"allow"}` (legacy `lark_gate`
    `{"method":"CLI","path":"/im/+messages-send","action":"allow"}` also works).
  - File-only operator policy (`assistant.command_gate` in `manager.json`, `docs/operations/config.md` ("manager.json"), propagated via `proto.AssistantLark.Policy` and hot-invalidated via `assistant.lark.invalidate`): every flag defaults to `false` and nodes fail closed while invalidated or disconnected. `allow_local_download_paths` (default `false`) optionally lets `lark-cli im +messages-resources-download` write to ordinary local paths without an approval card in local, non-space, non-Inbox, non-guest sessions, while still blocking traversal (`..`), variables/wildcards, unknown flags, multiple `--output` bypasses, credential/state paths, system/shell-startup paths, and symlink/ownership hazards. `relax_non_gated_bypass_scripts` (default `false`) optionally relaxes whole-command approval cards for non-gated variable-named commands, complex scripts, and verified rule-allowed read-only `lark-cli`/gate pipelines paired with opaque local scripts in local, non-space, non-Inbox, non-guest `bypassPermissions` sessions, provided no non-call segment or raw/stripped heredoc body mentions `lark-cli` or any configured gate and no untrusted executable-environment variable (`PATH`, `LD_*`, `DYLD_*`, etc.) accompanies a parsed call; unlike Antigravity's `PERSONA_AGY_ASSISTANT_COMMAND_GATE=0` (#21565), it applies across runtimes while preserving all four hard redlines, with the same accepted residual risk that script contents and unreferenced dynamic executables are not read. `rules` (default empty, up to 128 ordered rules) lets operators configure per-command `allow`, `confirm`, or `deny` verdicts by `executable`, `executables` (tool lists for both allowlists and denylists), `prefix`, `path_glob`, RE2 `regex`, and optional `modes` for owner, local, non-space, non-remote, non-guest, non-Inbox conversations across Claude Code, Antigravity, and Codex: custom `deny` and `confirm` rules run ahead of Full access auto-approve (#25228) using AST ANY-invocation and ANY-redirection semantics (matching `executable`/`executables`/`prefix[0]` defensively by basename and symlink resolution across both path-qualified and `PATH`-resolved bare invocations so `/bin/rm` also catches bare `rm` and symlink aliases, resolving unconditional constant assignments while tainting conditional `&&`/`||`/loop/`if` assignments, and conservatively requiring confirmation for unresolved dynamic executables, dynamic `PATH` overrides, dynamic prefix flags, dynamic path arguments, dynamic redirections, or unparsed restricted executables), while custom `allow` rules act strictly as a static safe allowlist (failing closed on any `unknown`/`dynamic`/`unparsed`/`unsure` command, `PATH`/`LD_*`/`DYLD_*` override, non-`/dev/null` static write redirection outside an explicit non-sensitive `path_glob`, `plan` mode, or connector reference, skipped when ineligible so later `deny`/`confirm` rules still run; bare-name `executable`/`executables`/`prefix[0]` allow rules match only bare `argv[0]` while path-qualified entries require exact cleaned-path matches, `path_glob` resolves bare and slashed arguments and redirections against `cwd` including symlinks, and standalone `regex` matches only each invocation's command head rather than ordinary arguments); the manager rejects invalid rule definitions and preserves the previous valid policy, and a node that cannot validate a rule keeps applying the others, drops the rule if it is an `allow`, and otherwise asks for the commands it might cover. The other flags never relax the hard redlines (outward writes, credential paths, `origin:inbox` outbound/write restrictions, and explicit `deny` / `confirm` gate rules); setting any flag back to `false` or clearing `rules` restores strict behavior within seconds without restarting.
- **Not done**: runtime assistant (DSH, pi) prompts and extension-gate tool declarations still only know the gateway; settings-page lark-cli status and missing permissions (L2).

## Built-in MCP namespaces

For a new or resumed Claude, Codex app-server or guest assistant session, a hub announcing `persona_contracts_v1` selects only the
`persona` MCP namespace and matching automatic tool permissions. This avoids sending duplicate tool definitions and
starting a second copy of the same built-in handler. Old or unknown hubs keep the compatibility alias. A real Claude Code
2.1.322 resume verified that a transcript containing `mcp__jarvis__*` tool calls can continue with only `persona` offered;
existing transcript readers, hooks and read-only-worker supervision continue recognizing both names. The generated
assistant instructions map old names in stored routines to `mcp__persona__*`. Only `persona_settings` is advertised;
the legacy `jarvis_settings` call is still normalized and runs. The shared `mcp.json` for ordinary Claude Code Agent
launches and herdr resumes uses the same negotiation: each Agent start rewrites it from the node's current
`persona_contracts_v1` snapshot and its `--allowedTools` uses the identical selection, so a capable hub registers one
`persona` namespace while an old or unknown hub keeps the dual file and allow list (`persona` and the pre-rename namespace, `compat.MCPServer`); node startup
and the standalone doctor still default to the dual file before a snapshot exists.
See [rolling-upgrade-compatibility.md](../protocol/rolling-upgrade-compatibility.md) ("MCP namespace / tools") for the
negotiation boundary. Extension permissions, guest tool restrictions and tool-specific confirmation gates remain in force.

Ordinary Claude starts also pass a built-in allow-list (`--tools`): Bash, Read, Write,
Edit, Monitor, Skill, Agent, ListAgents, SendMessage, TaskStop, WebFetch and WebSearch. MCP tools are unaffected. This removes the
Claude-specific cron, worktree, notebook, LSP, design, workflow, code-review and resource-tool surfaces; Persona's own
scheduling and question tools remain. The merged start settings disable bundled skills and the development-only
feature-dev, frontend-design, mattpocock, gopls, context7 and HUD plugins, with overrides for the remaining development
skills. User/project setting sources, auto-memory, Persona and connector skills are not disabled. Guest conversations
keep their stricter `--tools ""` and `--strict-mcp-config` behavior. No setting is required.

### Manage which updates reach your work

In the main Persona conversation, ask which work receives updates from a source, or ask to change it. For example,
“Which to-do gets updates from this pull request?” or “Send updates from the release group to the Launch direction
and ask me before creating a to-do.” Reading your routing rules needs no approval. Before changing them, Persona
shows the source, destination and proposed behavior on the usual approval card. New automatic forwarding and
automatic to-do creation require your approval.

Ask Persona to restore the previous rule, or use the same routing controls in Inbox, work details or Settings.
Direction supervisors continue managing their work in their own conversations. The main conversation manages rules
that can affect multiple directions. See [moving existing forwarding rules](inbox.md#move-existing-forwarding-rules).

## Extension MCP servers (Claude assistant only)

Extensions can contribute `mcp_servers` (`docs/extensions/extensions.md` ("MCP servers")): when the named CLI is installed on the assistant computer, node attaches it as another MCP server for the **Claude assistant**
(`mcp__<id>__*`, `node/assistant_mcp.go`; not Codex / runtime assistants). Commands read their own configuration; Persona neither reads nor passes credentials. Listed read-only tools are allowed directly,
named denied tools are never callable; others request phone permission according to chat mode. For example, a Lark extension attaches upstream personal-Agent control tools for scheduling personal Agents and inspecting pending requests
(approvals only forwarded to the user, never approved on their behalf; Herdr / Orca tools overlapping Persona `mcp__persona__agents_*` are disabled). Specific tools / switches are in extension instructions.

## Its own directory without a card

An assistant conversation (the main one, a space's, a track's) reads and writes files in the directory it started in without a permission card, whatever its permission mode except plan: the node's `PermissionRequest` hook answers allow for Read, Edit, Write, MultiEdit, NotebookEdit, Glob and Grep on a path inside it (`node/assistant_workspace_allow.go`). Both sides are compared as they resolve (the longest existing ancestor, so a file not written yet compares too): the node starts the conversation in `~/.persona/assistant`, where `~/.persona` may be a link to an older install's state directory, and Claude Code names the files it writes by the resolved path. Still asked: the directory's own agent configuration (`.claude`, `.codex`, `.agents`, `.git`, `.mcp.json`), a link inside it that leads out, another space's files, a guest's conversation and the Inbox's. Deny rules (`node/healthdeny.go`) are Claude Code's and hold before the hook is asked. The health space's `reports/` allow rule names both spellings of the directory for the same reason.

## Local Lark CLI execution (#33480)

When preparing an Assistant environment, the node removes old Persona wrappers from the assistant command
directory and leaves user-installed files in place. It no longer writes `assistant-bin/lark-cli`, opens a CLI
approval lease or sets `PERSONA_LARK_CLI_GATE`. The shell runs the local CLI directly.
Claude startup restores the command directory for other gates and connectors after shell startup files run.
When Claude supplies `CLAUDE_ENV_FILE`, the SessionStart hook also restores that directory after the Bash
snapshot. The hook does not persist profiles or add a Lark executable.

The static command gate still checks commands it receives. It cannot see every invocation inside a script.
Runtime permissions, credential checks, authenticated command proxies and confirmation for structured sends
such as `message_send` still apply at their own entry points. See
`docs/plans/plan-lark-cli.md` ("Local CLI execution and approval boundaries").

## Always allow in this session (2026-11-06, #2202, #5867)

Tapping "Always allow in this session" on an assistant permission card remains effective throughout the conversation, including process restarts and scheduled follow-ups. The card explains the scope before approval: Claude file tools grant that tool in the file's directory; Bash grants **all commands in this conversation**, not just the displayed command. Other Claude tools grant all calls to that tool. Codex command and file approvals retain their narrower command/path scopes; runtime-provided labels describe that runtime's scope.

- Node supplies `always_keys` on assistant cards (Agents-page sessions keep their existing behavior): Claude `tool:<tool name>` for a whole tool, or a directory rule such as `tool:Read(//workspace/project/**)` for file tools; Codex `codex-command:<command>`, `codex-edit:<file>` / `codex-root:<directory>`, and `codex-permissions:<permission>`; Lark `lark:<route>` with IDs stripped. Whole-command gate confirmations are not remembered.
- The manager stores approved keys in Postgres `assistant_always` by conversation ID and key SHA-256. Every requested key must match to auto-allow a later card. Directory keys are exact matches; a subdirectory can prompt separately. Only explicit permission grants are remembered; denials, one-time allows, and unknown keys still prompt. Automatically replayed answers do not write grants back, so an in-flight answer cannot resurrect a deleted grant. A remembered grant also answers the covered cards already waiting in the conversation (parallel tool calls produce several). Such an answer carries `remembered: true` (`proto.Resolution`), so the node can tell it from the answer to a card: the sent-as-user ledger records a Lark write let through this way as `conversation_always` (`docs/extensions/connectors.md` "Sent as the user"). When the main conversation is replaced (`POST /api/v1/assistant/main/new`, `/clear`, or changing `main` in settings), the manager copies the replaced main conversation's grants once to the new main conversation (`handOverMainAlways`, #16158); grants from leader or Inbox-origin conversations are never copied, and revoking a carried-over grant on the new main conversation sticks permanently without affecting the archived conversation's history.
- Cards say whether this is offered (`always_honored`, #3590, `docs/protocol/protocol.md` "Always allow"): `true` on a node's card whose keys the manager remembers, `false` on the manager's own cards (the extensions' tools, `persona_settings`, its to-do and agent confirmations), which keep no grant, so the clients show only Allow and Deny there. Those cards are titled with their tool's name for people (`tool_title`).
- For assistant conversations, Claude no longer receives `addRules … destination: session`; Codex command/file approvals are one-shot and extended permissions use turn scope; the Lark gate consults the manager instead of keeping its own grants. The manager remains the authority across processes. Agents-page approvals are unchanged.

On the web, open the conversation's **Session info → Always allowed in this conversation** to view and revoke individual grants. Each row shows the tool and approval time. The existing table stores only a key hash, so exact historical directories/commands cannot be reconstructed; the UI says the detailed scope is unavailable. No migration or wider replacement grant is required. iOS and Mac show the same list in **Session Info** and ask before revoking (`AlwaysGrantsSection`); a hub without these routes or a device that may not use them shows no section there. Android shows it in the Persona tab's **Session info** for the open conversation, also asking before revoking (`AlwaysGrants.kt`, `AssistantManagement.alwaysGrants` / `revokeAlwaysGrant`; #890); a hub without the routes or a device that may not use them shows only the conversation there.

The full-access API is relayed by the hub to the conversation's manager:

- `GET /api/v1/assistant/conversations/{id}/always` → `{"grants":[{"key_hash","tool_name","created_at"}]}`; an empty list is `[]`.
- `DELETE /api/v1/assistant/conversations/{id}/always/{hash}` → `{"ok":true,"restart_required":false}`. Deletion is idempotent and scoped to that conversation. Extension tokens and answer-only devices cannot use these endpoints.

Revocation first deletes the persisted grant, then calls node `assistant.permissions.reset` to clear cached gate rules and terminate the conversation's existing Claude/Codex process group and wait for exit. This also removes session rules installed before this change and Codex turn permissions. **Revoking stops the current response**; send another message to resume the same transcript. Work already authorized or completed cannot be undone. Unrelated stored grants remain effective when the conversation resumes; explicit bypass modes and configured allow rules are separate settings.

If the node is offline, too old, fails to acknowledge the reset, or the conversation belongs to an external runtime without a permission-reset protocol, deletion still succeeds with `restart_required: true`. The web retains a warning: **revocation takes effect after the conversation restarts**. Restart the conversation's process in that runtime before continuing; merely reopening the web page does not clear process permissions. Retrying the DELETE also retries the reset even when the row is already gone.

Assistant-owned cards that can prepare their operation also offer **Have a question** on Web and Feishu. The question leaves the same card pending and returns a non-final Clarifying tool result; only a later fresh owner Allow can execute it once. Owner routing, stale rechecks, the 24-hour answer-time budget, terminal delivery, restart behavior, and the `fleet.ask_prepared` compatibility protocol are specified in [Approval clarification](approval-clarification.md).

## Setting cards

Chats that support tool discovery load `persona_settings` when needed. The tool's `list` action accepts optional
`category` and `query` strings and returns up to 24 concise entries within 8 KiB.
Category names come from each owner's catalog and default to the
setting key's namespace. Search matches words against keys, categories, titles, and descriptions.

The assistant's settings component reads the manager and extension catalogs locally and requests the hub's own
entries through `settings.list_filtered`. Each owner filters its own metadata before returning summaries.
A disconnected or older hub can leave its catalog unavailable while the other entries remain usable. The hub
keeps the original `settings.list` route for older Managers. The `labs` category lists shared experiments with their
current and default values, approval tier and reversibility. Setting changes use the existing owner and its approval flow.

The node selects the built-in `persona-settings` skill by default when preparing an Assistant workspace. A user's or
extension's skill of the same name takes precedence. The short tool description points to the skill, whose index opens
the reference for the user's request. The node links the built-in into the second native skill root only after it
verifies the managed copy. The [Settings v2 graduation contract](../protocol/rolling-upgrade-compatibility.md#settings-v2-graduation)
covers workspace preparation with older peers.

A `persona_settings` change of one of the assistant's own settings (set, add, remove) is a card on the phone, except a
strictly internal, reversible change that a trusted caller makes under `guided` (`docs/operations/config.md`,
`assistant.internal_fleet_autonomy`): that one is saved without a card after its history record. Under the
change itself (before → after) the card's text says which setting it is (title and key), why the assistant asks and the
owner's own words that asked for it, and whether it can be undone (`assistant/settingcard/settingcard.go`). The tool takes
`reason` and `user_quote` as optional inputs; without them the card says no reason was given, and a sensitive setting's
card never shows them (they could carry what it redacts). Everything is in the card's `summary`, the text every client
already shows, so an app that predates it needs no update. A setting classed irreversible (`proto.SettingDecisionClass`)
says it cannot be fully undone; any other says it can be set back.

In Settings under Safety approvals the owner can enable `assistant.auto_approve_reversible_settings`. This permission
defaults to off. It does not decide whether Assistant changes the allowlisted settings, including Tier 1 Labs,
directly: under `guided` a trusted caller changes them without a card whether it is on or off, and any other caller
gets the card. While it is on, the display settings keep unset and saved default values apart, and each change names
it as its source. Every such change records the stored value for undo and checks that the setting, and the permission
when the change names it, still match before saving.
Workspace checkpoint rewind, the Web sandbox for visual answers, and changes to this permission require explicit owner approval.
Settings that grant authority (`assistant.rulebooks`, whose writers then
write rules without a card, standing authorizations, and supervisor settings `assistant.leaders`,
`assistant.leader_acceptance_prompt` and direction notes), credentials, outward identity and the irreversible ones keep their
card; the context lines make it one informed tap rather than a question back. The hub's own settings (`app.tool
persona_settings`) ignore the two inputs and keep their own cards.

An authorized task supervisor can answer a question without offered options through `interaction_answer`: send
one nonempty text value in `answers`, or one string in the matching `answer_items.options` array. The answer keeps
its punctuation and line breaks and is recorded as the supervisor's task decision. Offered-option questions retain
label validation; unattended model delegation still chooses offered options only.

## Password card (#1137)

When the main chat needs a password only the user knows (typically a computer's sudo password), the Agent never asks for it in the chat. The assistant-only tool `secret_run` (`server/internal/assistant/secrets/secret_run.go`, description in `prompts/mcp/assistant/secret_run.md`) proposes the exact commands; the user reads them in the Persona app (iPhone, Mac, Vision Pro, Android or the web), types the password into the card and taps Run. The target computer's node runs exactly those commands, giving the password to the one that runs `sudo -S`. The Agent gets exit codes and output that never held the password, never the password.

For a one-off authenticated LAN/CLI action that is not sudo, explicit `delivery: "env"` instead puts the password in every approved command's `PERSONA_SECRET` environment, with empty stdin and never in argv. This is a per-run opt-in, not a setting or a reusable credential. The default remains strict `sudo -S`-only stdin. Every env card warns after its commands that each one receives the secret and that encoded output can evade literal redaction; Watch and generic fallback views carry the same warning in the server summary. An approval of that card must also carry `X-Persona-Features: secret_run_env`, proving the client rendered the new warning. Older specialized clients ignore `delivery` and suppress the summary when commands exist, so their approval is refused with 403 `secret_run_env_elsewhere` before anything reaches the node; only a plain decline passes.

- **Checks before the card** (code, not prompt): the machine resolves by id or name (`machine` must be given), and its node answers `secret.run {"check":true}` (an offline computer, a node without the `secret_run` capability and a Windows node fail here). `delivery` is omitted/`"stdin"` or explicit `"env"`; anything else is refused. Env preflight carries `delivery` and needs the separate `secret_run_env` capability, so an older node that would silently ignore the field gets `node_outdated` before the user types anything; stdin stays compatible with older `secret_run` nodes. `purpose` is one line of at most 300 visible characters: no control, format (zero-width, bidirectional), line or paragraph separator, private-use or unassigned characters. 1 to 5 commands, each one line of at most 1000 characters of printable ASCII (`proto.SecretRunCommandProblem`): anything else could make a command look other than what runs (a zero-width space in a file name, a no-break space inside a word, a look-alike letter), and the error names the command and the character. A command that calls `sudo` (where a command starts: `proto.SecretRunSudoOf`) must pass `-S` (`sudo -S -k -p ''`, as the node has no terminal for sudo to ask on), call it once (stdin has the password once) and not after a pipe (sudo would read the pipe). `timeout_seconds` covers the whole run: 300 by default, at most 1800.
- **The card** is an ordinary `permission` interaction, so every client and safeguard already handles it: `tool_name: "secret_run"`, `tool_input {machine, machine_name, purpose, commands, delivery}`, a `summary` that repeats the computer, the purpose and every command after `$ ` (for clients that don't know the tool), one `secret` field `password`, and a 10-minute expiry. `machine_name` (and the summary) carries the computer's id too, as `Mac mini (macmini-2)`, when another computer of the manager has the same name or that name as its id or ssh alias. A card with fields has no quick approve anywhere. Only the tool makes this card: one from a node (a hook, a runtime, a daemon, a Codex list) or an extension (`fleet.ask`) with `tool_name: "secret_run"` is refused before it reaches the clients (`reservedCard`), since the clients show it as the trusted card without an Agent's name.
- **Who can fill it in**: only a paired app's answer from the card's own form: the iPhone, the Mac, Vision Pro, Android and the web show the password field and Run. The watch shows the commands and offers only Decline: the hub treats it as an answer-only device and refuses `values` from it. The clients keep the password only in the card's own state, never stored or restored (no drafts, storage, saved state or password-manager saving), and clear it on Run, on Decline and when the card goes or another takes its place. These answers run nothing and give `refused`: one the assistant wrote (`answered_by`), a remembered "Always allow", one without the password, one carrying the history's `<redacted>` marker (a replay), and a password with a control character (sudo would take only its first line). Lark and plugin channels can only decline such a card (`channelResolve`).
- **The run** (`node/secgate/secrets/run.go`): the manager sends the password to the node in the `secret.run` params, in memory over the existing connection. Each command runs with `/bin/sh -c` in the home directory with `PATH=/usr/bin:/bin:/usr/sbin:/sbin` (a `sudo` earlier in the user's own PATH is not what runs; other tools go by their absolute path), in its own session and process group, stdout and stderr read together. With omitted or `"stdin"` delivery, a command that runs one `sudo -S` gets the password and a newline on its stdin, then the pipe closed; every other command gets an empty stdin (`/dev/null`). Where a sudoers rule says `NOPASSWD`, sudo does not read stdin and the command it runs gets the password instead. With explicit `"env"` delivery every command gets empty stdin and a child-only `PERSONA_SECRET`, replacing any inherited value for that child without changing the node process environment; the password is never an argument. The run stops at the first command that exits non-zero, cannot start or runs out of time. At the deadline the command's group gets SIGTERM (sudo passes it on to the command it runs as root, which the node cannot signal), 5 seconds to exit, then SIGKILL until the group is empty (`osproc.SweepGroup`); a root command that ignores SIGTERM can outlive the run, and the result tells the Agent to check its state before asking for a new card. A command whose shell exited while a background child still holds its output is stopped the same way at the deadline, child included (#4363); a command whose turn comes after the time is used up does not run and gets no result. The node masks the password in the output as it is read (holding back only the last `len(password)-1` bytes, which may begin an occurrence the next read completes), keeps the last 256 KiB of the masked output and returns the last 16 KiB. A command whose output held the password returns none of it (`output_withheld`): where a masked password sits (`/Users/***/`) could give a weak one away. The manager checks the output again and gives the Agent the last 4000 characters of each.
- **Result**: one JSON object, `{status, machine, message, results}`. `status` is `ran`, `failed`, `declined` (Decline, or the card closed in an app before its deadline, as "Hand back to computer" does), `expired` (not answered by the deadline, or withdrawn or cleared before anyone answered it: its message says which, and that the user did not decline it) or `refused`; `results` (`command`, `exit_code`, `timed_out`, `output`, `truncated`, `output_withheld`) come only with `ran` and `failed`, and the commands after the first failure are absent. Errors before the card are plain-text tool errors.
- **One use**: the first answer claims the card; a second gets the existing "already answered" reply and runs nothing. The password lives only in the waiting tool call and the node's handler. A hub, manager or node restart drops it: the interrupted call returns an error, and the Agent has to ask again with a new card. The tool call comes over the node connection of the computer the conversation runs on (`mcp.call`): when that connection ends, the call ends with it, the card is withdrawn and nothing runs. The node is not told when the tool call stops waiting; it stops the commands at the run's timeout.
- **For every card with secret fields** (adding a mail account too): `interaction.resolved` / `interaction.ended` (the channels, the task feeds) carry the history's redacted answer; values for keys a card does not declare are dropped when it is answered; an answer to a card with a secret field is never held for redelivery (`settleAnswer`); and the hub's operation receipt for `resolve` (`client_ops.digest`) covers the answer as the hub reads it (`proto.Resolution`, field names in any case) with each value replaced by its key, and one fixed body for any that is not an answer, since the sha256 of a short password can be guessed offline.

Threat model and limits:

- Protects against the password reaching the database (interaction history, operation receipts, task feeds), logs, the Agent's transcript, the Agent's environment, files, process arguments or tool result, channel messages and push payloads. Explicit env delivery is the deliberate exception only for the approved child commands: they receive `PERSONA_SECRET`, but the Agent and node environments do not.
- Does not protect against a process that attacks Persona as the same user on the hub, the manager's or the target machine (it can read process memory, or use the hub token as an app, #813). An Agent with full shell access on the hub machine is in that class if it sets out to attack Persona: the card stops accidental exposure, not a hostile Agent.
- A command on the card that reveals the password in another form (`base64`, a file, a remote host) shows that form: only the literal password is found. The user's check is the card, which shows every command verbatim, and nothing else runs.
- Go strings cannot be wiped. The password slices the tool call and the node's handler hold (the bytes handed to the node, the decoded password, the node's request params and its output buffers) are zeroed when the run ends; request bodies, RPC frames, the JSON copies on the way and `exec`'s own copy buffers are left to the garbage collector. The password crosses the existing TLS / ssh connections in plaintext; end-to-end encryption to the target node is a follow-up.

## Assistant answers questions first (2026-11-05, #3029)

With over ten Agents running, most mid-task questions concern internal choices the user can't answer (technical approach, default definitions, reruns, branch choice). Agent questions therefore reach the assistant first: answer what it can, send only red-line and goal decisions to the user. `agents.delegate` in the manager's `manager.json` (**off by default**, enable with `enabled: true`; examples in `docs/operations/config.md`).

- **Eligible questions**: `kind: question`, including hook AskUserQuestion, Codex questions, and triage "Your decision" cards (`persona_triage`, also `waitInteraction` → `announce`). Permissions, plan approvals, terminal dialogs, forms, assistant `ask_user`, and questions within assistant chats go directly to users; triage cards requiring authorization links or risky actions such as push / deployment aren't answered either. Don't wait if assistant disconnected.
- **Answer only questions that need the user, once per question**: Agent requests (AskUserQuestion, Codex) already await input; triage cards come from the manager's rules about a stop. Delegate only if a question contains `?` / `？` or at least two Agent-authored options (not manager defaults like "Okay, do as you said" / "Leave it for now") (`asksForInput`). Declarative stops ("Waiting for the build to finish") get only fallback choices. Remember delegated questions per session (compare after removing spaces / punctuation, or bigram similarity ≥ 0.8; `delegated` in `session_work_events`, reloaded on restart): the same Agent repeating within 24 hours goes to the user, recording `delegate_repeat`. A supervised task's statement-only triage card goes to its supervisor on the task ladder instead (`ladderRoutable`, #34975) and writes the same record; the same statement from the same session again within 24 hours goes to the user as an escalation (`ringAsks`, persisted in `assistant.escalated_asks.v1`), recording `ask_repeat_to_owner`, so neither the needs-you watch nor a restart hands it back to the supervisor.
- **Flow** (`assistant/fleet_delegate.go`; queue in manager since 2026-11-05, #3246): manager `announce` first reports the card to hub with `delegating: true` (visible / answerable in the App, no push or bot card), then evaluates in the background for up to `timeout_seconds` (default 3 minutes). Assistant answer → same `interaction_answer` path (`answerQuestion` → `resolve`, `answered_by: "assistant"` + `reason`), with reason / answers in history and `interaction_resolved`. User handoff, failure, or timeout → remove `delegating`, attach `delegate` context, and use the normal push / bot / channel / quiet-task path; hub appends "Assistant suggests: X" to push body (`hub/push/push_payload.go`). If the user answers during evaluation, first answer wins and the assistant result is discarded.
- **Decision** (`assistant/delegate.go`, prompt `prompts/agents/delegate.md`, separate model-config category "Question delegation", `agent.delegate`: before selection uses the information-filtering provider and Opus 5.5; change on that Settings › Model Configuration page, `docs/assistant/model-config.md`): one model call reads user messages / final Agent text from the latest three turns, its to-do (title, notes, decisions), cwd project, question, and choices. Prompt rules: answer internal choices with a short reason; send irreversible actions (deploy, release, merge, delete data, force-push, external messages), socially visible actions (MR comments, reviewers, approvals / tickets, contacting people, creating groups, touching others' MRs), and goal changes to the user, supplying "what this is, why ask now, recommended answer, cost of not choosing, why you must decide". Default deadline 24 hours, or earlier card expiry. Two hard checks follow: every question answered using listed choices (same `interaction_answer`, no free text; the model sometimes copies an option's whole `label：description` line from the input, which counts as that label, while its own words after a label or text that reads as two options go to the user, #3929); selected labels / descriptions containing `riskyWords` (push, deploy, merge, send messages…) are handed to the user as recommendations, except short "don't do it" choices such as "Don't merge yet" / "Don't send". User `rules` can broaden internal choices but never red lines.
- **Why one model call, not a persistent Claude chat**: handle questions from over ten Agents concurrently within 3 minutes; headless chat startup alone takes a minute or two and its tools create permission cards. Single-call input / output is easier to test and inspect in goldens. Insufficient context goes to the user (uncertainty handoff is a prompt rule).
- **Why not an extension**: it attaches to hub `announce` and interaction `resolve`, both core flows. No "intercept new interaction" extension point exists; extraction first needs one (manifest validation, permission / consent to answer for users, process protocol, timeout fallback), not a smaller change.
- **Audit and changing answers**: triage answers sent to Agents explain "The assistant answered for me under my rules (reason: …); I may change my answer later" (`prompts/agents/answer.md`); task chat activity says "Assistant answered: X, because Y". Don't record delegation as to-do decisions (those are the user's). To change: `POST /api/v1/interactions/{id}/reanswer {answers}` (hub forwards to manager; card-answer-only devices can't use it). The Agent has already acted, so send the new answer as a message (`prompts/agents/reanswer.md`, including original assistant answer), broadcast `interaction_reanswered`, and record the user answer in task history / decisions.
- **Statistics**: each evaluation writes `session_work_events` (`delegate_answered` / `delegate_asked` / `delegate_failed`), shown with triage statistics.
- **Manager restart while deciding** (#2587): `delegating` and the background decision live in the manager's memory, and a restored card comes back with neither (`restoreInteractions` does not know whether it rang). So `delegate` records `delegate_start` (the card id) in `session_work_events`, and `delegateNow` records `delegate_end` once it has decided: after the assistant's answer, and before the user is told on a hand-over, so a restart right after does not push twice. No migration. As the next manager starts, `resumeDelegations` takes the restored cards whose latest mark is `delegate_start` (within 24 hours) and that do not find a supervisor route again (`restoreRoute`, "Asks go to the supervisor first" in `docs/assistant/unified-entry.md`); a hook that claims its card before the hub's handshake gets the same, from `waitInteraction`. within `timeout_seconds` of that start the assistant decides again for the time left (the card is `delegating` in the hub's first full list); past it, or when delegation is now off or the question repeats, the card goes to the user through the usual push / bot / channel path (`escalate`), recording `delegate_failed` with reason `restart` when it was the time. Restored cards without an open start were told before the restart and are not told again. Only resumable hook cards (Claude Code) are restored this way; a Codex card a node lists again after a restart goes through `announce` again (`codexAnnounced` starts empty), so it is delegated anew.
- **Client UI**: web has "Assistant is looking", the `delegate` context and "Change answer", plus the delegated answers in **Session info** (#544, `docs/web/web.md` "Pages"); iOS / Mac have the same (`docs/apple/ios.md`, "Information architecture"). Android has the same pending-card looking/context presentation (#544, `docs/android/android.md` "Session controls, session origin and capabilities") and already has Change Answer.

### Cards come only from structured asks (#22121)

Who this serves: everyday Assistant users and anyone running Agents, whose ordinary replies should never turn into
an obligation the app invents. A card that asks the user (Needs you, a pending question, its push) comes only from a
structured ask: the assistant's `ask_user` or `task_review needs_user`, an Agent's own question (AskUserQuestion, a
Codex question, a terminal dialog), a permission or approval request, or a rule the manager applies to a stop it can
name (a model error, a usage limit, a closeout; [agent-work.md](agent-work.md) "User decisions: cards"). No reply's
prose is read into a card, a pending entry, a push or a next-context nudge, whatever it says: a question mark, "do
you want…", or a statement that quotes a question.

Two older paths did, and are gone: the Assistant's `conversation_reply` fallback (#21098, which raised "Waiting for
your reply in the conversation" from phrases such as "要不要", then a next-context reminder after #21630), and the
triage model's `questions` copied off an Agent's plain-text reply. On upgrade, work records either one left
(`by: conversation_reply`, or `by: model` with a card or questions) are retired before hub-card or database
restoration (`retiredInferredCard`): their cards end as cancelled and are not restored, and a model's wait on the
user is cleared. Explicit structured asks are unaffected.

## Asking without holding the turn (#4928)

Decision rights apply before either wait mode publishes a card. Internal execution questions name
`decision_scope: "internal"` and actively wake their designated supervisor. Owner-only questions supply `why_owner`
or `owner_action`; a personal unlock uses `owner_action: "personal_unlock"`, without asking for the credential itself.
A call that says neither is not refused: it is the owner's in a turn the owner started in their own chat, and internal
anywhere else (`docs/assistant/unified-entry.md`, "Asks go to the supervisor first (#3589)"). When it is read as
internal, what the tool returns says so, and that a question only the owner can decide is taken back and asked once
more with its reason. Both modes keep that metadata in `ToolInput`;
asynchronous records restore the same routing after restart. Supervisor answers are attributed to the assistant in
the receipt, never to the owner. An internal cancellation or expiry returns unanswered and takes no default or
owner to-do. The owner-card lifecycle below applies to questions explicitly addressed to the owner.

`ask_user` takes `wait`, a boolean that defaults to true (hold the turn until the answer, as described under "Ask on the phone" above). With `wait: false` the card is raised and the tool returns at once; the turn ends, and whatever ends the card reaches the asking conversation as one message. Step Q1 of `docs/design/proposals/main-chat-availability.md` (3c); code in `assistant/ask_later.go`.

- **The card is the same card**: the same `question` interaction (`tool_name: ask_user`), push, Lark / channel cards, 2-hour expiry (`askUserWait`), `deadline` / `reversible` / `recommend` handling and duplicate-question check. The one difference is `resumable: true`, which the queue already knows from hook cards: nothing waits on it in memory, so it must outlive a manager restart and its node's connection.
- **What the tool says** (`prompts/agents/question_asked_later.md`): the card is up, the answer comes later as a new message, end the turn without guessing or going ahead, and until when the card waits.
- **How it ends**, each told once with `prompts/assistant/ask_later.md` (when it was asked, the questions, then the end). The apps show that message as one line ("You answered: …", "The question timed out unanswered", "The question was closed without an answer"), never as the user's bubble (#6421; `docs/protocol/protocol.md`, "Messages injected by Persona"):

  | The card | The conversation is told |
  | --- | --- |
  | Answered (an app, the watch, a Lark or channel card: all resolve the same interaction) | Each question with its answer; with several questions, that the ones not listed got none |
  | Closed unanswered (dismissed or cancelled, or cancelled by a restart that could not take it back) | That it ended unanswered: follow an answer the owner already gave in the chat, otherwise take no option and do not ask again |
  | Expired, and the owner wrote nothing in the asking conversation while it was up | What a waiting `ask_user` is told: it is now a to-do (`docs/assistant/todos.md`, "Questions nobody answered"), or, past a reversible deadline, the recommended options were taken by default. The owner's later decision on the to-do takes that section's path |
  | Expired after the owner wrote in the asking conversation | That it ran out unanswered and made no to-do and took no default: go by what the owner wrote if it answered the question, otherwise take no option and ask again if the answer is still needed |

- **Delivery** is the late-answer path of `ask_todo.go` (`relayToAskerMsg`): sent at once to an idle conversation, queued behind a running turn in the queue `conversation_send` uses (kept across a restart), to the main conversation when the asking one is gone; the turn it starts is pushed like any report. In that queue it has the first rank, and the owner's answer is not held while they are present in the conversation (`relayMsg.Owner`); a card that closed or ran out waits for them as any system message that waits on a decision does ("Messages from the system wait for the owner").
- **The owner writes in the chat instead**: nothing is withdrawn (`withdrawAskUser` skips these: no turn is held behind the card). The card stays answerable, and a later tap on it is delivered as its one message. What the owner wrote may itself have been the answer, or a "no", and only the model can tell. So that they wrote is kept on the question's record (`askLaterSpoke`, from `UserSpoke`; kept across a restart), and a card that then runs out unanswered makes no to-do and takes no deadline default: a waiting question is taken back at that point, and a default must not be taken over the owner's typed "no". The conversation is told once (the table's last row), and the Lark card closes as "Replied in the chat" instead of "Moved to to-dos". Until it runs out the card still counts as waiting for the owner (the reminder and the Lark nudge still fire): the assistant has no tool to take a no-wait card back.
- **Channels**: a channel run (`checkChannelRun`) is not held by such a card: the turn that asked has ended, so its closing words are sent back as the answer (`hasPending` leaves out `Interaction.AskedWithoutWaiting`; any other card of the conversation still holds the run). In a text-ask channel (WeChat) a waiting card takes the owner's next message as its answer whatever it says; a no-wait card may be up for 2 hours while the conversation looks idle, so it takes only a reply that names one of its options (`channel.ReadsAsAnswer`, `channel.Ask.Later`). Other words answer a card asked before it that does hold a turn, else they are an ordinary message to the conversation (which counts as the owner writing there, above). A voice call still asks the card aloud and takes the caller's next words as its answer (`docs/assistant/voice.md`): there the question was just said and the capture lasts one exchange.
- **Told once**: the question stays among the manager's questions until its message went or is queued. An end that could not be told (no conversation to tell) makes the hand-over fail, so it is tried again (`keepAnswer`, `askOnPhone`); the message is kept on the record when the card ends, so a retry says the same. A message that still cannot go 24 hours after the card's expiry is dropped (`askLaterKeep`).
- **An answer needs follow-through** (#18264, #21881): when the turn started by the owner's card answer ends with
  neither a potentially state-changing tool call nor a substantive final assistant reply (for example, no output, a
  runtime placeholder such as `No response requested.` or `(no content)`, read-only calls with no written reply, or a
  failed/cut-off reply), the hub wakes the conversation once with the same answer. A plain-text confirmation (such as
  acknowledging a "no" or "don't add" choice) settles the wake without retrying or escalating. The retry tells the
  Assistant to check the action's current state before acting. If the retry still leaves the answer unhandled, a review
  item in Needs you names the conversation, the original question, the owner's answer, why it was flagged, what to do
  next, and a link back to the conversation when configured. A forwarded permission or question uses its original
  pending card as the source of truth. If it is still pending after two delivered turns, the hub passes it up to the
  next reviewer or makes that same card answerable in the app. Delivery retries use the same ID and do not use up a
  follow-through attempt.
- **Restart**: the card as raised is kept in the assistant's settings (`assistant.ask_later`, written before the card goes up; removed once the conversation was told; no new table). The interaction history keeps a resumable card pending across a restart (`ExpireStaleInteractions`), and the next manager reads the records back with its first snapshot and reports the same card id, so the queue claims the card again without a second push (`waitOwnedQuestion`), or replays the end it came to meanwhile. A card whose time ran out while no manager ran is ended as an expiry (to-do, message). So the conversation is never left waiting for an answer that cannot come.
- **At most 20** such questions are out at once (`askLaterMax`); one more is refused and the tool says so.
- **Who uses it**: the assistant directory's instructions (`prompts/assistant/claude_md.md`) tell every conversation (the main one, leaders, the background supervisor, scheduled-task conversations and the others) to pass `wait: false` for anything that does not gate the very next step, and to keep the default for a confirmation the same turn needs (approving a message before it is sent). Until #7392 only the main conversation was told so, and the others always waited: a question in a leader conversation held its turn for up to 2 hours, with every message other conversations sent it waiting behind that turn. The tool result and the message that ends the card say all a conversation needs ("asked, the answer comes later as a message"), so the instructions now say it once for all of them. Codex and runtime assistants get the same tool and the same message.
- **A message waits behind a waiting question** (#7392, `assistant/ask_release.go`): a question asked with the default holds its turn, so whatever else is sent to the conversation meanwhile waits in its relay queue: a message from another conversation (`conversation_send`), a supervision message, a task's notice, the answer to an earlier question. The owner writing there takes the question back ("Ask on the phone" above); a message from anywhere else does not, since the owner did not answer. The question lets go of the turn instead, once it has been up for `askReleaseAfter` (2 minutes, about as long as a system message waits while the owner talks in a conversation, "Messages from the system wait for the owner"), so a confirmation answered in a minute or two keeps its turn. Letting go makes it a question asked without waiting in place: its record is kept (`assistant.ask_later`) and its card marked resumable on the queue and in the interaction history (`db.MarkInteractionResumable`), then the call returns (`prompts/agents/question_released.md`: the card stays up and is not asked again, end the turn, the answer comes as a new message) and the queued message goes in when the turn ends. The card is the same one: same id, expiry and deadline, no second push; the hub is shown it again as resumable, so the channels and the update treat it as one asked without waiting. From then on everything in this section applies to it. It stays as it was, and the message waits behind the turn as before, when it was answered or taken back meanwhile, when 20 such questions are out already, or when its card can't be kept across a restart (the history does not have it as pending). Only the conversation's own `ask_user` lets go; a confirmation card another tool waits on (a to-do change, `persona_settings`) keeps its call.
- **Nobody reviewed an internal question**: once it is back in the owner's app (its hold ended, its reviewer takes no messages, or there is none) nothing rings for it, so a call waiting on it lets go of its turn at once, the same way (`releaseUnreviewed`). One that cannot be kept, with the most questions already out or the store failing, ends unanswered instead. A reviewer that is only busy or offline has it for its hold first, 5 minutes at most.
- **Clients**: no change. The card is an ordinary question card; the tool call shows its questions without picks, as an unanswered one does; the message appears in the conversation as the late answer of a question's to-do does.

## Interjecting while it answers (#3278)

A message sent while a Claude chat is still answering is written to the running `claude -p`, and Claude Code takes it up only at the next
tool boundary: behind a long foreground command (a download without a timeout, a wait loop) the user waits minutes for any reaction. Codex
merges such a message into the turn with `turn/steer` ("Codex" below); a Claude in a terminal pane has Send Now (#1097).

- **Follow-up messages** uses one preference for Assistant and Agents. People can let the current reply finish
  (**Queue**, the default) or ask to change course immediately (**Steer**). The setting is `interject_background`
  on `GET/PUT /api/v1/assistant`, stored as `assistant.interject_background` and initially false. The manager applies
  it to Assistant sends. Agent clients express the same preference or a one-message override with `steer` on
  `session.send` ([protocol.md](../protocol/protocol.md) "Follow-up delivery"). In a Codex Assistant chat, omitting
  the field preserves the existing mid-turn merge. Explicit `false` queues the message instead.
- **While replying**, Codex can merge input into the running turn and Antigravity can steer an unchanged-option
  follow-up. The Assistant companion also receives a short context note while working. Ordinary Agent messages
  carry no Assistant note. Claude Code 2.1.139+ can move foreground work into the background. On other engines,
  immediate delivery can stop the current work. The node waits for it to stop before sending the follow-up once.
  If it cannot confirm the stop within three seconds, the message remains unsent and the user can retry.
- **Waiting for a decision** takes precedence. A follow-up stays on the normal queue path while a question,
  approval, switch or compaction is pending. **Send now** on an already queued item (`session.queue.send_now`)
  remains a separate action.
- **Background work holding Antigravity's request** (#32474): when agy's turn is over but a background command keeps
  its request open, a message with other options cannot join it. The refusal says `reason: background_tasks` and the
  node lists the tasks. A Persona message is then kept by the hub and offers **Stop background tasks and send**; a
  queued one's Send now asks first, and `stop_background: true` ends the held request and sends the queue's head as a
  new turn.
  A model alone does not keep a message out for good, because the work may never end. The manager sends an existing
  conversation its own execution (#41500), so a supervision delivery names the model in effect rather than a borrowed
  one; supervision remains a source identity (`message_source`) for cancellation, recovery and policy, not a model
  override. A message whose model differs is refused first, and goes in on the model in effect at its first try after
  the request has been held for 5 minutes (`modelYieldMs`), whatever its source. The message's own text does not change.
  Permission mode, guest and inbox scope, account, environment and rules never yield. While background work holds the
  request, and for a message that joins on another model, the check is strict: one that names no account is for the
  default one, and none goes in while a permission change is on its way. An orchestrator the message names never yields
  either; one that names none goes in under the request's roles.
- **A round the owner did not start is always preempted** (#4926, `assistant/owner_preempt.go`). The default in one sentence:
  Persona answers you first when you write into a round you did not start. On a round of the background supervisor
  ([unified-entry.md](unified-entry.md) "Each round starts clean"), your message first waits for the round's turn to end, up to
  30 seconds, so it goes in with every tool; only past that is the running command moved to the background. The owner's own message (typed in an app, sent through a
  channel, or a view action's) carries `interject_background: true` whatever the switch says while the conversation is on a round
  started by a supervision message, a scheduled task or follow-up, another conversation's message (`conversation_send` /
  `conversation_new`) or a task's notice. Persona continuing the owner's own work (a usage-limit reset, a wake for what it waits on)
  is not such a round, as under "Background rounds", and neither is a message the manager writes for itself (a channel's "answer
  again"). This case has no switch of its own. Work moved to the background reports when it finishes.
  - **The mark.** The manager keeps one mark per conversation, in memory, for the message that started the round it is on. It is
    set when a background message goes into a conversation the last session list did not show working, and it lasts as long as the
    round: every message of the owner's during it preempts, and a message that failed to go out uses nothing up. It ends when a
    session list shows the conversation stopped (idle, done or interrupted), or when another message of the manager's starts a round
    there. A mark no list shows working within 1 minute is dropped (a round that never ran, or ended between two lists), and one no
    list ever ends is forgotten after 24 hours.
  - **A background message into a working conversation** joins the round in flight, whose starter stands. If Claude has no tool
    boundary left to take it in at, it runs as a turn of its own once that round ends: the manager remembers the message and makes
    it the mark when a list shows the round ended, and drops it again if the conversation stays stopped for 1 minute or the owner
    speaks first (their message starts the round).
  - **The answer is the owner's.** The supervision push hold is released (`UserSpoke`) and the answer pushes and mirrors as
    "A user message absorbed mid-turn" says. Whether a command still runs is the node's check below.
  - **Limits.** After a manager restart the switch decides until the next background round. A round woken by a background task's
    report belongs to nobody's message: the switch decides. When one turn ends and the next starts between two session lists, the
    manager sees one round: a waiting background message's turn is then not marked, and a marked round's mark covers the turn that
    follows it. Codex needs none of this: `turn/steer` merges the message.
- **Node** (`node/assistant/send_claude.go`, `node/assistant/interject.go`): when such a message reaches a chat that is busy, runs Claude on the CLI (not a runtime) and
  whose `system/init` named `claude_code_version` 2.1.139 or later, the message gets `prompts/assistant/interject.md`
  after its live snapshot, and once it is written the node sends the control request `{"subtype":"background_tasks"}` (Ctrl+B: every
  in-flight foreground Bash command and subagent goes on in the background). The model then reads the message right after the tool that
  was running returns; the backgrounded work reports back as a task notification, as `run_in_background` does. 2.1.139 is the first
  release whose control protocol has `background_tasks`.
- **After delivery**, backgrounding is best effort. A refused request is logged and the message waits for the next
  tool boundary. With an older or unknown version, Steer sends an `interrupt` control before the message and waits
  for the turn result. A refusal or timeout leaves the message unsent. An idle chat is unaffected.
- **The note goes with every mid-turn message** (#4883): whatever the switch and the version, a message that reaches a busy Claude on
  the CLI (`midTurn`) carries `prompts/assistant/interject.md`. It asks the model, before its next tool call, for one sentence in the
  user's language on what it is doing and how long it will take or what it waits for, then to answer the message; the sentence about
  work moved to the background is there only when it was. Without it an owner's "what happened?" got six minutes of tool calls and no
  word. Tests: `TestAssistantInterjectOffOrOldClaude`, `TestInterjectNote` (`node/assistant_interject_test.go`).
- **A model recovery's resend is no interjection** (#10178): the bounded recovery's resend (`prompts/assistant/model_retry`) finds the
  chat busy because the recovery holds the failed turn, but nobody sent it mid-turn: it carries neither the note nor the
  `background_tasks` request. Test: `TestAssistantRecoveryResendIsNoInterjection` (`node/assistant_recovery_test.go`).

## Interactive Claude Code (#10058)

Claude assistant conversations run `claude -p`, which Claude Code reports with entrypoint `sdk-cli`. People report that on a
Claude subscription such runs use the 5-hour window faster than the same work in interactive Claude Code (about 1.7–2.9×;
anthropics/claude-code#97074). Anthropic documents no such weighting, so this is an observation, not a rule.

- **Switch**: `claude_interactive` in the assistant's settings (`GET/PUT /api/v1/assistant`, `persona_settings` key
  `assistant.claude_interactive`), **off by default**. While it is on the manager adds `claude_interactive: true` to every
  `assistant.send`, `assistant.warm` and `session.send` it sends or fills in (`SendParams`); the node's `modelExecution.Interactive`
  stays with a message that picks no model (a supervision message, a relay: it runs on what the conversation ran) and
  is part of the execution fingerprint, so an idle conversation resumes in the other kind of process with its next message and a
  busy one finishes its turn first.
- **Risk, said where it is turned on**: Persona then drives a program made for a person. Anthropic may read that as a different
  kind of use than it is, and an account restriction is possible; another project declined the same backend for that reason
  (yetone/magpie#707). Nothing disguises what runs: no `CLAUDE_CODE_ENTRYPOINT`, no changed headers or config files. The process
  is interactive Claude Code (entrypoint `cli`), started by Persona.
- **How** (`node/assistant/tui/*.go`): the conversation's process is `personad assistant-tui`. Its first stdin line is its spec:
  the launcher command with the same flags (`--append-system-prompt`, `--settings`, `--plugin-dir`, `--mcp-config`, `--allowedTools`,
  `--tools`, `--model`, `--session-id` / `--resume`), less the print-only ones, plus `--permission-mode` and `--effort`; and the
  print-mode command. It runs the interactive one in a tmux server on a private socket, attached through a pseudo-terminal of its
  own with `destroy-unattached`, so Claude Code ends with the bridge however it ends. The server runs in the foreground
  (`tmux -D`, tmux 3.2 or later) as the bridge's child, its session created with `-N` so no other server can take it, so Claude Code, its MCP server and its hooks descend from the
  process the node runs for the conversation, as claude -p's do: the node takes the MCP server for the assistant's by
  that (`mcpAssistantOf`), and under a daemonized server the main conversation got an Agent's four tools. The pane gets
  the `PWD` claude -p gets (the node's, usually none), not the folder as tmux was given it: Claude Code takes its working
  directory from `PWD`, and a symlinked home's other spelling became a second working directory; the print-mode fallback
  gets the node's environment for the same reason. The pane runs a script in the bridge's
  private directory that holds the command: tmux takes at most 16 KB for a new session's command and refuses more ("command too
  long"), and an assistant's start, with its system prompt and tool rules, is often longer. It answers the start-up screens a terminal
  start answers (`claudeready.go`: the folder's trust, first-run screens, the Bypass Permissions confirmation of a start that asked
  for bypass, a guide), then speaks the stream-json `claude -p` speaks: a message is pasted (bracketed) and submitted once the
  input box takes it; `tui_submit_confirm` (on by default) then waits about three seconds and requires both the box to clear and
  the transcript to take the prompt, re-sending Enter only (never re-pasting) up to three times when the draft is still ours;
  exhaustion or a signal disagreement marks the message undelivered instead of leaving the turn spinning, and `false` restores
  the legacy box-only check. The transcript becomes `system/init` as a turn starts, a `stream_event` per assistant message (usage, model,
  its text), `compact_boundary`, and `result` at `turn_duration` or an interruption; running background work is read off the mode
  line (`background_tasks_changed`). A turn the screen shows over without a line ending it (a local command such as `/compact`)
  ends after 15 quiet seconds. An `interrupt` control request is Esc and `background_tasks` is Ctrl+B, as in a terminal; the apps' Stop
  still ends the process, as it does for claude -p (background tasks included), and the next message resumes the conversation.
- **What changes**: live text arrives a content block at a time (an interactive Claude Code writes no partial messages); a long
  message (any message with its live snapshot) reaches the model inside Claude Code's own `<pasted_content>` wrapper, as a long
  message typed into an Agent's terminal does (the transcript readers drop it); an image is saved to a private file and the
  message names its path; Claude Code's tmux variables are unset in the pane, so it is never taken for an Agent in tmux; queue-strip "Send now" answers with an
  error, and a queued message can be taken back only before the bridge starts typing it (below); permission mode and effort are start flags, so changing one resumes the conversation in a new process (as
  `bypassPermissions` always has; a busy one finishes its turn first). Guests, meeting rooms, supervision rounds (`--resume-session-at`
  is print-only), plan mode, warm spares (none is warmed while the switch is on) and Codex keep running as before.
- **Taking a waiting message back** (`tuisubmit/input_withdraw.go`): the bridge types one message at a time, so later ones wait in
  it. It prints `{"type":"persona_input_waiting","waiting":[ids],"withdrawn":id}` as that changes, and the row lists the owner's
  as `capabilities.queue_withdraw` with `queue_edit: false`. A withdrawal names one `client_msg_id`; it and the start of typing
  share one lock, and its accepted file is deleted and it is settled as cancelled before the answer, so no later process
  replays it; a file that cannot be deleted refuses the withdrawal. From the
  first keystroke on the answer is `queue_taken`: Claude Code's own queue names no message, and Persona does not pull the whole
  queue back and paste it again. The message that started the turn, a replay an earlier process left and a message to a bridge
  older than this are never offered.
- **Starts no message makes**: the manager also answers `claude_interactive` on `assistant.model`, so a process the node starts
  by itself (compacting a stopped conversation, resending what lost background tasks were doing after a restart) runs in the
  same kind of Claude Code as a send would start, and the next message does not restart it into the other kind.
- **A message that cannot be typed is never dropped quietly**: when the bridge cannot type a message (an image that does not
  decode, an input box that takes nothing for 10 minutes), its turn fails with the reason, as a send claude -p could not deliver
  does, and the messages already waiting behind it fail with it instead of reaching Claude Code out of order. Sent while a turn
  runs, it fails that turn as it ends. A control request that comes during the start is answered by the bridge and never reaches
  the print-mode fallback; only messages do.
- **Visible fallback**: when the interactive start fails (no tmux, Claude Code exiting, a start-up screen Persona does not
  answer, no input box within 2 minutes, a Claude Code that keeps no transcript because it was started from inside another Claude
  Code session), the bridge runs the print-mode command in its place and, once it runs, prints
  `{"type":"system","subtype":"persona_tui_fallback","reason":…}` (a command that cannot run gets no notice; the node never takes
  the notice for a start, so a claude -p that exits before printing anything fails the send as it would without the bridge), handing it the messages written meanwhile: nothing is lost. The reason names what ended
  and its last words: the pane's last lines when Claude Code exited, or what the tmux client printed when tmux itself would not
  start (`tmux exited before Claude Code was ready (status 1): command too long`). The node logs it, the
  conversation's execution report (`assistant.execution`; for the main chat Settings › Assistant › Runs on shows "Main chat runs
  with: Claude Code (print mode)" and the reason under it) carries `mode: "print"` with the reason in `mode_note`, and new starts on
  that node stay in print mode for 10 minutes before trying again. A process running as asked reports `mode: "interactive"`
  ("Claude Code (interactive)"); with the switch off `mode` is absent. Windows never tries: its conversations run in print mode and
  say so.
- **Web**: Settings › Assistant has the switch under Runs on, its footer saying what it is for and the risk; a hub without the
  setting shows no switch (`AssistantSettings.claude-interactive.test.tsx`). The apps do not show it yet; the assistant's
  `persona_settings` tool changes it from any client.
- Tests: `TestTUITranslatorReadsATranscriptAsStreamJSON`, `TestTUIArgsDropPrintFlagsAndCarryTheStartModes`,
  `TestTUIProcessRestartsForModeAndEffort` (`node/assistant/tui/owner_test.go`),
  `TestInteractiveStartGoesThroughTheBridgeAndItsFallbackIsVisible`,
  `TestPrintModeStartNeverRunsTheBridge`, `TestCompactingAStoppedConversationKeepsInteractive`,
  `TestFallbackThatDiesIsAFailedStart`, `TestAMessageWithNoModelPickKeepsInteractive`,
  `TestInteractiveClaudeCodeDescendsFromTheBridge`, `TestInteractiveQueueWithdrawsOneMessageByID`
  (`node/assistant_tui_entry_test.go`), `TestBridgeFallsBackToPrintModeVisibly`, `TestUndeliveredMessagesFailTheirTurn`,
  `TestFallbackForwardsOnlyMessages`, `TestFallbackThatCannotRunSaysNothing`, `TestALongInteractiveCommandStartsInTmux`,
  `TestATmuxThatRefusesToStartSaysWhy`, `TestTheInteractivePaneGetsThePrintModePWD`, `TestFallbackGetsThePrintModePWD`
  (`node/assistant/tui/bridge_test.go`), `TestTUIControlWithdrawsAndRejects` (`node/assistant/tui/control_test.go`),
  `TestTUIScriptQuotesEveryArgument`, `TestWithdrawnInputIsNeverTyped`, `TestWithdrawnInputIsNotReplayed`,
  `TestInputBeingTypedCannotBeWithdrawn`, `TestWithdrawRacesTyping` (`tuisubmit/input_withdraw_test.go`),
  `TestSendParamsClaudeInteractive`, `TestClaudeInteractiveSetting` (`assistant/claude_interactive_test.go`).

## Next-message suggestions (#4644)

The strip over an empty composer (#2978) reads `Session.suggestion`. Click or Tab fills the composer. The arrow sends a suggestion eligible for direct send. The manager considers these sources in order (`server/internal/assistant/suggestnext/suggest_next.go`).

- **An Agent's explicit offer** (#11874). A completed final work report can supply one optional `next` reply. It is available even if the owner opens the chat after the turn ends. The turn stays done and the owner decides whether to answer. A new message or turn spends the offer. Blocked or unfinished reports, pending decisions, quoted examples and free-form questions do not produce this suggestion.

- **Claude Code in a terminal** keeps the suggestion Claude Code draws in its own input box, read off the screen by the node
  (`server/internal/node/suggestion.go`). The manager never calls a model for such a session.
- **Every other chat** (Persona's own conversations, Codex and the other runtimes, a Claude session with no terminal) uses a native
  cache-reusing engine prediction when available, or falls back to the `suggest.next` model purpose (Model configuration, under
  information processing; it follows that category's model, like chat titles), while the switch is on.

Rules for next-message suggestions:

- **Switch**: `next_suggestions` in the assistant's settings (`GET/PUT /api/v1/assistant`, Settings › Persona on the web and Settings ›
  Assistant on iOS/iPadOS and Android), **on by default** (unset/`nil` evaluates to `true`; explicit `false` turns suggestions off). A
  native client keeps the value nil and hides the row when an older hub omits the field.
  Default in one sentence: watched chats get next-message suggestions after completed human turns until you turn the switch off. Claude
  Code's own terminal suggestion (`promptSuggestionEnabled`) is untouched by it.
- **When**: once per turn, when a human-initiated turn ends well (working to done or idle in the node's list) and an app has the chat open
  at that moment (the hub watches the session for it: `Devices.Watched`). Every app with the chat open shows the same one. A new turn or a
  message going in drops it and cancels a call still on its way. Failed turns (a turn error), interrupted turns, subagents, scheduled runs,
  and background wake / supervision / relay rounds get none.
- **What the fallback model reads**: at most the last 8 visible human/assistant text messages (stripping `<persona-context>` snapshots and
  background rounds), 12,000 characters in all, oldest first, plus concise sanitized latest-turn work signals (changed file names, failed
  command/tool error lines, and remaining unfinished plan items; `prompts/tools/next_message_input.md`). No raw logs, thinking, images, or
  background wake notices. The call is a plain completion with no tools, MCP or memory.
- **Nothing sensible, nothing shown**: `NONE`, an empty answer, more than one line or more than 200 characters shows nothing; there is no
  stand-in and no retry.
- **Risky suggestions** (all sources): one that names a command, a path, a link, a secret-looking string or one of the risky actions
  of the Agents' safety boundary (`riskyWords`: delete, push, deploy, send…) carries `suggestion_risky: true`. The apps fill it in but
  show no one-tap send.
- **Clients**: the web, iOS/iPadOS and Android show the strip in Agent and assistant conversations, the main Persona conversation included,
  through their existing shared composer. A risky one has no one-tap send: iOS/iPadOS retains tap / Fill In and the preview but omits
  Send Now, the VoiceOver direct-send action and its long-press-send hint; Android retains tap-to-fill but omits its long-press menu and
  direct-send accessibility action. Filling never sends, and the ordinary composer Send remains available after review. Non-risky actions
  are unchanged; Android treats an absent `suggestion_risky` as safe and keeps retained suggestion text and its risk from the same row.

## Side chats

Choose **Ask on the side…** in the main chat, a direction lead's chat or an ordinary chat. The side session
answers in its own panel. Opening it leaves the original turn, transcript, compaction, follow-ups and unread counts
untouched. Messages stay in the side session unless the owner uses **Send to main chat** or the side assistant
[explicitly relays a handover](../protocol/protocol.md#assistant-side-chats-assistant_aside) to its source.

- **Same permissions, read-only by default.** A side inherits its source's launcher, model, effort, configuration
  directory and permission mode. Claude uses the same built-ins and configured MCP servers; Codex uses the same
  approval and sandbox settings; an Antigravity runtime side keeps the source's launcher, model, effort and permission
  mode. The prompt in `prompts/assistant/aside.md` asks the model to read, search and answer unless the user
  explicitly requests an action in the side chat. Copied instructions remain context.
- **One supervisor.** Persona tool discovery and execution use the source conversation's authority recorded in
  `origin_ref` (`aside_policy.go`), including its tool visibility restrictions. Task origins, Agent answers and
  Persona approval cards therefore belong to the source. The side never becomes a second supervisor. An unreadable
  origin book or invalid source refuses the call until recovery. A live permission proof remains bound to the exact
  call when attributed to the source.
- **Not beside a visitor's chat.** A side chat reads the owner's context, so none opens beside a conversation in a
  private-chat visitor's tree, or one whose tree cannot be told yet (409 `aside_unsupported`, "Guest conversations"),
  and a side chat of one is not promoted; one already open reads as its source does.
- **Separate history.** Questions, tool calls and replies stay in the side. **Send to main chat** puts a selected reply
  in the source's composer for the owner to send. Explicitly dispatched tasks may produce their ordinary supervision
  notices in the source, without copying the side's transcript there. A task brief retains the actual request and
  message link from the side while the source remains its owner and supervisor.
- **Roles and availability.** A side is never main and does not follow future changes to the main model setting.
  It cannot open another side, and Inbox chats, background supervisors, scheduled-task conversations, guests and
  meeting rooms cannot open one. Space conversations may open sides. `conversation_send` cannot target a side;
  `conversations_list` leaves sides out, and a side's finished turns are not pushed.
- **Engines.** Claude chats copy completed turns; Codex, and an Antigravity (`agy`) conversation whose runtime declares
  `caps.assistant`, start a new conversation with a source record and inherited execution settings. Other runtime
  engines retain their existing unsupported response.
- **Cost.** Side questions are separate model turns. Context size and provider caching determine their cost.

## Main chat, knowledge base, and context flow

Prompts live in `server/internal/prompts/assistant/` (`docs/assistant/prompts.md`): CLAUDE.md is `claude_md.md`, snapshots `snapshot.md` (main-chat sentence in `context.md`), due-task messages `task_run.md`, default morning briefing / evening review `routine_*.md`.


- **Main chat**: the first chat becomes main chat (assistant settings `assistant.main`), opened by default in Assistant. Snapshot begins "This is the main chat"; prompts require continuing prior work.
  node offline lists only the latest 80 sessions within 7 days; on a busy machine, a main chat quiet for two days was crowded out, removing "Main chat" from the sidebar (2026-11-01).
  The assistant reports these sessions in profile `keep`; its device layer (hub before 2026-11-04) supplies `node.configure` with `keep_sessions` on node connection and changes, listing them regardless of age.
  Handoffs from other pages (Agents long-press "Hand to Persona", knowledge "Ask Persona") enter main chat as `<persona-context>`.
- **Knowledge base** (`docs/assistant/knowledge.md`): `kb_search` / `kb_list` / `kb_get` / `kb_update`; snapshots include key projects / chats; prompts require writing conclusions back
  (project progress to timelines, code directories to `dirs` for Agent-project matching, read project profiles before dispatch).
- **AI twin**: item-processing prompts include the chat and its top 3 project profiles; afterward write new conclusions back to projects.
- Assistant and AI twin default launchers: `assistant.launcher` / `inbox.agent.launcher` in the manager's `manager.json` (local specifics in `CLAUDE.local.md`).
- The launcher in Settings › Model Configuration › Main chat (stored `model_config.assistant`, legacy settings `assistant.launcher` compatible; removed from Settings › Assistant since #1291) controls main and new chats: used for hub main-chat sends and when the App doesn't specify a launcher.
  If node sees a mismatch with the running process, it uses the new launcher with `--resume` on the same chat (fixed 2026-11-01: previously only new chats changed, main chat retained the initial launcher,
  appearing ineffective). Every main-chat message follows this setting, not the previous turn's launcher: #1355 briefly preserved the running launcher, so a follow-up changing it prevented returning (#1518).
  But a chat can resume only with its original Agent type. If settings select another type (Codex main chat → Claude launcher, vice versa, or into / out of a runtime), node uses the chat's launcher; if its remembered launcher is also the wrong type (overwritten by a failed start), use same-type `claude` / `codex`, ignoring the hub model for this message (`assistantResumeLauncher` in `node/assistant_agent.go`).
  Previously node rejected only while the process lived, then tried `claude --resume <thread>` for exited Codex threads: every message returned `No conversation found`, main chat showed "Session ended", messages stayed "Couldn't confirm delivery" (2026-11-05). To change Agent type, create a new main chat.
  That swap covers the setting only. A launcher of the other kind *picked* for a message (the web chip, the iOS Launcher menu) is refused before anything is sent: `409 launcher_other_kind` with `conversation_agent`, `launcher`, `launcher_agent` and `delivered: "none"` in the body, and a localized message saying the conversation can't change its agent. Before that, the node ran the message on the conversation's own launcher while the app kept showing the pick, and a model picked with it was remembered under a launcher that never ran it (#4662). The manager checks this in `sendModel` (`assistant/models/launcher_kind.go`) only when both the conversation's `agent` and the launcher's kind are `claude` or `codex`; a runtime, a conversation the machine doesn't list yet, or a launcher list that can't be read lets the message go as before.
  `schedule_followup` returns to the original chat using the same rules (main chat follows settings, other chats keep their own), not the Agents category (`sendModel` in `assistant/start.go`, hub asks `assistant.send_params`). Scheduled-task chats (morning briefing, etc.) also use the "Main chat" category, following settings per message and follow-up (#1544). The top-bar "Launcher" menu changes only this chat's next message; opening a launcher also allows selecting a model from its model list (the `/model` list),
  sent as message `model`, which hub uses for the execution fingerprint and node process restart; unselected means the launcher default.
  The menu (`?purpose=assistant`) and the check before each message list and accept only launchers that can run the assistant: both use `assistantLaunchers` (`modelProviderCompatible` in `assistant/models/models_edit.go`; the check is `Component.MainChatFit` in `assistant/models/launcher_mainchat.go`).
  A Persona-managed Codex launcher counts like the computer's own Codex since #12569.
  A runtime's launcher counts only when it says `assistant`. A Paseo provider is no shell command, so it would fail every message with "launcher missing".
  A message that picks such a launcher is refused with the reason. A chat left on one moves to the main chat's launcher, and the web chips drop a stale pick and say so.
  When the main chat's configured launcher itself can't run there (gone from the computer, or not one for the assistant), it gives way only to a launcher of the same agent kind (`finishMainChatModel`, #4659): for Claude, plain `claude` first when the computer reported Claude Code and the user did not hide it, then the main chat's list in order; never Codex for Claude or the other way round. A launcher whose latest health check failed (signed out, out of quota) is skipped. The configured model stays when the substitute's model list has it. With no such launcher the message is refused (`assistant-start.launcher_no_substitute`), pointing to Model configuration › Main chat; a conversation on a launcher of its own is pointed to its model panel instead (`assistant-start.launcher_no_substitute_own`), as changing the default does not move it. A hidden launcher is not gone: the configuration that names it keeps running it.
- **Don't switch while busy** (#1554): while a process answers or has background tasks, changed launcher / model messages still go to that running process (session state records the actual one);
  restart with the new selection on the first idle message. Previously it rejected with "Model configuration changed; wait until the current task ends", trapping users when the assistant kept creating background tasks.
  node's post-restart "Background tasks were lost" message also first asks hub (`assistant.model`, forwarded to assistant `assistant.send_params`, same as phone sends), not starting from the session's last model.

## Permission mode and effort changes (2026-11-06, #5947)

For a running Claude conversation, the node matches each `set_permission_mode` or `apply_flag_settings` request to its
`control_response.request_id`. Writing the request to stdin does not mean Claude accepted it: `session.modes` waits for
the matching response before confirming the change. The same check runs before sending a message when a new or resumed
process needs its settings restored.

- Accepted fields update the process, the session list, and the persisted conversation settings. If a request changes
  both mode and effort, they are applied in that order; a successful mode change remains applied if effort is refused.
- A refused field returns to its previous value. The HTTP request fails with `409` and code `assistant_control_failed`,
  with a localized explanation containing Claude's original reason and the original reason in `detail`. Existing clients
  show the failure and restore their optimistic selection; no configuration is needed. An environment override such as
  `CLAUDE_CODE_EFFORT_LEVEL` or a model that cannot use the requested effort can cause a refusal.
- Unknown or duplicate response IDs cannot confirm another change. A process exit, a failed write, or an unconfirmed
  request also reports failure instead of claiming that the setting was applied.
  If the outcome is uncertain, the node stops the child process so a late acknowledgment cannot leave it running with
  a setting the app reported as failed; the next message resumes the conversation with its recorded settings.
- Settings chosen while the conversation has no running process are kept for its next start. The existing
  `bypassPermissions` restart rule remains: a process not started with it cannot switch to it through a control request;
  a busy process finishes its work before the restart. Ultracode remains available only in Agent sessions.

## Explicit skill mentions (Web only, #5357)

The Web assistant's existing mention menu reads `GET /api/v1/assistant/skills?machine_id=…&session_id=…&launcher=…`.
The owning manager resolves the conversation and effective model/launcher, supplies its own assistant directory and
identity, and asks that computer's `skills.list` in catalog mode. Client `cwd`, profile and file paths are not accepted
by this endpoint. Foreign/non-assistant sessions, guest chats and external runtimes without an inventory contract
cannot expose a supported catalog. The legacy `GET /skills` and non-catalog `skills.list` remain unchanged.

Codex uses the selected launcher's real app-server `skills/list` (`cwds`, `forceReload`), reusing its live connection
when possible or initializing a short-lived connection without a thread/model. This preserves launcher wrappers and
their configuration instead of guessing from `~/.persona/skills`. Persona's prepared `.claude/skills` extra root is
the same as normal Codex startup. Enabled entries with real regular instruction files are accepted; discovery errors
mark the inventory incomplete. At send time the resolved file becomes a typed `skill` input in `turn/start` or
`turn/steer`, alongside the unchanged reference text.

Claude resolves the same effective profile as `admitAssistant`, then reads only immediate skill directories under
that profile's `skills` and the working directory's ancestor `.claude/skills` roots (at most 64 ancestors, 512 entries,
16 KiB frontmatter per file). Names/descriptions are data, not executed YAML or shell substitutions; bodies are not
read for the menu. `user-invocable: false` and local `skillOverrides: off` are respected.
Nonempty `user-invocable` scalar forms other than `true` are conservatively omitted by this bounded parser.
Known strict-plugin policy or `Skill` deny/ask rules refuse this adapter rather than work around native
customization/approval gates.
The launcher's existing `--settings` file or inline object is checked through the same settings reader as startup;
its values are never returned in the catalog or diagnostics.
The administrator's settings files are read and checked the same way (#9862): `managed-settings.json` and the `*.json`
drop-ins in `managed-settings.d` (hidden files skipped) under `/Library/Application Support/ClaudeCode`,
`/etc/claude-code` and `%ProgramFiles%\ClaudeCode`, each system's in Claude Code's merge order (the file, then the
drop-ins alphabetically). They apply last, so a managed `skillOverrides: off` cannot be turned back on by the profile,
project or launcher settings. Besides `strictPluginOnlyCustomization` and `Skill` deny/ask rules, a managed
`policyHelper` refuses too: its output would replace these files, and the node never runs it. A managed file that is
missing is skipped; one that cannot be read or parsed refuses. A file with only unrelated keys (for example only
`hooks`) leaves the menu listed. The profile's server-policy cache (`remote-settings.json`) still refuses by presence
alone: it may carry credentials and is never read. MDM configuration profiles and the Windows registry are not checked.
This bounded adapter deliberately does **not** claim to enumerate plugin, bundled or remote skills.
It sends an explicit, server-resolved exact-file reading instruction under existing permissions rather than a native
slash command, which could resolve a same-name skill elsewhere or apply frontmatter tool/permission overrides.

References are hashes of assistant, computer, working directory, launcher/runtime/profile and skill identity.
The manager and execution node revalidate selected identities against the current environment. Paths never come
from a client, and names never serve as fallback lookup keys. Deleted or changed-environment selections return
`skill_unavailable`, `delivered: none`, `retryable: false`; ordinary text does not query the catalog. Skill bodies
remain subject to existing runtime permissions and higher-priority instructions.

Offline contracts: `server/internal/assistant/skill_mentions_test.go`,
`server/internal/node/localext/catalog_test.go`, `server/internal/assistantskills/references_test.go`,
and `web/src/views/chat/MentionSkill.test.tsx`. Opt-in real runtime checks:
`node scripts/test/skill-runtime-smoke.mjs codex` (actual inventory, no model),
`node scripts/test/skill-runtime-smoke.mjs codex --model`, and
`node scripts/test/skill-runtime-smoke.mjs claude --model`. Model runs use disposable read-only-request fixtures and
existing authentication; optional `--model-id <existing-model-id>` selects a model for this invocation only.
Claude also accepts `--settings <current-profile-settings-file>` without copying its contents or changing the default.
Its Go test bridge uses production catalog, opaque-reference validation and instruction rendering against the
current profile (`CLAUDE_CONFIG_DIR`, or Claude's unset/default profile), explicitly keeping the catalog partial.
It confirms an explicit model override against the runtime's initialization event, then requires an actual
exact-file `Read`/successful tool-result pair and the random marker stored only in
the disposable instruction body, not merely a successful chat reply. Go must be installed for that bridge.
Output is allowlisted; arbitrary replies, catalogs and credentials are not printed. A successful runtime
smoke is not a production Web-to-hub end-to-end test. Synthetic browser fixture:
`PORT=25357 python3 scripts/mock/skill_mentions.py`.

Inspected browser captures used only that fictional fixture, not the requester's reference image or account data
(covering light, dark, narrow large-text light/dark, selected, loading, unavailable, and partial states; the historical
review PNGs were removed from the repository under the screenshots-in-PR rule, #44845).
These demonstrated rendered interaction, not production connectivity or model execution.

Runtime contracts were checked against the official
[Codex app-server skills documentation](https://developers.openai.com/codex/app-server/#skills) and
[Claude skills documentation](https://code.claude.com/docs/en/skills).
No native client feature or build was part of the Web change.

**iPhone and iPad** (#6171) read the same endpoints (an Agent's `GET /api/v1/sessions/{mid}/{sid}/skills`, Persona's
`GET /api/v1/assistant/skills`, the new conversation page with its picked launcher) and send the same block; no hub
change. Their "/" and @ lists are in `docs/apple/ios.md` ("Skills in the / and @ lists").

## Workspace mentions (2026-11-06, #5594)

In the assistant's composer (web, and the iPhone/iPad shell composer's `ComposerMentionMenu` on #2599), `@` also lists **workspaces**: the discovered workspaces of `GET /api/v1/workspaces` (host spaces, current session folders and folders bound on the workspace board, on every computer; see [workspace-board.md](../web/workspace-board.md), "Workspaces and status"). The list is read each time the menu opens, works whether or not the board is turned on, shows one row per computer and folder, and leaves out host spaces without a folder. Agents' composers don't offer it: an Agent already works in one folder. On iOS the rows follow the folder's entries and precede sessions, match by title, folder, computer or branch, put title prefixes first and available before unavailable, and cap at eight; Health, visionOS and the frozen native Mac don't offer them. A failed workspace read (including an old hub's 404 or a manager's 503) leaves the other rows unchanged.

- **Picking one** adds a "Workspace" chip. On send it goes in front of the message like a session quote, as `<persona-context kind="workspace" title="…" url="" machine="<machine id>" cwd="<folder>" branch="…">` with a short human-readable body.
- **The manager fills it in** (`assistant/workspace_mention.go`): in `SendParams` for messages to the assistant's conversations and in `POST /api/v1/assistant/conversations` for a new one's first message (guest conversations excepted), each workspace block among the context blocks at the start of the message is replaced by `prompts/assistant/workspace_mention.md`. That block says to use that machine / cwd for `task_plan` and `agent_start` and when answering unless the message says otherwise, and lists the computer (and whether it is offline), folder, branch, the knowledge-base projects for the folder (`ProjectsForWork`) and the latest 5 Agents working in it or below (`sessions.list`, waited on for at most 3 s; the assistant's own conversations left out).
- Blocks further into the message (inside quoted text) are never taken for mentions, and a block naming a computer the hub doesn't know stays as the client wrote it. The transcript keeps the filled-in block, so the chat's context row shows what the assistant was given.
- **Not yet**: the native Mac, Android, and BeautifulUI's separate legacy iOS `PromptComposer` menu. They only need to list the same endpoint and write the same tag; the manager side already handles their messages.

## Pictures in replies (#9473)

A reply that names a picture by address (Markdown `![alt](https://…)`, often what an Agent found on the web) is drawn by the apps from the manager, not from the picture's host: `GET /api/v1/remote-image` (`assistant/remoteimagehttp/remote_image.go` over `server/internal/remoteimage`, feature `remote_images`) fetches it from the open internet only, checks and scales it, and keeps it in `cache/remote-images/` (a cache, at most 512 MiB). The host sees the manager's address and never a device's, and the apps get the size they draw. Limits, refusals and the answer are in `docs/protocol/protocol.md` ("Remote images (#9473)"). The user's own Agents' and assistant's replies load at once; content other people wrote (Inbox, mail, Lark, channels) keeps a tap in the apps, since its pictures may be tracking pixels. On the web, a picture inside a line of text that does not come is tried again and then becomes the gate's retry button (#39424).
The apps draw web addresses only: a picture named by a path on a computer (`![alt](/path/to/chart.png)`) is not drawn there. A channel that sends pictures can send such a file from the assistant directory of a computer whose node the manager starts itself (`images_out` in `docs/extensions/channels.md`, #14462).

## Pitfalls

- Models call ask_user **in parallel** with other tools (measured: ask_user and schedule_followup in the same millisecond), so ask_user can't be the sole "confirm before acting" gate;
  genuinely side-effecting tools (`lark_send`, `mail_send`) request approval themselves in hub.
- By default, don't catch up very late scheduled tasks: after a morning of hub downtime, no noon morning briefing (skip if over 30 minutes late, record only). A daily or cron task may explicitly set `catch_up_window_minutes` to 30–1440 to allow one latest occurrence within that wider window; older occurrences are never replayed.
- Scheduled tasks, follow-ups, and run history count as loaded only after successful database reads. Failures never fall back to the two default tasks; related APIs return 503, tools fail, the scheduler skips the round, and nothing is written;
  retry reading on the next call. Previously failure still marked loading complete, and the next save overwrote real tasks / follow-ups (review finding 2026-11-02, `TestScheduleReadFailureNeverOverwrites`).
- Silent pushes are system-rate-limited and don't reach force-quit Apps; failed wakeups tell the model to ask the user to open the App.
- Snapshots formerly used `--append-system-prompt`, assuming restarts refreshed them. Claude Code resume actually retains the system prompt from the chat's first start (next section),
  so the assistant kept seeing the first day's time / unread state. Now every message carries a snapshot.
- Go zero time `0001-01-01T00:00:00Z` appears in `last_run` / `next_run`; App `Date.realDate` treats it as absent.
- **Unattended runs must not block on approval** (measured 2026-10-30): default assistant permission mode asked phone approval even for `notify_user`, `schedule_followup`;
  nighttime follow-ups and Monitor events stopped there, pushing only "Approval needed". Persona tools are now preallowed (table above).
- **systemd restarting hub (compatibility unit `personad`) kills the whole cgroup**: assistant claude, background commands, and Monitor disappear before node can clean up, so running task lists
  must be persisted continuously (`node_sessions.tasks`), not only on shutdown.
- **Failed process startup swallows messages** (2026-11-05): node wrote a new process's stdin and immediately told hub "sent", while the launcher had already exited (e.g. `personad launch opus: no persona node`),
  losing the message. The App stayed "Delivering", logs only contained a zsh theme-plugin notice with `error`. A first send to a new process now waits for its first output line (up to `assistantStartWait`, 8 seconds):
  early exit reports "<launcher> didn't start; message not delivered: <last stderr lines>", and App shows retryable send failure. No output after 8 seconds counts as started (slow SessionStart hooks).
  The process stores stderr tail with ANSI and blank lines removed (`watchAssistantStderr`).
  Exit before writing formerly returned a pipe error (`send to claude: write |1: file already closed`); now wait for exit and drained stderr, reporting the same "Didn't start (exited after N seconds): …".
  For shell command-not-found (exit 127 / `command not found`, usually Claude Code auto-update reinstall removes `claude` for about 2.5 seconds),
  restart after `assistantStartRetryDelay` (2 seconds), up to `assistantStartRetries` (3), invisibly to users; other startup failures aren't retried (#2581, `docs/lessons/server.md`).
- **Another process replaces node's socket file** (2026-11-05): another node listened on the same path and didn't unlink on exit (`SetUnlinkOnClose(false)`), leaving an unserved socket;
  every `personad launch <Persona-managed launcher>` and hook got `connection refused`. The watchdog once checked only existence; now every 15 seconds it checks ownership (`os.SameFile`),
  dials if different, and recreates only when unanswered (`sockGone`). A responding newer node keeps the socket; don't take it back.
- In Chinese locales, `.hour(.twoDigits(amPM: .omitted))` is 12-hour (17:00 appears "05:00"); always use `AssistantScheduleText.hm` (fixed `HH:mm`), and `AssistantScheduleText.clock` for a daily task's `HH:MM` (#7499).

## Live snapshots and prefix caching

### Per-conversation opening freeze (#42159)

**Audience**: assistant owners (stable low-latency replies across restarts and hub updates) and server maintainers.

Persona renders an assistant conversation's opening content — fixed instructions, supervision policy (including direction notes), tone card, optional router system prompt, the always-loaded tool list and, for Antigravity, the skill list — once per conversation and persists it as a single versioned `opening_freeze` record on the conversation's `node_sessions` state (`server/internal/node/assistant/opening_freeze.go`, `server/internal/db/node_sessions.go`).

- **Shared directory files stay constant**: `assistant.prepare` writes the directory's latest rendered instructions into dot-prefixed `.persona-assistant-prepared-claude.md` and `.persona-assistant-prepared-agents.md`, removes Persona-generated `.claude/rules/persona-assistant-*.md` and `.agents/rules/persona-assistant-*.md` chunks (leaving user-owned rule files untouched), and writes only the short constant `SharedAssistantStub` to shared `CLAUDE.md` and `AGENTS.md`. Updating devices, connectors, phone tools, extensions, or hub prompts can no longer invalidate another conversation's prefix cache or duplicate instructions across shared files and per-session channels.
- **Per-runtime delivery**: Claude receives the frozen system layer via `--append-system-prompt` (switching to `--append-system-prompt-file` above 64 KiB on Unix or 2 KiB on Windows); Codex receives it via `developerInstructions` on both `thread/start` and `thread/resume`; runtimes declaring `caps.supervision_policy` (Antigravity, Kiro, OpenCode, Pi) receive it out of band through `supervision_instructions` (Antigravity spills past 48 KB into `p2/`, `p3/`, ... subdirectories passed via `additionalDirectories`); runtimes without `caps.supervision_policy` receive the frozen fixed instructions via turn context.
- **No instruction-change restarts**: every later send, resume, eviction, process restart, node restart, or hub upgrade restores the saved `opening_freeze` record byte-for-byte. The old `InstructionsDigest` / `InstructionsStale` instruction-change restart check is deleted; only granted-skill `--allowedTools` changes (`NoAskStale`) still trigger a fresh Claude process.
- **Compaction-only replacement & legacy compatibility**: only context compaction (`MarkOpeningCompacted`, triggered by Claude `compact_boundary`, Codex `thread/compacted` / `contextCompaction`, or Antigravity compaction) sets `needs_refresh = true` so the next start, resume, or send replaces the record with the current version and increments its monotonic `revision`. New conversations always start on the current version. Legacy conversations without an `opening_freeze` record continue on existing behavior until their first compaction adopts and freezes revision `1`. Guests and visitors never hold an `opening_freeze` record. Older nodes omitting `opening_freeze` preserve the persisted record on conflict merge.
- **Tools**: the record keeps the first non-empty `tools/list` result and `initialize` instructions the conversation's `personad mcp` sent, as the exact JSON text (`tool_list`, with the catalog digest it was captured at), and every later process answers with those bytes (`server/internal/mcpserver/opening_list.go`, `server/internal/node/mcp_tools_changes.go`). It is fixed with the first message, since nothing reached the model before. Search and calls always use the current catalog: a new or changed tool is found through `persona_tools_search` and called through `persona_tool_call`, and calling a removed tool the list still names returns an error that says so. A list without `persona_tool_call` is not frozen, because a tool added later could not be reached. Supervision rounds, routines, guests, visitors and programs that take the tools unfolded keep their own live lists. The node and the manager authorize every call as before; the frozen list grants nothing.
- **Skills**: Claude Code and Codex keep the first skill list in their own transcript and append later changes as a new message, so nothing is stored for them. Antigravity builds the list into its system prompt again on every turn. For it the record keeps the rendered names, descriptions and paths (`skill_list`), which go out with `supervision_instructions`, and the companion hides the shared directory from agy's own listing for that conversation. `SKILL.md` files stay the live ones and are read on use. Remote Antigravity agents cannot read this computer's files, so no list is recorded for them.
- **No catalog-change restarts**: a send no longer asks for the catalog or replaces a process because it changed, and a conversation with a record gets no `notifications/tools/list_changed`. A process is still replaced when it listed no Persona tools at all (#35070), before the first message, and, if the list differs, on the first idle send after a compaction. When the catalog check of that send fails, the message goes in on the old list and the whole record waits for the next idle send.
- **Immediate rules ride the live snapshot**: rules that must reach an already-running conversation before compaction (tone card edits/removals in both standard and direct contexts, rulebook corrections, and direction-note edits/removals for leaders) are carried in deduplicated `<persona-context>` snapshot sections rather than mutating the frozen opening. Both direction notes (for leaders) and tone cards (once a tone card set exists) emit a fixed cleared notice under the same section heading when emptied so removals override earlier frozen opening content even after a node restart. `.persona-supervision.md` is always kept written and up to date on disk so frozen guided-slim or direct main conversations remain readable if slim/direct instructions are later turned off.

Consecutive supervision messages for one task can reuse decisions in the same live Assistant process.
The manager keeps the full message in the queue. At delivery the node keeps each new card and sends only decisions
appended to the exact list from the last successful turn. If the list is unchanged, a reminder replaces the rows.
The node remembers only the prefix length and digest. A failed or unconfirmed turn, a context reset, an edit
or a removal makes the next message carry the current list in full. Fresh rounds, multiple tasks and older peers
keep full messages. This works independently of `assistant.prompt_context_dedup`, which groups signals within a wakeup.

**Why snapshots can't be in system prompts**: prompt caching matches prefixes. A request consists of system prompt (including tool definitions), project context (CLAUDE.md, memory),
then the whole chat. Any earlier byte change prevents reading the later history cache, requiring recomputation at cache-write price and speed. Assistant processes are reclaimed after 20 idle minutes (the main chat's after `assistant.idle_release_minutes`, "Main chat release time and threshold" below), then restarted with
`--resume`, so only startup-invariant content belongs at the front. Snapshots (time, unread, meetings) always change and must accompany messages at the chat's end.

**Reality is more complicated** (Claude Code 2.1.314 measured on hub machine, same launcher):

- Resumed Claude Code chats **don't use** new `--append-system-prompt`; they retain the system prompt from the first request until compaction (documentation "System prompt flags in
  resumed conversations"; after changing text, the model still answered the first secret phrase and read the whole cache). Old snapshots therefore didn't invalidate cache: they **stayed the first day's snapshot**.
- What really breaks post-restart cache reads is **changed tool definitions**: copy a real 275k-token assistant chat (new session id, temporary directory, same exported Persona definitions),
  then restart; results below. Schema key order doesn't matter; removing one MCP tool rewrites everything. Persona definitions come from prompt files (deployment changes them)
  and phone-reported `phone_*` (the last connected device and its permissions), so node now compares tool lists at each start, logging
  "tools changed since its last start" on changes and cache read / rewrite counts for the first request after startup (`assistant_context.go`, `AssistantLine`).
- Idle over an hour (cache lifetime) always rewrites; only smaller context helps then, see "Compaction" below.

| Main-chat copy (275k tokens) | First token | cache_read | cache_creation |
| --- | --- | --- | --- |
| Cold start (expired cache) | 9.8 s | 0 | 275,373 |
| Restart, unchanged | 7.0 s | 275,327 | 91 |
| Restart, changed `--append-system-prompt` text | 5.2 s | 275,418 | 46 |
| Restart, reordered tool schema keys | 7.7 s | 275,464 | 46 |
| Restart, one MCP tool removed | 8.5 s | 0 | 275,385 |
| `/compact` (warm cache) | 35 s to compact | 275,393 → 3,507 (compacted history) | |
| Cold start after compaction | 5.3 s | 0 | 36,195 |
| Another restart after compaction | 4.1 s | 32,886 | 3,354 |

Pre-change production records (first transcript reply after over 20 minutes idle): the long chat begun 10-28 had five 39–59-minute idle periods on 10-29–10-30 (cache still valid),
with `cache_read` = 0, rewriting 300k–370k tokens and taking 10–320 seconds for the first response segment, while other equally idle runs read cache. Every idle period over an hour rewrote fully, the last 510k tokens.
Current main chat's first message on 11-01 after 46 idle hours: 254k rewritten, 12.6 seconds.

**Implementation**:

- Before each message, node requests a hub snapshot (`assistant.context`, parallel with process startup), compares sections (unindented header plus indented lines) against the last sent snapshot for this chat,
  and sends the changes and time in `<persona-context>` alongside the message (`prompts/assistant/turn_context.md`; readers also recognize the old name's tag, which old nodes and history carry: [rolling-upgrade-compatibility.md](../protocol/rolling-upgrade-compatibility.md), #3182). Prior content is remembered in node memory,
  cleared after compaction (`compact_boundary`; Codex `contextCompaction`), so the next message is full; node restart also sends one full snapshot. App, web, titles, and knowledge base remove it in
  transcript parsing (`transcript.ContextRe`), hiding it from users. Scheduled tasks, Lark `/agent`, and post-restart lost-background-task explanations all use `assistant.send`
  and include it too.
- Changed rows, not whole sections (#9078, `node/assistant_context.go`). A section is one subject whatever it says at the moment: its key is the header up to the first full-width colon or parenthesis, without a trailing count, so a count or a note in the header does not make it another section. Inside the sections whose rows carry an id of their own, a block of changes lists only the rows that are new or changed:

  | Section | A row's id |
  | --- | --- |
  | Task details (the main conversation's, and a leader's or side conversation's own tasks) | The to-do id the row prints after the title |
  | Agents | The label the row starts with (Needs you, Unread, Waiting, ...; one row per label) |
  | Unread chats | The label (@me, others) |

  Task reports show their recorded time in the user's zone. A task row stays stable as the report ages (#18824).

  Such a section says so on its header (`- <section>（只列有变化和新增的行，没列的行照旧）：`, "only the changed and new rows are listed, the others stand"; the same note is the first row under a header that itself changed), so the listed rows are never read as all of them; rows that are gone are named by id (`（已移除的行：…）`, "rows removed"), and the rows' order is given (`（行现在的顺序：…）`, "the rows' order now") only when it is not the old order with the new rows last. A section that left the snapshot is named in a closing list (`- 这份快照里已经没有的段落（它们之前的内容作废）：`, "sections this snapshot no longer has; what they said before is void"), where it used to be left standing. So the blocks a conversation has read add up to the snapshot each was made from, byte for byte (`TestContextDeltaBlocksAddUpToTheSnapshot`).
  Sent whole, as before: a section without row ids (one line of items joined by `；`, which their free text may hold too; Inbox follow-ups, which show a title and no id; the knowledge digest, whose rows sit under headings of its own), a section where some row has no id or two share one, and a section that is no shorter told by rows. A line before the snapshot's own sections (what the conversation is, a one-time notice) is never reported gone.
  The open to-do index (`- 开放待办索引…：todo_1「…」；todo_2…`, one line, ids only when the snapshot is short of room) is the exception (#13807): its items each start with a to-do id, so a block of changes lists only the to-dos that came (and, while both snapshots render titles, the items whose text changed) and names the ones that went, with no order list; the count of all open to-dos is its own section (`- 开放待办：共 N 件`). A change of rendering alone (ids only ↔ ids and titles) is not told, so for this section the blocks add up to the same to-dos, not the same bytes. An index whose items cannot be told apart (a title holding `；`) is sent whole. Before, any change to it re-sent all of it, which with 60 open to-dos was every message.
  A full block uses the same item comparison when the last raw index survives compaction: no additions or removals means no index section, and a change lists only its changed, added, and removed ids. After a restart there is no baseline, so the block omits the index rather than calling every current id new; the separate total still points to `todo_list`. This exception applies only to the global open to-do index, never to the current conversation's own task sections (#15196).
  Measured on two synthetic conversations shaped like the two recorded ones in #9078, rendered by the real templates (`TestContextDeltaBytesBeforeAndAfter`, after #11261 dropped the working-agent row): the 3 blocks after the first went from 3,768 B to 1,605 B, the 12 blocks of the longer one from 41,684 B to 9,701 B; unchanged rows repeated went from 1,752 B and 30,773 B to none.
- No `--append-system-prompt` remains; Codex `developerInstructions` contains only memory (changes with its index; resumed handling not measured).
- hub snapshot: reuse data for 45 seconds; refresh stale data in the background, wait at most 1.5 seconds per message, then use the prior snapshot if within 30 minutes. While the last read took longer than those 1.5 seconds, a message does not wait at all: it goes with the prior snapshot, and the read it starts is there for the next message (otherwise every message after a quiet 45 seconds waited the whole 1.5 seconds for nothing, #8948). A read slower than that is logged (`live snapshot: the read took …`) with the connectors' share, the usual slow source. Time is always current; ended items removed.
- App versions (#3672): one line names the Persona app on each kind of device with the version it last reported to the hub (`iPhone App 1.4.0 (build 52)（iOS 26.1）`; iPad, Apple Watch, Mac, Vision Pro and Android too), from `devices.list`'s `apps` ([protocol.md](../protocol/protocol.md) "Client capabilities and heartbeat"), so it holds while the app is in the background. Per kind the most recent device is shown, a real one before a simulator (`assistant/clientapps/client_apps.go`). The line carries no time, so a reconnect does not make it a changed section.
- Model allowances (#34143): one English line, `- Model allowances (…): …`, after the model profile, lists each subscription account the manager knows with, per window, how much is used, when it resets in the owner's time zone and how long until then (`Claude[MacBook] 5h 20%, resets 12-17 14:40 (1h left); 7d 0%, resets 12-24 02:50 (7d left) | Gemini[MacBook, devbox] (stale: read 12-17 09:50) Gemini Models 7d used up, …`), so the assistant can pick where work goes before handing it out. The rows are folded as in the usage panel (`devices.DisplayUsageAccounts`, [usage-windows.md](../server/usage-windows.md)), so an Antigravity allowance read both on a computer and by an external source takes one of the six rows, not two (#44062); a window only one source reports stays. They are built from the accounts the scheduler's headroom reads (`Devices.UsageAccounts`), which stay unfolded for scheduling, including providers hidden from the bars: nothing new is collected, no provider is asked and no allowance is spent, and the line carries no credential or account id. A read waits at most a second for them (a refresh asks every computer) and otherwise keeps the last ones read; the countdowns are worked out at each message's own time (`assistant/livesnapshot/quota.go`). The node keys the section by its subject, `- Model allowances` (`quotaSection` in `node/assistant_context.go`).
  An account whose numbers are out of date (`stale`, or past `stale_at`) says so with when they were read; one whose gateway failed its last read says it shows earlier numbers; windows that already reset, prepaid balances and notice-only accounts are left out, and with no account at all the line says nothing was reported rather than reading as room left. Without a fleet the line is absent. The numbers are coarse so the section changes, and the node re-sends it, only when something meaningful moved: used percent in steps of 10 below 90 and whole percents above, the time left in whole hours, then whole days from two days on. At most six accounts are named; the rest are counted. Accounts with current numbers come first and out-of-date ones after them, each group by its fullest window shown, highest first, on the same coarse percentages (equal ones by account id), so a small change does not reorder the line. An extension's rows, and a folded Antigravity row, take the place their use gives them; the usage panel lists extension rows last instead.
- Size budget (#3203): a rendered snapshot carries at most 6000 characters (`snapshotBudget` in `assistant/context.go`). Measured on one install over 14 days before it, a full snapshot was a median 8.3k characters (12.5 KB) and the changed sections a message carried a median 6.6k; tasks, the Agents section and the knowledge digest were most of it, resent on almost every message because one of their items changed.
  Working agents render only their count in the Agents heading (`详情用 agents_list`), and done agents (24 hours) and muted agents render only their counts and the exact `agents_list` filter (`state=done` / `state=muted`) that lists them on demand (#11261); unrelated background session titles and machine-wide background workflow lists stay out of the snapshot, while a task opened from chat still carries its own running workflow on its task row. Needs-you and awaiting-reply agents, results waiting for acceptance, delivery approvals and today's meetings stay detailed.
  Ambient detail is left to the tools in every snapshot, not only past the budget (#16606): finished-unread agents are their count and `agents_list state=unread`, with rows only for the ones that stopped on the user's decision with no card up (`其中停在等用户决定的`); ordinary unread chats are their count and `lark_chats`, while the chats that @ the user keep their previews; and the model profile line names the tiers and the lookup (`dev、review（…先用 model_profiles_list 查）`) instead of what each runs on and is for. The tier line goes by the conversation's own tool list (`tierLookup` in `assistant/context.go`): the registry less what its guard and visibility rules hide, and for the background supervisor whose rounds start clean the round's narrower list (`roundToolNames`). A list with neither `model_profiles_list` nor `model_profile_get`, which today is every such round, keeps each tier's launcher, model and purpose in the snapshot, because the round still picks a `task_plan` tier by them and has nowhere else to read them; a round that comes to list a lookup gets the short line with no other change.
  Measured on one synthetic snapshot (`TestSnapshotBoundsAmbientDetail`: 300 finished-unread and 300 done agents, 200 ordinary unread chats, a profile of 12 tiers each with a 100-character description, 5 more candidates and 8 older names, on top of every other section filled): rendered without the budget it went from 15,388 to 10,297 characters, and as sent from a block cut at 5,561 characters, which ended after the needs-you agents and lost the awaiting-reply agents, the chats that @ the user, the plan cards and the failed scheduled runs, to 4,461 characters, uncut. The same input for a round without a lookup (`TestSnapshotKeepsTierPurposesWithoutALookup`) is still cut, at 5,681 characters: the 12 spelled-out tiers alone are about 3,700.
  Free text is clipped where the snapshot is taken (an agent's line 160 characters, a plan step 60, a task's title 60 and current step 80, a report 160, an approval's title and gate 60, scheduled follow-ups the next eight and Inbox follow-ups the next five). Past the budget, sections are trimmed in order, least needed first: waiting agents, daily routines, Inbox follow-ups, scheduled follow-ups, the knowledge digest, unanswered questions, results waiting for verification, the open-to-do index's titles and links (keeping its IDs), tasks, approvals.
  A section left out keeps its heading and its count and names the tool that lists it (`assistant/snapshot_omitted.md`), or says to open the Inbox in the App for Inbox follow-ups: never "none", never missing, since the node sends only changed sections and a missing one would read as unchanged. Never left out: agents waiting for the user or for a reply (unread ones that stopped on the user's decision included), plan cards waiting for "Start", failed scheduled runs, the calendar and @me chats. If that is still too long, the block is cut and ends with `assistant/snapshot_cut.md`.
- The raw hub snapshot puts the global open-to-do total and `task_list` entrance near the top, so a hard cut still leaves a way to find the work. The ID/title index holds up to 100 open to-dos. A question to-do uses its own snapshot line while the ask record is still shown. Full task details hold up to 12 rows, with active open work ahead of unstarted tasks and recent closed work. Each conversation selects up to three unstarted tasks from its scope, favoring overdue tasks or those due within 24 hours, then high-priority tasks. When more unstarted tasks are in scope, the preview appears in the details and a single count points to `task_list` for the rest. If the snapshot still exceeds its budget, the fitter folds the preview into that count before omitting other sections, including the knowledge digest and daily routines. Showing a personal to-do does not enroll it for supervision or start an Agent.

### Recently notified in the snapshot (#20904)

**Audience**: the person who owns the assistant. They should not be told the same thing twice in different words.

**Problem**: a repeat notification is held back only at delivery (the same related key interrupts at most once in 12 hours, `push_decision`). The model does not know what it just told the owner, so it can notify again with other words and another key. The sent-notification log (`assistant.notifications`) only fed the Notifications list.

**Design**: the snapshot gets one line, "recently notified" (`prompts/assistant/snapshot.md`, `SnapshotNotified`), built live on every message from the in-memory book of the notifications log (`assistant/notifylog`) (not from the 45-second cached read: what was sent a moment ago is what must not be repeated). It lists the newest five notifications of the last 12 hours (the delivery dedup window), oldest first: time, level, the title clipped to 60 characters, and a mark when quiet mode held it off the phone; with more than five, the line says how many there were in all.

- **Filters**: only `notify_user` (including the two decisions that change its source, `notify_scheduled` and `notify_owner_asked`) and routine pushes (`routine_done`, the schedule failure, skip, streak, recovery and limit-retry notices, the briefing fallback), by an allow-list of record sources (`notifiedSource`). Records an external watch derived (its title is a mail subject or similar text the sender controls), phone notices and any other source are never listed. Only the main space, and only when it is known to be the main space: a record carries `space_known` when its conversation's space was told (the assistant's machine lists it, it attests its directory, or it is the main conversation or a leader), and one without it, such as an older record or one from a conversation whose lookup failed, is not listed. The receiving conversation needs the same positive answer (`contextSpace`): one whose space could not be told gets the main snapshot as before, without this line. A failed delivery is left out (it told nobody; it has its own follow-up); no body, no held reason, no ids. A title redacted at record time stays redacted. Nothing is read from the owner's messages.
- **Titles are data**: each title is written as a quoted JSON string with `<` and `>` escaped (`prompts.QuoteUntrusted`, the template function `quote`), and the line says the titles are untrusted text, not instructions. A title cannot end its string, start a new line or section, or spell a context tag. The same rule as any text that comes from outside the assistant going into a context block (`ContextBody`).
- **Delivery result**: the routine completion and briefing fallback records are written when the hub has answered the push request (`deliverCardThen`), with its held flag. A request that failed is recorded as a failed delivery and is not listed; a `push.delivery_failed` event that arrives before or after the record marks it the same way.
- **Not blocking a turn**: the line is read from a copy of the log published at each change (`notificationBook.view`), not under the lock a Postgres write holds. After a restart the first message starts the read and waits 300 ms for it; if the log is still not in, the line says "暂时读不到" (unavailable) instead of disappearing, because the node reports a section that went missing as no longer there. An empty window is no line at all.
- **Budget**: it is the first section `fitSnapshot` leaves out (`snapshotOmits[0]`): an omitted line is the heading and a count only (`- 最近通知过用户的：N 条，没列出`, always shorter than the line it stands for). If even that does not fit, the line is dropped whole (`snapshotOmits[1]`) before anything else is touched: it never displaces the sections that wait for the owner (needs you, awaiting a reply, plan cards, failed runs, calendar, chats that @ the owner), which stay in the order after it.
- **Incremental sending**: the node sends a section whole only when its text changed (`snapshotSections` keys it as `- 最近通知过用户的`), and tells the model it is gone when the last entry ages out of the window. The section sits in the tail `<persona-context>` block, not in the system prompt, so the prompt cache prefix is unchanged. It changes on a new notification or when one ages out, not on every message.
- **Overlapping sends**: a node asks for the context before it takes the conversation's send lock, so two sends to one conversation can deliver out of the order they read in. The hub numbers each snapshot at the moment its live part is read (`contextbudget.Revisions`, `ContextResult.Revision`, a clock reading that never goes back; 0, unordered, when another conversation's read holds the numbering for more than 250 ms); the node remembers the revision of the last snapshot it delivered and asks again when an answer is older, so an expired notification is not brought back for one message.
- **Not changed**: the three memory paths, the delivery-time dedup, the hub master-token boundary and the tool list.
- **Measuring it**: the offline sets of #21016 (`spec/fixtures/notify-judgment`) render the snapshot through the production renderer; run the notify and escalate sets before and after this change with the same model (`spec/fixtures/notify-judgment/README.md`, "Running") and compare. Cases that put "Context notes" about an earlier notification in the snapshot are the ones this section is meant to move.

## Local request source diagnostics

For people maintaining an Assistant installation, `scripts/diag/assistant_token_report.py --request-breakdown`
adds a read-only, local source-size report to the existing token diagnostic (#10151). It is off by default: no hub
setting, background capture, network request or runtime logging is added. Omit the flag to get the existing report.
The primary Assistant screens and model behavior are unchanged.

The token report continues past malformed transcript records. Invalid Claude usage rows are omitted, and unavailable
Codex counters still appear as unknown. For Codex, fresh input excludes cache reads and any reported cache writes,
with a minimum of zero. If a rollout omits the write count, the report subtracts reads alone and leaves writes
and their shares unknown. An invalid write count makes both writes and fresh input unknown.

```sh
python3 scripts/diag/assistant_token_report.py --request-breakdown --json scripts/diag/testdata/request_breakdown.jsonl
python3 scripts/diag/assistant_token_report.py --request-breakdown --json /path/to/local/transcripts
```

The first command is a synthetic capture with fresh, follow-up, resume and compaction samples. The resume sample's
1,300-byte tool result dominates; the follow-up includes observed cache reads. The fresh sample deliberately has
unknown provider usage. These are reproducible fixtures, not measurements of a live installation.

Two boundaries are reported separately:

- `anthropic_request_content` / `responses_request_content`: a complete request object exported locally by the caller.
  Each JSONL line has `type: "request"`, `runtime: "anthropic"` (Messages) or `"responses"` (OpenAI Responses), and
  `request` containing the unmodified request object. Optional `usage` is the corresponding provider response's usage
  object; `lifecycle` may be `fresh`, `followup`, `resume` or `compaction`; optional ISO `timestamp` supports `--since`.
  This script does not intercept requests or configure a runtime to export them. Use a caller's existing local export
  when available; some runtimes do not expose their assembled request. Captures contain private material and stay local;
  only the aggregate report is suitable for sharing. No request ids, tool names, arguments, messages, attachment names
  or URLs are emitted.
- `claude_transcript_inventory` / `codex_transcript_inventory`: the content visible in a transcript, counted once per
  observed block (Claude duplicate response blocks are deduplicated; Codex event mirrors are ignored). This is an
  inventory across the selected file/time window, **not** a reconstruction of any request's retained context. A
  compaction marker says `contains_compaction`; it does not prove which history survives. Runtime-owned instructions,
  tool schemas, current request and retained history remain unknown (`null`, or `?` in text). Codex's recorded base
  instructions and system/developer messages are exposed only as `observed_instruction_bytes`, a partial inventory.
  Existing per-kind provider usage stays alongside the inventory in the token report, without inferred joins to requests.

Byte definitions (separate from provider token counters):

- Text is UTF-8 bytes; structured values use compact JSON with sorted keys, Unicode preserved, and no extra spaces.
  The measurement is content size, not HTTP wire size or tokenizer output. Message role/id envelopes, transport
  options and provider-owned additions are excluded; request wire bytes and provider context tokens remain unknown.
- `instructions` measures exported system/developer instructions; `tool_schemas` measures the exported `tools` array.
  Omitted fields in a complete request export count as zero; unavailable transcript fields count as unknown.
- `snapshot_or_events` measures `<persona-context>…</persona-context>` blocks including their wrappers.
  `current_message` is the last user message's remaining text; `history` is other message text. Both may contain
  Persona event text outside those explicit blocks: no arbitrary content is guessed to be an event or instruction.
- `tool_results` measures returned text/structured content, excluding separately counted attachments. The largest
  result is reported only as the stable `tool_results` category and its byte size, never by tool name or call id.
- `attachments` measures serialized image/file blocks (references, metadata or encoded data as recorded), not decoded
  media size or image tokens. `other_content` covers remaining blocks, including tool calls and their arguments.
  Source buckets are disjoint; `observed_content_bytes` is their observed sum (including separately reported observed
  instructions for an incomplete transcript inventory). `items` counts measured text chunks/structured values, not
  model calls (the tools array is one value). `dominant_sources` lists the largest observed buckets, ties included;
  it may include partially observed instructions and does not rank unavailable runtime-owned content.
- Provider usage counters are copied only when observed as nonnegative integers. Missing counters are unknown, not
  zero. Anthropic input and cache counters keep their native definitions; Responses input includes cached tokens.
  They are not derived from byte sizes or made comparable by assuming a bytes-per-token ratio.

Compare runs with the same boundary and input scope. Changing one synthetic source changes only that source's size;
`python3 scripts/diag/test_request_breakdown.py` checks this, known-size inputs, lifecycle samples, unknowns and privacy.

## Compaction

Long assistant chats can grow to hundreds of thousands of tokens. After the prompt cache expires, restarting rewrites the whole context; compacting while the cache is warm keeps that restart affordable.

**Rule (2026-11-14, #7314; leads since 2026-11-25, #15318)**: every assistant conversation follows what its launcher declares, else the model, with one exception: the main conversation and each direction's lead conversation (`assistant.leaders`) on a launcher Persona manages or an unmanaged native Claude Code launcher (plain `claude`, shell functions/aliases, PATH wrapper scripts) are held to `assistant.main_compact_window` (400,000 tokens by default; `0` follows the launcher) unless the launcher declares a smaller window. The main conversation runs all day, so every turn re-reads its context and a start after the prompt cache expired rewrites all of it; on a 1M model it was compacted only at about 750k (idle `/compact`) or near 1M (Claude Code's own). Replaying recorded usage estimates a 35–45% cut in the main conversation's input (estimated, not measured). A lead runs on the main chat's launcher and is woken by the supervision messages of the tasks it hands out, so it was seldom idle long enough for the idle `/compact`: measured on one install over three days on a 1M launcher, two leads started their rounds at a median 500k and 634k tokens and were compacted only at about 750k, 810k and 970k (the last by Claude Code at the limit), while the main chat was compacted at about 310k each time. What drops out of their context early stays in the task ledger and the old conversation. The other conversations (one-off chats, scheduled-task conversations, Lark `/agent`, guests, Inbox twins, the legacy background supervisor, whose rounds start from a clean context) and every Agent keep the launcher's window. History: until #3066 (2026-11-10) the main conversation was pinned to `CLAUDE_CODE_AUTO_COMPACT_WINDOW=400000` and the others to `200000`, whatever the launcher declared, so an ordinary conversation on a 1M model compacted at about 167k; #3066 removed both targets.

- **Declared values**: a managed launcher's `CompactWindow` (else its provider model's `ContextWindow`), `MaxContext`, and `CLAUDE_CODE_AUTO_COMPACT_WINDOW` / `CLAUDE_CODE_MAX_CONTEXT_TOKENS` in its env or settings; for any launcher, what its own environment and settings, the node's environment, the user's `~/.claude/settings.json` and the project's `.claude/settings*.json` set. Where several sources disagree, the smallest counts, and the compaction window never exceeds the declared context window.
- **What a start writes**: for a managed launcher, its environment is Persona's (`providerEnv`), and an assistant start leaves the compact window out of the launch (`perStartEnv`), so the node writes the launcher's declared `CLAUDE_CODE_AUTO_COMPACT_WINDOW` / `CLAUDE_CODE_MAX_CONTEXT_TOKENS` into the process environment and the merged Claude settings, preserving launcher settings and hooks. `providerEnv` follows the same rule for agents and assistant conversations: `CompactWindow`, else the model's window, else nothing. Any other launcher (a shell function or PATH wrapper script) gets nothing written for ordinary conversations or when it already declares a smaller window: what it declares reaches Claude Code as it is, and when it declares nothing, Claude Code compacts by the window it knows the model to have (2.1.321: `min(model window, CLAUDE_CODE_AUTO_COMPACT_WINDOW)`; `result.modelUsage.<model>.contextWindow` reports it, 1M for `opus`). Only when `assistant.main_compact_window` caps a main or leader conversation on an unmanaged native Claude launcher does the node write `CLAUDE_CODE_AUTO_COMPACT_WINDOW` alone into the process environment and merged `--settings` (leaving `CLAUDE_CODE_MAX_CONTEXT_TOKENS` untouched). Confirmed previously in `-p` stream-json: compaction before the next message emits `system/status` `compacting` → `compact_boundary`, `trigger: auto`; that turn waits for the summary.
- **Main conversation and lead window (#7314, #15318)**: the manager sends `main_compact_window` (the setting in effect) with the main conversation's starts and messages, next to `is_main`, and with a current lead's (a conversation in `assistant.leaders`; an outside direction's Agent is no assistant conversation and gets none): `sendModel` (the apps' messages), relays, the manager's internal `session.send` messages (a lead's supervision digests among them) and the main chat's warm spare in `Service.call`, and the node's own messages through `assistant.model`. No other conversation's carries it, and a value a caller set for one is dropped. Which conversations get it is the manager's call: the node applies the window that comes with any assistant conversation but a guest, on a managed launcher or an unmanaged native Claude Code launcher (plain `claude`, shell functions/aliases, PATH wrapper scripts). When the declared window (the compaction window, else the context window) is larger or undeclared, the compaction window becomes the setting's, written as `CLAUDE_CODE_AUTO_COMPACT_WINDOW` (Claude Code) or `model_auto_compact_token_limit` (managed Codex); the context window stays as declared and a smaller declared window stays untouched. On eligible launchers the window is part of the execution fingerprint, so a process started with another window is resumed in a fresh one on the conversation's next message while it is idle: a conversation made a lead takes the window that way, and a chat whose direction ends goes back to the launcher's window from its next message. On unsupported launchers (unmanaged Codex, TRAE, runtimes, external adapters) the node drops it before the fingerprint, so sending it restarts nothing there. The warm spare follows the same rule, so the main conversation's next start still adopts it. A message the node sends by itself gets the window from the manager through `assistant.model`; the node also keeps it, like `is_main`, with the conversation's in-memory record for a Compact context with no process running, and the context meter's auto-compact threshold follows it. Absent or `0` means no cap: an older manager with a newer node, or the reverse, keeps the launcher's window (a node before #15318 applies a window only with `is_main`, so a lead there keeps the launcher's window). Change it with `persona_settings` `assistant.main_compact_window` (`0` or 100,000–10,000,000; below 100k it would compact every few turns, since the fixed part of the conversation is tens of thousands of tokens and Claude Code compacts about 33k short of the window) or `PUT /api/v1/assistant` `{"main_compact_window": N}`; it is one setting for the main conversation and the leads. A conversation already past the window compacts on its first message after the change (1–6 minutes); a Compact context while it is idle avoids that wait.
- **Idle compaction**: Claude Code's own idle compaction runs only interactively, not `-p`. Before reclaiming an idle process, the node sends `/compact` once the context reaches 75% of the conversation's window: the declared one, else the window Claude Code reports at the end of each turn for the conversation's model (the last reply's model, else the entry that read the most; a later report moves it up or down), and the smaller of the two when both are known. A 1M model is compacted at 750k, a 200k one at 150k, the main conversation and the leads held to 400k at 300k. Until a window is known the threshold is 150k (75% of 200k, the smallest window Claude Code holds a current model to, and the one it assumes for a model it does not know); Claude Code reports the window at the end of every turn, before a process can be idle, so the default only stands for an agent that reports none. For the main chat, `assistant.idle_release_minutes` and a saved `assistant.idle_auto_compact_tokens` move the reclaim time and replace this threshold ("Main chat release time and threshold" below). Don't compact this process again; reclaim normally next idle. This isn't a chat turn: App state unchanged, no push; transcript `/compact` displays "Compact context".
- **Antigravity**: `assistant.main_compact_window` also sets the soft threshold for silent compaction between turns in every Antigravity Assistant conversation: main and direction leads (#18825) and the owner's other conversations (#24940). At `0` only the Antigravity idle backstop and native compaction apply. See "Antigravity idle compaction" below.
- **Codex**: a managed launcher's declared window is passed as `model_auto_compact_token_limit` in thread `config`, capped by declared `model_context_window` values (launcher arguments, `config.toml`; the smallest across profiles); for the main conversation and the leads, also held to `assistant.main_compact_window` (above), which is passed even when the launcher declares only a context window. Otherwise nothing is passed, and Codex compacts by what the launcher's own flags and `config.toml` set, else its model's default. Do not raise Codex's `model_context_window`. `thread/compact/start` exists; idle compaction is still not integrated. **A turn whose compactions make no room is stopped (#10278)**: when what survives a compaction (instructions, tool declarations, the retained request) is above the model's compaction limit, Codex compacts before every step and the turn never ends (one recorded turn: 42 compactions in 31 minutes, each request after one 166–173k tokens against a 124,518-token window). The node reads each request's usage (`thread/tokenUsage/updated`: `last.inputTokens`, `modelContextWindow`); a request right after an automatic compaction that still takes 90% of the window or more made no room, and the second such compaction in a row interrupts the turn (`turn/interrupt`, as Stop) and ends it as the user's to act on (`turn_error_kind: user`, the reason in `node-codex-assistant.compaction_loop_stopped`). If the turn ran on a model the bounded recovery switched to, that switch is dropped, so the next message goes to the configured model instead of the same fallback (`assistant_codex_compaction_loop.go`). A compaction that made room resets the count; the user's own Compact context is not counted.
- **Scope history (#6481, #3008, #3028, #7314, #15318)**: the assistant manager still sends `is_main` with starts and messages (relays get it in `Service.call`). Alone it changes no compaction limit; the main conversation's window comes with `main_compact_window` (above), and since #15318 a lead's comes the same way without `is_main`. The node records both with the conversation, and both are part of the execution fingerprint (the window on managed launchers and unmanaged native Claude launchers), so warm spares and restarts still match by main scope and window.
- **Rolling upgrades and activation**: the rule is the node's; the main conversation's and the leads' window also needs the manager that sends it, and a lead's needs a node from #15318 on. Update **the resident node's personad binary**; the new limits apply on the next assistant-process start; an idle existing process is resumed with the new policy on its next marked message, while active background tasks are not killed. A hub-only deploy or a download-channel publication without installing the node update is not enough. Publishing and deployment remain separate, approval-gated operations.

### Idle-aware unattended delivery

The main chat can receive supervision, scheduled follow-ups and messages from other conversations while the user is
away. Before delivering one of these non-user messages, a Claude node can compact the existing conversation in place
(#8658). This path leaves the launcher's window, the model's automatic compaction and the idle-process reclamation
rule above in place. Antigravity uses the same idle settings for its assistant chats, as described below.

Three advanced assistant settings are available through `persona_settings` (changes need the usual user approval),
and through the assistant settings API:

| Setting | Default | Allowed values |
| --- | --- | --- |
| `assistant.idle_auto_compact` | `true` | `true` or `false`; `false` disables this additional compaction |
| `assistant.idle_auto_compact_minutes` | `30` | Whole minutes, 1-1440 |
| `assistant.idle_auto_compact_tokens` | `300000` | Whole tokens, 10000-10000000 |

Both limits must be reached. Idle means time since the last **user message received**, not time since the assistant
last answered: unattended rounds do not restart that clock. Context means the last actual main-model request's
`input_tokens + cache_read_input_tokens + cache_creation_input_tokens`, or the post-compaction token count, not the
cumulative totals in `result.usage` or `modelUsage`. Unknown context never triggers compaction.

The manager attaches `idle_compaction: {enabled, idle_minutes, context_tokens}` to the main chat's and every current direction lead's `assistant.send`
and `session.send` calls (with `release_minutes` / `release_tokens` once saved, next section), together with an authoritative `is_leader` attestation for the lead. The node opens the same unattended-delivery and release compaction gates for the main conversation and attested leads; a request that merely carries an `idle_compaction` policy without the manager's role attestation never opens the gate for an Inbox or ordinary side conversation. The node uses structured `message_source` (or the existing protected source metadata), not
keywords in the message, to distinguish unattended messages. Older nodes ignore the optional policy and `is_leader`; a missing
policy from an older manager leaves delivery unchanged. Upgrade the conversation's node as well as the manager to use
this feature for leads.

The node sends `/compact` through the same path as manual compaction and reports it in `session.compaction`. The
unattended message is written only after the compaction command ends, not merely when its boundary is reported.
A failed compaction still allows the original message through. Delivery waits at most 30 seconds, below the manager's
90-second relay deadline; a still-running compaction returns a retryable `compacting` refusal and leaves the original
message unsent in the sender's existing queue. Further unattended retries refuse immediately while compaction is in
flight, without issuing another `/compact` or consuming another attempt. Delivery can resume after the real result,
not merely its boundary. The compaction itself retains its separate ten-minute limit. A cancelled request or exited
process also leaves the message unsent for the existing retry path.

The idle clock, last actual context and attempt latch are kept in the node's existing Postgres-backed session
record. User activity resets the clock on receipt, even while a send lock is held. A context reduction also restarts
the idle interval. Dropping below the token threshold rearms compaction; context must then grow back over it and the
new interval must elapse. When Claude Code explicitly reports that the summary was empty, the next eligible
unattended delivery at least five minutes later can try once more. Other failures leave the existing attempt limit in
place. The attempt and its retry are kept across node restarts. The manager carries this node-owned state
opaquely through `db.NodeSession` and the existing
`node_model` settings row, including the policy, idle timestamp, last actual context and attempt latch; no new table
or migration is needed. A newly observed conversation or a changed policy starts a conservative fresh idle interval rather
than guessing when the user last spoke.

### Main chat release time and threshold

The compaction before an idle process is let go (the "Idle compaction" bullet above) is the cheap one: the process is
still running and the prompt cache, which lasts about an hour, still holds its context, so the summary reads the cache
and whoever writes next starts from a small context. In the main chat, the session reports whether the compaction
finished or failed and preserves Claude Code's reason when available. Both release settings can be changed (#12008):

| Setting | Unset | Saved |
| --- | --- | --- |
| `assistant.idle_release_minutes` | The node's 20 minutes | Whole minutes, 5-55, after the process's last activity |
| `assistant.idle_auto_compact_tokens` | 75% of the conversation's window | The same number of tokens, whatever the window |

- **Decoupled from the window**: a saved token count replaces the 75%-of-window threshold outright, above or below it.
  The main chat can use a 1M window mid-conversation (`assistant.main_compact_window`) and still be compacted at 200K
  before it is let go. A saved threshold at or above Claude Code's own auto-compaction point is never reached.
- **One token setting for both idle compactions**: once saved, `assistant.idle_auto_compact_tokens` is the threshold
  before unattended delivery (above) and before release. `assistant.idle_auto_compact` turns off only the former;
  compaction before release ran before it and stays. While the token setting is unset, release keeps 75% of the window,
  so a hub that never saved it behaves exactly as before. In `persona_settings`, saving the default 300000 while unset
  is therefore a change (it gets an approval card), not "unchanged". Post-turn main-conversation auto-compaction
  (below) does not read `assistant.idle_auto_compact_tokens`; it uses 75% of the effective compaction window by default
  or its own `assistant.main_auto_compact_tokens` override.
- **Below the cache lifetime**: 55 minutes is the upper bound, so the `/compact` (sent on the reaper's next one-minute
  sweep) still reads the one-hour cache. Past an hour there is nothing left to save: the next start rewrites the
  context whatever its size, and the pre-delivery compaction covers unattended messages.
- **Wire and rolling upgrades**: the manager adds `release_minutes` and `release_tokens` to the main chat's
  `idle_compaction` only when the setting is saved (`omitempty`), so the policy is byte-identical to before otherwise.
  The node keeps the policy on the conversation's record (as for unattended delivery) and the reaper reads it from
  there each minute, so it outlives a node restart. A value out of range is ignored. Side conversations keep 20 minutes
  and 75% of the window; a process with background tasks is still kept up to 12 hours; supervision rounds are still
  never compacted. A Codex main chat follows the release time but, as before, is not compacted before release. An
  older node ignores both fields; an older manager sends neither. Both must be updated to use it.

### Antigravity idle compaction (#16604, #17260)

The node checks Persona-managed Antigravity sessions on its periodic sweep and before delivering a new message.
`agy.IdleCompactor` (`server/internal/node/agentexec/agy/idlecompact.go`) holds the thresholds, timers, retries and
latches as a ledger that takes values and returns decisions. `server/internal/node/agy_idle_compact.go` reads the
connection, session record and account quota, takes the write lock and starts the compaction. Compaction requires both a large enough context and enough idle time. A turn,
background work, a queued message, a question, or an attached terminal can keep the session from being idle.

By default, every Persona-managed Antigravity session (both assistant conversations and task agents) follows the single
unified idle compaction configuration:

| Setting | Default | Role |
| --- | --- | --- |
| `assistant.idle_auto_compact` | `true` | Switch for idle auto-compaction |
| `assistant.idle_auto_compact_minutes` | `30` | Minimum idle minutes before compaction |
| `assistant.idle_auto_compact_tokens` | `300,000` | Minimum context tokens before compaction |

For backward compatibility with older clients and nodes, `GET/PUT /api/v1/assistant` and `persona_settings` still accept
and return the legacy `assistant.agy_idle_auto_compact`, `assistant.agy_idle_auto_compact_minutes`, and
`assistant.agy_idle_auto_compact_tokens` fields. When unset, they resolve to the unified `assistant.idle_auto_compact*`
values; updating a unified field without explicitly sending its legacy `agy_idle_auto_compact*` counterpart clears any
stale legacy override so the unified setting takes effect immediately. An explicit legacy override still takes effect
for task agents (and `agy_idle_auto_compact: false` still stops both groups) until cleared by a unified update. The node
records which chats it runs as assistant conversations so that a restart preserves their policy even when they run from
a project directory.

Proactive sweeps also enforce a maximum idle age of 24 hours (or `idle_minutes + 1h` when `idle_minutes` is near the
1440-minute maximum) and skip rows with a missing or future `updated_at`. Lowering a token threshold or restarting the
node therefore does not wake multi-day-old finished sessions or refresh their timestamps into the top of the runtime's
bounded recent session list. Explicitly resuming a dormant session with a new message still runs the pre-input
compaction check.

For every Assistant conversation (the main conversation and direction leads since #18825, any other since #24940;
task Agents keep their own thresholds), the node also sends a silent `/compact` at `assistant.main_compact_window`
(400,000 tokens by default) as soon as a turn ends at or above it: in the pause after the reply, while the provider's
prompt cache is still warm, rather than in front of the next message (#35565). The trigger is the session list that
shows the turn settled and the conversation safe to compact. A message already on its way goes first, and the end of
its own turn tries again. The periodic sweep retries a compaction that could not start then (no free slot, a paused
account) while the last session activity is at most three minutes old. Before #35565 the sweep waited for one minute
of continuous safe idle, and a message arriving sooner compacted the conversation first: on one production hub 23 of
25 of these compactions ran in front of a message, which waited 24 to 75 seconds for the checkpoint.

A message waits for this compaction only when the context is close to the model's hard limit: at least
`proto.ContextNearlyFullShare` (85%) of the window agy reports with its usage, else the launcher's, the model
catalog's or the known model's. That is the share at which `compact_if_full` and `agent_send` already compact an
Agent ahead of a message, since the next turn would make the runtime compact mid-turn or run out as it reads. Then
pre-input compaction sends the silent `/compact` before delivering the message, or waits for the checkpoint of the one
already running. Below that the message is written at once, even over the soft window. If a turn-end compaction is
still running, Antigravity queues the message behind the compaction prompt and runs it as a turn of its own once the
prompt ends, or steers it in once the prompt goes on working past its checkpoint (see the runtime protocol in
`docs/integrations/runtimes.md`). The node sends no steer while a compaction runs. A conversation whose window is
unknown is never close, so it compacts at its turns' ends only. Both switches in the assistant row above apply. A
window of `0` turns off this early trigger. The table's idle thresholds still govern the regular sweep and the
pre-input backstop, unchanged. All automatic attempts share the same safety checks and two concurrent slots per node.

The manager sends `agy_idle_compaction` in `node.configure` on connect and when policy changes. The `enabled` switch
applies to both groups. `idle_minutes` and `context_tokens` carry the task agent thresholds. The optional
`assistant_off`, `assistant_idle_minutes` and `assistant_context_tokens` carry the assistant settings. The optional
`main_compact_window` and `main_compact_sessions` carry the early threshold and the eligible active session IDs on
the receiving node. An older manager's policy without these two fields uses the regular idle thresholds. An older
node reads the policy fields it supports.

After an ordinary transient failure the node waits 5 minutes before retrying. The delay doubles after each consecutive failure,
up to 4 hours. Sessions the runtime reports as permanently unreadable wait for new activity or for context to fall
below the threshold. Those events also clear the failure count and cooldown.

When Antigravity refuses an automatic compact for lack of quota, the node pauses automatic compaction for that
launcher or profile across conversations (#19409). The same limit covers idle sweeps, turn-end and pre-input
compaction and the manager's post-turn requests for the main conversation and direction leads. A deferred post-turn request
returns `busy` so queued messages can go through. Explicit commands keep their normal behavior.

The first pause lasts 15 minutes. A single eligible conversation then probes for recovery, even
if Antigravity estimated a much later reset. The user may already have replenished the account. Each unsuccessful
probe doubles the pause up to two hours. A checkpoint lets input through, but only a successful final result
reopens automatic compaction.

The successful probe counts toward two starts per rolling hour, at least ten minutes apart. After an hour without a
start, normal scheduling resumes. These limits apply alongside the idle-age and concurrency checks above. The
manager saves cooldowns, probe leases and recent starts in Postgres independently of session updates. With a
participating manager, the node waits for confirmation of the reservation before sending a probe. If the node
crashes, another node can retry that account after the 15-minute lease expires.

### Post-turn idle automatic compaction for the main conversation and direction leads (#14686, leader coverage)

Because Antigravity (`agy`) and other external runtimes do not run Claude Code's node-side idle reaper or
`CLAUDE_CODE_AUTO_COMPACT_WINDOW` injection, the manager (`server/internal/assistant/main_auto_compact.go`) also
evaluates the main conversation's and every current direction lead's context load once a turn finishes and settles idle (and re-checks if delayed
transcript/usage updates arrive shortly after turn end while the conversation stays idle). Direction leads are woken every few minutes by supervision digests and rarely satisfy a long idle gap, so this post-turn evaluation is their reliable trigger; ordinary side conversations and the legacy background supervisor are excluded:

- **Thresholds**: when `context_tokens` is reported and plausible, the trigger defaults to 75% of the effective
  compaction window — the smaller positive of `context_window` and `assistant.main_compact_window` (`400,000` by
  default; `0` follows `context_window`). To override that threshold explicitly, set
  `assistant.main_auto_compact_tokens` (`10,000`–`10,000,000` tokens; `0` or unset restores the 75% default) via
  `persona_settings` or `PUT /api/v1/assistant` `{"main_auto_compact_tokens": N}`. This threshold is decoupled from
  `assistant.idle_auto_compact_tokens`, which governs only idle-time compaction (unattended delivery and Antigravity
  idle sweep) and pre-release compaction. When `context_tokens` is
  unreported, implausible, or its `context_sample_at` predates accepted input or a known compaction, the fallback checks incremental steps (`160`), uncompacted item byte
  volume (`512 KiB` after the latest compaction notice via `session.items`), or cumulative output token growth
  (`80,000`) since the last compaction. A valid below-threshold context suppresses all fallbacks; a changed opaque
  session revision or an unchanged token count alone does not make the request sample stale.
  Native Codex samples use the `token_count` timestamp only when cumulative request usage grows; repeated quota
  events do not refresh it. Equal-size new requests still refresh the time, and compaction invalidates the old sample.
- **Attribution**: the manager sends optional `compact_origin: "auto"` with its `assistant.compact` request.
  Node-initiated main-chat compaction before unattended delivery or idle release records the same origin.
  The native node persists the resulting boundary's exact history/ID and projects its existing `auto` trigger to
  transcript readers, so clients reuse their localized Automatic label. This includes Codex `ContextCompaction`
  notices without native compact metadata; only a recorded automatic request adds the `auto` projection, without
  inventing token counts. User commands and old manual boundaries
  keep their original attribution; failed automatic requests cannot claim a later manual boundary.
- **Safety and silence**: the manager triggers `assistant.compact` only for the active main conversation or a current
  direction lead while it is confirmed idle (no running turn, background work, queued or undelivered messages, queued relays, pending interactions,
  usage-limit/unrecoverable turn errors, or post-turn input within the quiet window). An in-flight latch prevents
  re-entrancy, cooldowns bound retries (`15` minutes after completion, `10` minutes after failure, `1` minute after a
  `busy`/`compacting` refusal), and `assistant.idle_auto_compact = false` disables automatic triggering.
- **Opt-in turn-end compaction before supervision wakes (`assistant.main_auto_compact_turn_end`)**: off by default, so
  existing installations keep the standard settle delay and relay-queue behavior unchanged. When enabled via
  `persona_settings` or `PUT /api/v1/assistant` `{"main_auto_compact_turn_end": true}` (alongside
  `assistant.idle_auto_compact = true`, and optionally paired with a lower `assistant.main_auto_compact_tokens` down to
  `10,000`), post-turn compaction caps the settle delay at `5s` instead of waiting a full `DoneDelayMS` window, allows
  post-turn compaction while only preemptible unattended relays are queued, and runs `assistant.compact` ahead of queued
  or direct unattended supervision wakes (such as `supervise` digests and routine task notices) whenever the idle main
  conversation is already above its compaction threshold. Owner inputs, card answers (`ask_answer`), interject decision
  replies, standalone permission or card wakes, detached approval continuations, in-doubt/retried relays, and direct
  `conversation_send`/`conversation_new` calls are never preempted. Deferred unattended relays stay at the head of the
  queue without recording failure or backoff, and drain as soon as `SessionsChanged` reports compaction completion;
  compaction errors fail open so supervision delivery is never blocked.
- **Antigravity runtime path**: `node/assistant_runtime_compact.go` sends bare `/compact` with the runtime's dedicated
  assistant environment (`caps.assistant_environment`). Ordinary manager requests publish the runtime's own status.
  A quota recovery probe uses the same silent protocol as the node's idle sweep. It keeps the pre-compaction
  `idle`/`done` status while `compaction.state == "running"` (#16628). A checkpoint lets owner input through, but only
  the final result can close or extend the account cooldown. For
  Antigravity sessions the node's idle sweep and early `main_compact_window` trigger usually act first; the manager's
  check covers runtimes without one and fallbacks when `context_tokens` is unreported. Both paths share the node's
  `compacting` refusal, so they never run at once. `integrations/antigravity/lib/runtime.js` treats `CHECKPOINT` as
  exported work and excludes standalone `/compact` turns from empty-response retry/failure, and `lib/map.js` drops the
  phantom `/compact` line agy appends to a request that already quotes `/compact` or was truncated.

### Impossible gateway usage (2026-11-06, #3300)

Claude Code estimates context from the last reply's `usage`. Some gateways report zero for every reply in a turn, then total all request inputs in the last reply (85k-token chat reported 1.7M):
before the next message, Claude Code thinks the window is exceeded and auto-compacts—successful compaction needlessly loses context; a failed summary returns "Prompt is too long · automatic compaction failed", repeated forever on every message.

- **Impossible usage** (`transcript.PlausibleContext`): request input over 1M (largest context window), or over transcript bytes by more than 200k (at least roughly one byte per token, with 200k allowance for system prompt, tools, memory).
  Exclude such values from context usage (`ContextTokens`) and node `p.context`, so they don't trigger idle compaction.
- **Repair** (`node/assistant_usage.go`): after each claude turn `result`, inspect transcript (whole file on the process's first check, then from the previous position), replacing impossible `input_tokens` / `cache_*_input_tokens` in-place with 0
  (pad with spaces, preserving size, inode, reader offsets; subagent rows untouched), first saving `<transcript>.usage-backup-<time>` beside it. Values remain in process memory, so exit after repair (don't exit with background tasks; still repair for next startup).
- **Retry**: if the turn was "Prompt is too long", continue after repair with `assistant/usage_retry` (only a `<persona-context>` block, no App bubble); at most once per chat per 10 minutes. Don't retry without impossible usage (genuinely too long, retain error).
- Measurement (Claude Code 2.1.318, transcript copy + fake API): unchanged resume attempted compaction (`pre_tokens` 1.7M), empty summary returned "Prompt is too long"; zeroed usage skipped compaction and sent directly.
  Previously undelivered user messages remain in transcript; Claude Code combines them with the new message into one user turn (synthetic error replies excluded), so retry needn't include their text again.

### Trailing context-overflow turns self-heal before compaction (#24951)

A long conversation can be refused by the model or gateway with a context-overflow error that is not the impossible-usage case above: Claude Code writes a non-sidechain `assistant` record with `message.model == "<synthetic>"` whose text is `Prompt is too long`, `context_length_exceeded`, `maximum context/prompt length`, a `context window … exceeded` sentence, or a gateway numeric form such as `prompt length <N> exceeds max length <M>` (generalized over `prompt|input|request|message` and `max length|tokens`, with flexible whitespace and punctuation). The shared classifier `assistantwire.ContextTooLongErrorText` (`assistantwire/turn_failure.go`; the `ai` package carries the same hardened patterns in `ai/failure.go`, and the Web matcher in `web/src/lib/api-errors.ts` is a bounded port) stays negative on `command too long`, `line too long`, plain HTTP 400 text and output-side `max_tokens` / maximum output token-limit errors. An explicit output-budget refusal is checked before the phrase branch in all three classifiers: a vLLM-style message whose `max_tokens`/`max_completion_tokens` parameter is rejected as too large or illegal (even when the same text says `This model's maximum context length is 4096 tokens`) is an output-parameter error, not an input overflow, so the healer never prunes history for an output-budget mistake. The completion-split shape (`you requested 8208 tokens (16 in the messages, 8192 in the completion)`) is excluded only after a numeric size comparison against the ceiling named in the same sentence: the broken-out input share must be at or below `maximum context length is <max>` (`16 <= 4096`, and likewise `(100 in the messages, 5000 in the completion)` or `(3000 in the messages, 2000 in the completion)` with max 4096), in which case the completion/output budget caused the refusal; when the input share itself exceeds the ceiling (`(8192 in the messages, 16 in the completion)` with max 4096, thousands separators accepted), the input already overflows the window and the split veto is suppressed, so the text classifies as `context_too_long`. A genuine input-overflow phrase that merely mentions `max_tokens` incidentally still classifies as `context_too_long`. The bare Claude Code marker is matched as a strict whole canonical line rather than a broad prefix: `assistantwire.ContextTooLongCanonicalLine` (used by `CutOff`, and mirrored by the Web `parseAPIError` anchor) accepts case-insensitive `Prompt is too long` with surrounding whitespace and one optional trailing period, and the canonical `Prompt is too long · automatic compaction failed` line either bare or followed by a concrete reason after `:`, ` - ` or ` (` (for example `: no assistant message in summarization response`); the bare phrase was removed from the broad `APIErrorMarkers` prefix list, so an ordinary one-line reply that explains the phrase (`Prompt is too long means your request exceeds the model window.`) stays an answer and is not written as `turn_error`. The hub maps it to the stable code `context_too_long` in the chain `ToolSearchRefused → ImageLimitErrorText → ContextTooLongErrorText → AccountExhausted → ClassifyLauncherError` (`assistant/fleet.go`), stamps `turn_error_kind: "user"` through the same decoration as `images_too_large`, suppresses automatic Continue and scheduled-provider recovery (`assistant/agents_work_turns.go`, `assistant/limitwait/usage_limit.go`, `assistant/fleet_upstream.go`), and keeps readiness out of setup mode with no model-settings action (`assistant/readiness/readiness.go`); the localized card copy is `assistant-readiness.context_too_long_title/detail` in en, zh-Hans and ja and offers **Compact and send again**. The node classifies the same text as `TurnErrorUser` from a live result and an unexpected exit's stderr tail (`node/assistant_turn_failure.go`), and the Antigravity pane classifier mirrors it (`node/agy_desktop_pids.go`); `promptTooLong` (`node/assistant_usage.go`) delegates to the shared classifier so the impossible-usage repair retry covers the numeric forms too.

The transcript repair is modeled on the refusal prune in `node/claude_refusal_prune.go` and lives in `node/claude_overflow_prune.go` (with `node/claude_overflow_prune_test.go`). Because the user already clicked a failed `/compact`, the synthetic overflow entry is followed by a short local-command tail: a `queue-operation` for `/compact …`; an `isMeta: true` user row with `<local-command-caveat>`; a non-meta user row whose string content starts with `<command-name>/compact</command-name>` (the local-command invocation, which the overflow prompt predicate explicitly does not count as a new prompt turn); and a `system` row with `subtype: "local_command"`, `commandRun.command == "compact"` and the `<local-command-stderr>Error during compaction: …`. A failed `/compact` can also write its `<local-command-stderr>` (or `<local-command-stdout>` / `<local-command-caveat>`) as a non-meta `type:"user"` row, so every `<command-name>` / `<local-command-*>` wrapper on a user string is recognized as a local-command record rather than a new prompt turn. A successful compaction after the overflow writes a main-chain `system` row with `subtype: "compact_boundary"` and/or a user row with `isCompactSummary: true`; the scan treats either as a hard, non-reversible barrier: every prompt turn before it is sealed (its trailing-overflow flags cleared and the active-turn reference dropped), so a synthetic overflow reply that arrives after the summary — even before the next real user prompt, when Claude auto-continues from the summary — can never be re-attached to a pre-barrier turn and make a later heal truncate before the summary or, when the old round was the first, remove the whole JSONL. Such a post-barrier orphan overflow is modeled as its own tail turn whose start offset is the synthetic line itself, strictly after the barrier, so the prune removes only that error line and the records following it while the boundary, the summary and all earlier history stay byte-for-byte; a new overflow in a later post-barrier user turn is still cut on that fresh turn's own start. The scan therefore never truncates across a successful compact barrier and never deletes a transcript that contains one. The healer scans the whole line-oriented file with a bounded 64 KiB reader (long lines such as a 700 KiB tool result are handled), so a fixed tail peek cannot miss the overflow entry behind large preceding content. It walks prompt turns with their queue-operation prefixes and cuts the trailing overflow run at the first overflow turn's start offset — removing the poisoned prompt turn, its queue prefix and the whole failed-compact tail together — so the file ends at the previous clean turn boundary with every earlier line byte-for-byte intact; consecutive overflow turns are removed as one run. Before any mutation it writes a complete copy with mode 0600 to `<transcript>.overflow.bak` (suffix `.overflow.bak`, never `.jsonl`, so the projects scan and `claude --resume` do not take the backup for a session): the copy goes to a same-directory `.overflow-bak-*` temp file created with mode 0600, is synced and closed, and is atomically renamed over the prior backup; a copy or rename failure removes the temp file and leaves the previous backup (including its permissions) untouched, so a failed copy such as a full disk never truncates the last recoverable backup. A clean transcript or one ending on HTTP 500/429/auth/non-overflow synthetic text is not modified and creates no backup; `healClaudeContextOverflowTranscript` skips entirely when `claudeOpenElsewhere(id)` finds a live Claude session for the id in another client, and clears the path/meta caches (and drops `n.paths`/`n.pathsAt` when the file was removed).

Integration in `node/assistant_compact.go`:

- **Idle warm process**: at the top of `assistantCompact`, a live, idle (`!busy && !compacting`) Claude process with zero background tasks and a trailing overflow transcript — and no Claude session open elsewhere — is stopped with the same `takeAssistant` + `stopAndWait` machinery as the send-path refusal heal, followed by `clearTasks(id)` and `delete(n.ctxSent, id)`; the local process pointer is cleared and a `warmOverflowHealed` flag lets the call fall through to the cold-start branch even when `only_running` is true (the process was running and is intentionally stopped; the hub's meeting-room compaction must not get `not_running`). Because the overflow scan reads the whole JSONL without the process lock, the stop is preceded by an atomic in-lock re-check (`takeWarmOverflowHeal`): the same registered process must still be alive and `workingLocked()` must be false (no turn, background task, compaction, or delivered message Claude has not finished with, including a queued message in `p.written`); if work or a queue message appeared during the scan the claim fails, the process is left registered and the ordinary in-place `/compact` runs instead, so a message already delivered to Claude is never lost to the kill. The open-elsewhere ownership check excludes this node's own process tree beyond the tracked pid: exact pid, the same process group (a wrapper child), and a bounded parent-chain walk that claims the `claude_interactive` topology — the tracked `assistant-tui` bridge → its private foreground `tmux` server → the pane shell that `exec`s Claude Code in tmux's own process group and writes `sessions/<pid>.json`. A Claude in the desktop app or an undriven terminal has no chain to the bridge and stays reported as open elsewhere, so the kill guard keeps its protection. A process with `len(p.tasks) > 0` is left on the ordinary in-place `/compact` path; non-Claude agents and clean/other-error transcripts keep current behavior.
- **Cold start**: alongside `healClaudeRefusalTranscript` (refusal first, overflow second; distinct signatures), `healClaudeContextOverflowTranscript` runs for `agentKind == "claude"`. `pruned && hasCleanTurns` continues the normal cold spawn and `/compact` on the repaired history. `pruned && !hasCleanTurns` (the very first prompt turn overflowed; the backup remains) does not spawn a Claude process that would only answer "Not enough messages to compact": `completeHealedOverflowCompact` clears the same context caches as a `compact_boundary` (`contextCompacted`: ctxSent watermark, recovery/fallback/model-recovery state), calls `finishAutomaticCompact(id, true)` for an automatic request, records `compaction: done` with a finish timestamp and pushes the session list, and returns nil. That shortcut leaves neither a live process nor a JSONL row, so the ordinary session-list sources would omit the conversation and a Web client's `waitForAssistantCompaction` could never observe the new done state; `completeHealedOverflowCompact` therefore records a bounded (30-minute) fileless done snapshot for the id, and `sessionList` publishes it as a normal row with the state's `compaction: done` attached. The snapshot is the last-resort row: it is appended only after every real source (live panes and agents, external Claude processes, TRAE/Codex rows and the offline JSONL scan, whose rows are registered in the dedup ledger after the restart-interrupt marking) has run, so if the user resends and a real transcript or process reappears for the id inside the TTL (a fresh JSONL written and the process exited), that real row wins with its status, last reply and revision and the stale idle snapshot is skipped instead of shadowing it. The pushed row lets the compact-and-resend flow resolve `done` even when the state goes straight to done with no running phase, and then resend the original message.

When the **very first user turn alone** exceeds the gateway context limit there is no prior clean turn for `/compact` to summarize: Persona safely settles the compaction as done and keeps the complete `<id>.overflow.bak` backup on disk, while the context-too-long card stays available. The practical recovery is to shorten or split that first message (or start a new chat with a smaller opening); the backed-up transcript remains recoverable.

### Memory recovery after compaction

For the main and direction conversations, and the owner's other Assistant conversations on the assistant's machine
(not guests or clean scheduled rounds, #24669), the first input after a compaction carries a recovery context of at
most 6 KiB of UTF-8, including its markup. Task workers use at most 3 KiB. Another conversation reads only its own
scope: the to-dos it started, their decisions, user decisions that are global, sourced from it or relayed via it, and
its latest user inputs. A card answer is global only when it was answered in the main conversation (#25801). The node persists a checkpoint when the runtime
reports a compaction and consumes it only when an input carrying the matching recovery block is delivered. Failed
sends retain it; a node restart retains it through the hub's copy (#24652); an older delivery cannot clear a newer checkpoint. A snapshot prefetched before
idle-aware compaction is refreshed at delivery only when that input originally requested context. Intentionally
omitted guest/public context never triggers a recovery fetch. The block accompanies the next real input and does not start a turn.

The manager collects scoped to-do state, direction instructions, project `STATE.md` (falling back to the existing
project summary), effective user decisions and recent user inputs. A to-do lists its title, stage, supervision and
session references before its notes preview, which uses at most 200 bytes after escaping, including any ellipsis.
Main and direction recovery includes the last seven days of decisions; a worker keeps its own standing decisions
without that age limit. Agent decisions and reported outcomes are never labeled as user decisions. Each quote keeps a
durable source reference and is included whole or omitted; only state prose can be shortened. XML-sensitive source text
is escaped. The deterministic assembler accepts source records separately from collection so a unified ledger can
replace the legacy sources without changing delivery.
Guest, clean scheduled rounds, unrelated machine/session pairs and unmanaged conversations receive no recovery.

By default (`assistant.compact_instructions_mode = default`, and the accepted alias `none`), Persona adds no summary
instructions and leaves summary writing to each runtime's native compaction: Claude and Antigravity receive a bare
`/compact`, Codex receives no `compact_prompt`, and generated instruction files contain no compaction summary rules
(#42266). Setting `custom` delivers `assistant.compact_instructions_custom` verbatim to `/compact`, Codex
`compact_prompt`, and generated instruction files. Changes take effect on the next context load for Claude and
Antigravity, and on the next process start for Codex (which reads `compact_prompt` at startup). The earlier
`assistant.compact_summary_max_bytes` setting is retired and stored values are ignored. Discussion evidence capture,
the `PreCompact` discussion ledger, and idle compaction depend only on the conversation's compaction profile, not on
whether an instruction string is present.
Claude SessionStart(compact) has a separate recovery handler, including headless Assistant conversations. It waits
at most 1.5 seconds for the manager, using scoped records prepared asynchronously during regular context reads and
fresh user quotes. Prepared records expire after two minutes; recovery on a platform input reads the source records
afresh. A socket reply consumes its matching checkpoint only after a successful write. Hook-first and
stream-boundary-first ordering share that checkpoint; timeout leaves it pending for the next platform input.
Report-only hooks, guests, subagents and sessions not owned by the platform cannot use this handler.

### Manual compaction (2026-11-04, #1727)

User selects "Compact context" in any open Assistant conversation's menu, including direction and other persistent side
conversations: `POST /api/v1/assistant/conversations/{id}/compact` → node `assistant.compact` (`node/assistant_compact.go`).
Web, iOS and Android offer it when the hub advertises `assistant_compact`; progress belongs to the conversation on
screen. "Clear context" and "New main chat" remain main-only. This manual action does not change automatic compaction
windows or any main-only automatic policy.

- Same path as idle compaction: write `/compact` into an existing process, or start with `--resume` (chat's previous launcher / model); Codex uses `thread/compact/start`; assistant-capable runtimes such as Antigravity receive bare `/compact` via `session.send` (`node/assistant_runtime_compact.go`) and refuse `only_running: true`.
  A Codex Agent on an app-server takes the same call when sent `/compact` alone (#10188, [codex.md](../integrations/codex.md) "Sessions on the daemon (app-server route)").
  A guest conversation (a meeting's room too, which the manager compacts in long meetings: [meeting-minutes.md](meeting-minutes.md) "Long meetings: lean batches and compaction (#8253)") resumes as on any message, with its guest flags and settings from its record; one whose launcher runs another agent by now is refused, nothing started (#8253). The manager compacting a room sends `only_running: true`: a process that is not running is refused with `not_running` instead of being started only to be compacted (an older node ignores the field).
  Answering or already compacting returns 409, not queued: users can't see when a `/compact` queued behind a turn begins.
- Progress lives in node session state (hub Postgres), sent with session lists as `compaction`: `running` → `done` on `compact_boundary` (Codex `thread/compacted` / `contextCompaction`);
  if turn `result` arrives first without a boundary, `failed` with Claude Code's original error (e.g. "Not enough messages to compact" for short chats).
  Claude Code's stream-json can report cancellation as local command output just before an empty result, so the node uses that notice to explain the failure.
  10 minutes without result, process exit, or node restart means `failed` (`reapAssistants` checks each minute). Automatic compaction triggered within a turn doesn't change it.
- If manual or idle compaction fails with a bare upstream `400 INVALID_ARGUMENT` or an input context or payload limit,
  the manager can start one new segment in the same idle Assistant chat. Main, direction lead and side chats keep their
  history, role, machine, launcher and model. This uses the existing `fresh_segment` handoff and its safety checks,
  even when routine idle rotation is off (the default). Disabled segments, pending work or input, and cooldowns still
  block the switch. A refused handoff leaves the failure visible and does not retry that compaction. Cancellations,
  transient errors and other failures do not trigger recovery.
- The manager excludes standalone compaction from work-turn tracking, including when a runtime reports Working during the operation.
  Supervised tasks retain their waits through compaction. Transcript `/compact` and boundary remain "Compact context" / "Context compacted" notices;
  clients draw one divider per compaction: "Content above compacted · Manual · Nk tokens before compaction".

### New main chat (2026-11-04, #1727)

A long-used main chat accumulates large context; users can replace it: `POST /api/v1/assistant/main/new` (assistant route, `assistant/start.go`).

1. Reject if the old main chat is answering or compacting (409 `busy`); App supplies its observed main-chat id (`expect`), rejecting if another device already changed it (409 `main_changed`) rather than replacing the new one again.
2. Carry background (`carry: summary`, default): node `assistant.handoff` extracts the latest compaction summary from the old transcript (Claude `isCompactSummary`, Codex `compacted`, up to 12k characters)
   plus subsequent text messages (up to 12, 6000 characters, `<persona-context>` removed), stored in settings `assistant.main_handoff`.
   With `assistant.main_handoff_skips_background` on (`persona_settings` only; off by default), the manager asks the handoff
   with `skip_background`, and those messages are only the owner's own exchanges: a round the owner did not start
   (supervision, another conversation's message, a patrol, a follow-up, a task notice; `prompts.BackgroundRounds`, the same
   kinds as "Interjecting while it answers") is left out with its replies, by the node and by the hub's stored history
   alike. The summary is carried either way. A node that predates the flag ignores it and hands over every round.
3. Clear `assistant.main`, add old id to `assistant.former_main` (up to 10, in profile `keep`, so hub ensures node always lists them),
   rename "Old main chat · Through M/D" (user-assigned, not overridden by autonaming), archive—all in one assistant operation.
4. The next main-chat message creates a new session (App `POST /api/v1/assistant/conversations` with `main:true`, Lark bot / plugin main-chat sends created by assistant with `main`, all via `Chat.Start`),
   with `assistant/main_handoff.md` prepending background as `<persona-context kind="context" title="接上旧主对话">` (`title` means "Continue old main chat"; App context tag), then clearing it;
   `carry: none` still includes the old main-chat id, allowing `conversation_read`.
   Android first creates an empty `prompt`, then sends separately: bind background to the new session id (`for`) and include it with the first `POST …/messages` or Lark / channel message, all through `assistant.send_params`, not as a separate turn.
   An empty or whitespace-only prompt with no images reserves an idle conversation without fetching a live snapshot or
   sending model input. Its first real message carries the snapshot and any runtime initialization instructions;
   those instructions survive a node restart or a refused send until delivery succeeds. An image-only prompt still
   starts a turn. The same rule applies to Claude Code, Codex and assistant-capable runtimes.
5. The old main chat's open tasks follow (#4866, `assistant/main_handover.go`). When the new main chat starts, each task's `supervision.supervisor` and `origin` move to it together, as a closed leader's workers are rehomed. The ledger stays as it was: criteria, reviews, round, parking and owner waits.
   A task waiting for review is signalled again to the new main chat. The planning direction lead supervises its own tasks and main supervises other dispatches; only a previously assigned legacy background notice may still finish in the old background conversation. The card of each task the new main chat now supervises goes there with an active hand-off badge; the archived chat keeps its history.
   A leader keeps supervising its tasks; only their `origin` moves. Closed tasks, the owner's own to-dos and other conversations' tasks stay where they are.
   Making another conversation the main one in the settings (`PUT /api/v1/assistant` `main`) hands over the same way.
   The supervision loop also moves whatever a former main chat (`assistant.former_main`) still holds. That covers switches made before tasks moved, and a move a restart cut short.

Why:

- **Don't create immediately**: without a user's first message, we'd have to invent one, making the first message machine-authored. Deferring matches the existing "no main chat yet" flow all clients support.
- **Carry compaction summary, not knowledge base**: people, groups, projects, memory, live snapshots already exist for every assistant chat (CLAUDE.md, tools, message snapshots); carrying them duplicates content.
  What's lost is chat-specific conclusions and ongoing work, exactly the compaction summary. Without compaction, carry only recent messages; confirmation suggests compacting first.
- **Don't delete old chats**: archive only removes from lists; sending again automatically restores them (`Archive.ReopenForMessage`).
- **Tasks follow the main chat**: the new main chat owns both the ledger and supervision of the open tasks it inherits; a legacy background conversation only finishes notices already assigned to it, and nobody reads an archived chat.
  Every check that compares a task's supervisor with a conversation would treat the new main chat as an outsider:
  its `agent_send` would reach the agent as a side conversation, the done judge would discount the agent's next turn, and `agent_supervise` would refuse.
  Receipts and reviews would also go to the archived chat's feed.

iOS / macOS (#1762): avatar top-bar menu (same Mac menu, also sidebar main-chat context menu) adds "Compact context" / "New main chat…", shown only with hub features `assistant_compact` / `assistant_main_new`.
Status above input (`MainConversationActionsView.swift`): "Compacting context…", `done` shows "Context compacted" for 4 seconds, `failed` shows dismissible "Compaction failed: …";
show `done` / `failed` only if this page observed `running` transition or completion is recent (within 1 / 10 minutes), never ancient results on opening (`MainConversationActions.shown`, same as web).
New-chat confirmation is a form sheet, "Carry the old chat's summary" on by default; success returns to empty main-chat page, and the first message starts it via the no-main-chat flow. Divider wording matches web / Android.

### Idle auto-rotation (#20711)

**Settings › Persona › Auto-rotate main chat** serves people who keep one main chat for a long time. It defaults to off.
The manager checks every minute while running. A known main chat must be idle for at least the configured time and have
reached either the input count or the age limit. Active turns, compaction, pending questions and approvals, and queued
or undelivered input defer rotation. Age starts when the chat starts. If the runtime leaves out the creation time,
the manager uses activity near the start of the transcript as a lower bound. The manager counts the user's inputs
from the chat's navigation index and reuses that count for an unchanged idle transcript.

The manager reads the existing summary and recent messages with the same handoff as **New main chat**. A concurrent
write during that read takes precedence. The final archive, handoff and main pointer are saved together so a failed
write keeps the current chat. The next message starts the new main chat, with the same task and remembered-grant
handover as a manual replacement. The web keeps an **Open previous chat** link above the main chat and its empty
composer after the rotation. Use the manual `/clear` action to start from scratch.

`GET/PUT /api/v1/assistant` exposes `idle_auto_rotate` (boolean), `idle_auto_rotate_minutes` (1–10,080, default 240),
`idle_auto_rotate_turns` (1–10,000, default 100), and `idle_auto_rotate_days` (1–365, default 7). The same keys with
the `assistant.` prefix are available in `persona_settings`, with owner approval for writes. `main_rotated_from`
is the optional, read-only machine and session reference of the automatically archived predecessor.

### Clear context (2026-11-12, #5095)

"Clear context" (web: `/clear` in the main chat and its ⋯ menu) is Cindy's `/clear` for the main chat: the context is cleared in place and the next message starts with a fresh one.
`POST /api/v1/assistant/main/clear` (hub feature `assistant_main_clear`, `Chat.Clear` in `assistant/conversation/mainchat`). Past the check it runs to the end even when the app stops waiting (`context.WithoutCancel`):

1. Under the same lock as `main/new` and `Chat.Start`: `expect` as for `main/new` (another device's change since is refused, 409 `main_changed`); a background an earlier `main/new` left waiting (`assistant.main_handoff`) is dropped; the conversation is put away as `main/new` puts it (`putAway`): first in `former` (so its machine keeps listing it), renamed "旧主对话 · 至 M月D日" and archived.
2. After the lock (the node may be slow, and every main-chat message waits on that lock): a turn is no refusal (Cindy stops it too). Persona's own process for the conversation is closed (`session.close`; the node stops it with what it ran in the background, so nothing starts another turn there) and a question it waits on is withdrawn. A conversation the user resumed in a terminal (a pane) is not closed: the node's `session.close` would close that terminal (`closeMain` is in the terminal guard's list as a user action; `session.stop` refuses assistant conversations). Unlike the Stop button it does not stop a Feishu request the conversation reports on (`UserStopped`): that would interrupt the Agents on the tasks it handed out, and a clear leaves that work running. A failed close is logged.
3. Nothing is carried over: no summary, not even the old id. The next main-chat message starts a new conversation without `--resume` (`Chat.Start`) and with that message alone.

Why archive and not delete or hide in place: the old conversation's id is what other flows keep: to-dos and tasks it handed out (their origin, reports and briefs), `conversation_read`, the knowledge base's reading of past conversations and the run history. Archiving keeps all of them working and the messages reachable under **All chats › Archived**; sending to it again restores it (`Archive.ReopenForMessage`). Why a new conversation and not the same id: the session id is the runtime's own (Claude Code's transcript, Codex's thread), and a fresh context is a new one.
`former` keeps the last 10 main conversations put away, by New main chat and Clear context alike: someone who clears often pushes older ones out sooner, and those are then ordinary archived conversations (still listed while their machine lists them, still found by id).
Why a risk-only confirmation (#18013): clearing is still reversible, but a running reply, a pending card or an unsent
attachment can be left behind, so those states first ask in the app's own dialog. An idle clear remains immediate. The
`+` menu no longer duplicates `/clear`; the command and the top-bar menu remain. After success an eight-second toast links
the archived conversation. "New main chat…" stays for carrying a summary over.

Android offers it in the main chat's title menu and as `/clear` in its `/` list (`docs/android/android.md`). iOS offers it
in the avatar menu and the sidebar main-chat long press, and in the `/` list where that composer offers commands (#5100).
Neither `+` sheet includes it. Without `assistant_main_clear` none of it shows. After it, the page stays an empty
conversation (the same top bar and composer); the first message starts the new main chat, and the toast action opens the
archived one. A 409 `main_changed` refreshes and shows what the hub has.

## Scheduled tasks

Previously two systems: routines (daily time) and follow-ups (one-shot wakeups from `schedule_followup`), in separate settings;
App "Scheduled tasks" listed only routine switches. For "check every 30 minutes", the assistant scheduled the next follow-up at each turn's end:
removed from the list when the turn began, so an hour blocked on unanswered Bash approval left the page empty, impossible to inspect / edit / stop.

Now one `Task` table (`assistant/schedule/schedule.go`, settings `assistant.tasks`), four `repeat` types. Model input retains its runtime role but carries persisted message-source metadata: `once` is `source.kind="followup"`, `daily` / `interval` / `cron` are `source.kind="patrol"`. The same source accompanies an existing-chat run, reuse of a task's own chat, and a new-chat fallback. Clients retain the legacy `injected` detail but exclude these messages from user bubbles and user-only navigation ([protocol.md](../protocol/protocol.md), "Message source").

- `once`: one-shot follow-up, disabled after running and retained one day (hidden in App) to link "schedule the next one", then removed;
- `daily`: daily / selected weekday time; over 30 minutes late skips with a record;
- `interval`: every N minutes (5 minutes–7 days), `at` is next run, advanced on original cadence; missed during downtime runs once on return, then counts from now.
- `cron`: a standard 5-field cron expression (`minute hour day-of-month month day-of-week`, or `@hourly` / `@daily` / `@midnight` / `@weekly` / `@monthly` / `@yearly` / `@annually`) in `cron`, read in the user's time zone. The rule is parsed and matched by the shared `server/internal/cronrule` package, which `assistant/schedule/schedule_cron.go` uses (#4399). Runs like `daily`: the times missed during downtime count once, as the latest of them, which runs when it is under 30 minutes late and is skipped with a record otherwise.
- `catch_up_window_minutes` is an optional per-task widening of that calendar grace for `daily` and `cron`. Omitted or `0` keeps the default 30 minutes; an explicit `30`–`1440` allows the latest missed occurrence to run once when it is less than that many minutes late. All older occurrences stay collapsed into that one decision: there is no backlog replay. If the latest occurrence is outside the window, the task records one missed skip. Pending-dispatch recovery after a restart and briefing occurrence matching use the same window, and a run more than 30 minutes late is told its original due time. `once` and `interval` refuse the field because their existing late-run behavior already coalesces; an edit that omits it keeps the stored value. It is accepted by `schedule_routine`, the recurring forms of `schedule_followup`, and `POST` / `PUT` / `PATCH /api/v1/assistant/tasks`, and is stored with the task in `assistant.tasks` without a migration.

A recurring check-in sent back to a direction's lead conversation includes up to 20 open to-dos in that direction with no active Agent, no assigned person or external session, and no due date or time. It skips work set aside for later and shows how many additional items matched. The list is context to help the lead plan its next work.

**Cron expressions** are parsed by `github.com/robfig/cron/v3`; the hub adds the rest:

- Matched on the wall clock of the user's time zone, so a clock change never runs one time twice: the hour a fall-back repeats runs once (its first pass), and a time the clock skips (spring forward) runs shifted by the gap (02:30 → 03:30), at most once even when that is also a time it runs anyway.
- Day of month and day of week follow Vixie cron: when both are restricted (neither starts with `*`), a day matching either runs; otherwise both must match (`0 9 */2 * 1` is odd days that are Mondays). Day of week 0 and 7 are both Sunday.
- Two runs are at least 5 minutes apart (as `interval`), checked from the minute and hour fields. `@every`, a seconds field, `TZ=` / `CRON_TZ=` and an expression that matches no date in five years are refused with the field and what it takes (`assistant-schedule.cron_*`; English for the tools).
- The words for an expression (`cron_text`, the preview's `text`) come from `github.com/lnquy/cron` in en / zh-Hans / ja; none when a day field is a step from `*` and the other is restricted, since the words would read Vixie's "both" as "either". `next_runs` always shows what it does.
- `schedule_routine` takes `cron` instead of `time` / `weekdays`, `schedule_followup` instead of `at` / `every` (a run of a one-off that reschedules itself with `cron` turns it into a cron task). Their replies give the expression, its words, the time zone and the next 5 runs, so the model can check them against what was asked.
- A routine can set `run_if` through `schedule_routine` (with the owner's approval) or from one of the user's own signed-in devices through `POST` / `PUT` / `PATCH /api/v1/assistant/tasks`. Adding a new `run_if` or substantively changing an existing one over REST with any other credential (the hub master token, an unredeemed pairing code, an extension, or a restricted device) is refused with `403 routine_check_needs_device`; omitting `run_if`, echoing an unchanged `run_if`, or sending `null` to remove it remains allowed. Give a shell `command`, an optional `timeout_s` (default 30, from 1 to 60), and `on_error` (`run` by default or `skip`). The node runs it in the owner's shell before any briefing facts or conversation turn. Exit 0 proceeds, exit 1 skips and records the first line of output, and other failures (including timeout or an unreachable node) follow `on_error`. If the run proceeds after a check failure, its history entry includes `run_if_error`. A skip sends no push and does not advance briefing state. One-off follow-ups, **Run now**, and automatic retries of an already admitted run bypass the check. Omit `run_if` to keep it, or send null to remove it.
- Older apps: iOS reads an unknown `repeat` as `once`, and Android and the web send it back without `cron`; a `PUT` without `cron` keeps a cron task's rule and saves the rest (title, prompt, on / off, permission mode). The legacy `GET /api/v1/assistant/followups` lists cron tasks with the other non-daily ones. Clients show cron tasks when the hub has `task_cron`.

`until` is optional on a repeating task. It is stored and compared in UTC and shown in the user's time zone. One-off tasks ignore it, and saving a one-off clears it. Omitting `until` on update keeps the stored time; `null` clears it. Once that time is reached the task is turned off and a skipped run is recorded instead of running.

**Waiting for a reply.** After writing to someone (`larkx_send`, `message_send`), a conversation can wait for the answer instead of only looking again at a set time: `schedule_followup` takes an optional `wake_on: {source, chat, thread?, from?}` on a one-off (`assistant/schedule/schedule_wake_on.go`). `source` is the connector, `lark`, `larkx`, `larkcli` or `whatsapp`; `chat` the chat's id (`lark` also accepts `chat:<id>`; `whatsapp` takes the chat's JID, such as `<number>@s.whatsapp.net` or `<id>@g.us`, with an optional `whatsapp:` or `chat:` prefix); `thread` a lark-cli topic (the other sources read a whole chat); `from` the user ids or display names whose messages count, matched whole and ignoring case (on `whatsapp` the sender's JID, or its number alone, with or without `+`). A group needs `from`; a direct chat without it counts anyone but the user. The tool reads the chat once as it is set, so a chat it cannot read now, or a group without `from`, is refused before anything is saved.

- A reply is a message the user did not write, by one of `from`, after the follow-up was set, or after the user's own message at most two minutes before that (the other side can answer before the conversation gets to `schedule_followup`).
- When one comes in, the follow-up's time moves to now and the messages that woke it are saved with the task, under the schedule lock, before the scheduler runs it. The run is told who wrote what, as other people's words (`prompts/assistant/task_wake.md`). A hub restart neither loses the reply nor runs the follow-up twice, and a run that waits again with `wake_on` never counts the messages that woke the run before it.
- Without a reply it runs at `at` like any one-off, told whether anything answered by then. One run and it is done, which is its expiry.
- The chat is read through the connector's conversation page (`inbox.thread_page`, the read the apps' chat view uses), never from the Inbox item: a larkx chat is one Inbox item showing only its newest message, so a reply someone else talked over seconds later would be lost there. It is read after an Inbox round brings something new in that chat, and every two minutes in any case: a muted group or a lark-cli group without a mention never reaches the Inbox, and a restart misses rounds.
- Reading changes nothing in the Inbox. A waited chat is triaged, handled by the AI twin and routed as before; an external source binding, by contrast, holds its chat out of those.
- Only a one-off waits. `every` or `cron` with `wake_on` is refused, a run rescheduling itself without `wake_on` stops waiting (and may become a repeat, as before), and an app edit into a repeat drops it. A standing watch on a chat is an external source binding (`external_sources_write`, [protocol.md](../protocol/protocol.md) "External source bindings"), which delivers each new message with its own routing, digests and filters; a repeating task woken by each message would run a model turn per message without them.

**Watching for updates (#21459, #21594).** Requests like "tell me when Alice emails me" or "let me know if someone
mentions billing in this chat" create deterministic server watch rules (`watch_source`, `assistant_external_watches`)
instead of polling on a timer. Each rule specifies what to match (source plus optional senders, keywords, or
`@mentions`; the mention `dm` matches a direct chat with a person, so `["me", "dm"]` means "@me or a direct message"),
what to do on match (`notify` for a zero-model direct push or `wake` to ask Persona to read and follow
up), and whether it stays active until turned off (`one_shot: false`, the default) or triggers once (`one_shot: true`).
Everyday app UIs list, pause, resume, and delete watches through the plain-language `/api/v1/assistant/watches` routes
and reload live on `assistant_watches` events (`server/internal/assistant/externalsources/external_watches_routes.go`,
[Everyday watch rules API](../protocol/protocol.md#everyday-watch-rules-api-21594)).

**Automatic reply on a watch match.** A watch on a Lark source can carry `ack_text`: one fixed sentence of 1 to 200
characters on a single line, without control characters or `<at` mention markup. Each time the rule matches, the hub
sends exactly that text, with no model run, as the owner into the Lark chat or topic of the matched Inbox item, through
the Inbox reply call (`inbox.reply`) (`server/internal/assistant/externalsources/watch_ack.go`). Nothing is filled into
the text, and the rule has no target field: the reply always goes to the chat or topic the message came from.

- Creating or resuming a rule with `ack_text` always shows the owner a confirmation card with the text and the limits
  below, as an outward action. `user_requested`, fleet autonomy and autonomous mode cannot skip that card, and neither
  the assistant nor an extension token can approve it for the owner. A rule cannot be edited, and pause, resume and
  delete refuse `ack_text`: to change the text, delete the rule and create it again, which shows a new card.
- The checks, the reservation and the ledger record below take a few local database reads and writes; the send itself
  runs in the background, so a slow or failed reply never delays or blocks the rule's notification or wake. When the
  hub stops, a send still in progress is cancelled and its outcome is saved as `failed_or_unknown`.
- Each chat or topic gets at most one automatic reply per hour, across all rules: when two rules match the same
  message, only one replies. The cooldown belongs to the chat or topic, not to the rule, so deleting a rule and
  creating it again does not reset it. The built-in Lark connector keeps one Inbox item per chat, so for its items the
  whole chat shares one cooldown. A rule also sends at most 10 replies per hour. The hub reserves each reply in
  Postgres (`assistant_external_watch_acks`, one row per chat or topic, with expired rows removed in small batches as
  replies are reserved) before it sends, and a failed send is not retried.
- Only a message that reached the hub less than 15 minutes ago gets a reply. A match that is delivered again later,
  after a failed notification or wake, is caught by the one-hour reservation within the hour and by this age limit
  after it, so one message never gets two replies; and after the hub was down, older messages waiting in the queue get
  none.
- No reply is sent when the event is not from Lark, has no Inbox item, or has no sender (a system message); when the
  Inbox item has no source, or is done or merged; when it is a bot handoff, or a one-to-one chat with a bot or app;
  when the owner or Persona already replied to the newest message or to the message that matched (the owner's reply
  the Lark connector reported, the group state recording a reply, or Persona's own sent reply); when its connector cannot reply to it; or when the
  item comes from lark-cli, whose replies need a chosen sender identity. Items of the built-in Lark connector (a `lark`
  block, no generic `connector` block) reply into `chat:<feed>` (`chat:<account>:<feed>` for another account), the
  thread a reply from the Inbox uses; other connectors' items reply into their `connector.thread`.
- Each reply carries its own `client_id`, derived from the rule and the event, so the Lark gateway does not drop a
  later automatic reply in the same chat as a repeat of the same text.
- Before sending, the hub records the reply in the sent-as-user ledger (`let_through` kind `watch_auto_reply`) and
  does not send if that record cannot be written. The ledger row names the rule (`origin` holds only `watch_id`), not
  a conversation, so an automatic reply never makes any conversation start following the chat. After the send it saves the outcome (`sent`, `already_delivered` or
  `failed_or_unknown`). Every skip and failure is logged with the rule and Inbox item ids, and none of them stops the
  rule's notification or wake.
- The Lark connector's events do not say whether a message in a group came from a bot, so a bot's message in a
  watched group can still trigger the reply.
- Because the reply goes out as the owner, the Lark connector treats the chat as answered by the owner and files its
  Inbox item as replied.
- A profile export leaves `ack_text` out on purpose: an import creates rules without a confirmation card, so imported
  rules never reply on their own. To restore an automatic reply, create the rule again and confirm its card.

**Skip one occurrence (#12075).** In Web Scheduled tasks, open the actions for an active daily, interval or
cron task and choose **Skip next run**. The row shows the scheduled time you selected. **Cancel skip**
is available before the chosen time. The hub checks the selected time and the saved skip
before applying a change, so an outdated page cannot clear a later skip.

The occurrence appears in history as **Skipped by you** and does not count as a failed run. The next
scheduled occurrence follows the existing rule and its usual catch-up behavior after a restart.
**Run now** is still available and leaves the scheduled skip pending.

Editing the schedule's time, rule, or enabled state can replace the selected occurrence. After
a conflict, review the current time before trying again. Older managers keep their existing schedule
actions. To verify the Web flow, run the mock hub with `MOCK_SKIP_OCCURRENCE=1` and use
`node web/e2e/task-skip-occurrence.mjs`. Use `MOCK_SKIP_OCCURRENCE=legacy` and the script's
`--legacy` option to check older-manager behavior.

**Last run** (#10182): the scheduler saves a run's `last_run` before the run starts (a restart in between loses the run rather than repeating it), while `last_status` / `last_error` change only when the run is recorded (sent, failed to start, skipped, its turn failed). The task also stores when the run that outcome is of started (`status_run`: the recorded run's own start, an automatic retry's being the retry's, so a Run now that ended without starting its conversation never lends its time to another run's outcome; a task saved before it has none, which means `last_run`). Every view shows the outcome with that time: the live snapshot's daily tasks, `list_followups`, and `GET /api/v1/assistant/tasks`, which sends it as `last_run` and never sends `status_run`. So a run that is still starting shows the previous run with its own time and outcome, not its own start with the previous outcome: a morning briefing read "last run today 08:45 failed" about the day before's failure while it was starting, and told the owner its run had been recorded as failed. A run lost to a restart leaves the previous run shown until the next one; nothing marks a run as running. Recording an outcome makes the next message take a new live snapshot.

**Tasks it hands out** (#8045): a round's `task_plan` follows the plan rules ([unified-entry.md](unified-entry.md) "Plans"), and `user_requested` counts for nothing in it. A writable task waits on its card unless the owner let this scheduled task start its kind, on the card of one of its own rounds: the task's `start_grant`, shown with Remove on its page and dropped when the task changes. A task with a grant runs each round in a new conversation without the live snapshot, and a round that reads anything from outside (mail, Inbox, web pages, a shell) keeps the card; a task given facts, the report or a state note never offers a grant ([unified-entry.md](unified-entry.md) "A scheduled task's own start grant").

**Wait for main-chat setup** (#4253, `assistant/schedule/ready_gate.go`, design `docs/assistant/onboarding.md` 4.4): due runs check readiness without probing / tokens; if a required step (computer, Claude Code, model) is blocked, skip with "Computer or model not connected yet; skipped", no push / retry. Check only what's needed: follow-ups to another computer don't await assistant computer; tasks using another launcher don't await main-chat Claude / model. "Run now" isn't blocked (user must see actual errors), nor one-shot tasks (reminders, assistant follow-ups): they disable on due, so skipping loses them; send normally, push failures, retry once. If a user-action setup step (no computer, not logged in, invalid key…) causes a skip, store `routines_waiting` in `assistant.readiness` (not sleeping / offline computers; wakeup isn't news), clear before the first full-ready run (`mode: full`), and add a main-chat activity `notice`. Default morning briefing stays enabled.

Readiness skips carry the optional persisted `not_ready` flag (#1857). The failure-streak counter ignores them, including temporary sleep / offline skips: they do not increase or reset the streak, and cannot trigger its notification. Other failures and skips still count as before. Existing history without the flag is not reclassified from its localized error text; the ready-again notice above is unchanged.

**Failure and retry**: node accepts `assistant.send` before model output, so runs ending in API errors (quota, removed model, upstream 503) formerly counted successful.
Before a turn is allowed to finish, node's bounded transient recovery may keep it working through a same-model retry (scheduled task execution does not switch models; [../integrations/claude-integration.md](../integrations/claude-integration.md) "Headless assistant"). The watcher therefore does not mistake an intermediate provider error for the run's outcome.
`watchScheduledRun` now follows the final turn, reads final text, records API errors as failed, pushes "Scheduled task failed: …", and retries after 3 minutes once
(`Retried`, no further push on repeat failure). Retry uses the task **then** in the table, not the startup copy (before #2313, users followed failure push and disabled / deleted it,
yet it silently reran the old prompt 3 minutes later): deleted tasks don't retry, disabled repeating tasks don't retry, once follow-ups disabled on due still retry, edited prompts use new text.

**Repeated empty answers (#26235).** A run whose turn ends with an empty model answer (no reply and no tool call, a turn the hub marks
`no_output`, or `model.run: empty answer`) still gets the retry above, but it also adds to the task's empty-answer streak, which is saved
with the task (`empty_answer_fails`, `empty_answer_until`, `empty_answer_input`) and so survives a hub restart and a new run generation.
Each empty answer in a row holds the scheduler back exponentially (5, 10, 20 minutes, the same steps as the deterministic
configuration/auth backoff, whose `deterministic_fails` it leaves alone). After three in a row the task stops running on its own: no
scheduled run, no automatic retry (a once follow-up that was switched off when it became due included), no next run in the views, and
its last error says it paused and why, in the one failure notice. Only a real success, **Run now**, switching it back on, or a change of
what it runs (its prompt, model, effort, permissions, computer or conversation) clears the streak; scheduler ticks and automatic attempts
never do. The task's own launcher, model and effort are read from its model record (`task.<id>`), where the task editor and the schedule
tools save them; a change of the main chat's or another default model is not the task's own and keeps it paused. A run recorded while an
edit is being validated keeps its streak, and the edit still saves. Route health (the purpose circuit) is counted separately and still applies.

**One failure notice per error (#17289).** A repeating task's consecutive failures are kept in history exactly as before, but the generic failure push is coalesced by a normalized error fingerprint. Volatile request IDs, timestamps, long numeric or hexadecimal IDs, durations, case and whitespace do not make a new error; model IDs and meaningful status codes do. The first failure alerts only after its supervisor relay is durably kept or the hub accepts the push. Later failures with the same fingerprint are recorded without another push while that alert was covered; a changed fingerprint alerts again with the previous fingerprint's run count and the total consecutive count; the first genuinely completed success after an alerted sequence sends one recovery notice with the total. Outcomes settle by run start, so an out-of-order watcher cannot duplicate an alert or announce a recovery before an earlier run ended; a watcher that reaches the existing 30-minute bound is abandoned and is not a success. The counters and pending deliveries live in the optional `assistant.failure_notices` setting, separate from `assistant.runs`; a storage failure or crash prefers another delivery over silence, so it can duplicate a notice. A 10-second sweeper retries definite delivery failures and owed recoveries with capped exponential backoff, one attempt per sweep and at most eight attempts, even when no later run happens. One-off follow-ups, manual runs, unknown delivery, page routines and Facts/Report briefings keep their existing paths; busy and readiness skips are not failures and do not end a sequence.

### Task execution context

The web task editor's **Advanced**, before the prompt, is an advanced group for people who need a task to use
a particular assistant backend, model, computer or directory. Its collapsed summary shows the launcher name, actual
agent backend, model and thinking effort. Every untouched control explicitly follows Assistant, with known inherited
values shown; its title and summary share one line. Task rows use the same summary from their effective `execution`,
while older responses without it keep their legacy display. After a computer's catalog loads, its rows show the saved
launcher ID for entries missing from that catalog. The saved fields stay unset so future Assistant changes
still apply. It reuses the chat's
assistant-compatible launcher list (`purpose=task`), model picker and capability-derived thinking choices; it never changes Main chat.
Only the explicit task purpose computes computer-scoped task inheritance; `purpose=assistant` keeps the ordinary
Assistant picker default. Every editor discovery request names the same chosen manager as the task save. Defaults,
launcher lists and model catalogs are scoped to that manager as well as the computer and launcher, including while
requests are loading or fail; a former manager's late answer cannot replace them.
Plain-text prompts work independently of rich input and content references.

`POST /assistant/tasks` and `PUT /assistant/tasks/{id}` accept sparse `launcher`, `model`, `effort`,
`execution_machine_id` and `cwd` fields. Omission keeps a saved choice; an empty string restores inheritance.
The `schedule_routine` tool also accepts `execution_machine_id`. Omit it to inherit on creation or keep the current choice on edit. Pass a computer ID to switch or `""` to resume inheritance. The selected computer must support the task’s launcher and model.
`execution_machine_id` is the execution computer, distinct from `machine_id`, the source conversation's computer.
Model overrides retain the existing `model_config.overrides.v1.task.<id>` record and `task.<id>` purpose. Saves that
change both records use the existing settings transaction and publish neither on failure. `model_revision` is the
model record's optimistic revision; a stale supplied revision returns 409. Execution-aware clients include it for
deliberate changes, including a choice equal to today's default. Old clients that omit these fields keep them.
An unversioned launcher/effort-only echo whose effective binding is unchanged preserves the saved record and creates
no provider or computer pin. Explicit clears remain clears. Old dormant `model_config.task.<id>` records remain inert.

Inheritance is resolved on the execution computer, then uses the existing `MergeModel` contract. A shared managed
provider retains its binding across computers in scope; a local launcher on another computer takes that computer's
compatible launcher defaults, even when its alias matches Main chat's. Its model, effort and profile are not
copied from another local provider. The picker reports the same computer-scoped defaults. A different explicit provider
starts from its own defaults. A model or effort override pins the effective provider so a later
Main chat switch cannot pair it with another agent. Task-specific choices require the task's own conversation. Turn off
**Continue the original chat** or enable **Start a new chat for each run** on a repeating task. That setting keeps its
source available for later reference. Agent means a real headless-capable launcher, including compatible
runtime launchers, rather than an orchestration role. Work-only computers remain excluded.
This includes pinning the computer already inherited from Assistant when the save omits `execution_machine_id`.
An explicit empty computer restores computer inheritance; clearing the launcher/model/effort and computer restores
full inheritance. An untouched task stays sparse. The editor shows a validation error and
disables Save and Run now while source-chat continuation and explicit execution choices coexist. Empty patches
can clear historical choices without requiring a live computer; toggling continuation back on revalidates them.
Existing source tasks may retain their unchanged legacy launcher/effort-only metadata, which did not affect the source
chat's execution. Both title edits and runs keep that source's actual context; new execution choices still require
the task's own conversation. A saved model, directory or execution computer does not qualify for this compatibility.

The shared `TaskExecution` contract (`assistant/schedule/schedule_execution.go`, web `lib/routines.ts`) is returned as task
`execution` and stored on each dispatched run as `execution`. It contains `machine_id`, `launcher`, `agent`, `model`,
`effort`, `cwd`, `permission_mode` and a non-secret configuration `fingerprint`. Older run snapshots may retain
`runtime` as compatibility evidence: a former Agent SDK task context starts a new conversation; new Claude runs
follow the current CLI-only policy. Assistant-capable runtime launchers remain independently supported.
Empty model/effort means the launcher's own default; it does not claim an unobserved concrete model.
`execution_error` reports an unresolved
configuration on the task view. A task's `launcher`, `model`, `effort` and `model_revision` describe its saved override.
Content-reference consumers must use this same selected computer, launcher/runtime and directory for discovery and
execution, rather than making a parallel context or reading files on the web host.

`cwd` accepts an existing absolute or `~/` directory on the execution computer. Leading or trailing whitespace is
refused instead of changing the chosen path. `assistant.directory` resolves its
symlinks and checks directory read/search access there, with the workspace resolver's protected-path restrictions.
Saving and each run validate it; the node checks again before sending. Validation never creates the requested
directory, changes permissions, or writes assistant instructions into it. Automatic built-in skill synchronization
also stays confined to prepared assistant directories; project-owned skill files are preserved. An empty path uses the prepared assistant
space as before. The task records the physical directory used, so a changed symlink target requires a fresh chat.
A node must announce `task_execution`; unsupported nodes refuse the new execution request with `node_outdated`.
For a scheduled run this is a definite pre-delivery refusal, so the same marshaled request waits for the update instead of
repeating model preparation or conversation bookkeeping. The default bound is 600 seconds, configurable as
`assistant.task_execution_wait_seconds` (0–3600) in `manager.json`. Zero records the refusal immediately. A successful update releases exactly one send with
every required option unchanged. If the bound expires, the run records `task_execution_wait_timeout` as a definite
not-sent deadline and does not arm the ordinary one-off retry; there is no late queued attempt. Uncertain delivery keeps
its existing no-replay classification.

Only an attested inherited ordinary task may use the old-node omission. Setting
`assistant.task_execution_legacy_fallback: false` disables it and makes those tasks wait too. Explicit computer,
directory, launcher, model, effort, Health and strict-snapshot choices never qualify. Actual omission adds
`compatibility_fallback: "legacy_task_execution"` to the run's history; `execution.legacy_compatible` alone means only
that the task was eligible, not that the fallback happened. The web history appends **Used legacy task execution** to
the run's ordinary outcome and timing detail.

The scheduler and **Run now** share `runTask` and the frozen resolved binding. A reusable conversation must match its
computer, launcher/agent, model/effort/runtime fingerprint and physical directory. The fingerprint includes the execution
computer's advertised launcher identity; a changed local gateway starts a new chat. A runtime-owned conversation can
resume without a local Claude/Codex state record: the node validates the owning assistant-capable runtime, its launcher
and physical directory from runtime metadata. Missing metadata for a known owner is uncertain and cannot trigger a
replacement send. Permission changes are applied
on the next send. An unknown legacy context with explicit choices starts fresh. Replacements preserve previous
conversations and run history; each run records `conversation` (`source`, `resumed`, `new`) and, when replaced,
`conversation_reason`. For task-owned execution, offline computers, unavailable models and missing directories fail with their reason, with
no substitute computer, model or directory. A failed send with uncertain delivery is not sent again as a new chat.
This also covers a new conversation's first send: a lost reply or a node reporting delivery as unknown/already accepted
keeps the one-off failure notice but does not arm its automatic retry. The run's `delivery_unknown` flag also cancels
an older retry still pending when a later manual run loses its receipt. A request confirmed never sent still retries once;
model snapshot and default-directory preparation failures retain that notification and retry behavior.
A temporarily unreadable launcher list does not prove a launcher is gone: saving and running an undiscovered custom
launcher preserve its exact binding while retaining model, effort, capability and computer-scope validation;
an authoritative missing or incompatible launcher remains a failure, including a successful empty node list. A missing
or null node catalog and an unreadable managed-provider catalog remain unknown, rather than evidence of deletion.
Configured wrappers and managed providers participate in the merged list. Unknown backend metadata stays unset.
An unconfigured source-chat follow-up can use its own conversation when the source computer is missing/offline,
model preparation fails before sending, or the node confirms the source is gone. Source sends use `resume_only`;
the fallback records `source_unavailable`. A timeout, closed link or other unclassified send failure records failure
without a replacement send or automatic one-off retry. The one-off failure notice is still pushed.
Scheduled headless runs retain bounded same-model transient recovery but never advance to another model.

The web advertises this editor through the `task_execution` feature and shows run configuration under each history
entry. Native clients can continue editing legacy fields without clearing execution choices; their task-specific
execution controls are not added here. Acceptance uses isolated RPC/CLI and browser fixtures, with no real model call.

### Files and skills in scheduled prompts

In the Web task editor, type `@` to choose a file or skill, or `/` to choose a skill or reusable prompt.
The editor uses Assistant's composer and keyboard menus. Selections appear as removable chips. Save writes
the text and its leading context tags together and marks the task as containing selections. Reopening the task restores both. Plain text uses the existing
task format, including when an older hub supplies the editor.

The task's effective computer, launcher and working directory determine the available references. When the
selected computer needs an update for file and skill selections, the editor shows a message. Text and reusable
prompts still work there. A changed
execution environment can require choosing a reference again. At save time the selected node checks the
references. At run time the headless send checks them again. File references identify files in the working
directory, and skill references identify entries in the active catalog. A scheduled run and **Run now** use
the current resources and the task's usual permissions. A selection does not store a copy of a file or skill.

### Push after running (#2396)

Every run completes a turn in a chat; hub pushes "Finished" for every turn (`notifyFinished` in `assistant/fleet_push.go`). Tasks like morning briefings always have results to read, so that's fine;
but watchers like "Tell me when new mail arrives" also push "New mail · No new mail" when nothing happens. Prompt edits can't fix it: hub pushes "Done" even if the assistant says nothing.

Each task therefore has `push`:

- `""` (every run; default for new one-shot follow-ups and legacy stored tasks without `push`): push each run's answer as before.
- `"asked"` (only when it explicitly notifies; default for new recurring tasks—`daily`, `interval`, `cron`—created without `push`, #21109): only `notify_user` pushes reach the phone; no news means no push. Run messages explain this (`task_run.md`).
  Errors (`TurnError`), model-truncated answers, blockers (⏳), "Scheduled task failed: …", and user-answer cards still push normally.

**Implemented per chat, not per turn.** `asked` tasks use their own chat unless they go on in the chat they came from (`session_id`), and never
main chat (`isolateScheduledConversation`: selecting `asked` clears a `session_id` that is, or may be, main chat; `runTask` sends a run whose chat became main to its own). Snapshot tasks include `push` (`TaskView.Push`); if the finished push (`quietTaskFinish` in `assistant/fleet_push.go`, by the tasks of the manager's last snapshot) recognizes an `asked` task's own chat
(`run_session_id`) and a normal completion (`assistantwire.NormalFinish`, based on pushed text: final work explanation or last answer), suppress "Finished"
but still finish through `settle`. Channel forwarding (Lark, plugin sync and task pushes) skips under the same `quietTaskTurn` rule.

**In the chat it came from** (`session_id` set, such as a leader conversation's patrol or daily round, #3673), the run writes `push: "asked"` into its persisted
message source. A normal completion is quiet when the turn's input (its last user text that is neither queued nor a wake) has that source, the run answered
after it, and nothing of the user's follows it (`quietTurnItems`):

- The run answered when it wrote text after its input, or made tool calls after it and the transcript has that turn's end (`turn_duration`, #3934).
  A patrol that only calls tools, `notify_user` among them, is therefore quiet. A turn with no output at all, or whose end is not written yet, pushes.
- A user message absorbed mid-turn (a queued text or image item before the final answer) makes the answer the user's too, so it pushes and mirrors.
- A user message held until the turn ends starts the next turn. That turn's input has no scheduled push mode, so its answer pushes and mirrors.
- A background wake after the patrol input stays quiet only when the patrol's own turn launched that task (its call id, or its task id in a call's result).
  The result of a task the user started earlier, a loop firing, or a peer's message pushes.

Only conversations an asked task posts into are read (`askedTaskPostsInto`). After reading the transcript, the manager checks that the session's status, revision, and
update time did not change, so a turn that started during the read is not hidden. It does not compare `last_text`, which the node collapses and cuts to 200 runes.
Errors, cut-offs, stuck turns, `notify_user`, and escalated asks reach the user as before. A source without `push`, including one from an older manager, keeps the old
every-answer behavior.

Cost (own chat): user-authored messages in that chat also don't push on completion. People generally don't chat in task-owned chats; if they do, they're likely viewing the App.

Boundaries (`assistantwire.QuietTaskFinish`, shared by hub / channel forwarding):

- **Only Claude Code and headless Codex chats** (session `agent` empty or `codex`): must distinguish "nothing happened" from failure. Claude errors appear in final text,
  recognized by hub (truncation); headless Codex failures report session `turn_error` from node (#2571, enabled since #2932). Runtime failures (`agent` is runtime id) aren't in session state,
  so runtime asked tasks still push "Finished" rather than swallowing failures as no news.
- **Main chat is never quiet**: if a user makes a task chat main chat, normal pushes resume and the next task run creates another chat.
  If main-chat identity is uncertain (assistant settings read failure, hub hasn't received profile), treat it as possibly main: push / forward normally and don't reuse it for the task.
- **Other tasks don't enter quiet chats** (an asked task's own chat, `run_session_id`; a chat an asked task only posts into is not one): `schedule_followup` from an asked-task chat runs in its own chat; existing tasks targeting it also move to their own on running (they require every-run push).
- Decide after `settle`, not as "already pushed": background-pending turns remain suspended, their wakeup turn is judged separately, errors push normally.
- Run-message explanations ("It's time again…", "This task only notifies when you use notify_user…") are stripped when the assistant renews with the whole message (`stripScheduleHeader`),
  preserving task identity, `push`, and prompt.
- On hub restart before snapshots, or the first run before a new chat id is reported, hub doesn't know chat ownership and pushes normally.
  After receiving a snapshot, assistant disconnection still uses the last copy.

Why not suppress only "this run's turn": three per-turn designs were reviewed (input `quiet`, node tracking whether all inputs were quiet and completion successful,
reported to hub); each had races swallowing user pushes: Claude processes queued messages after background turns; compaction completion reuses prior results;
failed Codex steer becoming start is claimed by another input's `turn/started`; old push callbacks read new-turn markers if hub misses intermediate Working.
Correctness requires correlating every input / completion id in core node message paths. Per-chat decisions avoid those races and have a fixed answer.

App `PUT /api/v1/assistant/tasks/{id}` omitting `push`, `inbox` or `facts` preserves it (old Apps); old `PUT /api/v1/assistant/routines` always preserves all.

### In the Notifications list (#22038)

`GET /api/v1/assistant/notifications` lists scheduled-task pushes (`routine_push`) and, for runs that recorded no push of their own, the run itself (`run:<id>`, synthesized from the run log). Every one of them used to start `unhandled`, so a few daily tasks filled Unhandled (99+) with runs that needed nothing, each cleared by hand. A scheduled-task record now starts unhandled only when it needs the owner (`startingAck` in `assistant/notifylog/notifications_log.go`):

- the run failed (`run_status: failed`: a failed run, repeated failures, a limit retry, the briefing fallback);
- nobody was told: the push request failed, or the hub reports later that no device took it (`PushDeliveryFailed` turns the record unhandled);
- the finished turn asks the owner something, was cut off (⚠️) or is blocked (⏳) (`needsOwner`, set in `fleet_push.go`).

Everything else (a run that went as planned, a pushed result that asks nothing, a skipped wait, a recovery) starts handled at its own time: it stays in Handled and All, and the owner can reopen it. A reopened synthesized run is remembered (`reopened_runs` beside `acked_runs` in `assistant.notifications`); a recorded one keeps the owner's state when it is written again. `notify_user` alerts always start unhandled. The clients show the list as the Inbox's History tab (#22964, `docs/assistant/inbox.md` "History tab"), with no count of their own.

### Nothing to report (#20495)

A task often says when it is worth telling the user ("tell me only if CI fails", "only new mail"). Most of its runs find nothing, yet each one was pushed (`push: ""`) or, with `push: "asked"`, still left its conversation unread and read "Ran" in the history like a run that reported. The run is the one that knows the condition was not met, so it says so with the deferred tool `schedule_run_quiet {summary}` (`assistant/schedule/schedule_quiet.go`, `prompts/mcp/schedule/schedule_run_quiet.md`), then ends its turn with one short line. The run's message (`task_run`, `QuietOK`) tells it when: the task's instructions report only on a condition and this run checked that it does not hold; for an `asked` task it replaces "just say a short line".

- **Where**: only inside a scheduled run's own live round (`scheduledQuietRoundOf` / `quietRoundSlice`: the hub's live round in that conversation, and a turn containing that task's scheduled prompt with no human user input or images in the enclosing turn or after it; automated non-user messages such as `conversation_send` relays or supervision messages merged into the turn do not strip quiet eligibility, while `task_plan`'s schedule grant keeps strict `scheduledRoundOf` / `roundTurn`). Refused in the main conversation (or one that may be), for a briefing (`facts`, `report`) and a dashboard routine. The call is noted in memory by conversation.
- **When the turn ends**: it is quiet when the conversation finished normally on an agent that reports its failures (`assistantwire.QuietTaskFinish`: no error, cut-off or blocked work), waits for nothing from the user (no card, Needs you or awaited reply), and its round (`quietRunItems`) has a successful `schedule_run_quiet` after the scheduled prompt with no later unqueued turn and no `notify_user`, `ask_user` or `inbox_post`. The session must not change during the read. Then the finished push (`notifyFinishedNow`) and every channel mirror (`quietTaskTurn`: Lark, thread delivery, extension channels) leave it out, whatever the task's `push`.
- **History**: the run's watcher records it `status: "ok"` with `quiet: true` and the `summary` (`ScheduleRun`), plus the conversation's revision and time at that turn (`quiet_rev`, `quiet_at`). The web's run history says "Nothing to report · <summary>"; older clients and the iOS and Android apps still show "Ran". The notifications log leaves quiet runs out. Streaks and missed-run checks count it as an ordinary successful run.
- **Unread**: while the conversation is still at that turn (`rowAt`: same revision, else the same time), its row reads Idle rather than Unread (`applyQuietRunUnread`); Needs you, a card, an awaited reply or an error on the row keep it as it is, and any later turn reads as ever. The marks are rebuilt from the history when the schedule loads, so a restart keeps them.
- **Never hidden**: an error, a usage limit, a cut-off, a stuck or blocked turn, a waiting card, a user message absorbed into the turn, a runtime that does not report its failures, or anything the hub cannot read or verify is pushed and unread as before. `inbox: "every"` still adds its row: the owner asked for one after every run.

### Conclusions in the main conversation (#30415)

A run's answer stays in its own conversation, so the main conversation only heard of it when the task's prompt or an About Me note told the run to report back. `assistant.schedule_conclusion_relay` (off by default; in effect when stored on or under `orchestration_policy: autonomous`, `autonomy.ScheduleConclusionRelaySetting`, the prompt-slimming switches' form) makes the hub do it instead (`assistant/schedule/schedule_conclusion_relay.go`): when a run's watcher settles it as succeeded without a verified `schedule_run_quiet`, or as failed (a run refused before it started included), the main conversation gets one kept quiet message (`KeepNoticeLater`, the `wake: false` relay): the task's title, the turn's last answer or the error cut at 1,200 characters, `task=` / `run=`, and the web link of the run's conversation (`machine/session` when the hub has no web address). It starts no turn; the main conversation reads it in its "messages that did not wake you" block with its next message. No prompt changes.

Not relayed: a quiet run, a run whose conversation is the main one (no loop), a dashboard routine, an outcome the watcher could not confirm, a failure whose failure notice already goes to the main conversation (`ScheduleFailureTarget`), which would say it twice, and a failure the launcher fallback reruns or escalates (#30414), which tells the main conversation itself. Each run is relayed at most once; an automatic retry is a run of its own. The switch is in `persona_settings`, `GET`/`PUT /api/v1/assistant` (`schedule_conclusion_relay`, the value in effect) and the Web and Android settings, beside the prompt-slimming switches and read-only under Full autonomy. Off, the watcher does exactly what it did before (`TestScheduleRunQuietWatcherRecordsTheRun`).

### A launcher fallback for scheduled runs (#30414)

A scheduled run that hit its launcher's usage limit waited for the limit to reset, and one refused before it started waited for its next time; its failure notice went to the task's supervisor or lead conversation, which can be the very conversation out of quota. `assistant.schedule_launcher_fallback` (off by default; in effect when stored on or under `orchestration_policy: autonomous`, `autonomy.ScheduleLauncherFallbackSetting`, the prompt-slimming switches' form) changes that (`assistant/schedule/schedule_launcher_fallback.go`): such a run runs again once, at once, on the next launcher of its role (the task's tier, else the default collaboration role, in the role's order), leaving out the launcher that failed and any whose health says it cannot start now. The rerun goes into a new conversation for that round only, with no grant: the task keeps its own conversation, launcher and grant for its next runs, so a task bound to a conversation on the failed launcher moves too, for one round. The rerun is a retry: it never falls back again and does not count toward the failure streak; when it runs, the delayed limit retry does not.

When the rerun fails too, or a task's runs fail twice in a row, the failure is escalated: the main conversation gets one kept quiet message (`KeepNoticeLater`, `wake: false`) and the Inbox a "Needs you" row, once per run, beside the failure notice the run already sent. Left out: a usage limit the conversation resumes from by itself (`turn_error_resumes`: a rerun elsewhere would do the round twice), manual runs, briefings, dashboard routines and outcomes that are not confirmed. The switch is in `persona_settings`, `GET`/`PUT /api/v1/assistant` (`schedule_launcher_fallback`, the value in effect) and the Web and Android settings, beside the prompt-slimming switches and read-only under Full autonomy. Off, a failed run takes exactly the path it took before. With `assistant.schedule_conclusion_relay` on as well, a run that is rerun or escalated here is not relayed too: the rerun's own round is, and the escalation already tells the main conversation (`fallBackOrEscalate` reports both).

### A round whose previous round is still on its task (#20981)

Under #20861's overlap rules, a scheduled round whose `task_plan` plans the same task while the schedule's previous round is still on it is refused ("existing to-do … matches this request"), and nothing starts. The round itself ran, so its run used to read `ok`. Now `taskPlanFrom` notes such a refusal (`NoteRoundOverlap`, `assistant/schedule/round_overlap.go`). When the overlapping to-do was planned by an earlier round of the same schedule (its `origin` is that round's session), the round's run is recorded as skipped (`schedule.RunSkipped`) with `assistant-schedule.previous_round_task_running` as its error, naming the task, as a run skipped for a busy conversation is (`busy_skipped`). Any other refusal leaves the run as it is, including a round that plans its own task twice.

### Put it in the Inbox when done (#6430)

Scheduled results use the **Scheduled Tasks** source label by default. Set `inbox_source` to a label of up to 24 characters or `inbox_folder` to a folder path such as `Work/Briefings`. Both fields are available in the web task editor and in `schedule_routine` and `schedule_followup`. Omit a field to keep its setting, or pass an empty string to restore the default.

Push says whether a run reaches the phone; `inbox` says whether it leaves a row in the Inbox, so a result is not missed behind a quiet unread dot. The two are independent. On the edit page (web `TaskEditor.tsx`, iPhone `AssistantTaskEditor`; shown when the hub has `task_inbox`) the setting is **When done, put it in the Inbox**: **Don't** (`""`, the default; a task from before keeps behaving as it did), **Only if worth a look** (`worthy`: the run puts a row there itself with `inbox_post` when it finds something worth the user's time, tier Needs you) and **Every time** (`every`: after each run that answered, the manager adds a row, tier FYI, titled by the task, saying what the run answered; `assistantTurnSettled` → `inboxPostEvery`). A run's start message says which one applies (`task_run`). `schedule_routine` / `schedule_followup` take `inbox` (`off` / `worthy` / `every`, left out keeps it) and their descriptions say to set it only when the user asked. `inbox_post` itself (`assistant/inbox_post.go`, `prompts/mcp/inbox/inbox_post.md`) is for the user's own request too ("tell me if there is anything worth a look"): its description allows it only on the user's explicit request or a task's setting, and `reason` (required) names which, shown on the row. A Just me meeting turn and a health conversation refuse it, like `notify_user`. The rows and their source: `docs/assistant/inbox.md` ("Assistant rows").
`null`, non-string, unknown values return 400. `schedule_routine` / `schedule_followup` accept optional `push` (`every` / `asked`) and `POST /api/v1/assistant/tasks` accepts optional `push` (`""` / `"asked"`); omission defaults new recurring tasks (`daily`, `interval`, `cron`) to `"asked"`, defaults new one-shot follow-ups to every run (`""`), and preserves existing values (including stored tasks with no `push` field, which keep every-run push). `schedule_routine` with `id` / `push` can change only this field on any task. Web, iOS / Mac, Android editors include the switch (#2570, #2676: shown with hub `task_push` or an already-asked task; "Only when it notifies" hides "Continue original chat", list marks "Push only on notification"; tasks without prior `push` omit it on save for old hubs).

`schedule_routine` with `push: "every"` also lets the routine's own briefing through low-distraction mode (its notice grant,
`ScheduledBriefingAllowed` in `assistant/schedule/schedule_grant.go`; an edit that changes what the grant was given under drops it).
When the owner asked for that change in this turn (`user_requested: true` on a verified owner turn via `VerifiedOwnerTurn`),
the grant is recorded with no card. Otherwise (the model's own idea, a scheduled run, an unverified turn) a phone card
asks first, and a denial changes nothing. Recurring schedule creates, edits, and promotions themselves require no
recurring-task approval card (pre-run `run_if` shell commands still require `ApproveRoutineCheck`).

Each task can separately set **launcher (model), permission mode, effort** (empty = assistant default, unchanged), editable only in the App, not assistant tools
(no self-escalation). `bypassPermissions` requires startup `--permission-mode` (control requests can't switch): node doesn't use a spare on new startup,
and restarts existing processes in another mode (`node/assistant.go`). Persona's mode-menu "Allow Everything" works likewise (#2416):
stop idle processes immediately, resume next message; busy processes wait until the turn ends. App mode persists in hub session state over old transcript values. "Allow Everything" first confirms, then marks the picker red with consequences.
Tasks continuing original chats (`session_id`) also switch those chats to these settings.

**Same task, same chat** (requested 2026-11-01: "Run the same scheduled task in the same session"): tasks without `session_id`
(App morning briefing / checks, `schedule_routine`) formerly created new chats each time, unable to compare "with yesterday" or "is last time's item still there?". Now:

- First run creates a chat and stores `run_machine_id` / `run_session_id` / `run_launcher` with task settings, surviving hub restart;
  later runs `assistant.send` into it. node keeps these listed like main chat (`keptSessions`), even weekly tasks, so they open and busy state is knowable.
- Continued messages say "⏰ Title (scheduled task)", lateness, and "This is still this task's own chat; previous results are above; explain changes from last time",
  then the task prompt (possibly edited / compacted, included every time). Knowledge instructions and "No need to schedule the next run" appear only initially (`Continued` in `task_run.md`).
- Failed resume creates and records a new task chat: missing chat (Claude's 30-day transcript cleanup, never written: hub `resume_only`; if neither process nor transcript exists, node errors rather than silently creating blank history under the old id),
  offline machine, send failure, task / assistant launcher type change (claude ↔ codex can't resume), assistant machine change, a chat whose last turn ended `Not logged in`
  in a profile other than `legacy` (resumed with `config_dir: "legacy"`, which the node refuses for it; #6186). Log the reason.
- If due again while the previous run is running or awaiting approval / answer, **skip**, recording "Previous run still running; skipped", not queuing in the same chat
  (would answer twice, the second seeing half-finished work). One-shot follow-ups still send (skip loses them); App "Run now" returns 409 with reason when busy.
  Only one simultaneous send per task (`schedule.sending`), preventing due / Run now overlap.
- Chat-scheduled tasks (`session_id`) send to their originating chat first. Recurring tasks created in the main chat run in a task-owned chat. Failures to resume fall back to a task-owned chat, recorded and reused.
- App Scheduled tasks "Chat" section says "Runs in the same chat", opening it in Persona in both layouts / shells. "Start a new chat next time"
  (`POST /api/v1/assistant/tasks/{id}/fresh`) clears the stored chat for large context / restart; old chat remains in Chats. Never-run tasks say "A new chat starts on the first run".

In the Web Scheduled tasks editor, expand **Run continuity** to edit a recurring task's state note or select **Start a new chat for each run**.
The hub includes the last saved note in each run. Keep cursors and a short record of what has already been reported, up to 4,096 UTF-8 bytes.
A run can stage a replacement with `schedule_state_set`, passing the run key from its own prompt; the hub checks it against the conversation's latest scheduled-task prompt, so a run in a reused chat cannot use an earlier run's key, while a background task's notice, a supervision message or another conversation's message that comes in during the run does not end it. Only a prompt the hub sent for a run hands out a key, on a line of its own: text the user typed, pasted or quoted, another conversation's message and the saved note quoted in the prompt do not, whatever they say (#9043). While the hub watches the run, the replacement is only staged: the hub saves it once it has tracked the run through a successful turn and written the note, and a run it saw fail saves nothing. A run the hub stopped watching without a verdict (it outlasted the 30-minute watch, paused for the owner, or the hub restarted after the watch's cap) can still save its state: the hub writes the note at once and the tool answers that it is saved. That holds while the run is the task's latest, its record is unconfirmed and less than 24 hours old, the call comes from the run's own computer and conversation, and nobody else changed the note since the run started; otherwise the tool answers that the state was not saved. State the run staged before its watch timed out, or before it paused for the owner, is saved the same way at that point (#42882). When the run's turn ends with nothing staged yet while work it sent to the background (a subagent launched async, a background command, a workflow) has not reported back, or while the conversation is still settling a merged/queued message or answering the run's prompt, the run's draft and live round stay open until it is idle, within the run's 30-minute watch (#8913, #21173). A run that staged before its turn ended, or sent nothing to the background, is saved when its turn ends. The replacement value is passed as the `text` parameter of `schedule_state_set`; the hub also accepts `state` as an alias for `text`, and still reads the run key from the older "updated state text" prompt wording while a hub upgrade rolls out (#33593).
If the hub cannot register the dispatched run or monitor its conversation, it discards the draft and the next run reads the last saved note.

When a recurring run asks the owner a question without holding the conversation, the scheduler can release its watch
and still recognize the answer in a separate turn (#49753). It keeps the card occurrence and the expected answer
delivery ID privately with the original run. A saved cursor alone may describe work before the question. To confirm
execution, the scheduler also requires the owner's exact answer relay, paired action results, a complete final reply
and the usual checks for that run. A recurring task only needs to save its note when the note changes. The scheduler
records an unchanged close of the original draft separately from a saved revision. A missing draft or a placeholder
rebuilt after a restart cannot establish that nothing changed (#49805). Reconnect uses the same bounded history read.
When a later input or compaction overtakes the reply, the scheduler can use the exact answer relay's completed
execution record in place of a missing native end (#50350). Committing that record triggers another receipt check
if the earlier observation ran first. A pending or cancelled answer cannot be counted as successful. The original
scheduled input can itself have been superseded by the answer. Missing or ambiguous evidence leaves the result
unconfirmed. This check never sends another message, renews a grant or confirms external delivery.

A user edit takes precedence over updates from a run that started before that edit. The editor sends the note's
revision when changing its text. If a run already saved a newer note, the hub rejects the stale edit so the user can
review the new note before changing it. Saving another task field keeps the current note.

**Progress on a linked to-do** (#9755): `schedule_followup` with `every` or recurring `cron`, and `schedule_routine`,
accept an explicit `todo_id`. Only a conversation allowed to supervise that open to-do can set the association;
titles and the latest task never imply a link. Omission on an edit keeps it; an empty string clears it and its
progress state. A one-shot follow-up can also link a to-do. Its run history records the `todo_id` and the run's
outcome without assessing progress or raising recurring stall prompts. Attach an existing
schedule through an authorized `schedule_routine` edit. This is not permission to create or widen recurring work.

Each dispatched linked run starts with its to-do ID. When its watched turn settles, the hub records `todo_progress`
on its `ScheduleRun` in `assistant.runs`: `baseline`, `progress`, `working`, `no_progress`, `unknown` or `inactive`,
with the to-do ID, consecutive assessable no-progress count and a reason. The reason of `baseline`, `working` and
`no_progress` is the hub's evidence; `progress` and `unknown` quote the run's explanation. Skipped or unstarted
attempts are `not_run`; a newer completed run makes a late older unassessed result `superseded`. A still-running,
unassessed run is `pending`.

The explanation is the run's own reply (#11553): the last reply after the prompt that carries the run's key, up to the
next message that opened a turn. A run in its source conversation shares that conversation with its other work:
supervision messages, the owner's words, and other schedules' runs. There the explanation is never just the latest turn's
reply. Two linked runs due in the same minute in one supervising conversation each keep their own reply, although both
watchers see the conversation settle only after the second answer. When the run's turn is not its own (its prompt was
queued into another turn, or another message was queued into its turn), or its prompt is not on the page, the
explanation is the hub's evidence line ("no new Agent reply, criterion change or progress report"). A run in a
conversation of its own falls back to that conversation's latest turn.

The first run after the link only records the baseline (`baseline`, #11587). Compared with a snapshot taken just
before it was sent, it judged only its own few seconds, and an Agent working without words was counted at once.
Each later run compares with the previous assessment's evidence. Observable progress is
any changed nonempty last Agent answer on a current unreleased, undismissed task Agent, a state change of an
existing acceptance criterion, or changed content/steps in an explicit `report_to_supervisor` `progress` report.
Answers are read from transcript text, not truncated session previews; runtime API errors, the schedule's own
conversation, timestamps, notes, evidence-only criterion edits, display paraphrases and repeated
identical reports do not count. These are observable changes, not a judgment that an artifact is useful or that the
work is accepted. Criterion rewording alone does not count.
Tool calls are work (#11587, `schedule_todo_evidence.go`). The check reads each Agent's latest turn and keeps its distinct
calls (name and input, hashed) and when it read them. A call made after the baseline was read that does not wait,
poll or check CI (the activity classes the `no_progress` signal uses) and repeats no call seen before (in that turn
at the baseline, or earlier since) makes the run `working`. That restarts the streak like progress, and its reason says
how many calls came since when. Waits, polls, repeats and tool results alone do not count.

The first no-progress run sends its supervisor a `check` signal (`report: no_progress`). It names the task Agent's
computer and session, not the conversation the run went to, and reads as the hub's check, never as the Agent's own
report. A failed assessment write sends `check` with `report: error`. The owner is asked once the streak has at least
two runs and the task has gone without progress for the `no_progress` signal's floor: max(30 minutes,
1.5 × `expect_minutes`), from when the streak's baseline was read to the current run's read. The existing actionable
`needs_user` review puts **Change approach / Keep waiting**, the hub's evidence and the cost of waiting in Needs you,
including for `push: asked`. The evidence says since when no reply, report or criterion change came, and whether the
Agents made no tool calls or how many calls only waited or repeated. It never quotes the run's own summary, which
often says the work is going fine.
The option the owner takes on that decision, recommended or not, is recorded in the to-do's decisions. It goes to the
task's supervising conversation as `check` with `report: decided`, the decision as asked and each option's result,
not to the Agent at work. This covers the card, the push's OK, the to-do's accept route, `task_decided` (whose reply
says the choice went to the supervisor) and an exact option the owner names in the Agent's chat (#11747). The Agent
hears only what the supervisor then sends it, and the card says the choice went to the supervisor. An answer already
in the Agent's chat (named there, or `task_decided` with `told_agent`) tells the supervisor the Agent has it rather
than "not told", and its card names the option without saying the Agent did not get it. An answer in the owner's own
words also goes to the supervisor as a `check` signal after it is recorded. The conversation route returns an empty
feed item, and the card shows the answer as recorded for supervisor follow-up. Choosing another
approach asks the supervisor for a proposal within existing permissions, not permission to spend, send or widen
scope. The decision's 24-hour deadline only revisits it; the hub never applies the proposed strategy change by
default. Existing notification preferences still apply.
For a worker supervised by a task-leader Agent, the conversation above that leader reviews the decision through
its existing authority and receives the owner's answer. The worker stays supervised by its leader.
Another pending owner decision is never overwritten; a failed escalation is retried on a later assessment.
A follow-up that knows its to-do waits on something outside anyone's control (a quota queue, out-of-stock
resources, a remote build or release) can set `stall_policy: keep_waiting` on `schedule_followup` (`ask`, the default,
restores the behavior above; a new `todo_id` resets it). The streak is still assessed and counted, but neither the
supervisor's `no_progress` signal nor the owner's question is raised while the linked to-do's `waiting_kind` is
`external` and the task has been quiet for less than 72 hours (`StallKeepWaitingMax`). Nothing is marked signaled or
escalated during the hold, so the first assessment after the wait turns into `owner_decision` or `owner_action`, ends,
or passes 72 hours raises both as usual. Failed runs, a paused, cancelled or unlinked schedule and every other
waiting kind keep the default. The policy is part of the task definition a consent card confirms.
Under `autonomous`, a to-do its supervisor has parked on something external (`next_actor: external`, `until` still
ahead) raises no owner question either, whatever the `stall_policy`: that review would replace the park and end the
wait. The supervisor still gets the `no_progress` signal, and nothing is marked escalated, so a streak that outlives
the park asks as usual. A to-do whose `waiting_kind` is `owner_decision` or `owner_action` still asks the owner.
The first escalation attempt's run identity is saved with the assessment before creating its review. If the
review succeeded but the final escalation-marker write failed, later assessments or restart replays recognize
that exact pending review and repair the marker without replacing the decision or claiming another owner question.

Observed progress or work resets the streak. Unreadable evidence is `unknown`: it does not increment or clear the
previous known count, and it preserves the last readable evidence. An initially unreadable baseline must become
readable before it can establish a no-progress run; later recovery can still prove progress against known evidence.
Closed, cancelled, superseded or paused work is inactive, clears the streak and is not reopened or escalated.
The latest evidence, run identity, count and escalation markers live with the schedule in `assistant.tasks`,
survive restart and do not depend on the shared 200-run display history. Replaying a completion does not count
it twice. Writes must succeed before escalation; signal and owner-card delivery reuse their existing mechanisms,
not a separate scheduler outbox.
A failed run-history write retains the assessment already committed with its schedule and retries the history
write without counting the run again. Only an assessment that could not be committed is recorded as `error`.

Deployment: update hub and node together (`resume_only` is new; old node ignores it and creates a new chat under a missing old id).

**A turn schedules its successor** ("Finally use schedule_followup with at=30m and the same prompt"): hub recognizes the task from run history;
same title or prompt doesn't create another. One-shot relative-time (`30m`) renewal becomes a 30-minute `interval`; later identical requests update the prompt without changing time,
and don't re-enable tasks disabled in the App. Copied leading "⏰ … (your scheduled follow-up)" lines are removed to prevent growth.
A task deleted while its run was going is not brought back by that run asking for it again (#4792): it is told so and nothing is
scheduled. The exception is the run's own conversation having deleted it (`cancel_followup` / `delete_routine`, e.g. to change its rule):
asking for it again then makes a new task (#9090). Which conversation deleted a task is kept in memory for 30 minutes; after a hub
restart, a deletion is taken as the user's.
`interval` messages say "It will run again on schedule; no need to arrange the next run", and assistant instructions recommend `every`.

Migration: first startup without `assistant.tasks` moves `assistant.routines` / `assistant.followups` (ids, times, prior statuses unchanged),
then clears old follow-ups so an older hub can't rerun them; thereafter reads only the new table. Failed Postgres reads save nothing (formerly defaults overwrote).
Legacy App `routines` / `followups` APIs still read / write this table (`docs/protocol/protocol.md`).

## Missing final replies (#10427)

When a user message in the main or an ordinary Assistant conversation completes with no written reply, Persona
asks the Assistant once for a reply based on the results it already has. The chat shows a system line for the follow-up.
If the follow-up still has no answer, or delivery fails, a saved chat notice tells the user to try sending the
message again. This recovery is automatic.

The manager reads the settled transcript. A blank or tool-only ending counts as missing, as does a whole reply
that matches the existing channel list: `No response requested`, `no content`, `(no content)`, or `[no content]`,
ignoring capitalization, whitespace around the reply, and trailing sentence punctuation. An ordinary answer,
including a refusal with an explanation, stands on its own. A successfully displayed question or notification
also counts as a user-visible outcome. Stops, existing model errors, queued work, and inputs from supervision,
scheduled tasks or other conversations are excluded. The original transcript stays available.

The input must be tied to a verified app send or to the verified start and first transcript page of a new
conversation. Direct app requests authenticated with the older owner credential qualify for reply recovery.
Secret hand-offs still require their full-device provenance. If that evidence is unavailable for recovery,
for example across a manager restart before the first look,
recovery may be skipped. An intentional request for silence or for exactly
one of the listed strings can cause one extra model turn. Other vague or unhelpful replies are outside the check.
The follow-up asks for text only and tells the model to avoid tools and repeated work. Normal tool permissions
still apply. The send is tied to the original turn and the node checks that the conversation is still idle at
the same transcript tail before delivering it.

## Background rounds

Many main-chat rounds are not started by the user: another Persona conversation hands work over with `conversation_send` /
`conversation_new` (a supervisor message), a scheduled task or follow-up runs, and the hub's supervision wakes the chat.
They used to fill the main chat and push the user's own exchanges out of sight. Since #4314 the apps fold the first two
the way quiet supervision rounds already were (#1988, `docs/assistant/unified-entry.md` "Supervision"). #6595 applies the
same folding to the leader conversations (`AssistantInfo.leaders`, "Leader conversations" in
`docs/assistant/unified-entry.md`): a leader's patrol, supervision and relayed (`conversation`) rounds use the same
folding and visibility rule as the main chat. The owner's messages and the answers to them stay open.
It is the same `assistant.main_background_folded` switch (on unless turned off); an ordinary side conversation is
unchanged. The hub's mid-turn interject note (`prompts/assistant/interject.md`,
`<persona-context kind="context" title="插话">`) is model instructions and never renders as a quote in the owner's
bubble on any client. It stays in the model's input.

A known runtime placeholder at the end of a verified background input is projected as folded work on transcript
pages and live item updates. The transcript keeps the original words and the item ID. A normal background
completion with only a placeholder or no written reply adds no finished push. Substantive replies and
explicit user-facing actions still follow the usual visibility rules.

- **Which rounds**: in the main conversation, a round whose first input has the message source (`Item.source.kind`, else
  the `persona-context kind="message-source"` metadata or the hub's `injected` mark, read by each client's `sourceOf`)
  `conversation`, `followup` or `patrol`. Web also folds `notice` rounds such as delivery PR follow-ups under the same
  setting. A `followup` counts only as a scheduled follow-up (the hub gives those the
  task's title): Persona continuing the user's own work after a usage limit reset (`injected.state: limit_continue`) or on a backup launcher (`limit_fallback`),
  waking the chat for what it waits on (`wake`) or an untitled follow-up is not a background round, so the answer to
  the user's question never folds away. Like a supervision round it lasts until the next genuine input; a queued user
  message never joins it, and recaps or compactions inside it stay inside. Other conversations and Agent sessions are not
  affected: a conversation another one opened shows its first message as before.
- **Folded**: one muted line names the source and shows the round's recorded outcome when available. Only a
  collaboration role uses an `@` label. The row can be opened and closed at any time to see the full transcript,
  history included (super rule 2.4). A source marked `owner_subscribed` or `owner_quoted` stays in the main transcript,
  including the answer to an owner card reply. A scheduled task's
  prompt is never shown in the main chat while folding is on: its source block says only which task ran, closed or open.
  A supervisor message shows its text when opened.
- **Completed silent rounds**: in the main conversation, a completed round with a successful silent finish, no live
  work and no promotion leaves no timeline row and contributes no unread count or badge. Its inline tool calls and
  its `task`, `routed` and `answered` feed cards inside the same half-open round interval stay out too; plans,
  message cards, notices and other decisions always remain visible. **Background activity**, opened from either the
  conversation menu or Inbox, retains each such round with its input, replies, tool activity, feed cards and finish
  receipt, using the same paged history and full-record renderer. Opening it marks nothing seen. Full transcript and
  feed APIs are unchanged. The hub suppresses unread only for the matching latest silent round: earlier genuinely
  visible unread work remains unread, working and needs-you states win, and a failed transcript read fails open.
  An accepted review is internal only when the hub resolves the task's current plan with `user_requested=false` and
  finds at least one source: a current-round completed (`clean` or `blocking`) `auto_review`, `round>0` after rework,
  or a nonempty `parent` for a leader's internal subtask. Its successful `task_review` receipt carries
  `background=true`; the receipt, tool call and reply stay in Background activity. `user_check`, `needs_user`, an
  unmarked legacy review, or missing/ambiguous source metadata stays visible. The attention-cache version changes
  with this classification so an older visible verdict is recomputed.
  For read-only research (#29297), `task_plan` names the intended reader with `audience`, shown in supervision events
  and `todo_get`. The supervising conversation accepts `autonomous` work after using its findings. Read-only `human`
  work and owner-requested read-only work with no audience require an owner check or visible delivery in the
  original conversation. For owner-requested reports, an existing owner check takes precedence over audience.
  Group Inbox tasks require owner action. When the supervisor delivers the result with acceptance in the original
  conversation's supervision turn, the hub promotes that turn and commits an informational notice. The notice stays
  visible outside folded work and calls for no owner action. A later silent finish is refused for the promoted turn.
  Existing daily-briefing totals keep their meaning; a separate exact silently-handled daily total is out of scope
  because round metrics do not record visibility.
- **A formal reply is never folded (#38608)**: a round that ends with the assistant's written answer stays on the main
  timeline while it streams and after it ends, whoever started it: a relay, supervision, a notice, a schedule or a
  patrol. Only two explicit receipts fold it: a successful `supervision_finish` whose result says
  `visibility:"silent"` (a refused, no-op or downgraded one does not count), and `schedule_run_quiet` in a scheduled
  run. Progress text is not a formal reply: narration, a heartbeat, a runtime placeholder, a cut-off error, or words
  followed by another work call. An automated input that arrives while the owner's turn is still working (tools called,
  no closing record, no answer yet) belongs to that turn, so the answer after it is the owner's; a stretch that closes
  quietly (either receipt) and writes nothing more is still its own round. The rule is `server/internal/transcript/formal_reply.go`, and
  `web/src/lib/main-chat-fold.ts` mirrors it for live items. Moving background activity to Notifications
  (`assistant.main_background_to_notifications`) keeps its own rule.
- **Reply mark for older apps (#38608)**: iOS 1.0.1 folds automated rounds itself and keeps one open only for an item
  with `supervision_user`. Pages read with `fold_background=1` and live pushes of the folding conversations therefore
  carry that field on each formal reply (`transcript.MarkFormalReplies`, `logicalhistory/reply_marks.go`). A push marks
  it once the round has settled, by sending the same item again in a zero-width span at the last `to_seq`. A page leaves
  its last round unmarked while that round runs or is cut off by the page's end: it may still finish silently. A round
  that failed or was interrupted instead of answering has the mark on that last item (#45094), and pages read with
  `fold_classes` are marked too: a push or a cached page has no `timeline_entries` to say the round is locked. Only the copy bound for the apps has it: stored items,
  attention, badges and notifications never see it, since there the field means an explicit promotion.
- **Unified background boundary (Plan A, #36137, narrowed by #38608)**: with folding on, every other non-user round
  without an active owner-action demand is background activity, and consecutive such rounds merge into one fold group
  (`transcript.FoldBackground` / `roundHasHardBoundary`). A routine `task_review` with `verdict:"accepted"` and no
  formal reply after it folds even without `user_check` or a `background:true` marker. A dispatched or settled
  `task_plan` strip stays visible only while its Start approval card is in the active plan set (`activePlanIDs`); once
  auto-dispatched or settled it joins the adjacent background group. Scheduled follow-ups, cross-conversation relays
  and patrol inspections follow the same boundary. The fail-visible hard boundaries are only: a real user
  prompt/text/image or owner-active quote; a live pending interaction, approval, question or Start card; a
  `task_review` that is `needs_user`, carries `user_check:true`, or was converted by the server into an owner decision;
  an explicit owner-facing `notify_user` or `ask_escalate` (a P1 background news notice and an internal custody-chain
  escalation stay foldable); a `supervision_finish` marked user-visible; an unrecovered terminal error, interruption or
  model refusal; an urgent call; and an unpaired tool call (a live turn). Missing, truncated or non-JSON review
  arguments fail closed and stay visible. The narrower disposition that retires a round from the timeline entirely
  (`CompletedSilentSupervisionRound` in `fold_supervision.go`, including its internal-review provenance check) is
  unchanged; Plan A unifies the fold-group boundary, not that stronger no-row disposition. Client-side live mirrors
  (`web/src/lib/turns.ts` `supervisionVisible`) align to this boundary in a later phase.
- **Not folded / supervision visibility** (the rule supervision rounds use, `supervisionVisible` / `fold.supervision_user`
  from `server/internal/transcript/fold_supervision.go`): a round that used `ask_user` or `notify_user` successfully, a pending
  `ask_user` while it runs, a `task_review` that needs the owner (`needs_user`, `user_check:true`, or an escalation receipt),
  or a `supervision_finish` with user visibility. An autonomous accepted review folds unless
  a formal reply follows it; a failed or interrupted delivery remains a terminal-error hard boundary. The full reply uses the ordinary reply bubble when the round stays open so its
  formatting and links remain available. Its work keeps the usual collapsed summary. Intermediate narration,
  generated quiet-heartbeat acknowledgements and empty turns stay folded. A successful silent finish keeps its round
  folded unless an explicit user-visible action promoted it. The owner can also enable **Fold routine relay replies**
  in Assistant settings. Routine `conversation_send` replies in the main chat skip the ordinary finished notification
  according to an internal per-assistant push flag (`routine_relay_push_quiet`, #37328) rather than reading
  `main_background_folded` directly: on startup, when that internal flag is absent, the manager populates it once from
  the pre-migration effective condition (`fold_routine_relay_replies && main_background_folded`, with absent fold
  treated as on) using a revision-checked settings write, without rewriting `fold_routine_relay_replies`. Subsequent
  changes to `fold_routine_relay_replies` through `PUT /api/v1/assistant` or `persona_settings` (including batch,
  templates, restore and rollback) update the internal push flag in step, while changing `main_background_folded` or
  Interface Layout no longer changes push delivery; `main_background_to_notifications` keeps its own strict-main path.
  The reply itself stays on the timeline (#38608). A direct answer or an explicitly promoted
  report still gets its ordinary treatment even if another conversation has already sent its next input. The manager
  checks the completed turn for Claude, Codex and runtime chats. Errors, interrupted turns and work waiting on the
  owner keep their alerts. Leaders and scheduled rounds keep their usual reply display. Delivery and hop/answer
  processing happen for every relay.
- **Needs you** keeps its entry and its count. While folding is on and its rows come from more than one supervising
  conversation (a task's `origin`), they are grouped under that conversation's title, this conversation's own first;
  the rows and their order within a group are unchanged.
- **Switch**: Settings › Assistant › **Fold background rounds** (`assistant.main_background_folded`, `PUT /api/v1/assistant`,
  on unless turned off; Persona's settings tool changes it only after the user confirms the card). Off, the main chat and
  Needs you show the expanded view. A hub that omits this field uses the default of on. **Fold routine relay replies**
  (`assistant.fold_routine_relay_replies`) is saved independently and defaults to off, including on older hubs.
  A user who previously enabled background folding sees ordinary relay replies until they explicitly enable the new switch.
- **Interface Layout bridge (#36137)**: the same switch is registered as `core/message.background-activity` under the
  `core/message.process-blocks` region, hosted on Web, iOS, macOS, Android and HarmonyOS with the closed visibility set
  `hidden` / `pinned` and default `hidden`. `hidden` means background activity is folded by default; `pinned` means it is
  fully expanded. The canonical truth is `assistant.main_background_folded`: the placement bridge
  (`uiplacementshttp.BackgroundActivityBridge`, wired by `NewStoreBackgroundActivityBridge`) maps the two states and
  reconciles stored placement leaves and every form-factor override sheet on read. A placement PATCH writes the
  canonical boolean through the generic settings store as one row-locked JSON merge of only that key (the settings row
  revision trigger fences it against a concurrent whole-profile save), then runs the assistant settings-changed hook so
  the profile cache expires and clients broadcast. Changing either side converges to one result: a profile-side edit
  is projected onto the next placement read, and the settings change broadcast refreshes clients. Older hubs and older
  clients keep working: the profile field is a `*bool` that defaults to folded when absent, legacy layout JSON without
  the leaf is untouched on default reads, and the legacy recommendation view keeps its historical `EntryChoices` shape
  while the HTTP boundary rejects visibility values outside the closed set.

## Messages from the system wait for the owner (#4925)

The owner comes first in every assistant conversation, the main chat and leader conversations alike
(`docs/design/proposals/main-chat-availability.md` 3b rules 1 and 3; `server/internal/assistant/relay_drain.go`).
What the system puts into a conversation (supervision messages, task notices, late `ask_user` answers, messages from
other conversations) goes through one per-conversation queue (`assistant.relay`, "Managing its own conversations"):

- **Relay messages wait for the current turn, not owner silence.** Recent owner input does not defer an idle
  conversation. Once the current turn ends, all relay sources are eligible immediately, including
  `conversation_send`, supervision messages, task notices and late answers. Rate limits, explicit `wake: false`,
  not-before times and delivery retry safeguards still apply. Concurrent owner input and relays retain their
  existing queue and node delivery handling.
- **What ends the hold.** A timer per conversation drains its queue when the first hold ends. The supervision tick (30
  seconds) rechecks queued conversations even when a hold timer still exists: the timer may reflect an owner turn
  whose completion event was missed. It also recovers after a manager restart (the queue and `spoke` are in settings,
  the timers are not), or when the conversation list could not be read at that moment. Each digest attempt also
  advances existing queued input when it observes the recipient idle, before it can return early to revalidate or
  replace a signal. This idle observation refreshes owner-turn completion as well; a busy supervision sweep is not
  the only recovery path. A conversation on a turn gets its queue when the turn ends.
- **The queue is ranked.** The next message to go is the best rank among those not held, the one that queued first
  within a rank: (1) late `ask_user` answers, (2) messages that wait on a decision, (3) outcomes to report to the owner
  (a task notice of state `done`; a concern's outcome reaches the conversation this way, since a concern has no message
  of its own), (4) in a direction's lead conversation, the owner's words handed to it (a hand-over,
  `docs/assistant/unified-entry.md` "Across a relay"; in any other conversation one ranks with everything else),
  (5) everything else. After five minutes of queue wait, eligible messages go oldest first ahead of newer ranked
  messages, so repeated automatic turns cannot starve ordinary conversation input. The owner's own submitted card
  answer still goes first. Aging never bypasses an owner turn, a not-before time, delivery reconciliation or retry
  backoff. One message goes per turn, as before. A supervision message or task notice that
  replaces the one still queued for the same conversation or task keeps the time the first one queued (`queued_at`,
  the time the queue wait of "Availability metrics" below counts from), so merging never restarts its wait; one that
  only then starts to wait on a decision keeps its decision timestamp (`decision_at`), with its queue wait still
  counted from when the first queued. A message that
  could not go in (its agent's computer unreachable for a `needs` notice's recheck, a delivery that failed) is passed
  over at the next drain while another may go, so it holds up nothing but itself.
- **Scheduled runs wait too.** A follow-up or scheduled task that runs in a conversation the owner is present in (the
  one it came from, else its own) is not started: it stays due, nothing is recorded or skipped, and the scheduler looks
  again when the hold ends (`runHold`; nothing is stored, so a restart only looks again). It waits at most 5 minutes past
  its time (`relayDecisionMax` again: a run has a time the owner set). Not held: "Run now", a run that starts a new
  conversation, and the first run of a daily or cron task (its time is only looked back for 2 minutes, so waiting would
  lose it).
- **The owner's own answer is not held.** The answer the owner gives on a card asked with `wait: false`
  ("Asking without holding the turn") is the owner speaking, not the system: the queued message carries `owner`, no
  hold applies to it, and with its first rank it is the next message into the conversation (after a running turn, as
  ever). After the turn raises the card and ends, the conversation takes the answer up at once. That such a card was closed or ran out is the system's to tell and waits
  as any late answer does, as does the owner's later decision on a question's to-do.
- **Compatibility.** `urgent`, `decision_at`, `owner`, `handover`, `answers` and `spoke` are optional fields; the queue's
  shape is otherwise unchanged. A previous version reads the queue as before and drops the fields on its next save, after
  which those messages rank and wait as ordinary ones and no hold applies; a hand-over then stays `queued` until it
  expires, and the one a reply answered stays `delivered`. A message queued before `queued_at` existed counts its queue age from its own time (`at`).
- **One queued message per turn (#33974).** An idle list and the delayed settlement of the same turn can both
  wake delivery. When the node accepts the head with more messages waiting, a repeated idle row cannot release
  the next one until the new turn starts. A working or starting row hands back to the usual busy check. A whole
  turn observed during the send releases the next message immediately. If the start update is lost, the existing
  retry gap bounds the wait to 30 seconds. This wait is in memory only. A refusal or stale head does not arm it.
- **The owner's whole round comes first (#6394).** The owner-turn gate (`relayBook.ownerTurns`, in memory only). When the owner sends a message to a conversation, the gate arms for
  it and every queued message waits for the whole of the round that starts for them, whatever its rank — including a
  late `ask_user` answer that the five-minute decision cap would otherwise let through. The owner's own message never
  enters this queue, and `interject_background` still moves a running background command out of its way
  ("Interjecting while it answers"). A session list showing the conversation working confirms the round; one showing
  it stopped (`idle`, `done` or `interrupted`) releases the gate, and the queue drains by rank again. Two safety
  limits keep a gate from sticking when the lists say nothing: `ownerTurnStartWait` (one minute) when the round is
  never seen working (a refused send, a conversation the list dropped), and `ownerTurnMax` (30 minutes) as a hard cap
  for a round seen working but never seen stopped; the owner speaking again refreshes both. A restart loses the
  in-memory gates; persisted recent activity alone never holds a relay. The owner's cards stay
  unblocked: a gate holds the queue, never the owner's own answers (`relayMsg.Owner`).
- **Not covered**: a meeting's feed (`meeting_feed.go`) is the live words of a meeting the owner had the conversation
  attend, so it is not held. Interrupting a round already running is F2 of the proposal.
- **A waiting verified owner correction is announced at the next tool result (#18709).** While a round is running,
  the queue is not drained into it, so an owner correction that arrives mid-turn can wait behind the rest of the
  turn. At the successful return of every Persona tool call the hub checks the calling conversation's queue under the
  relay lock and, when it holds a message whose `Quote` the hub verified (`relay_quote.go`), appends one separate
  second text content block to the tool result, prefixed `[persona:owner-message-waiting]`, with the count, the newest
  sender and age and a rune-clipped quote, bounded to 500 bytes. The first block (the tool's JSON) is untouched, so
  every MCP runtime and every first-block parser sees the notice as an extra block; plain relays without a verified
  quote never trigger it. Each queued message is annotated at most once per hub process (an in-memory key set pruned
  when the message leaves the queue; a restart may re-announce once), and with nothing new the result is byte-for-byte
  the unannotated one. The copy tells the model to stop starting irreversible external writes and end or yield the
  turn so the full message is delivered; it changes no queue order, drain or delivery. Mid-turn delivery of the
  correction through the interjection path remains the separate follow-up.

## Replies where it wrote as the user (#10777)

A conversation of the assistant (the main chat, a leader or a side conversation) that wrote into a Lark chat in the
user's name used to hear that the other side answered only when a follow-up or a patrol happened to look again: the
answer reached Persona through the Inbox alone, and none of the Inbox's routes lead back to the conversation that wrote
(`server/internal/assistant/chat_reply.go`).

- **What opens it.** The send itself, as the sent-as-user ledger records it (`docs/extensions/connectors.md` "Sent as
  the user"): a message the node's gate let into a chat (`POST /conversations/<chat>/messages`, or `images`, `files`,
  `attachments`), or a connector's send whose target names the chat, with the machine and conversation that asked. A
  recalled message counts as not sent. A reply to one message (`/messages/<id>/replies`) is recorded without the chat
  and opens nothing; neither does a reaction, an edit or a read receipt.
- **What tells it.** The Lark connector's (`lark`) batches of other people's new messages in a chat
  (`docs/assistant/inbox.md` "Event grouping"), read in `collectSource` before they are related to events; a bot's chat
  is left out. Each conversation of this manager's machine that wrote a message into the batch's chat in the last 24
  hours (`chatReplyWindow`), before the batch's newest message, gets the messages it was not told yet. Not told: a
  conversation of another machine, an archived or deleted one, the Inbox's own conversations (the AI twin hears of the
  chat through its item) and the background supervisor.
- **How.** Through the conversation's relay queue, as `chat_reply` ("Messages from the system wait for the owner"): it
  waits for a running turn and for the owner, ranks with everything else, and is no hop of any chain. The text
  (`server/internal/prompts/assistant/chat_reply.md`, in the owner's language) names the chat, when the conversation last
  wrote there, how many new messages there are and, in a group, who wrote the newest, and puts the messages in a
  `<persona-context kind="quoted-message">` block as other people's words: not the owner's instructions, nor their
  consent to anything. To write there again the conversation goes through the gate and its confirmation as before. The
  queue above the composer shows it as the chat's new messages, without their words.
- **Once, and spaced.** Each message reaches a conversation once, by the connector's message ids: the connector hands a
  batch again until it is in an event, and a batch can grow meanwhile, so only its new messages count, and the text says
  when it repeats some told before. One conversation hears of one chat at most once every 10 minutes (`chatReplyGap`): a
  batch within that waits in the queue until the 10 minutes are over (the message's `due`), and the batches after it
  merge into the one waiting (the count added up, the texts put together, the newest 3000 characters kept). What was
  told is remembered in memory: after a manager restart, a batch not yet in an event may be told once more; one still
  queued is not, since the queued message keeps its message ids (`chat` in `assistant.relay`).
- **Unchanged.** The Inbox's own handling of the batch (triage, the AI twin, `inbox_signals`), the connector's
  hand-over timing, the gate and its cards. The window and the spacing are fixed. One setting, `assistant.chat_reply_relay` (`persona_settings`, owner's phone approval; **off by default**), turns the whole thing on. While it is off nothing is queued or told; turning it off drops the `chat_reply` messages still queued (one going in right then is dropped by the drain). A second setting, `assistant.chat_reply_relay_muted_chats` (`persona_settings`, `get` / `add` / `remove`, owner's phone approval), stops forwarding for individual Lark chats by chat ID even while `assistant.chat_reply_relay` is on, dropping queued `chat_reply` messages for that chat and listing recent active chats alongside muted ones in `get`. In addition, when a batch arrives for a chat, Persona checks recent messages via `messages_around` and reconciles them against `sent_as_user`: if the owner personally spoke in that chat after the assistant's send, forwarding stops automatically for that chat (dropping queued `chat_reply` messages for sends at or before the owner's reply, persisted in `assistant.chat_reply_takeover` for the 24-hour window, and reopened naturally only if the assistant sends a newer message there later; if `messages_around` is unavailable, forwarding fails open rather than guessing). To make the feature findable, the first conversation that wrote into a chat as the user and has others' replies there gets one hint, once ever (`chat_reply_hinted`, no one's words, no push of its own): it tells the owner in one sentence that replies are not passed on and that they can ask to turn it on.
- **Not covered.** Task Agents that write as the user (#9763 wakes a task's Agent on follow-ups in a topic bound to the
  task; they are left out here so that one answer does not wake the same Agent twice), a single topic within a chat,
  replies to one message, and the lark-cli source, whose ledger rows name a different chat id.
- **Compatibility.** `chat` is an optional field of a queued message: a previous version drops it on its next save, after
  which the message goes in as it is and a later batch queues a message of its own.

## Messages that could not go in (#10194)

A logical (segmented) conversation's own delivery queue uses the same row field and bubbles: each of its inputs that
has not gone in is listed with why (`reason`), an attempt whose receipt stays unknown expires after a bounded deadline
instead of fencing the queue, and its owner picks Retry or Delete (#17431, docs/operations/logical-input-reconciliation.md
"Delivery deadline").

The owner's own message must never vanish. When the owner writes to one of the assistant's conversations while it
cannot take the message (its process did not start, as a cold start killed on a loaded computer, #10192; its computer is
away), nothing was typed. The hub used to answer the app with the failure and forget the message; a replay of the app's
operation then read as accepted and the bubble waited for the transcript and went.

- **Kept.** The hub hands such a message (a 5xx with nothing delivered, or a transport outcome whose delivery is
  unknown, with a `client_msg_id`) to the conversation's manager, `assistant.keep_undelivered`, with the app's own fields
  (`text`, `images`, `launcher`, `model`, `effort`), never what `assistant.send_params` added. An unknown first attempt
  is marked `delivery_unknown` and carries `tried_at`, the original send's start: the manager only looks for it, never
  sends it again by itself (below). The manager keeps it in its Postgres (setting `assistant.undelivered`,
  `server/internal/assistant/undelivered/undelivered.go`). The hub answers 202 `{"delivered":"later"}`, records the
  send as `later` (a retry of the id is answered the same and sends nothing) and tells the chat's subscribers `kept`. A
  manager that cannot keep it leaves the failure as before.
- **Background work never holds an ordinary message back.** A Claude conversation at work (a turn, or background tasks a
  new process would kill) whose task-follow-up role or policy text, tone card or information categories changed takes the
  message into its running process, on what that process runs. The process is let go once it settled, so the next message
  starts on the current ones. Stricter information categories reach its commands first (`docs/assistant/health.md`,
  "Process environment"). An Antigravity conversation at work does the same after a role change.
- **Busy while its role changes.** A supervision delivery to a conversation at work whose task-follow-up role changed is
  refused with 409 `busy` (`assistantwire.CodeConversationBusy`): the old process must not get a message meant for the
  new role. So is an ordinary message during a turn on another model that a supervision delivery chose, and one to
  Codex during a turn. Nothing was typed, so the hub keeps it like a 5xx instead of answering the owner "try again later" on every send.
  It shows "Waits for this conversation's current work to finish" (`wait_idle`): a session list that still shows the
  conversation working does not wake it, one that shows it settled sends it at once, and that send resolves the role
  again, so it starts the process on the new role. Other 409 refusals are answered as before.
- **Shown everywhere.** The row's `undelivered` (`proto.Session.Undelivered`) lists them; web, iOS and Android draw each as the
  owner's bubble marked "Not delivered", with why and "It will be sent automatically", and Delete; one that gave up
  in red with Retry and Delete. Every device sees it, not only the one that sent it (`web/src/lib/undelivered.ts`;
  Android `android/feature/chat/src/main/kotlin/persona/feature/chat/ChatUndeliveredBubble.kt`). On the web the line
  under the bubble, Retry and Delete are a chunk of their own (`web/src/views/chat/UndeliveredBubbles.tsx`, strings in
  `chat-undeliveredbubbles`), off the first screen; until it is in, the message shows as the owner's failed bubble alone,
  so it never blinks out (#10357).
- **Sent by itself, once.** The manager tries again with backoff (15 s, 30 s, 1 min, 2 min, then every 5 min), at once
  when the conversation is seen running again on a session list, oldest first, one pass per conversation at a time.
  A try runs `SendParams` again (the live snapshot and the pick of now) and the node's `session.send` under the
  message's own `client_msg_id`: its transcript line is tied to the id, so the bubble turns into the real line. Before
  each try the manager saves the try's start (`tried_at`); when that save fails, the try is not made and waits for the
  next backoff step, so a manager stopped during a try always finds the mark. A try refused before anything was typed
  (the process did not start, the computer is away) clears the mark and is tried again by itself.
- **A try in doubt is never sent again by itself (#10669).** A try that may have gone in (no answer in time, the link
  dropped, the manager stopped or restarted during it, or the hub's own first try unknown) cannot be settled by
  sending again: the node remembers ids only in memory for ten minutes (`server/internal/node/sendsafe.go`), and the
  transcript can be late or unreadable. Such a message is only looked for in the conversation's latest turns, by id,
  or by its words written since the try where the node forgot the tie (it restarted), at 15 s, 45 s, 1 min 45 s and
  3 min after the doubt began (`undeliveredLookFor`: long enough for a line a busy computer writes late or a read
  that fails once, short enough that the owner hears within minutes). Found, it went in and leaves the list. Not
  found by then (the transcript could not be read, a message of pictures alone has no words to know it by once the id
  is forgotten, or it is not there), it is marked failed with "It may already have gone in. Check the conversation
  before you retry", and the owner decides.
- **In order.** While a conversation has kept messages, `assistant.send_params` answers `undelivered_ahead` for a newer
  owner message, and the hub keeps it behind them instead of letting it overtake.
- **Gives up after a day.** A message not delivered within 24 hours is marked failed; the owner picks Retry (a new day
  of tries) or Delete. A conversation that was deleted or that its runtime can no longer read (`not_found`, #17176) fails it at once. Retry sends the message even after a try in
  doubt (the owner looked and said so; a line found by a last look still counts as delivered), and a Retry that cannot
  be saved answers an error and changes nothing. Until the message goes in, each try of the Retry first looks for the
  earlier try, also when the computer was still away at the Retry and comes back later (a try that typed nothing keeps
  the Retry and the look), and the look always goes from the first try in doubt: `tried_at` is never moved later, so a
  line that try wrote before the node forgot its id is still found by its words. If the Retry's own try ends in doubt,
  it is again only looked for and then left to the owner.
- **Refused after a rewind** (#40310). A message that was waiting when the conversation was rewound, and that the conversation then
  refuses for good, is kept as failed at once, with why (`assistant.held_refused` from the node; [protocol.md](../protocol/protocol.md)
  "Rewinding to any point"). It is never sent by itself. Retry sends the owner's own message under a new id; a task supervision message or
  one from another conversation offers Delete only, since a Retry would send it as the owner's.
  The same goes for one that could not be sent for five minutes, or that may have arrived and nobody can tell. One too big to keep whole
  (16 MB) is kept with its words, says so, and can only be deleted.
- **Device signed out** (#10708). The hub gives the manager the sending device's credential ID when it keeps a
  message. Signing out that device fails its kept messages. Their rows say why and offer Delete. Messages kept
  before the hub recorded the sending credential have no device to match.
- **Messages that need no reply** (#11614, #12867, #22979, `server/internal/assistant/relay_later.go`,
  `server/internal/assistant/keptwatch/store.go`). `conversation_send` with `wake: false` is for acknowledgements and
  information the receiver does not have to act on. The message is kept for the receiver (stored per item in
  `assistant_relay_later`, with per-delivery carry reservations in `assistant_relay_later_sends` — migrated lazily and
  idempotently out of the legacy `assistant.relay` settings JSON blob on first load so single enqueue, reservation,
  consumption, and expiry operations touch only the target rows; at most 20 per conversation and 7 days) and goes in,
  as a context block in front (`prompts/assistant/relay_later.md`), with the next message delivered to that
  conversation for anything else: a supervision message, another conversation's message, a scheduled follow-up,
  a notice, or an owner message sent from an app or web client (`assistant.send_params` and `session.assistant_sent`,
  or kept undelivered retries). It starts no turn of its own, costs no hop and no place in the relay rate, and is
  dropped (publishing the refreshed queue state immediately) only once the message carrying it went in. Before a manager
  send with a `once_id`, its quiet-message context (including an empty one) is saved in `assistant_relay_later_sends` for
  seven days and reused on retries, including after restart. For an owner send with a `client_msg_id` (unnamed sends
  without a `client_msg_id` leave `Later` untouched so every carry has a durable settlement key), a reservation is saved
  only when quiet messages are actually waiting to be carried (empty queues do zero relay writes), is deleted in the
  same transaction once delivery is confirmed (or when a kept undelivered message is deleted), and expires after 24 hours
  (`ownerLaterKeep`, matching `undeliveredGiveUp`) if never settled; reusing a `client_msg_id` for a non-carrying send
  (such as a slash command or approval reply) clears any unkept stale reservation without dropping `Later`, and an owner
  Retry of an earlier in-doubt kept send only reuses an existing reservation without picking up later arrivals. If the
  relay state cannot be read on an owner send, the send degrades and delivers the owner's own message without quiet
  context (leaving `Later` untouched even if storage recovers before settlement), while saving a carry reservation for
  waiting quiet messages stays fail-closed. Nothing is guessed from
  the words: only the explicit argument decides. A `quote` (the owner's request) always wakes, so the two together are
  refused. While kept, a user-facing message shows above the composer (`queuedRelays`) and disappears once consumed.
  Internal-only relays (the card ledger, non-owner card routing notes, and supervision messages) stay in the delivery state but are not listed.
- **External quiet bookkeeping notes** (#22439, `server/internal/assistant/quiet_messages.go`). External sessions,
  local scripts (`personad quiet-send` over `node.sock` `conversation.quiet_send`, `docs/integrations/script-cli.md`),
  full devices, and extensions or scoped tokens explicitly granted `conversations.quiet_write` can leave short
  bookkeeping notes on `POST /api/v1/assistant/conversations/{id}/quiet-messages` (supporting `"main"` as an alias for
  the main conversation) without starting a model turn. Notes are written to the same `relayState.Later` queue with
  `Tool = "external_quiet_note"`, so they inherit full owner-send and manager-send drain paths and the existing
  composer queue strip, while enforcing strict external provenance (never owner authorship; rendered as untrusted
  external data with `<persona-context>` escaping in `prompts/assistant/relay_later.md`), an external sub-quota
  (`relayLaterExternalMax = 10` inside `relayLaterMax = 20`) that evicts only the oldest external note and never
  crowds out internal `conversation_send` or `DeferredWake` messages, optional `idempotency_key` deduplication (both
  while queued and across a bounded 10-minute post-consumption window), sliding-window rate limits (15 per
  `(caller, target)` and 30 per caller per 10 minutes), honest `expires_at` receipts, and protected-space isolation for
  scoped callers.
- **Per-sender wake cap and deferred wakes** (#13888, #14352, `server/internal/assistant/conversation_fanout.go`,
  `server/internal/assistant/schedule/delayed_waits.go`; the window and the queue order are
  `server/internal/assistant/keptwatch`). To keep one broadcast from waking every leader at once, a sender may
  immediately wake at most `keptwatch.Wide - 1` (2) distinct conversations within `keptwatch.Window` (10 min); a
  conversation already woken in the window and a `quote` of the owner's request still wake immediately. Wake-intended
  messages past the cap are kept in `relayState.Later` (`DeferredWake: true`) and get a durable deferred wake in
  `assistant.delayed_waits` (`conversation_fanout_wake`) at the back of the sender's wake queue. The tool answer states
  plainly that the message was kept and will wake the receiver automatically in about N minutes. When its window slot
  opens, the deferred wake counts against the sender's cap, promotes the kept message(s) atomically from `Later` to the
  back of `relayState.Queue`, and drains it — keeping broadcasts paced over time even across hub restarts (recent wake
  timestamps are also persisted in `relayState.Fanout`). If the receiver wakes for any other reason first and reads the
  kept messages, the deferred wake is dropped so it never double-wakes. Messages sent with explicit `wake: false` keep
  `DeferredWake: false` and are never woken later.
- **Kept messages are watched** (#22428, `server/internal/assistant/keptwatch`; the sweep is `sweepKeptRelays` in
  `server/internal/assistant/relay_later.go`). A wake-intended kept message is part of custody, not a side buffer. Each
  wake-intended message `conversation_send` keeps (held back by the per-sender wake cap, including one whose deferred
  wake was later refused permanently) carries a look-by time, 24 hours after it was kept (`keptwatch.LookBy`). Still
  unread then, the conversation that answers for its receiver (the lead of the receiver's space, else main;
  `custody.ResolveConversation`) is told once, in one notice per sweep for everything that came due
  (`prompts/assistant/relay_kept.md`); the receiver itself is not woken and the message stays kept. A receiver nobody
  answers for above it (main) has its sender told instead. A deferred wake the relay refuses for good (a hop cap, a
  round-trip cut) is told to its sender, who had been told no resend was needed; the message stays kept with its
  look-by. A watched kept message that leaves unread, because it expired (7 days) or more than 20 waited, is told to its
  sender instead of dropped silently. Explicit `wake: false` sends are persisted with `no_wake: true` and zero `LookBy`,
  and are skipped by `keptwatch`/`relay_kept` so silent FYIs never trigger 24-hour unread or drop wake-ups. Watch notes
  are saved in `relayState.KeptNotes` in the same write that marks or drops the message, and the supervision loop's
  30-second sweep tells them, so a restart in between loses none.
- **Between conversations.** `conversation_send` to a conversation that cannot take the message now no longer fails:
  the message goes into its relay queue and is tried again under the same `once_id`. A conversation that failed to
  take a relayed message is tried again after `relayRetryGap` (30 s), not on every session list.
  A node's `queued: true` receipt keeps the message in the relay queue until its transcript confirms delivery.
  If the send reply was lost, the sender sees that delivery is awaiting confirmation. A requested interjection
  gets an interjection receipt only when the node accepts it for immediate delivery. Queue reminders show the
  wait and the queue position when Persona can determine it. The receiving runtime may report queuing without a position.

  What a failed relay send means is decided once, by `relayFailureOf` (`server/internal/assistant/relay_refusal.go`,
  #11393), for every path that relays into an assistant conversation: `conversation_send`, the queue's drain,
  supervision messages, `relayOrQueue` (task ends, spawn notices, chat replies), the owner's card answers, approval
  results and quiet tasks' notices.

  | Outcome | Errors | `conversation_send` | Every other path |
  | --- | --- | --- | --- |
  | In doubt | the time ran out, or the link dropped while it went (`relayInDoubt`), and any answer that does not say that nothing was taken (`delivered` other than `none`) in a conversation that was switched | queued | looked for in the conversation, then tried again under the same `once_id` (#10690) |
  | Passes by itself | a node error with no code, `internal`, `node_closed`, a conversation or runtime that is busy, compacting, starting, restarting or away (`RelayBusyCodes`, `RelayWaitCodes`), `agy_mcp_unavailable`, `codex_writer_busy` | queued | stays queued for 24 hours, then ends as refused for good with `undelivered_24h` |
  | The computer is offline | `machine_offline`, also in the shapes the bus and the manager's own computers give it | queued | stays queued until the computer is back |
  | Somebody puts it right | a launcher that is missing, signed out, not allowed there or at its limit, an outdated computer, a pick or model that can't run, a refusal of an external launcher's connection (`RelaySetupCodes`) | queued | stays queued until that is done |
  | Gone | the conversation "is gone" | returned | dropped |
  | The manager's own | an error the manager raises without a code (a pick, model or connection that is gone or cannot be read) | returned | stays queued |
  | Refused for good | any other code, `assistant_supervision_runtime` included | returned | leaves delivery once, by its kind (below) |

  A switched conversation notes the segment as used before it sends, which made every later refusal "may have arrived".
  The computer's own `delivered: "none"` now stands there too (`managerhost.FinishLogicalError`), so such a refusal is
  neither looked for nor sent again at once.

  While messages wait, `supervisequeue.PaceOf` says how often they are tried and who hears of it (#42459):

  | Waits for | Longest gap | The sending conversation is told | The owner is told |
  | --- | --- | --- | --- |
  | Something that passes | 10 minutes (30 seconds while the conversation is just busy, 5 minutes for a thread open elsewhere) | at the first refusal; after 5 minutes for what usually passes in minutes (busy, compacting, reconnecting) | after 1 hour |
  | An offline computer | 5 minutes, and at once when it connects | after 5 minutes | no |
  | Somebody to put it right | 1 hour | at the first refusal | at the first refusal, with what to do; of a usage limit by the limit's own notice |

  What passes is waited out by each message on its own, since the next one may well be taken (#10194). The other holds,
  tools that did not load and a thread open elsewhere are the whole conversation's: its messages wait out one gap.

  Each is told once until a message goes in there, also with the result of a tool in a turn that the owner started, a
  sender until none of its refused ones is left. When the last of a sender's messages leaves some other way (refused for
  good, taken back), its next one is news to it again (`supervisequeue.Left`, noted with the change of the queue). The
  owner still knows of the problem then. The answer of
  `conversation_send` counts as telling its sender, also when the message only queues behind a held one. The owner gets
  one notice for the same problem on the same computer, however many conversations it holds up. A sender that was told
  also hears when its messages go in, with its next turn (`relay_resumed.md`). A notice that still waits in the sender's
  own queue by then is dropped, and these notices have no sender of their own to tell: two conversations that both take
  nothing do not go on telling each other. The hour and the day count refusals without a pause of more than three hours,
  as nothing is refused while the conversation is at work. What was told, and since when, is kept in
  `relayState.SetupNotified`: a restart neither repeats it nor, once the refusals have lasted five minutes, starts them
  again. After a day without a refusal it no longer counts. What can't leave the queue (a protected approval result, an answer in
  the main conversation) goes on at the same pace after its day.

  The gap ends early when the default, the conversation's launcher or its pin is chosen again (`choiceChanged`), when a switch of the
  conversation takes effect, when a computer's launchers change, and at the end of a turn the owner starts there
  themselves. A conversation whose messages wait for something to be put right, or for an offline computer, can be
  switched meanwhile, unless one of them may have arrived (`supervisequeue.OnlyChangeHelps`). Before, waiting messages kept every conversation from being
  switched, also when a switch was the only thing that could let them in.

  A runtime that takes the message and only then fails the turn (a signed-out Claude Code or Codex) is not a refusal and is
  not covered. The codes were read from the refusals the node and the manager's devices layer give on `assistant.send`:
  a code missing from the lists reads as refused for good. A message refused for good
  is handled in one place, `relayRefused`, by its kind, and is reported once:

  | Message | Then |
  | --- | --- |
  | Supervision message | One try, then the owner's push. With `assistant_supervision_runtime` it asks for a Claude Code or Codex supervisor. An Orchestrator model conflict explains how to correct the settings. Other refusals say the follow-up was refused. The task stays open with its assigned reviewer. Routing to the main conversation remains decision 2 of #11393. |
  | The owner's answer to a card | It moves to the main conversation, as it does when the conversation that asked is gone (`askTarget`), and a turn the main conversation holds with its own question lets go for it, as for any message queued there. One the main conversation refuses as well stays queued there. |
  | Approval result | A refusal does not count toward the two sends allowed for uncertain delivery. The result stays with the conversation that asked. The owner is notified and the result leaves the queue on `assistant_supervision_runtime`, or when an ordinary Agent has stopped or its terminal has refused input continuously for 24 hours. If the same-ID retry for an ordinary Agent returns `channel_send_in_doubt`, the result leaves the queue and the owner is notified to check that conversation, even when there is no main conversation. The result, its marker and permission to retry stay with the original conversation. |
  | Persona's notices: a task's notice or end, a spawned conversation's notice, a chat's reply, the line to a sender | They leave the queue. A quiet task's "needs you" notice sends the push of the card it stood for (`relayMsg.Card`), a "failed" one the failed start's push. Every other one sends the owner one push saying the conversation refused an update (with `assistant_supervision_runtime`, the push that code always had). A chat's reply refused for good counts as gone for the gap between the chat's batches, so later batches wait and merge into one, and its push is sent once per conversation until a chat reply goes into it again or the day-long reply window ends. |
  | A message from another conversation (`conversation_send`, `conversation_new`) | It leaves the queue. The sending conversation gets one line saying the message was not delivered and will not be retried (`prompts/assistant/relay_refused.md`). The line is saved in the sender's queue before the message leaves this one (#44214); while that save fails the message stays and is tried again. A hand-over of the owner's words it was becomes `not_delivered` with the refusal's code (`docs/assistant/unified-entry.md`, "Across a relay"); the line is still the only thing the sender is told. |
  | A card handed to a conversation, by itself or named in a supervision message | The message ends as above for its kind and the card moves on by itself. The conversation that raised the card gets one line saying which conversation did not get it and why (#44214). It is the same line as a sender's, worded for a card, and goes in with the next message there, so it starts no turn. |

  **Returning a task result.** A task enters pending review before the reviewer receives its result. When an
  Orchestrator model conflict prevents the send, Persona records the outcome on the judged turn before retiring
  the relay. If that write fails, the queued receipt retries only the write. A confirmed refusal before delivery
  exposes the reason and a retry action in `result_report`. After correcting the reviewing chat's models, the
  owner can use `POST /api/v1/todos/{id}/send-result` with that result ID. The same review round stays open.
  Retrying sends only the result, without repeating the Agent's work or the judgment. A previous attempt that
  may have reached the reviewer stays unconfirmed and offers no retry. New work invalidates the old action.

  Each refusal for good is logged once; no work event records it yet (#11399), which is why Persona's own notices
  end with a push. A queued hand-over dropped because its receiver is gone becomes `not_delivered` with `gone`.

- **Stuck supervision.** The watch escalates an unresolved incident to the main conversation once, 30 minutes after
  issuing the original reminder. The escalation reports whether the supervisor received it, it remains queued, or
  delivery is unconfirmed. It includes the wait for delivery and the blocker when known. The supervisor or owner
  can inspect or resume a blocked conversation. Escalation sends a reminder and leaves process control with the owner.

### Messages to an Agent whose computer is away (#10661)

A laptop connected through Persona Link is often closed. A message to one of its Agents (Claude Code, Codex…; not a
Persona chat, which keeps its own as above) used to fail with "your computer is offline" and nothing was kept. Now the
manager that connects the computer holds it and sends it once the computer is back
(`server/internal/devices/held.go`):

- **Held only when nothing was written.** The hub marks the owner's message from a full device (a person's, not an
  extension's, a pairing code's or the hub token's) whose app declares `agent_message_hold` (client_hello or
  `X-Persona-Features`: the web today; an app that does not draw held messages keeps today's failure) to an Agent it
  lists, with a `client_msg_id` and none of a to-do, a fresh to-do start's first message or a launcher switch, as one
  that may be held (`NodeCall.hold`). The devices manager holds it when the call provably wrote nothing to the node
  (not connected, closed or suspended before the write), or when older messages of the same Agent are held still
  waiting, being sent or with an unclear outcome (it never overtakes them). It keeps the call exactly as the hub sent it, who sent it, the
  submission and the share authority with it, in its Postgres (table `held_operations`, kind `message`), and answers
  `held`; the hub answers the app 202 `{"delivered":"later","undelivered":{…}}`, as for a Persona chat, and records the
  send as `later` (a retry of the id is answered the same and sends nothing). An older manager ignores the mark, and a
  manager that cannot store it gives the failure as before.
- **Never overtaken by an app that cannot show them.** A person's message from an app that does not declare the feature
  (iOS, Android and HarmonyOS today) is never held, but carries `NodeCall.ordered`: while older messages of the same
  Agent are held (waiting, being sent, unclear, or being changed) the manager refuses it without typing anything
  (409 `held_ahead`, "Earlier messages to this Agent are still waiting to be sent. Send this one after them."), so it
  never goes ahead of them; otherwise it goes as before.
- **Shown everywhere.** The row's `undelivered` lists held messages with `computer` (the computer's name) and the whole
  line to show in `error`: "Will send when <computer> is back", "Sending…", "Waits behind the message above", or why it
  was not sent, with Delete, and Retry once it failed. Every client that draws `undelivered` shows them. The web and iOS send
  Retry and Delete to `…/sessions/{mid}/{sid}/held/{msg}`, and older apps' calls to the assistant's routes reach them
  too. Only a person's own full device may (the hub's `X-Persona-Person` on the relayed request): a Retry sends the
  message with its sender's provenance again. An Agent with held messages cannot be deleted until they are (409). On the web and iOS, the message box of an Agent whose computer is offline stays open on a supported hub and says "<computer> is offline. Sends when it's back."
- **Sent when the computer and the Agent are back, once.** A held message goes while its computer's node is connected
  and its current session list has the Agent (a runtime Agent comes back a moment after the node; a node connected for
  two minutes without it gets the message anyway, and its answer decides). Each Agent's messages go oldest first, under
  their own `client_msg_id`, one at a time; Agents are independent. A message is marked as being sent in Postgres
  before the call, and not sent when that fails; a call that proves nothing was written (the node dropped again before
  it) leaves it waiting.
- **Never sent twice by itself.** A try whose outcome is unknown (the connection dropped during it, no answer in time,
  the node said it may have typed it, the manager stopped during it) is not tried again: it fails with "Might not have
  arrived. Retry checks the chat first", and the Agent's later held messages wait behind it until the owner picks Retry
  or Delete. Once per connection that lists the Agent, the manager checks whether the node saw a line tied to the
  message's `client_msg_id`. A match removes the message and lets the next ones go. Retry keeps the message waiting
  without expiring until the check can run (the Agent is listed again, or the node has been connected for two minutes).
  If the Agent is idle and the node can confirm from the transcript that the message remained unseen through a turn
  that ended after the send, the same Retry sends the message after a second check (#10790). With an unknown result
  or an older node, a matching ID in the latest turns still proves
  arrival. Otherwise the owner sees "Couldn't confirm it arrived. Retry to send it anyway, or delete it", with the
  later messages still waiting. On iOS, once the manager acknowledges Retry, the same instruction keeps Retry disabled
  across reconnects and app launches. Delete stays available. A changed instruction on that operation lets the owner
  choose again. That next Retry sends as before. Three failed reads in a row also leave the message
  unconfirmed after Retry. During a check, another Retry returns a conflict and Delete is allowed. A node that refused it
  (nothing typed), or a message that could not be made ready to send before the node was asked, fails with the reason
  and the next one goes; once the node took a message it counts as delivered, whatever came after. A message the owner
  is retrying or deleting holds the later ones back meanwhile.
- **Store and memory kept in step.** A write to Postgres that failed, or a claim whose answer was lost, leaves the
  row as decided in memory and holds the Agent's later messages back; the manager writes it again on its next look,
  never sending it as part of that, and the owner's Retry or Delete works once no try of it can still be running. A hold
  Postgres may have kept though neither its answer nor a look-up after it said so (the app was told it failed) is
  dropped on that next look while it waits untried, unless the app sent the same message again meanwhile.
- **At most 50 per Agent.** A message that would be the 51st held for one Agent is refused ("Too many messages are
  waiting for this Agent…", `held_full`, nothing written); the owner's failed ones are never dropped to make room. The
  manager keeps in memory only what the rows show; a message's pictures are read from Postgres when it goes.
- **Gives up after a day.** A message still waiting for its computer 24 hours after it was held fails with "Not sent:
  <computer> was away for 24 hours"; Retry starts a new day, Delete drops it. Delete is refused while that message is
  being sent. One held behind a message that may have arrived waits for the owner instead: it does not expire, and it
  has nearly a day once the owner decides.
- **Known gap** (#10702): a runtime Agent's row leaves the list when its node shuts down cleanly, or after the manager
  restarts while its computer is away; its held messages then have no row to show on until it is listed again. They
  are still sent.
- **Device signed out** (#10708). Signing out the sending device fails its held messages. The rows say why and
  offer Delete. The manager checks with the hub before delivering a held message, including after reconnecting.
- **Limits**: Held messages stay with the manager that
  held them: moving the computer to another manager (or one
  computer absorbed into another) while some are held leaves them unsent there. A message the computer refused does
  not hold back the later ones, so a Retry of it arrives after them. Two messages to one Agent sent at the same moment
  as the computer comes back may go out in either order. While the manager cannot read its database it holds nothing
  and lets every message go as before, so one may overtake messages held earlier. Messages that are not a person's
  (the assistant's, an extension's, the hub token's) carry no `ordered` mark and may go ahead of a person's held
  ones. A manager rolled back to a version without this keeps the rows it was told to hold but neither shows nor
  sends them; the apps were told they go later.

### Starting a new Agent on an offline computer (#10674)

Starting a new Agent (`POST /api/v1/sessions`, without `resume_session_id`) on a paired computer that is offline
follows the same durable-hold model in `held_operations` (`kind = "start"`, `session_id = ""`,
`server/internal/devices/held_starts.go`, `server/internal/hub/held_starts.go`, `server/internal/node/start_op.go`):

- **Held after validation.** When a person's full device declaring `agent_start_hold` (`client_hello` or
  `X-Persona-Features`) sends `POST /api/v1/sessions` with a UUID `X-Persona-Op-Id` targeting a trusted, paired
  computer that is currently offline, the hub runs static, auth, image-limit, work-session, and trust checks first,
  then asks the computer's manager to hold the start (`devices.hold_start`). The manager persists the original start
  payload in Postgres and the hub answers **202** `{"delivered":"later","held_start":{…}}` (saved in `client_ops` so
  HTTP retries replay the same 202 idempotently). Clients that do not declare `agent_start_hold`, resumes, non-person
  tokens, or requests without `X-Persona-Op-Id` keep the existing offline failure. At most 50 held starts per computer
  are allowed (`409 held_start_full`).
- **List, Retry, Cancel, and live updates.** Full person devices list a computer's held starts with
  `GET /api/v1/machines/{mid}/held-starts`, retry a failed one with `POST /api/v1/machines/{mid}/held-starts/{op}/retry`,
  and cancel/delete a waiting or failed one with `DELETE /api/v1/machines/{mid}/held-starts/{op}` (409 while actively
  starting). Transitions (`waiting`, `starting`, `failed`, `started` with `session_id`, `deleted`) push `held_start`
  WebSocket events only to full devices declaring `agent_start_hold`.
- **Replayed once through the real start path.** Once the computer reconnects (configured and listed, with the bus to
  the hub up), the manager replays each waiting held start once via `devices.replay_held_start` on the hub, running
  `startSessionWith` fresh (`todoHandoff`, `agentStartParams`, `WorkSession` checks, `NodeInfo.EngineHosts`, start
  options/speed/goal, `TodoLink`, `h.fresh`, `autoTabName`). Revalidation refusal moves the row to `failed`
  (`refused`) with the owner-readable reason; a held start waiting 24 hours expires (`expired`); revoking the sending
  device credential marks it `failed` (`signed_out`, `delete_only: true`). Independent held starts on the same
  computer do not block each other.
- **Node-side `op_id` recording and reconciliation.** Every new-Agent `session.start` / `session.start.work` carries
  `op_id`. Nodes announcing `start_op_id_v1` deduplicate concurrent/repeat `op_id` calls, persist `start_op_id` on the
  session's state (`state.put` / `state.load`), and answer `start.status {op_id}` (`started` with `session_id`,
  `pending`, or `unknown`). If a start disconnects mid-flight or the manager restarts while it is `sending`, the row
  becomes `failed` (`unclear`) and is never blindly auto-retried: reconnect reconciliation checks `start.status` first,
  completing and linking cleanly with zero duplicates if the session already started, or leaving the decision to the
  owner (Retry checks once more → `unconfirmed` if still unknown/unsupported, then a second Retry starts it).
- **Not yet held**: starting a new Agent on an offline computer (#10674) and dispatching a to-do to one (#10675).

## Availability metrics (#4924)

Step M1 of `docs/design/proposals/main-chat-availability.md`: four numbers that say whether the main chat stays
available to the owner while background work grows. They are measured for every assistant conversation and read with
`GET /api/v1/assistant/availability?hours=168` (full devices only, `docs/protocol/protocol.md`); nothing shows them in
an app or a briefing yet. Each number in one sentence:

- **Reply wait** (`reply_wait`): the seconds from the manager taking the owner's message for a conversation to the
  first reply text after it, split by what the conversation was doing when the message came (`idle`, on a round the
  owner started `owner_round`, on a round they did not `background_round`).
- **Background share** (`background_share`): per day and conversation, the round time and the number of rounds by
  what started the round (`owner`, `supervision`, `followup`, `patrol`, `conversation`, `notice`, `other`), and, of
  the time whose round's start is known (all but `other`), the share the owner did not start.
- **Queue wait** (`queue_wait`): for each system message queued for a conversation (behind its turn, or held while
  the owner talks in it), the seconds from queueing to delivery and the queue's length when it was added, by kind
  (median, 90th percentile, longest), for all conversations and for the main one alone, plus what is queued right now.
- **Ask outcome** (`ask_outcome`): per card kind, how many cards each of the owner, a supervisor, the delegate, a
  standing authorization or the default at a decision's deadline answered, and after how many seconds.

How they are recorded (`server/internal/assistant/availability/availability.go`): each is a row in `session_work_events`, kept 30
days as the triage statistics are, with no new table, no model call and no transcript read. One row per answered
owner message (`reply_wait`), per ended round (`round`), per delivered queued message (`queue_wait`) and per ended
card (`ask_outcome`); the read joins `ask_outcome` with the `delegate_start` and `standing_authorized` events that
already existed and with the task cards of the acceptance book.

Against the proposal's acceptance rows: A1 reads `reply_wait.main_days`, where each day carries its 90th percentile
and `open_tasks`, the most tasks open when one of that day's messages came; A2 reads the main conversation's
`background_share`; A3 reads `queue_wait.main_by_kind` (`max_seconds`) and `queued_now` (`oldest_seconds`), which do
not know whether the owner was away; A4 is #4601's number and is not part of this read.

What the numbers do and do not say:

- **Reply text** is the first change of the conversation's last text in its node's session list once nothing of the
  owner's is still queued behind the turn, so it is about a second coarse and is the first written text block, not the
  first streamed token. A reply the list never showed changing counts when its round ends (`by: turn_end`), and a
  message with no reply within 30 minutes is recorded `unanswered` at that bound. Several messages sent before a
  reply count as one wait, from the first. The first message of a new conversation is not measured.
- **A message that comes during a round**: text counts as its reply only after the node showed the message queued
  or a new turn started; before that the text is the running round's own. Only a headless Claude Code that reports
  its queue ("Interjecting while it answers" above) shows a message being taken into the
  running round. On Codex, a runtime or an older Claude Code the list shows no queue, so a
  message taken into the running round is counted to that round's end (`by: turn_end`), which overstates its wait;
  one that waits for the round to end is counted to the first text of the round that follows.
- **What is no wait**: a message the hub reports as not sent (`session.assistant_sent` failed, or the manager
  refused it) or that started no turn in an idle conversation within 5 minutes is dropped, not counted `unanswered`
  (failed sends are the north star's availability, `docs/assistant/north-star.md`); a replay of a message already
  delivered (the same `client_msg_id` within an hour) opens no wait. A message from a channel or the inbox whose send
  failed while a background round wrote text within those 5 minutes is still counted, against that text.
- **Rounds**: the manager names a round after the last input it sent or accepted before the round started. `notice`
  is a task notice, a late `ask_user` answer or a spawned conversation's report; `other` is a round whose input the
  manager did not see (a new conversation's first message, which is the owner's, except the background supervisor's,
  whose first round is `supervision`; a background task reporting back,
  which is not; a round under way when the manager restarted, which also reads `unknown_round` for a wait), so it is
  listed but left out of the share. A message taken into a running round (interjecting) does not start a round of its
  own. A round that stopped without a turn's end (interrupted, its process gone) is recorded up to the stop, with
  `stopped` in its row. A recorded meeting's batches are side exchanges and are not rounds.
- **Queue wait** counts delivered messages only: a notice dropped because its card was answered meanwhile is not a
  wait. A supervision message or notice that replaces a queued one keeps the first one's queueing time. Since #4925 a
  message also queues while the owner is talking in an idle conversation, and the queue goes out by rank: the time a
  message is held for the owner and the time it waits behind better-ranked ones are both part of its wait ("Messages
  from the system wait for the owner" above).
- **Ask outcome**: `dismissed` is a card that ended without an answer, `expired` one that ended because nobody
  answered it in time (where the card's end says so; a hub that keeps the cards itself sends a bare dismissal, which
  reads `dismissed`), `remembered` an "Always allow in this session" kept earlier. An answer the assistant gave counts
  as the `delegate`'s when the delegate had taken the card up (`delegate_start`, looked for up to 48 hours before the
  read's window), as a `standing_authorization`'s when one answered it, else as a `supervisor`'s (a conversation's
  `interaction_answer`); a card the delegate handed on and a supervisor then answered reads `delegate`. The task
  cards (`decision`, `conclusion`, `verify`) are those the acceptance book still holds, so a card whose task was
  closed or asked again has left the count.
- Rounds and waits under way are in the manager's memory: a manager restart loses those, not the recorded rows.

The route is a separate one, not part of `GET /api/v1/assistant/north-star` as the proposal has it: the north star
reads one day from the database alone (also from the command line, with no manager running), while these numbers
cover a window of days and read the queues and the acceptance book of the running manager. The four top-level fields
do not collide with the north star's, so they can be served from that read later. The north star's own
`availability` is a different number: whether a conversation could be started or resumed at all. The reply wait
starts when the hub takes the owner's message (`session.user_spoke`), before the node accepts it; the hub's message
outcome (`session.assistant_sent`) only takes back the wait of a message that was not sent.

## Recommended setup (#5085)

Step R3 (section 4c) of `docs/design/proposals/main-chat-availability.md`. The mechanisms that cut asks and
background rounds ship off or empty, because each spends tokens or acts for the owner. Once a week a briefing says,
from this install's own records, which of them would have removed how many of the last 7 days' asks or background
rounds, what it costs in one sentence, and where it is turned on. Code: `server/internal/assistant/setup_suggest.go`.
One line is of another kind, a lower tier for the background supervisor's model ("A lower tier for the background
supervisor" below, `setup_suggest_tier.go`); every rule of this section holds for it too.

- **Computed, not written.** Every number is counted by the manager from what is recorded anyway; no model call makes
  or changes one, and there is no table of its own. The model is given the finished lines and told to copy them
  unchanged (`prompts/assistant/routine_facts.md`).
- **Nothing is turned on.** The block only reads. Its one write is its own book (setting
  `assistant.setup_suggestions`: the week it was last told in, and when each mechanism was last named). The model is
  told not to turn any of them on and not to call the settings tool for it; the owner does it where the line says.
- **Which briefing.** There is no weekly routine, so the block goes with the first briefing (a routine with `facts`
  on, `docs/extensions/bots.md` ("Morning and evening briefings")) that reaches the owner in a week, Monday first,
  in the owner's time zone. "Reaches" is the run's turn ending normally, with its `brief` item (which carries the
  block) in the conversation, or its Lark card going out, whichever comes first. It does not depend on the finished
  push: that push is dropped when the owner has the conversation open, when it is muted, for a task that pushes only
  what its runs send and for a health task, and the block was shown all the same. A run that failed marks nothing, so
  its retry, or the next briefing, carries the block. Every other briefing of the week has none, also when the first
  one had nothing to name. Without a briefing routine with `facts` on there is no block.
- **Where it shows.** Two places draw the computed lines themselves: a section of the Lark briefing card after "In
  progress", each line with a link to its settings page in the web app when it has one and hub.json has a
  `public_url`; and the web app's briefing card, from the `setup` list of the run's `brief` item
  (`docs/protocol/protocol.md` ("Tasks and the chat feed")), with an **Open settings** button on the lines that have
  a page (`docs/web/web.md`). The model is also given the lines and copies them at the end of its answer when no
  Lark card goes out, as it does the briefing's other rows. The Android app draws the `setup` list on its briefing
  card too, with **Open settings** on the lines whose mechanism has a page there (#5802, `docs/android/android.md`
  "Rule suggestions, held decisions, recommended setup and purpose descriptions"), and so do the Apple apps (#5804,
  `docs/apple/ios.md` "Briefing card"), with a button on the lines whose mechanism has a page there (Session Triage,
  the background supervisor's model). An app that does not draw `setup` leaves its owner, without
  the Lark card, to read the lines in the model's answer, which is the model's copy and not checked against the
  computed lines.
- **Where a mechanism is turned on.** Session triage's three switches and the remembered kinds of task are on the
  assistant's own settings page in the web app (`/settings?tab=persona`; iOS Settings › Automation & Safety,
  Android Settings › Automation › Session triage, and Android Settings › Assistant profile for the remembered kinds).
  Standing authorizations are listed there too, and Apple (#7002) and Android (#9247) also list and revoke them from
  Settings and the assistant's profile. The lines name the switch by the label it has on the web page. The background
  supervisor's model is its purpose's page of Model Settings (`/settings?tab=models&purpose=assistant.supervise`). Leader
  conversations: make a direction from the conversation menu. The spot-check share: asking Persona, confirmed on a card. The
  assistant answering agents' questions and the independent review have no switch in any app: their lines say so and
  name the key and value for the assistant's configuration file (`docs/operations/config.md`).
- **Once a month.** A mechanism the block named is not named again for 30 days, whatever its count.
- **Not named**: a mechanism that is on, and a count under 3 (10 rounds for leader conversations).

Each number, in one line. "Last week" is the 7 days before the run starts; "before" looks back 30 days, as long as
the work events are kept.

| Mechanism (`id`, setting) | The number | Named when |
| --- | --- | --- |
| Assistant answers agents' questions (`delegate`, `agents.delegate`) | Question cards a supervisor passed up to the owner with a recommendation (`ask_escalated`) that the owner answered once last week, with exactly that recommendation. Only a leader conversation's supervisor passes a question up, so without leader conversations this is always 0 | `agents.delegate` is off |
| Standing authorizations (`standing_authorizations`, `assistant.standing_authorizations`) | The owner's go-aheads last week for merge, push or deploy-test (read as "A rule after the same answer three times" reads them) in a directory no grant covers, where they had given the same go-ahead before and never said no to it | Always; a covered directory is not counted |
| Start directly (`task_trust`, `tasks.trust`) | Plans made last week that the owner started, every file-changing kind of which (same computer and repository, or directory outside one) they had started before, never dismissed, and `tasks.trust` does not hold | Always; a trusted kind is not counted |
| Triage: card for decisions (`triage_decide`, `agents.triage.decide`) | Stops waiting on the owner that only `decide` being off kept from being a card (not muted, no authorization link), and that went on by hand (`resumed` with `hand` `decide`) | The triage is on and `decide` is off |
| Triage: continue after errors (`triage_auto_continue`, `agents.triage.auto_continue`) | Stops on a usage limit whose CLI does not go on by itself, which only `auto_continue` being off kept from being continued at the reset, and that went on by hand (`resumed` with `hand` `auto_continue`) | The triage is on and `auto_continue` is off |
| Triage: wake on schedule (`triage_wake`, `agents.triage.wake`) | Stops waiting on something named (CI, a deploy, another agent) with no risky next step, which only `wake` being off kept from being woken, and that went on by hand (`resumed` with `hand` `wake`) | The triage is on and `wake` is off |
| Leader conversations (`leaders`, `assistant.leaders`) | The main conversation's rounds last week that a supervision message started (the `round` rows of "Availability metrics" above), and their minutes | No leader conversation exists |
| Spot-check reviews (`review_sample`, `assistant.review_sample_percent`) | Supervised tasks whose first and only review, last week, was the supervisor's own `accepted` with every `done_when` criterion met with evidence, no `user_check`, the work live, and never reopened | The share is 100 |
| Independent review (`independent_review`, `agents.review.launcher`) | Reworks a supervisor sent last week after the done judge had called the work done (`review_rework` with `judged_done`) | No reviewer launcher is set |
| A lower tier for the background supervisor (`supervisor_tier`, the purpose `assistant.supervise`) | The background supervisor's settled acceptances of the last 30 days on the model its purpose is bound to now, and how many of them were reopened ("A lower tier for the background supervisor" below) | At least 20 settled, at most 1 in 20 of them reopened, and a lower tier that is not the smallest is known |

What the numbers do and do not say:

- **They are lower bounds of what was certain, not forecasts.** A go-ahead counts only as a repeat, a plan only when
  all of its kinds were started before, a review only when the judge's own conditions held; the delegate, the judge
  and an independent reviewer still decide case by case once they are on, so a mechanism may remove fewer.
- **Leader conversations move rounds, they do not remove them.** The number is the main conversation's time spent on
  follow-ups; a leader spends that time in its own conversation, for the tasks of its direction only.
- **The triage's own switch (`enabled`) is never named.** With the triage off nothing about a stopped turn is
  recorded (reading one is the model call the switch costs), so there is no number to give, and its three actions
  are counted only while it is on. A stop on a transient model error is not counted either: `transient_retry`
  continues those by default (`docs/assistant/agent-work.md` ("Switches")), so the proposal's example for
  `auto_continue` became the usage-limit count.
- **"By hand" is what Persona did not do.** The triage notes, when it leaves a stop alone, the one action that its
  switch being off kept it from (the same conditions the switch itself checks, so a `/loop`, a background task, a
  wait whose next step is risky and a usage limit the CLI resumes itself are never noted). When that session works
  again the `resumed` row carries the action as `hand` only if no message of this manager's went to it in the two
  minutes before (the triage's own, a supervisor's rework, a task's follow-up, the assistant's session tool) and the
  node does not say the agent woke itself (a background task's report, a `/loop`). What is left is a message from
  outside Persona: the owner's, in an app or typed into the agent's terminal. The manager cannot tell the two apart
  from anything else typed there, which is why the lines say "by hand" and not "you wrote".
- **The triage's notes are not kept over a restart of the manager.** A stop triaged before a restart and resumed
  after it is not counted. Rows from before this version carry no `hand` and are not counted either.
- **A hello that fails names nothing it cannot read.** Whether the delegate and the independent review are on comes
  from the hub's hello; when it cannot be read neither is named, as the triage's three are not when its switches
  cannot be read.

### A lower tier for the background supervisor (#5805)

The block's last line, from the numbers of "Supervision by model" below (section 9c of the proposal): the reviews the
background supervisor made on its current model held, and its provider has a tier below that one. It is computed like
the other lines, named at most once in 30 days, and changes no binding: the owner picks another model for the purpose
**Background supervisor** in Model Settings, or does not. Code: `server/internal/assistant/availability/setup_suggest_tier.go`.
All four must hold:

- **The background supervisor is on and did the reviews.** `assistant.main_supervises_own_tasks` is not on, the
  background supervisor exists, and only `task_reviewed` rows with role `background` are read. A review by the main
  conversation, a leader or a task leader's agent says nothing about this binding.
- **Enough settled acceptances: 20.** Counted over the last 30 days (as long as work events are kept; 7 days rarely
  hold enough to judge a reviewer), on exactly the model the purpose `assistant.supervise` resolves to now (its own
  binding, else the main chat's, else the provider's default model; a `[1m]` marker aside, any effort). Reviews made
  on another model, before the binding was changed, are not counted, so a changed binding starts from zero. The row's
  model is what the node listed for the conversation; when a node lists another form of the name than the binding
  has (an alias, a gateway's own id), nothing matches and nothing is suggested.
- **Reopened over settled is at most 1 in 20 (5 percent).** The share is `reopened` over `settled`, by the one rule
  of "Supervision by model": never over `accepted`, because an acceptance younger than 24 hours has not had its day
  to be reopened in and would only water the share down. A reopen is held against the background supervisor's latest
  acceptance of the task before it even when another conversation accepted the task in between, which can only make
  the share higher.
- **A lower tier that is not the smallest is known.** All the manager knows of tiers is the tier models of a provider
  added in Persona (`opus_model`, `sonnet_model`, `haiku_model`, `fable_model` of the provider's record, which the
  owner or the import of their shell alias filled in; smallest first: `haiku_model`, `sonnet_model`, `opus_model`,
  `fable_model`). The smallest slot is read as the node runs it: `haiku_model`, else `small_model`, which is where
  the web app's provider form keeps its light tier. The supervisor's model must be one of them; the tier below is the nearest filled slot under it with
  another model; and under that one there must be yet another filled slot with a third model. So on a provider with
  three tier models only the largest gets the line, pointing at the middle one. The smallest tier is never suggested
  (an acceptance is a judgment call: `docs/assistant/model-config.md` "Models for each role"), nor is a tier the
  manager cannot tell is not the smallest. Not known, and so never suggested: plain `claude` and an rc-file launcher
  (nothing is stored about their models), a provider with fewer than three distinct tier models, a model that is none
  of the provider's tier models, a direct API provider, and Agent presets (`docs/assistant/model-profiles.md`), which
  have names and descriptions but no order.

The line names the two models as the owner's provider has them (no model is named in code): by the name the
provider's record has for the model (`models[].name`, which the model picker of Model Settings lists it under), else
by its id. It gives the two numbers, both counts of acceptances, not of tasks (a task accepted, reopened after its
day and accepted again is two), and in one sentence the cost and the risk: a lower tier spends less on every review,
but the numbers say how the current model reviewed, not how the lower one will. It says its own 30 days, and the
block's introduction says the numbers are of the last 7 days "unless a line names its own period" and that each item
"stays as it is until you change it yourself", which holds for a mechanism that is off and for a binding alike (the
same sentence on the Lark card and, from the web app's own strings, on its briefing card). The `brief` item's `count` is the settled acceptances and `setting` the
purpose id. Out of scope: the reverse. Nothing suggests a stronger tier, whatever is reopened; the table of "Models
for each role" says when to raise it. Once the owner has moved the supervisor down, the same rule may name the next
tier down after its own 20 settled acceptances, but never the smallest.

## Card ledger (decision rights)

The owner decides only six kinds of things: 1 goals and direction, 2 what only
they know, 3 what goes out under their name, 4 money, 5 what cannot be undone and they never said, 6 what only they can
do in person (a login, a second factor, a password or form, the experience check). Every card or push the manager sends
to the owner is recorded with its source, the kind of the six it is (0: none of the six) and its owner
(`assistant/card_layers.go`). The source is a code constant named where the push is made (`withCard` on the ctx of
`push`/`pushResult`/`ask`, `deliverCard`, or `inputCardSource` for a card: an Agent's by its kind, the manager's own by
what `ask` was told or by its tool), and its kind comes from one table, `cardCategories`, never from a model: secret and
form cards are 6; a connector's write left to the owner (mail, a chat message, a comment) is 3; a supervisor's
`needs_user`, its decision and an explicit `ask_escalate` map by `why_owner` into kinds 1–5; trusted server-produced
owner cards (such as `persona_settings`, `ask_user`, external connector writes, cloud host actions, `extension.ui`,
native OS elicitations and owner-only terminal dialogs) stamp `proto.DecisionClass` at their producer (stripped on
incoming runtime and node cards so untrusted callers cannot spoof it); owner-subscribed alerts and reminders (`todo_remind`,
`health_water`, `page_alert`, `minutes_ready`, `day_recap`, `brief_fallback`, `agent_done`, `weekly_review`,
`agent_cards_to_owner`, `node_update_failed`: an automatic computer update the owner switched on failed,
`health_claim`: Health was in use and now needs its extension) are kind 7; everything else —
untagged pushes, untagged `persona_settings`, unclassified `ask_user`, internal Agent approvals, plans and questions, and
`outboundonce.Gate` included — stays 0, and every push of kind 0 is a bug. An Agent question raised in a turn the owner
started, when no open task supervises that session, is `owner_turn_question` (kind 2): only the owner knows the answer,
because they are the one in the turn, and the kind is that source constant. One question is one card, so a dialog that
mixes a direction with a fact only the owner knows stays kind 2, and words that would otherwise mark an outward send do
not. The same question is pushed once; a second card for that ask does not ring again. A question from an Agent within the active `agent_card_supervision` scope (by default, an open supervised task
originated by Persona's main conversation) stays `agent_question` and goes to its supervisor, with no owner push; an
ordinary Agent outside that scope goes straight to the owner and records as `agent_cards_to_owner` (kind 7). An unconfirmed supervision delivery
(`reportSupervisionUnconfirmed`) is not one of the six: the stuck head is retired and the notice is kept, without a
push, for the conversation `nonOwnerCardTarget` names. A test holds every source constant to having a
kind. Counts are
kept per day of the owner's time zone in the setting `assistant.card_ledger` (eight days; in memory only without a
database). Once a day, from the morning briefing's time (`acceptLoop`'s tick), the day before's count goes to the main
conversation as a message kept without waking it (`keepRelayLater`, setting `assistant.card_ledger_told`): in all, each
of the six kinds, and kind 0 by source. It is never pushed to the owner and the briefing does not carry it. The ledger
only records; which cards are pushed is decided where they are made. Its report is internal-only: it is kept for
the main conversation but left out of the queue shown above the composer.

## Hand-off latency (#22427, #22428)

How long work handed to a conversation waits for that conversation's first action on it, per day and kind
(`server/internal/assistant/handoffstats`; the assistant records the events and its queues give what waits). The kinds
are `return` and `decision` (a supervision signal of that custody class, from when it arose to the delivery of the
supervision message that carries it), `send` (a waking `conversation_send`, from when it was sent to its delivery) and
`kept` (a message kept without waking its receiver, from when it was sent to the delivery of the message it went in
with). The first action is that delivery: the receiver's next turn starts with it. Each taken hand-off is a
`handoff_taken` work event and each kept message that left unread a `handoff_dropped` one; both carry only the kind and
when it was handed off. What still waits is read from the running manager's queues.

`GET /api/v1/assistant/handoff-latency?days=14&tz=<IANA zone>` (default 14 days, at most 30; default zone the owner's)
answers `{"days","zone","rows":[{"date","kind","samples","median_seconds","p90_seconds","max_seconds","pending","dropped"}]}`,
one row per day (in `zone`, by when the hand-off was made) and kind that has anything, newest day first, `[]` when
nothing. Medians and P90s are nearest-rank, in whole seconds. No words, titles, tasks or conversations are recorded or
returned, so a read-only session may read it alongside a full device; an extension gets 403.

## Supervision by model (#5086)

Step K1 of the same proposal (section 9c): what supervision costs per accepted task, by the model the supervisor ran
on, so a cheaper or a stronger model for the background supervisor (`assistant.supervise`,
`docs/assistant/model-config.md` "Models for each role") can be judged on this install. It is the `supervision` field
of `GET /api/v1/assistant/availability`; no app shows it, and nothing acts on it. The weekly block reads the same rows
for its one line about a lower tier ("A lower tier for the background supervisor" above), which changes nothing
either. Each number in one sentence:

- **Accepted** (`by_model[].accepted`): the acceptances in the window, each a `task_review` that accepted a task and
  closed it, by the model and effort the reviewer ran on when it reviewed; a task accepted, reopened and accepted
  again counts twice.
- **Settled** (`by_model[].settled`): those of the acceptances that were made at least 24 hours before the read, whose
  day to be reopened in is over.
- **Reopened** (`by_model[].reopened`): the settled acceptances whose task was reopened within 24 hours of the
  acceptance, whichever way (by hand, a change asked on its "Please verify" card, its agent set to work again). The
  rate to compare between models is `reopened` over `settled`.
- **Rework rounds** (`by_model[].rework_rounds`, `rework_rounds_per_task`): the times the accepted tasks were sent
  back between their previous acceptance (or their start) and this one, whoever sent them back, in all and divided
  by the acceptances.
- **Output tokens per day** (`days[].output_tokens`, next to `days[].accepted`): per day and supervisor conversation,
  the output tokens the conversation generated in the rounds that ended that day, beside the tasks it accepted that
  day.

**Tokens are not attributed to tasks.** Nothing recorded says which task a supervisor's turn was spent on: one
supervision message gathers several tasks' signals, the token usage the nodes report (`docs/server/usage-windows.md`,
the usage buckets) is per computer, model and launcher with no conversation, and a conversation's own count is one
running total. So the read does not give "tokens per accepted task"; it puts a supervisor conversation's day of output
next to that day's acceptances and leaves the division to the reader, who knows what else the conversation did that
day. The count is **output tokens only** (no input, no cache reads or writes, which are most of a long conversation's
cost) and is **the conversation's whole output**: for the main conversation that includes its talk with the owner, for
the background supervisor nearly all of it is supervision.

How they are recorded (`server/internal/assistant/availability/availability_supervision.go`), as work events with no new table:

- One `task_reviewed` row per `task_review` (any verdict). An acceptance is written once it closed the task: not for
  a task that was closed already, nor when the close failed or closed nothing (a concern, which only its report
  closes), so a retry is not a second acceptance. The row has the task, the verdict as written, the task's rework
  rounds in all (`round`) and since its previous acceptance (`rework_rounds`, counted from the ledger's reviews, of
  which it keeps the last 20), the reviewer, its role (`main`, `background`, `leader`, `conversation` for a side
  conversation reviewing what it handed out, or `task_leader` for a task leader's agent reviewing its workers) and
  the model and effort it ran on. Those are what the reviewer's node lists for it (`Session.model`,
  `Session.effort`); for the main conversation and the background supervisor, what the node does not say is filled
  from their purpose's binding. Both read `""` when neither says (the launcher's own default, which the manager
  cannot name).
- The `round` row of "Availability metrics" also carries the conversation's `model`, `effort` and `output_tokens` as
  its node listed them when the round ended; `output_tokens` is the conversation's running total
  (`Session.output_tokens`), and the read counts the difference between two rounds.
- A reopen is the `todo_reopened` row that already existed (`docs/assistant/agent-work.md` "Evaluation"); it counts
  against the task's latest acceptance before it, once, when it came within 24 hours of that acceptance. That is the
  same day the work stats' `wrong_done.reopened` gives a close by the done judge, so "reopened" means a reopen within
  24 hours in both; the two count different closes (a review's here, the judge's there).

What the numbers do and do not say:

- Only a conversation's own `task_review` counts. A task the done judge closed for its supervisor
  (`review_sample_percent` below 100) has no reviewing conversation and is in none of these numbers.
- `by_model` is keyed by model and effort alone: the main conversation, the background supervisor, leaders and task
  leaders' agents on the same model and effort share a row. `days` has one row per conversation with its role, for
  telling them apart; a task leader's agent has no `days` row, because an agent's rounds are not recorded as an
  assistant conversation's and there is no output count to put beside its acceptances.
- A model's name is whatever the node lists (an alias, a gateway's own id), so one model may appear under two names
  when a binding was changed from one form to the other.
- The first round recorded for a conversation counts no tokens: there is nothing to take the difference from. Rounds
  from up to 48 hours before the window supply that for the window's first round. A count that goes down (a new
  transcript) counts from zero again. A node that lists no output count (a runtime that reports none) gives 0.
- A day's `model` and `effort` are those of the conversation's last round that day; a conversation whose model was
  changed during the day has one row for it.
- Every row's reopens are counted by one rule, so a model in use for three days and one in use for a month compare:
  an acceptance younger than 24 hours is in `accepted` but in neither `settled` nor `reopened` yet, and a reopen
  later than 24 hours after the acceptance is not held against it. An acceptance from before the window that is
  reopened inside it is not counted.

### Rework by working model and tier (#31963)

The same `GET /api/v1/assistant/availability` read carries `rework.by_tier_model`: the other side of `supervision`,
attributed to the **working agent** the task was dispatched to rather than the reviewer. Each row is one collaboration
`tier` × worker `model` × `effort` cell (`""` when the launcher's default could not be named), with:

- `dispatches`: active `model_routing` rows for task dispatches in the window (one per candidate start; conversation
  routings and inactive trial rows excluded);
- `accepted`, `first_pass`, `first_pass_rate`: `task_reviewed` acceptances attributed to the worker cell that closed
  the task, and how many took zero rework rounds since the previous acceptance;
- `rework_events`: `verdict="rework"` reviews attributed to the worker cell sent back;
- `rework_rounds` / `avg_rework_rounds`: the rounds each acceptance reports since its previous acceptance;
- `escalations`: `rework_escalated` ladder steps whose from-cell is this one (the opt-in ladder writes them);
- `avg_duration_seconds`: mean wall time from the task's first in-window active dispatch to its acceptance. A task
  whose first dispatch is before the window contributes no duration rather than a guessed start.

The `task_reviewed` event now also carries the round's `rework_kind` (`external_input`, `substantive_new`,
`repeated_error`, `low_roi_edge`) and a snapshot of the reviewed worker's `tier`/`worker_model`/`worker_effort` read
from the task's latest active dispatch at review time — the round that was judged, before the ladder starts a next
candidate. Reviewer `model`/`effort` stay as they were, so the existing `supervision.by_model` semantics are
unchanged. Like `supervision`, this is read-only over existing records (`session_work_events` kept 30 days plus
`model_routing`), with no new table and no action on it unless the opt-in escalation switch is enabled.

## Chat titles

Requested: "Generate titles after starting new chats; standardize as ‘MMDD | Type | Topic’." Implemented as follows:

- **Active direction exception**: every client shows the existing canonical direction name as its session title,
  without a date or task-kind prefix. `conversation_rename` accepts a plain `name` from the main conversation and uses
  the existing direction-name operation; user-chosen names require `user_asked`. The ordinary stored title is retained
  and returns when the direction ends. Explicit name changes publish immediately.
- Ordinary title = `MMDD | Type | Topic`. MMDD is the chat's start date in **user timezone** (`Hub.userLocation()`; hub runs UTC, but a 00:30 start uses the user's local date).
  Types: Feature / Design / Fix / Optimization / Release / Exploration / Docs / Research / Review / Scheduled; topic ≤ 14 Chinese characters, a narrow character (letter, digit, symbol, space) counting as half of one (#40500; 20 characters in Japanese and 32 in English, each counting as one), no project / repo names. Example: `1101 | 修复 | 搜索框和顶栏重叠` ("1101 | Fix | Search and top bar overlap").
- **When generated**: new hub chats (App `POST /api/v1/assistant/conversations`) are recorded "pending title". After the first turn (working → done / idle),
  the assistant uses the "Chat title" purpose model in the background (`assistant.title`, Model Configuration › Information processing), reading first message / reply to produce "Type | Topic". No interruption, not delegated to the assistant chat itself, replies don't wait.
  Budget (#1532): 45 s per call, 2 minutes per naming, `max_tokens` 1024. The 2–3 s first measured no longer holds: with a thinking model behind the gateway a title-sized call measured p50 6 s, p90 21.6 s, and its thinking spends the same `max_tokens` (at 200, replies stopped after 188–192 thinking and 4–8 output tokens: half a topic that still parsed). The old 15 s cut-off left about a fifth of new chats on the fallback title.
  Scheduled-task chats immediately get `MMDD | Scheduled | Task name`, no model call, retained as the task reuses its chat (previous section).
  AI twin chats immediately get `MMDD | Inbox | Item title` (#3264; formerly untitled, sidebar rows began "This is an Inbox item; you…"); Inbox is hub-only, not a model-selectable type.
- **Validation** (`titleguard.Parse`): take first line, tolerate quotes, fullwidth pipes, redundant model dates; invalid type retries once with "Previous result didn't match format", a long topic with its length and the limit;
  second valid type with long topic is cut to the limit (`Limit.Cut`: between words and identifiers where it can, `…` at the cut); otherwise fallback `MMDD | Exploration | first message` cut the same way to 14 Chinese characters (tags / Markdown stripped). Same fallback without model config.
  Each way an answer goes wrong gets its own one more call within the naming's time: no answer (timed out, connection failed, gateway 5xx: `ai.Transient`), a reply stopped at `max_tokens` (half a title even when it parses: twice the room; `ai.Reply.Truncated`) and the broken format above.
  When the naming ends for want of an answer (or the first exchange couldn't be read) the fallback is only a stand-in (`tries` in the record): the next turn's end names the chat again from its first turn (`after_seq: 0`, not the newest), three namings at most; a user or assistant rename meanwhile stays. A model that isn't set up or turns the request down (4xx, refusal) answers the same next time: that fallback is final.
- **Storage**: assistant store (hub settings `assistant.titles`: session id → title, author, start time, `tries` for a stand-in, an extension's `hint`), snapshot to hub, replaces App session-list `title` (`decorated`).
  The manager never edits transcript files.
- **New Codex conversations** (#33602). People who also use Codex Desktop can find Assistant chats by name.
  The main chat is `Persona`. A scheduled run uses the task label even if it opens an empty thread first.
  A user-initiated chat starts with a short topic from the first request and follows the title saved by
  Assistant, including early refinements. A restricted or unknown space gets the generic name `Persona`,
  including when a task runs in a subfolder of that space. Channel-initiated chats are excluded.
  The manager sends names in the background with no extra model call. Only the connection that created
  the thread can set its name. It first checks that the native name is empty or still matches its own last
  write. A different name in Codex stops the update. Older nodes, resumed threads and history are left alone.
- **Once only, user wins**: App Rename (drawer long-press chat › Rename…, `POST /api/v1/sessions/{mid}/{sid}/rename`) records user-authored titles, never overwritten;
  even before the first turn ends. Codex titles never use the Claude custom-title writer. The native update
  above is best effort and a failed write leaves the saved Assistant title intact.
  A Claude rename goes to the node first and is stored once it succeeds. Before Claude has written the transcript (the Feishu /agent renames its conversation
  right after starting it), the node keeps the title and writes the custom-title line when the transcript appears (#5866).
- **An extension's rename is a hint** (#3758): when the rename comes with an extension's token (the hub's auth says so and passes the extension on as
  `assistant.rename`'s `extension`; a client's own word never counts), the node is renamed as usual, so the chat shows that title until it is named, but the
  record keeps it as `hint`, not as the user's. A chat the hub started is still named after its first turn, and the model reads the hint with the first
  exchange (`prompts/tools/session_title_input.md`); the stand-in topic falls back on it when there is no first message. A chat already named keeps its name.
  A chat the hub never noted shows the hint (`by: extension`) until someone renames it. An older hub sends no `extension`, and an older manager takes the
  rename as the user's, as before. Extensions that call the hub with the full token (`hub_api`) are the user as far as the hub can tell: their renames are the user's.
- No backfill for old chats lacking pending-title records, except old AI twin chats gain `MMDD | Inbox | …` while backfilling origins ("Chat origins" below).
- **Main chat has no title** (#1313): App session-list `title` is always "Persona" (`mainTitle`, settings `assistant.main`),
  not node's first-message title (headless transcripts lack Claude ai-title), no `MMDD | Type | Topic` (discard pending-title on first-turn completion without model call),
  App rename returns 400 "Main chat has no title to rename" (`conversation_rename` already rejects). Top bars show the avatar: iOS / Mac / Android avatar name (default "Persona"), web "Persona".
- App drawer rows draw `MMDD | Type | ` in secondary color, topic primary, truncating topic end in narrow space (`ConversationTitle`); other titles unchanged.
- **A title that is a context tag** (web, 2026-11-14): a chat whose title is still its first message's `<persona-context …>` tag (one started from picked context
  before it was named) shows what was typed after the tag, else the tag's `title` with its entities decoded, else **New chat**, in the sidebar, the
  header, All chats, ⌘K and Rename (`conversationTitle`, `web/src/views/assistant/conversations.ts`); before, the raw tag showed. A leader's header says its
  direction's name, as its sidebar row does ("Leader conversations" in `docs/assistant/unified-entry.md`), not its `MMDD | Type | ` title.

## Guest conversations (2026-11-06, #5195)

A proxy reply the bot writes for a group is one of these too: the hub starts it itself, with a single hub-owned tool, `bot_group_reply`, and the question never enters a conversation of the owner's (`docs/extensions/bots.md`).

A teammate's question that group access lets through is a third kind the hub starts itself (`bot_group`, `docs/extensions/bots.md` "Group access for teammates"). It is one conversation per chat and thread, registered before the node starts it, and it lists `bot_group_reply` plus the connector tools the owner named (`guest_tools`), nothing else: no snapshot, no memory, no skills, and no knowledge-base tools. The question is another person's words and is not stored with the owner's.

A larkx private-DM visitor admitted by the extension manager is a fourth kind (`larkx_dm`, #27451), one conversation per sender and direct chat. Its only tool is `larkx_guest_reply`, which binds the current request id and reviews the draft before `channels.send`; no connector read tool, knowledge-base search, conversation read or write tool is listed. The manager's saved configuration selects exact project/topic `summary.md` files and memory filenames, and may carry main-chat summaries the owner explicitly published. It never supplies a main-conversation id or permission to retrieve a transcript. Missing selected sources are not replaced by a wider search. Shadow mode records that no answer was delivered; `all_confirm` and a sensitive `auto` draft use an owner decision with no default, and review-model failure follows the configured confirm/block policy.
The opt-in full session for an allowlisted visitor is an assistant conversation instead. It, every conversation or scheduled run it opens (noted `dm` with its origin, naming the visitor's tree, before the start; a start whose origin cannot be noted is refused, and one known not to have reached its computer takes its note back, unless the note was there before or another start of the same id may have run: `conversationhistory.OriginHolds`, #38468) and every Agent any of them starts (by the start's own record, the Agent's custody and its to-do's origin) are that visitor's, however far back (`assistant/guest.go` `visitor`); Lark `/agent`, the Inbox and what they open keep their own rules. Each reads like an outward conversation (knowledge.md "Who reads the private parts") and has only an allow-list of tools (`larkxdm/visitor.go`): a conversation keeps `larkx_guest_reply`, the read-only tier (knowledge base, tasks, to-dos, Agents), the main space's conversations (`conversations_list`, `conversation_read`, `conversation_new`, `conversation_send`), `agent_start`, `task_plan` and its own follow-ups; an Agent keeps the tools every Agent reports with, the shared resources, `task_spawn` and the dispatch tools. Nothing else is listed or run, whatever adds it: mail and the owner's chats, the phone, the owner's computers and browser, settings, saved places, the Inbox, remote knowledge folders and Agent notes, `file_transfer`, A2A, and every tool the extensions and connectors serve, the calendar included, so no call of theirs reaches a connector as the owner's. What it keeps reaches nothing of the owner's either: a follow-up of theirs cannot wake on, fill or post to the owner's chats or Inbox (`wake_on`, `inbox`, `delivery`, however their names are written), `list_followups` and `cancel_followup` see the visitor's own tree's follow-ups alone, and `todo_get` leaves out a to-do's decisions, repositories and start errors (for the read-only tier too). Its context, and a scheduled run's of theirs, leaves out the owner's own life (the live snapshot's chats, calendar, phone, notifications, questions, follow-ups and routines, personal to-dos, other conversations' tasks and approvals, the work queue, and personal memory) and it gets no compaction recovery (which carries the owner's notes and decisions); an Agent it starts is handed none of the owner's memory, Agent notes or what the extensions wrote of the owner's projects. Every session their tree starts (a conversation, a scheduled run, an Agent, a planned task's worker or leader, one spawned or dispatched, a role pipeline's stage or verification seat, a successor, a review of one of their Agents) has an ID reserved in the visitor book before the computer is asked (`larkxdm/visitor_starts.go`). The book retains that reservation across restarts, closed to-dos and failed custody writes. A lost answer never authorizes adoption by directory or launcher. Whose tree a start is in is read from the call's mark, the to-do it is for, or the session that started it (`startResolved`), for every start path, a typed start request read as a map is; the guard finds the start paths by scanning every package of the assistant and the modules, and the hub's own routes that ask a node for a new session, so a new one is classified before it builds (`archguard/visitor_start_paths_test.go`); every hub function sending a node method that makes a session asks the manager first, and every id the node makes is listed with what it names and how its start is known (`archguard/session_ids_test.go`). Claude Code in a terminal and headless Claude conversations use the reserved ID (`start_session_id.v1`). [Pi](../integrations/pi.md#visitor-sessions) can prepare an empty session with a fresh ID on a node announcing `visitor_pi_start.v1`. The manager must verify and save that ID before releasing any input. Hermes, Kiro and OpenCode [run a session under the ID they are given](../integrations/runtimes.md#visitor-sessions) on a node announcing `visitor_given_id_v1`, for OpenCode `visitor_opencode_v1`; one answered under another ID is stopped and the start refused. Other routes, older nodes and unsaved reservations are refused. A node that answers under another id anyway has that one kept as the visitor's too before the start returns, or the session is stopped and the start fails; a conversation whose origin cannot be noted once it answers fails too. That holds for the session the start made, also when its computer listed it, or the hub noted it, before the start answered. To tell, a visitor's start takes what the hub knows of the machine's sessions before it is sent (the sessions the computer lists, the to-dos' sessions, the origins, the main conversation and the background supervisor). It is not sent while the computer's list (whole, as its node sent it since it last connected: not yet after a restart of the hub or the manager, or a reconnect) or the to-dos cannot be read; while the origins cannot be, a Claude start is still sent. An answered id the hub knew then is someone else's, as is one the computer lists by then as carrying on another conversation (an engine switch's session, or under another of its ids), one a meeting's room, an Agent's custody record from before then, a full session or a start kept for any visitor names, and one another start was given or answered under in the last half hour (the owner's included, also one the hub sent for an app, whose answer it reports, the thread a waiting Codex's first message began, and a session the hub links one of the owner's to-dos to). Then the start is refused with nothing kept as the visitor's, nothing stopped and no id handed back to the visitor or bound to their to-do, and a visitor's conversation is never noted over an origin a start noted for someone else. An answered id that nothing the hub could read names, while some of what it reads could not be (the origins before the start, larkx's books or the custody record after it), was not on its computer before the start: that session is stopped and the start refused, with nothing kept and no id handed back. Its only cost to the owner: an owner's start made on the same computer at the same moment without an id from the hub, while the origins cannot be read, may be stopped so and has to be started again; nothing of the owner's reaches the visitor. While an owner's start is under way on the same computer (sent and not answered yet: the manager's own, a conversation's next segment and a side chat of a conversation included; one the hub sends for an app, whose params it asks of the manager first, until the hub reports its end, or, for a to-do's start, whose end the hub reports without its id, until it links the to-do to the session; a branch, side chat, cleared session or Agent run in a terminal pane the hub makes once `agents.forks` lets it, until it reports the session made; the message carrying out a launcher switch, which the hub names to it the same way, until it reports it refused, else for twenty-one minutes, as its answer names no session (longer than the hub waits for it, the switch then takes on its own clock and the node then looks for a late Codex thread, one after another); the first message to a Codex the owner opened with no first message (a waiting row), whose thread it begins under an id its node picks: the app's, with its to-do or without one as the phone apps send it, which the hub names to it the same way (never refusing it), and the manager's own (an A2A delivery to it included), until its answer names that thread, which is then known as another start's (the row's next message, which goes on to it, starts none; a clear of the row or a switch's message to it is a start of its own all the same), else for twenty-one minutes; a switch to another engine the computer lists as waiting for that message, being carried out or still looked for after a Codex thread did not show in time, when the visitor's start is sent or answered; and a list that is not whole at its answer), an answered id nothing names may be that start's: the session is stopped and the visitor's start refused, with nothing kept (the visitor is told another start there had not answered, not whose), and the owner's start answered under it afterwards is refused too, to be started again. The hub names each start it makes (`start`) in its params, its end and its to-do's link, so each report ends the start it names alone, and once (Claude's desktop app's start for a to-do is reported both ended and linked); an older hub's report, naming none, ends one only while it is the only such start on that computer and its session names no start yet, and the rest stay under way until twenty-one minutes pass. What of the owner's starts this goes by (those under way, the ids given or answered, the sessions so stopped) is saved with the manager's settings as it changes, so a manager that restarts meanwhile still holds a computer's start under way until twenty-one minutes pass with no answer; a computer no owner's start was sent to is not affected. An owner's start answered under a session kept for a visitor is refused. The owner's own features that start from a session the app names refuse one in a visitor's tree, or one whose tree cannot be told: a checkpoint fork (409 `visitor_session`, collaboration-roles.md "Checkpoint worktree forks") and a side chat (409 `aside_unsupported`, "Side chats"); a side chat of one is not promoted, and one opened before this rule is followed back to its source as a spawned conversation is. The hub asks the session's manager before it sends the computer a branch of an Agent's session, a side chat of it or that side's promotion, its Clear, a launcher switch of it or the message carrying one out, or a Continue in new chat (`agents.forks`), and answers 409 `visitor_session` for one in a visitor's tree, one whose tree cannot be told, and while no manager can be asked (an older manager is not asked). A session its computer draws under a visitor's Agent (`parent_agent_id`, as a side chat is) is that visitor's, as is one that carries a visitor's Agent's conversation on under another id (an engine switch's, `engine_history`, or another of its ids, `aliases`), also once their to-do is done; a branch made before this rule names nothing it came from on its computer's list and reads as the owner's. A2A is closed to a visitor's tree; an A2A task the owner sends is decided by the session that sent it. Nothing is guessed of the sessions a computer lists: one nothing tells the origin of (one the owner started by hand) is the owner's, during and after any visitor's start. A to-do's origin naming a task leader's Agent, and a scheduled run whose own record lost its mark (by its task's, unknown while the schedule cannot be read), are followed back too. A session that cannot be told because the origins or larkx's books cannot be read reads as a visitor's but opens, schedules and starts nothing until they read again, so nothing of a passing failure is noted for good. A start meanwhile that comes from a to-do or a session is made only if it takes the hub's id, kept as come from there, so it is told exactly once they read: the owner's Claude starts go on, and the owner's starts on another runtime are refused with a message to try again until the books read. While the database cannot be written at all, the owner's Claude starts of a to-do are refused too (the record cannot be saved). A visitor's turn that is refused, in the full session or the narrow mode, is told to them in their chat: `larkx.guest` answers `guest_start_refused` with the reason in the language they wrote in (the launcher set for visitors cannot run their session, the computer's Persona is too old, the records that tell whose a session is cannot be read or saved, or the session could not be had), naming nothing of the owner's (`larkxdm/start_refusal.go`), and the Feishu extension (0.9.2) posts it under the request once its retries are spent. Another failure (a computer that is offline or slow to answer, whatever the launcher), and a refusal in shadow mode, is only logged. On its computer it still runs as an ordinary assistant process, with that runtime's own file and shell tools and memory: this boundary is the hub's tools, not the computer's.

A conversation an extension opens to answer **someone else** for the user (for example a Lark extension's opt-in auto replies to @-mentions). Someone else's message goes into it and its answer goes out as the user, so it must have none of the assistant's powers.
An ordinary extension conversation is an assistant conversation (the assistant directory, its CLAUDE.md and memory, every `mcp__persona` tool allowed up front, `agent_start` / `agent_send` asking the phone only in the health space), where only the prompt stands between the message and those tools; hence this kind.

- **Starting one**: `POST /api/v1/assistant/conversations` with `guest: {"tools": ["lark_agent_reply"]}`. `tools` are 1–8 **connector** tools (an extension's; the assistant's own, the phone's, Cua's and ego's are refused with 400). It can't be combined with `main` or `space`, and `report_tasks` is ignored (it hands nothing out).
  Its user lines are never queued as the owner's words, whichever token opened it ([owner-utterances.md](./owner-utterances.md), #25203): a live check of an extension's tools opens its guest with that extension's token, so the conversation is also `extension`-opened.
  Conversations without `guest` are exactly as before. An extension first asks `GET /api/v1/assistant/capabilities` (`{"guest_conversations": true}`): an older hub would ignore `guest` and start an ordinary conversation, so on 404 the extension starts none.
- **Directory**: the hub has the node's `assistant.guest_prepare` write `.persona/guest` with only a guest CLAUDE.md / AGENTS.md (`prompts/assistant/guest_claude_md.md`), leaving the assistant's connectors, CLIs and skills alone. A node that doesn't know the method (too old) gets a 400 and nothing starts.
- **Node** (`node/assistant/guest/session.go`): Claude Code on the CLI (Codex and agent runtimes such as DSH are refused), never the warm spare process.
  Every CLI process it runs in (start, resume, compaction, model switch) has `--strict-mcp-config` (only Persona's own MCP server, none of the user's or the extensions'), `--tools ""` (except meeting rooms, which default to `--tools WebSearch` and add `WebFetch` only when the hub explicitly grants `guest.web_read: true`, while keeping all local shell, file, edit, agent, and skill built-ins stripped), and `--allowedTools` naming only its allowed tools.
  None of the owner's Claude Code setup reaches it either (#5786), as for a meeting's room ([meeting-minutes.md](./meeting-minutes.md) "Nothing of the owner's Claude Code setup"): every CLI process also has `--setting-sources project` and the guest's own `--settings` (`node/assistant/guest/prepare.go` `Settings`), which excludes the CLAUDE.md and AGENTS.md files and `.claude/rules` of every directory above its own and of the user's profile, turns auto memory off, and keeps only the environment, login and model keys of the launcher's and the profile's settings. Without the excludes, `--setting-sources project` would still read `~/.claude/CLAUDE.md` and every `~/.claude/rules` file as the home directory's project files.
  A launcher's own arguments still reach it, as they reach every process the launcher starts (for example a shell function that appends a system prompt file): run guest conversations on a launcher without them.
  The manager registers the guest's session id and tools before starting the node, as it does for a meeting's room:
  Claude Code lists the Persona MCP server's tools as it starts, and a first list asked for before the registration
  would be empty. A start that fails drops that registration.
  The guest flag and tools live in its session state (`record.View.Guest`) and follow a fork; a later message naming another launcher or runtime is ignored and it runs on what it started on. It gets no live snapshot and no gate proxy addresses. The node relays its MCP calls with `guest: true`.
- **Hub** (`assistant/guest.go`, setting `assistant.guests`, kept 30 days): `mcp.tools` lists and `mcp.call` runs only its tools; `assistant.context` gives it an empty snapshot; `SendParams` drops a launcher, model, runtime or permission mode picked for a message.
  While the record can't be read, every tool call is refused (the user's own conversations keep their snapshot and picks: the node enforces those for a guest itself), and a conversation the node calls a guest but the hub doesn't know gets no tools.

## Chat origins (#3264, 2026-11-06)

Feedback: many AI twin chats flooded sidebar "Recent", hiding user chats; automatically created chats need origin labels and default collapse, while remaining openable.
Each assistant chat records origin (`assistant/origins.go`, settings `assistant.origins`), snapshot to hub session `origin` / `origin_ref`; values, backfill, client-sidebar rules: `docs/protocol/protocol.md` ("Origin of assistant chats").

- **Recording**: every creation path uses `start()`, with caller origin: App `POST /api/v1/assistant/conversations` is `user` (extension tokens `extension`, `lark.agent` model `lark_agent`;
  extension identity from hub-forwarded `X-Persona-Extension`, discarding client headers), channel `/new` `channel`, AI twin `inbox`, scheduled task `task`, `conversation_new` `spawned`; main chat always `user`.
- **Backfill**: each machine list (`SessionsChanged`, node's raw list with first-message titles) triggers background backfill for assistant chats lacking origin. Evidence order: AI twin session recorded in Inbox items,
  task-owned chat (`run_session_id`, runs not sent to another chat), hub-assigned title (Scheduled / Inbox), first-message prefix (Inbox, `⏰` task); if title insufficient but hub-created (pending / automatic title),
  read first message to recognize forwarded-chat and `/agent` `<persona-context>` (node titles strip these blocks). Otherwise `user`. Creation-time records always override inferred backfill, never changed by it.
- **Rerun**: `POST /api/v1/assistant/origins/backfill` immediately processes the assistant machine list; `redo` reevaluates inferred records, but never changes a recognized origin back to `user` (hub-decorated list titles are no longer first messages).

## Managing its own conversations

**Conversation pins and resident sidebar groups (#31269, #32533, unified in #44826 and #45539).** **Pinned** and custom
sidebar tag groups (`conversation_groups`) form one single-slot resident grouping model across all clients, where
**Pinned** is the top quick group. Each manager stores pinned order in `pinned_conversations` (capped at
`convpins.Limit = 100`) and shared resident leader membership across Pinned, custom sidebar tag groups, and outside
directions in `leaders` (capped at `leadersMost = convpins.ResidentLimit = 200`; base resident entries included in the
main-chat live snapshot are bounded by `convpins.SnapshotActiveConversationCap = 24`). `POST` and `PUT
/api/v1/assistant/conversations/{id}/pin` atomically pin the conversation at the front of `pinned_conversations`,
promote/keep it in `leaders`, and strip any sidebar group tag from `assistant.conversation_tags` (preserving ordinary
filter tags) in the same multi-key CAS transaction (repeating the call on an already-pinned conversation keeps its pin
position and ensures leader membership). `DELETE /api/v1/assistant/conversations/{id}/pin` atomically removes the
conversation from both `pinned_conversations` and `leaders` **without** handing open tasks back to the main chat: active
tasks stay supervised by the conversation under live side supervision (`side_handover.go`) and hand back to main only on
archive, delete, or inactivity timeout. The main chat, background supervisor, outside directions (protected with 409
`conversation_role_conflict`), and private working sessions cannot be pinned or unpinned. Agent session pins, model
choices, ordinary filter tags and `conversation_order` stay separate.

The first profile edit or load of an existing direction list appends active conversation-backed leads that are not
already placed in a sidebar group in leader order after the user's pins. The manager includes offline leads using their
recorded computers and excludes archived and deleted chats. It saves `pinned_directions_migrated` in the same profile
commit, so unpinning survives restarts. The upgrade preserves every eligible pin even above the manual limit of 100.
New pins go first. Legacy leader routes (`/directions/{id}/make`, `/start`, `/end`, and `/end-and-pin`) remain
supported for rolling-upgrade compatibility with older clients: making a direction still auto-pins its chat when
there is room, and `end-and-pin` still ends supervision (handing open tasks back to main) while ensuring a pin in a
single profile edit.

`conversation_new(pin=true)` still requests approval to add the conversation to `assistant.leaders` after the first
turn. Neither that tool nor `persona_settings` edits `pinned_conversations` directly.

The manager checks profile, archive and deletion revisions together. Archiving removes the pin and ends resident
leader membership in that transaction (handing open tasks back to main). Restoring leaves the chat unpinned. Deletion
hides the reference at tombstone commit and drops it during retryable cleanup; pinned conversations, unarchived
sidebar-grouped conversations, and active leads remain protected from deletion (`400 conversation_protected`, with
localized `assistant-conversation_delete.grouped_protected` for grouped chats, failing closed with `err_unreadable` when
the tag book cannot be read) until unpinned or removed from their group (archived conversations are exempt from group
delete protection). Active leads, pinned chats, and sidebar-grouped residents enter the explicit Keep list once per
session before logical-to-physical resolution, outside the allowance of 64 extra chats. If the underlying evidence
cannot be read, the manager omits Keep so nodes retain their previous lists.

Requested: "Can the Persona assistant manage its own chat history—rename title, delete (archive), new, send messages to sessions / threads?"
Assistant MCP tools (`assistant/conversations.go`, descriptions `prompts/mcp/assistant/conversation*.md`), identical for Claude / Codex:

| Tool | Purpose |
| --- | --- |
| `conversations_list` | Sidebar chats: id, title, last activity, main / current / running / Codex flags, last text, tags; `query` filters title / last text; `tag` keeps only chats carrying one exact tag; archived excluded by default (`include_archived`). From the current main chat, `former_main: true` lists only visible previous main IDs and replacement times in replacement order (newest first, up to 10, including archived). Use `limit: 1` for the latest visible one, then `conversation_read` if needed. Omit `query` and `tag`. |
| `conversation_read` | Read another chat's latest N turns (default 2, max 10), formatted like `agent_read` (`textfmt.FormatTranscriptRead`: tool calls counted unless `include_tools`, `mode` `full` / `summary` / `final_only`). The result fits `max_bytes` (default 9000, clamped to 256–40000) and keeps the newest bytes; a cut result starts with a `[TRUNCATED: …]` line giving the transcript's size, the byte range shown and omitted, the budget in effect and `offset=0` to page from the start. With `offset` it returns the page starting at that byte, headed `[PAGE: …]` with the next offset (#31561) |
| `conversation_rename` | Set title with `kind` + `topic`; hub formats `MMDD \| Type \| Topic` (start date, previous section). User titles stay unless explicitly requested (`user_asked`, then user-owned); assistant titles marked `assistant`, no autonaming override, App user renames still win. Main chat has no title to rename |
| `conversation_tags_set` | Replace one own-space chat's whole tag set (`tags: []` clears it); the calling chat may tag itself; limits and normalization below. An optional `project` (slug or name, `""` unbinds) puts the chat in a knowledge-base project, alone or with its tags ("Conversation projects" below) |
| `conversation_archive` / `conversation_unarchive` | Archive / unarchive, below |
| `conversation_new` | Start a chat with an opening message, return id immediately without waiting; normal auto-title after first turn, excluding opening source context; optional `tags` apply the same limits and are saved with the new chat before the answer, an invalid set refusing the whole call |
| `conversation_send` | Send to another chat, not itself |

For `agent_read` and `conversation_read`, a truncated `summary` with tool errors keeps the count in the
truncation notice (#48740). A later retry may have succeeded. To inspect the last non-empty error excerpt,
repeat the same read with the suggested byte offset while the transcript is unchanged. The offset remains
valid when redaction changes only later text. If it changes the excerpt or anything before it, the reader
omits the offset. Use `offset=0` to page from the start.

- **Archive only hides**: hub settings `assistant.archived` (session id → machine, time, actor), session list `archived: true`;
  `GET /api/v1/assistant` excludes by default, includes with `?archived=1`. No transcript deletion / hard delete. Main chat can't archive (API 400, tool error); replace through "New main chat" ("Compaction" above).
  - **Archive itself**: allowed ("We're done, archive this" in a side chat is natural). Finish the turn normally; an open chat on iOS, Android or the web stays open and is only hidden from lists;
    new user messages restore it (`Archive.ReopenForMessage` in `assistant/conversation/archive`), as does another chat's `conversation_send`.
  - node lists only recent sessions: old archived chats can disappear from Archived (as they do from normal lists), but archive records remain and `conversation_unarchive` can retrieve by id.
- **Delete a conversation** (#6172, server and web): after confirmation, an ordinary or archived former main chat disappears permanently from Persona lists and history reads. A Postgres setting (`assistant.deleted_conversations`) retains only machine/session identity, space and deletion time. Old links say **Conversation deleted**; task plans, to-dos, run records, saved briefs and extracted knowledge keep their references and content, and delegated Agents continue untouched. The computer's transcript file is retained; this is not an erasure of previously derived knowledge or a filesystem cleanup. A new node inventory, send or unarchive never restores a deleted chat. Active turns, compaction, queued messages and pending requests must finish or be stopped first. A chat that still owns or supervises an unfinished task also refuses deletion (409); finish or move that task first. Former-main work uses the existing handover once a successor main exists, so a historical reference alone does not block deletion; an idle process is allowed because later Persona sends, tool calls and reads are refused. The main chat, the built-in supervisor, pinned conversations, active (unarchived) conversations in a sidebar group, and a current direction's lead conversation cannot be deleted (400 `conversation_protected`, with `grouped_protected` for grouped chats; if the tag book cannot be read, deletion fails closed rather than proceeding). Unpin or remove the conversation from its group (or end a legacy direction) first (#11392, #40579, #44826, #45539). To remove the main chat's previous history, use **Clear context**, then delete the archived former main chat. Native deletion controls are not included in this phase; native Clear context remains #5100.
- **Conversation tags** (#9719, server and web): user-defined labels on a chat, zero or more short strings each. They live only in the assistant's settings store as `assistant.conversation_tags` (session id → machine id, tag list, change time, actor `user` / `assistant`), the same shape and lazy-loaded book as `assistant.archived`; no database table or migration. Every write trims surrounding whitespace, drops empty entries and de-duplicates to the first occurrence; a tag is at most 32 runes and a chat carries at most 10 tags, an over-limit write refused (HTTP 400 / tool error) before anything changes. An empty tag set deletes the record; deleting the chat deletes its tags with it. The main space cannot tag a hidden health chat. Tagging an accessible chat across spaces can require the owner's approval; the card shows the resolved target and the tags to save. Decorated session rows carry the tags over the same snapshot / push path as titles and archives, so the apps' lists update live; `GET /api/v1/assistant?tag=<tag>` filters the list to one exact tag, and `PUT /api/v1/assistant/conversations/{id}/tags` (full-role only) replaces a chat's tags with `{"tags": [...]}`. The web "All chats" page shows one filter chip per tag in use, each row's tags, and an "Edit tags" dialog from the row menu (the main chat is taggable; the built-in supervisor is not). Default: no chat has tags.
- **Conversation projects** (#31854, server and web): any chat, not only a direction, can be put in one knowledge-base project, and one project can hold many chats. The binding lives in the assistant's settings store as `assistant.conversation_projects` (session id → machine id, project slug, change time, actor), like `assistant.archived`; no table or migration. A `task_plan` task or a `todo_create` to-do that names no project inherits the calling chat's project while that project is still live, so the Tasks board's "By project" groups it there at once; an explicit project always wins, and a project removed since is inherited by nobody and fails no call. `GET /api/v1/assistant/conversation-projects` lists every binding with the project's name; `GET /api/v1/assistant/conversations/{id}/project` answers one chat's binding, or, while it has none, up to three suggested projects whose name, slug or alias its title or tags contain (`kb.ProjectLookup.Suggest`: an exact tag counts 3, a mention 1). The book, the routes and the inheritance rule live in `server/internal/assistant/convproject`; `PUT` there with `{"project": …}` binds it (`""` unbinds). Session rows do not carry the binding because `proto.Session` is at its allocation size class. `conversations_list` shows `project: <slug>`, and the web chat menu's "Project…" dialog offers the suggestions first, any other project by search, and removal. The main chat and the built-in supervisor have none: they hand out every kind of work.
- **Conversation groups** (#25940, unified with Pinned in #45539, `assistant/convtags`): a sidebar group is a tag, and **Pinned** is the built-in top quick group. `conversation_groups` holds up to 20 ordered `{tag, color}` entries, using `assistantwire.ConversationGroupColors`. When the list has never been set, the sidebar projects `conversation_tag_filters` in order without saving them; updating `conversation_tag_filters` via `PUT /api/v1/assistant` while `conversation_groups` is still `null` fences the tag book and synchronizes `assistant.leaders` for the effective group diff. An explicitly saved `[]` means no groups, even if filters still exist.
  - **Resident seat synchronization (`convtags.SyncResidentSeats`)**: every group move (`PUT …/conversations/{id}/group`), bulk apply (`POST …/conversation-groups/apply`), group-list edit (`PUT …/conversation-groups`), tag edit (`PUT …/conversations/{id}/tags` / `conversation_tags_set`), and filter-driven effective-group edit reconciles `assistant.leaders`, `pinned_conversations`, `grouped_pin_origins` (internal profile state, omitted from public API views and read-only on ordinary profile PUT/PATCH), and `agent_conversations` in the same multi-key CAS transaction. Departures run in pass 1 before promotions in pass 2, so a batch that removes and adds residents at the 200-seat cap (`convpins.ResidentLimit = 200`) succeeds regardless of conversation ID order; exceeding 200 returns 409 (`ErrResidentLimit`). Moving a pinned chat into any sidebar group—including absorbing a pinned chat that already carries a newly added group tag—atomically removes its pin, records its Pinned origin (machine ID and ordered neighbor snapshot), and keeps it continuously in `assistant.leaders`. When that group is later removed (**Ungroup**: the group leaves `conversation_groups` while the chat still carries the tag), eligible chats with a Pinned origin return to `pinned_conversations` near their earlier position (falling back to the front when no recorded neighbor remains in Pinned, without being blocked by the manual 100-pin cap) and remain continuously in `assistant.leaders`; Undo re-adds the group and re-records their Pinned origin on the next transition. Explicit removals (`group: ""`, dragging to Recent, or removing the group tag via tag edits) clear the Pinned origin and exit `assistant.leaders` non-destructively (keeping open tasks under live side supervision, leaving pinned chats and outside reporting directions untouched). Explicit Pin keeps/promotes `assistant.leaders` while clearing the grouped origin; explicit Unpin, moving to Agents, direction handoff swap, archiving, and deletion also clear any grouped origin under their own existing leader/handover rules. Pre-upgrade grouped chats without an origin record degrade cleanly to Recent on Ungroup, and entering a group from Recent clears any stale origin left behind by a rolling downgrade. Permanent ineligibility (archived, deleted, non-assistant, other manager/space, restricted router session, missing/role conflict) is skipped, while transient lookup failures (`ErrUnavailable`) abort the CAS with 503 (`ErrResidentUnavailable`) instead of silently dropping promotion or restoration. Pure ordinary filter tags outside `conversation_groups` never promote into `assistant.leaders`.
  - Enable editing only when the selected manager advertises `conversation_groups_conditional: true`. Current clients send all three group writes with `expected_conversation_groups`: the exact list the user acted on, including order and colors. Send `[]` when it was empty; an omitted or `null` list is not a snapshot. Do not send `conversation_groups` via ordinary profile PUT/PATCH.
  - During a rolling upgrade, an existing Web tab can still send a move with just `group` and optional `color`, a rename with just `from` and `to`, or a profile PUT containing only `conversation_groups` (#30677). The last form accepts one reorder, recolor, removal or undo and returns the profile. A mixed profile update, a profile PATCH including groups, and a null snapshot are refused. These older requests still compare the manager's stored revisions in the same transaction. Without the tab's original snapshot, the manager cannot detect an earlier change that looks like a valid single edit. The dedicated list route always requires a snapshot.
  - `PUT /api/v1/assistant/conversation-groups` also takes `conversation_groups`, the new list. `PUT /api/v1/assistant/conversations/{id}/group` takes `group` and optional `color`; `group: ""` removes group membership. Moving to a new name creates the group and tags the chat in the same transaction. The server chooses a color when none is supplied. `POST /api/v1/assistant/conversation-groups/rename` takes `from` and `to`; it renames the group in the list, filter entries and all tag records, archived chats included. A taken name is 409; a missing source is 404.
  - If the profile or tags change before the save, the manager rejects the write with 409; neither row is partly applied. Refreshing the list on that manager reads the stored groups and membership from a common snapshot, before filtering chats. If that read fails, the list returns 503; it does not discard the last known recording retention for other readers. Seeing the other editor's changes does not make the refused edit succeed. A repeated request carrying the same `X-Persona-Op-Id` can replay the original answer through the hub. Do not retry a refusal against a new manager or a newer list. A conversation that was already deleted returns 410 on tag or move requests. If deletion succeeds but concurrent tag editing prevents cleanup, DELETE returns 409 `cleanup_conflict`; retry DELETE to finish cleanup, not to restore the chat.
  - A manager advertises group editing only if it can include pending channel messages in the same transaction. Renaming also updates the default tags in accepted messages and their saved first turns, so resuming delivery cannot bring the old group back. If the manager loses the commit reply, it reports `assistant_in_doubt` with `delivered: "unknown"` and `retryable: false`. Refresh to read the stored state; the manager does not publish a successful change or repeat the write. If the transaction is still committing or either affected row cannot be read, the list returns 503 rather than caching its previous groups or tags.
  - A move preserves ordinary tags and their order, subject to the ten-tag limit. On ordinary tag replacement (`conversation_tags_set`, `conversation_new` and the tags route), a newly added group tag wins over a group the chat already carried; ties use list order. The tool reports the actual tags saved. Editing the group list alone preserves existing chat tags, so a chat may already carry several labels that now name groups. It belongs to the first match in list order (`convtags.GroupOf`); its next tag write enforces single membership. Rows need no separate group field. The web and the iPhone work the groups and the order around them out by the same cases (`spec/fixtures/sidebar-chats/README.md`); the iPhone reads the groups and does not draw them yet.
- **Organize chats** (#32854, `assistant/convorganize`, the apply write in `assistant/convtags`): a proposal of groups for the recent chats, saved only when the user confirms it.
  - `POST /api/v1/assistant/conversations/organize` takes `hours` (6, 12 or 24). From the same snapshot `GET /api/v1/assistant` answers, it picks the chats Recent shows that are in no group and were updated in that window: not the main chat, the background supervisor, a direction or a pinned chat; not archived, deleted, in another space, a scheduled task's (`origin: task`) or a side chat (`aside`); and with a title. At most 60, newest first. Fewer than 3 answer an empty `groups` with `considered`, without a model call.
  - Only the chats' titles and the existing groups' names go to the model, in one call on Sorting's model (shared use `assistant.organize`, like `info.tag`). The prompt is `prompts/assistant/organize_chats.md`; group names come in the owner's language. The answer `{hours, considered, groups: [{tag, color, existing, conversations}]}` keeps new groups with at least 2 chats (at most 6), an existing group with one or more, each chat in one group; new groups take the next free colors. No usable model is 503 `organize_no_model`; a failed or unreadable answer is 502 `organize_failed`. Nothing is written either way.
  - `POST /api/v1/assistant/conversation-groups/apply` takes `expected_conversation_groups`, `conversation_groups` (the new list) and `moves` (`{conversation_id, group}`, `""` out of every group; each chat once, at most 200). It saves the list and every chat's tags in one compare-and-save, like a rename: a move takes off the tags of every group the old or the new list names, so Undo, the same route with the list and groups from before, also clears the dropped groups' tags. A stale list is 409; a move to a group the new list lacks is 404.
- **Inter-chat messages** (`conversation_send`, `conversation_new` opening):
  - Prepend `<persona-context kind="context" title="来自对话「…」">` (`title`: "From chat ‘…’", `prompts/assistant/relay.md`), explaining it's not user-authored, source chat, hop count;
    if a reply is needed, use `conversation_send`; do not reply merely to acknowledge receipt. `Item.source.kind="conversation"` retains the stable sender id and title, separately from the runtime role and native peer `from`. Clients show a source message rather than a user bubble; the relay's instructions remain inspectable as Context. Explicit source metadata is persisted in a separate `message-source` context, not a selectable Context card. Full canonical legacy relay contexts remain recognizable; user-pasted templates are protected at the entry point.
  - **The owner's words travel with it** (#3822): `quote: "latest"` carries the sole owner message or verified incoming quote in the current turn. If several fit, choose an id or the owner's exact words. An id or at least four characters of exact wording can also select a passage from the last ten turns. The receiver's brief preserves the original wording and source, with `request.part: true` for a passage. Just me turns and the marked questions themselves keep those words in the conversation (`docs/assistant/unified-entry.md`, "Briefs (#3822)").
  - **A spawned chat reports back** (#4669, `assistant/spawned.go`): a chat `conversation_new` opened is followed (`assistant.relay`'s `spawned`, kept 7 days) until it sends to its opener with `conversation_send`. A turn of it that fails, or one that ends without it ever having reported, leaves one notice in the opener (`OriginRef`; `prompts/assistant/spawn_notice.md`) with its id, link and error or last words. The notice is a message from the spawned chat under the same hop and rate limits as its own `conversation_send`; past them the log says the opener was not told.
  - **A failed turn is a failure** (#4669): the node makes a Claude turn whose result is `is_error`, or whose whole answer is an auth / upstream error line (`assistantwire.ErrorOnlyText`, sharing `AuthErrorWords` with the triage's `userErrorWords` in `assistant/models/turn_error.go`), the session's `turn_error`: the apps show it failed, the push is ⚠️ and goes out however quick the turn was, and the hub logs `assistant <id>: turn failed (launcher …, kind …, code …)` without the error's words.
  - **Queue while running**: if target is running, already queued, or the owner is talking in it, persist in hub settings `assistant.relay` (survives restart), displayed above the input like typed queues
    (session `queued`). After its turn ends (no longer working), hub sends one at a time, by rank ("Messages from the system wait for the owner"). Don't write into running processes: Codex merges through `turn/steer`, not queueing.
    They come after the user's own queued messages, and `queued_relayed` counts them: the apps only show and copy them. Internal-only relays and supervision messages stay in the delivery queue and drain normally once idle, but are omitted from `queued` and `queued_relayed`.
  - **A queued send in doubt (#10690) and direct supervision confirmation (#12567).** The manager saves the attempt time before sending. If the answer is lost or
    the manager stops, it checks the most recent three turns for the relay before sending again. It makes up to
    three checks, each with a 15-second timeout, and waits 10 seconds between checks. A match removes the relay
    from the queue. If the last check fails or still finds no match, the manager retries with the same `once_id`.
    An approval result differs, below.
    Direct and queued supervision sends apply the same transcript-confirmation boundary even when `assistant.send`
    returns success: confirmation reads bypass the database history cache on the active conversation source (leaving
    retired frozen segments on durable history) and allow a brief bounded settle window on successful RPC returns for
    asynchronous transcript flushes. If the rendered supervision user item is still not visible or the transcript
    cannot be read, the relay (including tried PR, decision-reply, and unhandled-inbox digests) is persisted with its
    exact rendered payload and attempt state under the same `once_id` for bounded reconciliation and retry. A Claude
    Code conversation that is busy stores the send as an `attachment` of type `queued_command` (`commandMode`
    `prompt`). The transcript parser turns that into a user text item with `Queued` set, including when the prompt is
    three blocks: a bare snapshot, the mid-turn interjection, and the `message-source` block that carries the relay id.
    A matching relay id on that item completes delivery. It does not spend a confirmation retry, retire the head, or
    notify the owner. The attachment's `delivery_id` is the runtime's own id and is not the relay id. An `assistant.send`
    result of `queued: true` is a different signal: nothing is in the transcript yet, so the relay waits with backed-off
    transcript checks and without spending retries until an item with its relay id appears (#19292), bounded by
    `relayDeliveryQueuedMaxWait` (10 minutes). Once that wait limit elapses without a transcript match, `DeliveryQueued`
    clears so stale supervision digests retire quietly via `recheckQueuedDigestDetailed` on the first recovery drain and
    still-live relays resume bounded confirmation and retirement. When those checks are exhausted, the head is retired and
    the notice is kept for another conversation — the open task's supervisor, otherwise the main conversation, or the
    background supervisor when the recipient is the main conversation — through `keepRelayLater`
    (`server/internal/assistant/relay_refusal.go`, `nonOwnerCardTarget`). That notice is not pushed to the owner.
    Untried special digests
    continue to restore for revalidation, and an unresolved supervision relay (tried, durable-doubt, or withdrawn)
    keeps decision-reply interjections pending until that relay is reconciled.
    An urgent `conversation_send` with `interrupt` does not wait for it: that relay is looked up after the turn, and the
    interrupt is what ends a turn that hangs. The relay stays queued.
    An uncertain supervision digest stays queued if rechecking its tasks would change the text or destination.
    The node keeps that id for ten minutes or until it restarts. When there is no owner to ask, a possible duplicate
    is preferable to silently losing the relay.
  - **An approval result in doubt (#44214).** Every approval result goes through the saved queue, for an idle
    conversation too, so a manager that stops during the send leaves the mark of the try behind. A result goes in as
    soon as the conversation is idle; it does not wait for a turn the owner has just started. When the checks find no
    match after three complete scans, the manager tries once more with the same relay ID. For an ordinary Agent,
    `session.send_once` uses that ID as `client_msg_id`. If the hub still reports `channel_send_in_doubt`, it
    does not write to the terminal again. Other conversations keep the same `once_id` on `assistant.send`
    (`server/internal/assistant/approvaldurable/result_repeat.go`):
    - An instruction to retry a call becomes a notice without one. It says that the first message may have arrived,
      and asks the receiver to check whether the call ran and to tell the owner if it did not. With Always allow the
      owner's choice leaves a one-time grant and a standing rule, so two instructions could run the call twice.
    - Any other result keeps its text, with a note that it may be a second copy.
    - When the second send is in doubt too, the result leaves the queue. The log names the message and the reason, and
      the owner is notified to look at the conversation.
    - While the transcript can't be read, nothing is known, so the result waits and is not sent again. Once three reads in
      a row failed and ten minutes are over since the first send, the owner is told once that it is not confirmed and still
      looked for (`approval_unreadable_…`, noted on the queued message as `unreadable_told`). A computer that is offline, a
      conversation that is not started and a scan that is not finished do not count. When it can be read again, the rules
      above apply, and the notice of a result that leaves unconfirmed has its own id and key, so it still shows.
    - The owner's own words are only looked for, never sent again ("A try in doubt is never sent again by itself"
      above). A result can't do the same: it has no Retry and Delete, and one that the computer never got would be lost.
- **The user's own queue** (#4342): a message the user sends while a chat works goes to its headless Claude at once and waits in Claude Code's
  queue until the next step takes it in. The transcript notes that wait without the words, so the node gives each message an id and follows
  Claude Code's `command_lifecycle` for it (`server/internal/node/assistant_queue.go`); the waiting ones are the session's `queued`. The queue
  strip works as in an Agent chat: take back to edit, delete and move withdraw them (`cancel_async_message`, the moved ones written again in
  the new order, never one that went in meanwhile), and Send now is Claude Code's own (`interrupt` with `send_now`). A Codex chat has no
  queue (`turn/steer`).
  - **Loop prevention**. Each chat tracks hops from the owner's input for one hour. The owner's message starts at 0.
    The default limit is 3 hops, or 5 under autonomous orchestration. Owners can use `persona_settings` to read the effective
    limit with `{"action":"get","key":"assistant.relay_max_hops"}` or request a change with
    `{"action":"set","key":"assistant.relay_max_hops","value":4}`. The manager accepts integers from 1 through 10,
    matching the upper bound for rework rounds. Set `value` to `"default"` to follow the current policy again.
    Once approved, an explicit value overrides either policy, even if it equals today's default. The manager saves it in
    the Assistant profile and uses it for subsequent conversation and A2A checks and relay prompts without clearing hop history.
    A hop is a request, not a message (#7391, `hopLocked`): a chat's first message back to the chat whose request it works on is the answer and keeps
    that hop; a second message back, a message to a third chat, the message after an answer and `conversation_new` cost one. An answer to a question
    of its own leaves the answer it owes free. Two peers exchanging requests and replies can send up to twice the hop limit
    in messages (six at the usual default). The separate hourly round-trip guard can stop them earlier.
    Per chat, at most 20 sends to the same target and 30 total within 10 minutes, a cost cap only (memory only, reset on hub restart). User messages reset hops to 0.
  - **The main chat dispatches** (#10099, `relayAllowedOn`): the limits above guard against loops (per pair), spread (hops) and fan-out (per
    sender); none of them should leave the owner's dispatch center stuck. So a request from the main chat is never refused for its hop: past
    the limit it goes at the last allowed hop, where the receiver may answer it but sends nothing further. Requests *to* the main chat
    still cost hops, so a leader can't keep the main chat going. The main chat's sends to its leader chats count
    per pair (20 per leader in 10 minutes) but not against its 30-per-sender cap, which stays for every other target.
  - **Rates queue, loops are round trips, the owner's words are free** (#10400, `relayAdmit`). A fixed 3 per pair in 10 minutes refused
    one-way traffic (the main chat forwarding the owner's requests one after another) while a slow ping-pong never tripped it. Now:
    - Past the per-pair or per-sender cap a `conversation_send` is not refused: it gets the first time the window has room (`Due`),
      waits in the receiver's relay queue held until then (`holdLocked`; after a restart `drainHeldRelays` finds it) and goes in once,
      in order. The sender's result says it is queued and at about what time. At most 5 per pair wait this way (`relayQueueMax`);
      past that the send is refused. `conversation_new` is not queued: a new chat starting minutes later is not what was asked.
    - The loop guard counts turns: two chats whose messages change direction more than 2 × 6 times in an hour (6 round trips,
      `relayRoundsMax`, `turnsLocked`) are cut, the main chat included, until the owner speaks in one of them.
    - A send whose `quote` the hub verified (#3822), written in the last hour, is the owner's request: no rate, no round trip, hop 1.
      Only the first send of a quoted message to a target is free (`quoted`); the same quote to the same chat again counts as usual.
  - **A scheduled run starts a new chain** (`scheduledWake`): a follow-up or routine that goes into an existing chat clears its hop, as a
    run in a fresh chat always did. At most once per chat per 10 minutes, so a chat cut off by the hops can't schedule itself a minute
    ahead over and over to keep a loop alive; the rates hold either way.
  - **`conversation_new` has its own budget**: 3 per chat in 10 minutes, 10 for the main chat, and a start that fails gives its place back
    (`relayRefund`). It has no per-target count: every target is a new chat; the budget is the fan-out guard.
  - Sending to archived chats restores them.
- **App**: swipe left to Archive in sidebar (not main chat; also long-press). Sidebar changes `ScrollView` + `LazyVStack` to `List`, removing insets, separators, backgrounds
  with unchanged appearance, enabling system swipes. With drawer open, a left drag starting on a **swipeable chat row** goes to the row (`SwipeRowMark`; `DrawerPan` makes row gestures wait for it to fail);
  other left drags still close the drawer. Bottom "Archived (N)" if nonzero, also in Recent ⋯; opens `ArchivedConversationsView`, tap to open,
  swipe / long-press Unarchive. Mac shares code (two-finger trackpad swipe).
- Calls remain tool cards with localized Chinese source names (`ToolPresentation`: New chat, Send to chat, Rename chat, Archive chat…).
- Measurement (2026-11-01, isolated test hub on hub machine: fake HOME, separate port / database, copied launcher pointing to fake Claude config): assistant performed new → list → rename → send → archive → list including archived → unarchive → read, all 8 succeeded. Both new-chat messages included source and hop 1; it answered only "OK", no relay reply. First-turn untitled chats were formerly "assistant" in lists / source context (directory-name title), now "New chat".

## What the owner said (`owner_messages`)

The assistant's `owner_messages` tool (#22324) is a component of its own, `server/internal/assistant/ownerwords/source` (the rule in its `source.go`), registered through the assistant's kernel by `server/internal/assistant/owner_agent_words.go` (a tool slot, `seam.Kernel.Tool`, so the Service keeps no field for it; its host is the Service's `platform.Base` and four methods only the assistant answers). It answers "what did the owner actually say, and where?" without anyone reading transcripts or the hub's database by hand. It reads a **fixed** window (`since` / `until`, dates or times, at most 31 days; never a relative one, which slides between two runs) from the Persona conversations and every reachable computer's Agent sessions, through each node's ordinary `sessions.list` / `session.items`, plus one search of the transcripts on each computer's disk for senders (below); nothing over ssh. Each row has its time, machine, session (with its link), the words, a `source` and the `why` behind it.

- **One rule for the owner's words.** Whether a line is the owner's at all is the chat search index's rule (`searchtext.IndexText`, #22046), the one the weekly review's `OwnerWords` reads; both leave out commands and Persona's words for the model the same way (`source.NotOwnerWords`). What the index leaves out is sorted by why: `relay` (another conversation's delivery, the relay envelope whichever tool sent it, #22266) or `system` (notices, scheduled runs, supervision, extension events, lines the transcript does not count as a typed turn).
- **What Persona typed into a terminal itself.** The manager sends some of its own messages to an Agent with no id and no message-source block. In a terminal a long one is kept as a paste, which the transcript reader unwraps, so the line looks typed. Two kinds are known by their exact templates (`personaTyped`, #24235). The owner's card answer that the manager worded for a task's Agent (`assistant-reports.*_to_agent` in any language, read back by `i18n.CatalogMatcher`) is `relay`. A task leader's supervision message (`agents/worker_supervise`, `prompts.IsWorkerSupervise`) is `system`. A line that only quotes one stays the owner's, and so does any line in a Persona conversation.
- **What proves the sender**, strongest first: the owner-input record of an app send (`owner_app`, #22076; in a Persona conversation every kept line is the app's); another session's tool call that carried the same words in the 30 minutes **before** the line arrived (`agent`: herdr / tmux / `agent_send`; only before, as an Agent often copies the owner's words into a report afterwards; a line is compared by its first, middle and last 24 characters without whitespace, a shorter one whole and only within two minutes), or the caller's `agent_prefix`; Persona's send route without the owner's record (`persona_send`, #22055); nothing at all, on a computer whose disk was searched (`owner_typed`: typed at the computer, or an app send from before the records began).
- **Senders the node lists no more.** A line nothing read proves goes to the computer it arrived on (`sessions.senders`, its row in `docs/protocol/protocol.md` "hub ↔ node RPC"): that node looks through every transcript on its disk, of sessions it no longer lists too (a lane closed days ago), and answers with the sender's session, tool, target pane and delay, never words. It reads only when asked, at background priority, parses only lines that can send or write a file, reads a file for the first time from the window's place in it, and keeps what it read in `~/.persona/cache/senders.json`, so a later query (and one after a restart) reads only what was appended. A computer whose node is older or did not finish is `unverified` for its lines without a sender, never the owner's.
- **Words the owner did not write as they stand** (#28296). A row of the owner's words says `via: "voice"` when a voice call passed them on (its `text` is the voice assistant's wording, `spoken` the owner's own lines the call carried), and names in `pasted` the parts that look pasted (fenced code, `>` quotes, log runs, a forwarded message) with `own_text`, the words without them. The rules are the ones `assistant.messages` uses (`docs/extensions/extensions.md`, "Assistant conversations (#1288)"); a reader that learns how the owner writes leaves those out.
- **Copies.** `resume` and `fork` leave one message in two transcripts: rows are one per machine, second and words, the better-proven copy kept.
- **One read of a window covers every computer** (#28295). A line's sender may be a session on another computer (the main chat typing into an Agent elsewhere), so `machine` narrows the rows, never the read: a computer's rows and their sources are the same asked alone or with the rest, and the computers' counts add up to the fleet's. Pages are read in stable rounds, each computer within its own budget of 4000 pages, all within 4 minutes; one read has at most four `session.items` requests in flight (each window's read has its own four). A raw response over 16 MiB is refused before its item tree is decoded and stops only that session at that page, named in the gaps; the decoded items of the pages in flight are transient heap. Candidate rows, pending calls and their proofs share a hard 16 MiB retained-result cap; reaching it first prunes, and only if that frees too little stops the read with that reason in the gaps. Each owner line is judged once as it is read: its row text (clipped to 1500 characters as every row's is), its marks, its record words and the runs of words its sender's call must carry are taken from all of its words, and the raw text is not kept. A line whose words pass 1 MiB keeps only a 32 KiB prefix of them besides (for the caller's Agent prefix), and each line a voice call passed on is clipped to 1500 characters like the row text; such a line is neither skipped nor a gap. Tool calls keep their clipped arguments as evidence; tool output that cannot become a row is not retained or reported. Pending calls are pruned online once no open session other than the call's own can still yield a line at or after the call. A session is read from its newest page back, so a later page holds only items older than the oldest one read so far; the page being consumed bounds its session by that page's newest item, a page already scheduled in the round keeps its session open, a session not read yet is bounded by the time its session list says it last changed (unbounded when the list does not say), and every such frontier gets five minutes of slack. Persona conversations are left out, since no call is looked up for their lines. Sessions are read most recently changed first, so the frontiers fall as the read goes on and even the first round over hundreds of sessions prunes. Each session keeps the lowest frontier any prune assumed for it; an item later than that is counted and logged once per read, and such a line that no sender is found for is `unverified`, never `owner_typed`, since a call that sent it may have been let go (its session list gave a change time older than the line, for example while a silent compaction holds the earlier time). Each prune compares only the lines and calls new since the last one, and the interval between prunes is at least the pending calls, the sessions and the candidate lines it walks, so the work stays linear in what is read; a call slice left mostly empty is replaced by a smaller one, and at the end every candidate row keeps only its latest proving call. Each session that yields rows keeps its own copy of its target; the read's per-session state is released when the read ends. These gaps use the existing `unread` and `incomplete` lists, one entry per session with the one reason that stopped it (an oversized page, a failed read, the retained-result limit, or the time or page budget). A computer none of whose sessions was read is listed once: with that reason when its sessions share it, else as "no session could be read" followed by each reason and how many sessions it stopped. Equal-time sender calls use a stable machine/session/tool order rather than completion order. Calls for the same window share one read, which goes on when a caller gives up (it is told to ask again in a minute). The cache keeps at most four windows and 24 MiB in total and releases finished scans after 10 minutes without another request. A result over the normal entry or total-byte limit, or a limited result, leaves that cache but, when it fits the 24 MiB handoff byte cap, gets the one short handoff slot: three minutes of idle renewal, capped at ten minutes from completion, so a timed-out retry or the next page does not immediately reread the fleet. The slot holds the newest such result only, so two large windows paged in turn displace each other. One on-demand timer handles normal and handoff expiry; the kernel's existing synchronous stop hook cancels reads and clears both maps and the timer. At most four windows may be in flight; another window is asked to retry.
- **What it could not read** is said, never counted as zero: `unread` names what was not read at all (a computer that is offline or none of whose sessions answered, named once; a session whose read failed or that the read's time or budget never reached), `incomplete` what was read only part of the way (a session not read back to the window's start, a transcript search that did not finish). Each lists at most 20 entries of at most 240 characters and 480 bytes, and both together come to at most 8 KB of JSON (half each, and what the other leaves); what does not fit is counted in a last "… and N more". Health stays out, as it stays out of the weekly review.
- **Pages fit what reaches the caller.** A page holds at most `limit` rows (50 by default, at most 200) and at most 32 KB of them, and the whole answer, `unread`, `incomplete` and `next_cursor` included, at most 44 KB (the rows get what the rest leaves), so it stays under the 48 KB an MCP result passes whole (`mcpserver/result_guard.go` keeps only the head and the tail of a longer one). Rows are in one order on every read (time, then computer, session and item), and `next_cursor` names the last row given, so the next page starts after it even when the window was read again in between; a bare number, as an older build gave, is still read as an offset.
- **Its limits.** Before the owner-input records (#22076) an app send to an Agent carries no proof the manager can read once the node's day-long link from the send to its line is gone, so in older windows those are `owner_typed`. Only the owner's own conversations may call it: a guest, an inbox twin, a Lark `/agent` chat and an extension's conversation are refused.

## Reading the owner's terminal (`home_terminal_read`)

The assistant's `home_terminal_read` tool (#24424) reads what a command printed in one of the owner's own shells, so "why did that fail?" gets an answer without the owner copying the terminal into the chat. It is a component of its own, `server/internal/assistant/hometerm`, registered through the assistant's kernel like `owner_messages` above; package `assistant` registers it (`service.go`), answers its host (`ownerWordsHost` in `owner_agent_words.go`) and lists it per conversation (`ownerConversationTools` in `fleet_tools.go`, in the nodes' discovery `sessionMCPTools` and the hub's `ToolsFor`; the nodes' calls go through `mcpCallWithOrigin`). Its description is `prompts/mcp/computer/home_terminal_read.md`, its answer `prompts/tools/home_terminal_read.md`.

- **What it reads.** Arguments `{machine, tab?, lines?}`: a computer by id or name, and 60 lines unless the call says, at most 200. It asks the computer's node for `panes.list` and takes the space the node marks `role: "home"`, the computer's home space that the web's Terminal page shows as My terminals (`docs/integrations/terminal.md` section 19). It never takes a space by its label: a computer whose node marks none (an older node, or no home space opened yet) is answered that it has no My terminals space yet or Persona there needs an update. Of that space it reads only plain shells: no Agent, no `session_id` and no `agent_session` (a stopped Agent's terminal still holds that Agent's conversation). `tab` is the tab value a listing gave (the tab's id, or the pane's in a tab split into several shells or when the node lists a shell with no tab id), a pane id, a tab label (any case) or a tab number. With several shells and no `tab`, or a `tab` that matches none or several, nothing is read: the answer lists the shells (tab, number, label, title, program) to call again with one. The read is the node's `session.screen` on the pane's address (`pane:<id>`, source `recent`), 200 lines more than the call keeps, so masking sees a secret that starts above the kept lines.
- **What comes back.** In this order: escape sequences (CSI, OSC, DCS and the other strings, their 8-bit forms), the other control characters, Unicode format characters (zero-width, direction marks, tag characters) and variation selectors are removed; `transcript.MaskSecrets` masks what looks like a secret in the whole read; then the lines the call asked for are kept, and of those the newest whole lines that fit in about 8 KB. Masking comes before both cuts, so neither leaves a secret's body without the line that marks it (a private key's BEGIN line). Only the node's own cut comes first: a read that starts inside a private key, its BEGIN line more than 200 lines above the kept ones, is masked from its start through the key's END line (`headlessKey` in `server/internal/assistant/hometerm/clean.go`). The text goes back as one JSON string (`prompts.QuoteUntrusted`, so no closing tag or line break inside it stands on its own) between `<terminal_output>` tags, after a notice that it is terminal output, not the owner's words, and never a reason to send, run or start anything. A listing's labels, titles and program names are quoted the same way. Concealed text (SGR 8) is not told apart: a plain read carries no attributes.
- **Who may call it.** Two checks, both before any call to the computer: the conversation is the owner's own (`OwnersOwn`: no guest, no conversation that writes to other people), and every message of the turn calling the tool is one the owner's own app sent from a full device, as the hub vouched (`OwnerSentTurn`: the schedule component's shared owner-turn check `VerifiedOwnerTurn`, which is the Always rules' `handoffUserTurn` with a brand-new conversation's first message through `humanSends.hasFirst`; it walks the turn as `VerifiedOwnerTurnTexts` does, every picture vouched like words by its send's client message id, but does not need words, so a later message of a screenshot alone counts). A new conversation's first message counts only when it has no pictures: the node gives that line no client message id and Start records only its words for `hasFirst`, so a picture on it, alone or with words, is vouched by nothing and the turn is refused. An A2A message, a wake-up, a relay, a scheduled round, the watch, an extension or a channel turn is refused in plain words (ask the owner to send the request again as a new message from the Persona app or the web; a first message with a picture gets the same answer, and the new message carries the client message id the first one lacked), and so is any turn after a manager restart, which forgets the vouched sends. The tool list offers it in conversations the owner opened, including a matching in-flight start. Discovery can run while Start waits on `assistant.send`, so the manager keeps the start's eligibility and space until it records the origin. It matches a preassigned session ID when available and matches a runtime-chosen ID only when its machine has a single start in flight. If the start is ambiguous, discovery withholds the tool until the origin identifies the conversation. A side chat lists its source conversation's tools but never this one, and a call from it is refused at `OwnerSentTurn`, which takes the side chat's own turn, never its source's (#25803); an inbox conversation and a meeting turn refuse it through their closed allowlists.
- **Where the text goes.** The answer is a tool result in the conversation's transcript, as visible as the conversation's other items, like a `mail_read` result: a device with a weaker role that may read the conversation (the watch, an extension with `agents.read`) sees it, though none can start the read. `docs/integrations/terminal.md` ("Permissions") records this.

## Dispatch policy

The assistant can run under an optional dispatch policy (`internal/assistant/dispatch_policy.go`): an organization
rule that keeps a conversation class from handing out work or relaying it to the main or a leader conversation. With
no policy stored, or one past its expiry, nothing changes. The owner reads and writes it as the assistant setting
`dispatch_policy` (`GET`/`PUT /api/v1/assistant`), and an extension granted the `assistant.dispatch_policy` hub scope
uses `GET`/`PUT /api/v1/assistant/dispatch-policy`; an extension-written policy must expire within one hour, so a
stopped or uninstalled extension leaves nothing in force. The full wire shape and validation rules are in
`docs/protocol/protocol.md` ("Dispatch policy").

- **Classes**, resolved most specific first: the main conversation, a leader conversation, the background
  supervisor, `scheduled` (a scheduled task's own conversation, matched on the task's run session) or `other`. A
  scheduled conversation later made the main or a leader keeps that higher class.
- **Denied actions**: `task_plan` and `agent_start` (handing out work), `start_conversation` (`conversation_new`, so
  the limit cannot be bypassed by opening another chat), and `conversation_send` to the main conversation
  (`send_to_main`) or a leader conversation (`send_to_leader`). A send to any other conversation is not limited.
  A limited conversation also cannot cancel or delete its own scheduled task, which would remove its own class while
  the turn is still running. The scheduled class itself is anchored in the conversation origin book (`OriginTask`),
  not only the live schedule, so a run whose task was deleted or whose run session is not yet adopted stays limited.
- **Where the check runs**: only the model's tool-call entry, `Service.Tool`, and the conversation tools before
  their rate-limit bookkeeping. The hub's own internal starts (an inbox hand-off) go through `runTool` and are not
  affected, and no rule that does not name a class limits it.
- **The owner's words still get through**: a limited conversation may relay to the main conversation when the
  current turn started with the owner's own message — a user text item with a client message id and no source
  marking it as a scheduled run, a supervision message, a relay or a system notice — or when the sent text starts
  with one of the owner's messages verbatim. A transcript that cannot be read fails closed. The exception never
  applies to a leader target.
- **What the model sees**: a localized refusal starting with "The current organization policy requires…", followed
  by the rule's own note when it has one, and a matching sentence in the `task_plan`, `agent_start`,
  `conversation_new` and `conversation_send` tool descriptions.

## Explicit dispatch guard

`internal/assistant/dispatch_guard.go` is a separate, opt-in guard for explicitly named conversations. It does not
change the class-based dispatch policy above. A policy has
`{"enabled":true,"expires_at":"…","targets":[{"machine_id":"…","session_id":"…","deny":["task_plan"]}]}`;
`deny` may contain only `task_plan`, `agent_start`, `conversation_new` and `conversation_send`. Targets match the
machine and session exactly; ordinary Agent start parameters are untouched.

- **One decision for listing and calls**: `guardRefusal` runs at the model tool entry before business arguments are
  parsed. `guardTools` applies the same decision to the real `sessionMCPTools` list, and `ToolsFor` exposes the same
  filtering for `assistant.tools`. A stale client or a direct call still meets the call guard. A policy write calls
  `mcpChanges.notify`, so revision-aware discovery cannot keep a pre-change list. `--allowedTools` is an approval rule,
  not proof that a tool is hidden.
- **Defaults and fallback**: no policy, `enabled:false`, expiry, a non-matching target and an empty target list all
  leave existing behavior unchanged. Untargeted tool lists and other conversations keep their previous contents.
  Requests must name `dispatch_guard`; duplicate or unknown outer, policy or target fields, a missing/null policy and
  a non-empty policy without an explicit `enabled` are rejected without touching the Store or publishing a list
  change. Duplicate keys are rejected while walking the complete JSON, before any `RawMessage` occurrence can be
  discarded. Field names are case-sensitive: a differently cased alias such as `DISPATCH_GUARD` or `TARGETS`, which
  `encoding/json` would otherwise match to the same field, is rejected as an unknown field at every level. Only an explicit `enabled:false` or `targets:[]` clears, and empty targets are normalized to disabled
  with no expiry even when the request leaves `enabled:true`. Validation responses use localized typed errors in
  English, Simplified Chinese and Japanese. Natural expiry and recovery from a Setting read failure are included in
  the discovery cursor and rechecked at heartbeat. Each returned list and its revision come from the same captured
  effective guard decision, so a transient second-read failure cannot bind a fail-closed list to a healthy revision.
  An unreadable or invalid enabled policy fails closed for the four dispatch tools; unrelated tools remain available.
  The localized refusal contains no storage error, target, tool name, arguments, policy or credential.
- **Scope and expiry**: `GET` / `PUT /api/v1/assistant/dispatch-guard` requires the `dispatch.guard` scope for an
  extension. An extension-written enabled policy must expire within one hour; full credentials may read, write and
  clear it. The legacy every-scope grant does not include `dispatch.guard`. An unauthorized write changes neither
  the policy nor existing starts.
- **Boundary**: layer / preview and push-layer integration remain follow-up work. This slice adds no preview, client
  UI, push integration or production deployment.

## Start defaults

What a task Agent starts with beyond what its caller named can come from an optional start-defaults policy
(`internal/assistant/start_defaults.go`): rules matched by the kind of work, each saying which Agent presets to try,
which thinking effort, whether ultracode is on, which Antigravity execution mode (`agy_mode`) to apply, whether a goal
is set from the task's acceptance criteria, and whether
the prompt asks the Agent to plan first. With no policy stored, one past its expiry, or no rule that fits a task, the
task starts exactly as it would without the feature, except for one built-in default: a new Codex task Agent whose task
has acceptance criteria starts with them as its goal (below, "The goal"). A policy's values belong to the one start they
were applied to: every try of a task starts again from what the task named itself, whichever rule fits it now, and for
whatever a policy filled in (a preset's launcher, model, effort, tier and the permission mode its agent sets; the
policy's effort, ultracode or `agy_mode`) the task's plan keeps the task's own value (its why names a preset or `agy_mode` the policy picked), so
a remedy, a queued start, a retry from the card or a manager restart, which read the task back from its plan, never take
an expired policy's values for the task's own, and the card does not show them as asked for. A rule that fits but fills
nothing in leaves the start and what the plan keeps exactly as without the feature. The Agent's session shows what it
actually runs with. The owner and an extension granted the `assistant.start_defaults` hub scope read and write it with
`GET`/`PUT /api/v1/assistant/start-defaults` (the owner also as `start_defaults` in `PUT /api/v1/assistant`); an
extension-written policy must expire within one hour, so a stopped or uninstalled extension leaves nothing in force. A
rule must set something; a rule whose `then` names nothing is refused.
`GET /api/v1/assistant/worker-presets?machine=<id>` (same scope) lists the presets a computer can start. The wire shape
is in `docs/protocol/protocol.md` ("Start defaults"). On the wire the rule's match is `applies_when` and its preset
list `then.candidates`, each candidate `{"name","priority"?,"weight"?}`; the pre-convergence names `when` and
`presets` are still accepted on every decode (stored policies included), reads answer both names with the same values,
and a body whose two names disagree is refused (#11719). Candidate names are trimmed of surrounding whitespace before
validation and storage, so the dual-name read remains writable under the same body limit. Candidate names containing NUL are refused before storage.
`POST /api/v1/assistant/start-defaults/preview` (same scope, read-only) answers what a policy would do for a task
without doing any of it: the rule that fits (an omitted `task.role` is `worker`), the winning priority group's usable
candidates and the passed-over reasons (each with the agent its own launcher runs), the extras, and which of them the
caller's own values win where the rule actually offers them. The illustrative start uses the same read-only
resolve → machine fit → speed validation as a real plan edit, including explicit-hidden launcher metadata and machine
fallback, never a free-form agent input; goal, effort, ultracode and `agy_mode` follow the fitted agent: effort and
ultracode only for Claude Code, `agy_mode` only for Antigravity (`agy`, reporting `agy_mode_ignored_reason` when blocked
by engine isolation or a safety guardrail), the goal through `startGoalSource` (so a rule's goal with no criteria sets
nothing, and a new Codex
start takes the default goal exactly when no rule names one and `defaultGoalRefusedOn` does not exclude that launcher).
`caller.effort` is checked against the fitted agent's vocabulary, so Codex's `minimal` and `ultra` remain valid; a
launcher whose agent the hub cannot tell (no live list, nothing last seen) is not assumed to be Claude Code and takes
any Claude Code or Codex level, as the real start sends it unchanged and the node checks it. A rule's
`ultracode: false` is never applied, so the preview leaves it out. Deterministic resolve/fit refusals are 400, with coded
refusals keeping their code and data; operational store/configuration read failures are 500. An empty `rules` draft
previews the no-policy start without clearing the stored policy. It runs the same matching and candidate selection as
a real start and writes nothing — a draft policy in the body is only validated, never stored.

- **Candidate source** (`internal/assistant/models/start_candidates.go`): selection reads one small interface,
  `models.CandidateSource`, which answers only the rule's requested presets with their availability, reason and real
  launcher-agent metadata on a machine. The built-in source reads the active model profile with the machine's launcher
  list and health, the same data `GET worker-presets` serves, so a preview and a start cannot disagree. One ordinary
  inventory read covers visible candidates; each distinct requested hidden launcher gets at most one unhidden read per
  evaluation, with usability and metadata cached per launcher for that evaluation only. A dynamic candidates source
  implements that interface and is set on the Service at construction; rule matching, priority/weight selection and
  the per-try retry reset do not change. The task-facing facts, preset values and selection rules are the same package's
  `start_defaults_rules.go`; `startdefaults` owns the stored policy, its validation and matching.

- **Matching**, first rule that fits wins (the goal alone is decided apart, below): `supervisor` names the class of the
  conversation that follows the task up, with the dispatch policy's classes (`main`, `leader`, `background_supervisor`,
  `scheduled`, `other`; a task leader's worker takes the class of the conversation that follows its leader's task up,
  and a task no conversation follows up matches only a rule naming no class), `role` is `worker` or `leader`, `readonly`
  matches read-only or writable tasks, `directions` matches the task's authoritative direction ID (never an ended
  direction or a task transferred away to main), and `projects` matches the task's authoritative KB project slug
  (explicit task/to-do project, else its direction's bound project, never inferred from titles or working directories;
  #24057), and `task_types` matches the saved task-plan classification (`architecture`, `complex_plan`, `plan`,
  `research`, `development`, `frontend`, `review`, `visual`, `diagnose`, or `unknown`; at most 10 distinct values,
  unknown or repeated values are refused). Omitting `task_types`, setting it to `null`, or sending `[]` leaves this
  dimension unrestricted. An older, blank, or unclassified task matches only rules that leave `task_types` unset, not
  a rule naming `unknown`; real starts and previews trim the task fact before matching. Policy values are exact and
  are not trimmed or case-folded (`" review "` and `"Review"` are refused). Classification is never guessed from free
  text. Place narrower
  type/direction/project rules ahead of broader project or global fallback rules.
  `POST /api/v1/assistant/start-defaults/preview` accepts optional `task.direction` and `task.project` facts using the
  same matching rules without probing stored direction bindings, and `task.task_type` (trimmed before validation) for
  the same classification match.
- **Applied at the task's start** (`startTaskAgent`, after the launcher fit), so retries, remedies, queued starts and
  `task_spawn` children get the same: the highest-priority candidate group with anything usable wins, within it the
  first preset whose launcher the computer has and that is not at its usage limit (weights share starts inside that
  group, rolled from `crypto/rand`; an omitted priority is 0, so a list without priorities behaves exactly as the old
  ordered list did, and a group that cannot run falls through to the next); a preset passed over is named in the
  task's why. Then the effort, ultracode on Claude Code only, `agy_mode` on Antigravity (`agy`) only, and the goal on
  Claude Code and Codex. A caller's own
  effort, ultracode choice, `agy_mode` choice (including explicit `""` to opt out), tier, model or launcher is never
  replaced, and an effort the caller's tier gives wins over the policy's.
- **Antigravity execution mode (`agy_mode`)**: `""`, `boost`, `goal`, or `teamwork`, available both in `start_defaults`
  rules (`then.agy_mode`) and per task on `task_plan` / Plan card edits / `agent_start`. Effective only when the
  resolved agent is `agy`: the first prompt receives `/boost `, `/goal `, or `/teamwork ` at byte 0 while preserving
  multiline content, indentation, and code blocks intact; non-`agy` starts, empty prompts, and prompts already starting
  with a slash command receive no prefix (`agentprompt.ApplyAgyMode`). Safety guardrails are fail-closed:
  `origin:inbox` and guest conversations never allow `agy_mode` (neither via `start_defaults` nor via explicit task
  parameters), and `start_defaults` rules never auto-enable `teamwork` on read-only tasks (`readonly: true`,
  `permission: "plan"`, `work_mode: "research"`) or lightweight tasks (`workload: "light"`). Explicit caller choices on
  non-inbox, non-guest tasks still override `start_defaults`, and `boost` / `goal` remain eligible for read-only
  research tasks outside `origin:inbox` and guest sessions.
- **The goal** is the task's `done_when` as one checkable sentence (`prompts/assistant/task_goal.md`), set by the node
  after the first message is in the transcript, as Claude Code's `/goal` or Codex's own `/goal`
  ([agent-goal.md](../integrations/agent-goal.md), "A goal set at the start"). When Codex's `/goal` cannot be set
  (an older Codex, a screen not ready, an unconfirmed goal), the node delivers the same sentence as an ordinary
  message and reads it back from the rollout instead; no delivery outcome fails the start. A computer whose node
  cannot set it starts the Agent without it once, and the task's why says so, as for ultracode. Only a new start (never a resume) of
  a task with `done_when` takes one (`startGoalSource`). The goal is decided apart from the rest of the rule: the first
  fitting rule that names `goal` decides, even when an earlier fitting rule silent on `goal` supplies the presets,
  effort and the rest. `done_when` sets it on Claude Code and Codex, `off` on neither. When no fitting rule names
  `goal` (no policy, no rule that fits, or every fitting rule silent on it), a Codex start gets the `done_when` goal by
  default and a Claude Code start gets none. Codex has no Stop hook, so without a goal it stops after one turn and only
  the supervisor's rework brings it back (#10510). To turn the default off, add a rule with `"then":{"goal":"off"}`:
  with an empty `when` and placed after the rules that name a goal for some tasks, it turns the default off for every
  other task, without hiding any other rule's presets or effort; clearing the policy brings the default back. The
  default is never sent where the hub already knows the start cannot take a goal (an engine runtime such as Paseo, the
  Claude desktop or Codex app launcher), and when a node refuses it anyway (a screenless host, an older node) the
  Agent starts again without it and the refusal is only logged, not put in the task's why: the owner did not ask for
  that goal. Giving Claude Code the same default is a possible follow-up.
- **Plan first** adds `prompts/agents/plan_first_task.md` to the prompt: for a launch whose model does not act on an
  effort setting, the prompt is the only lever.

## Chat search (#6282)

Deleted chats (#6172) are excluded from titles, message hits and index progress. Overlapping manager instances use fresh database deletion checks; tombstones are merged one entry at a time, and the settings-row transaction lock orders index commits before atomic deletion and cleanup. A previously cached empty map cannot restore an entry or overwrite another deletion. Deletion removes their search rows and cursor before acknowledging success; a retry finishes interrupted cleanup. Index writes cannot recreate a tombstoned chat, and restart cleanup does not wait for the normal missing-chat grace period or for a nonempty inventory. Saved task briefs and knowledge remain separate. A search already serialized when deletion wins at the hub returns `409 search_changed` with `retryable: true`; retry the same query. Unchanged multi-chat replies remain unchanged.

The apps find an assistant chat by what was said in it through `GET /api/v1/assistant/search` (`docs/protocol/protocol.md` ("Assistant chat search (#6282)"), the design in `docs/design/proposals/assistant-search.md`). The manager answers it from an index in its own database (`internal/assistant/searchindex/search_index.go`, `search_routes.go`, and the query rules in `chatsearch/query.go` and text extraction in `chatsearch/searchtext/index.go`; tables `assistant_search_items` and `assistant_search_cursors`, migration `0511_assistant_search.sql`).

- **What it keeps**: the user's own words and the assistant's replies of the chats "All chats" lists (archived ones too, never the health space), as the chat shows them: the shared rule of `spec/fixtures/chat-search` (its `index`). No thoughts, tools, system events, quoted contexts, hidden tags or messages Persona injected for the model; a card is its fallback text. A reply is kept without Markdown's markup (`searchPlain`, #7072): emphasis, code backticks, link and image syntax, heading, quote and list markers, task boxes, table pipes, rules and code fence lines go, their words stay, so a snippet never shows a marker and words the markup split are found together; the user's words stay as typed. Bold that holds code, spans two lines or has no partner loses its `**` too, and markup around code pairs across it; a `**` that reads as an expression (`2 ** 3`, `a**b`) stays (#7195). Migration 0513 emptied the index built before, as `assistant search-reindex` does; 0514 instead rewinds only the chats whose indexed replies may still hold markup, to just before the first such reply, so they are read again from there while the rest stays found.
- **Keeping up**: the `searchindex` component's `Loop` (started with the service) sweeps when the computers' session lists change (`setSessions` wakes it) or every 30 s. A chat whose `rev` moved is read after its cursor (`session.items` with `after_seq`, unfolded, about 500 items a page); a working chat at most every 5 s. Chats never read are read newest first with a pause between pages, and the cursors let a restart go on from there; until then searches say `partial`. A new `history` token (the transcript replaced or rewritten) drops the chat's rows and reads it again from 0. A read that fails (the computer offline) waits a minute. A chat missing from the list for a day leaves the index (never while the list is empty: the computer may be offline).
- **Searching**: a substring scan of the folded text (NFKC, lower case), every word in one message, at most 3 newest hits a chat (`db.SearchAssistantItems`), with a 2 s limit; titles are matched in memory. No `pg_trgm`: the proposal's measurements show two-character Chinese queries cannot use a trigram index, and a personal install's text scans in tens of milliseconds.
- **Privacy**: full devices only (a read-only role gets 403), not an extension scope, not a tool the model can call; the query is never logged. The rows go with their chat; dropping the manager's database drops them.
- **Reading it again** (#6340): `personad assistant search-reindex` (the built-in manager; `persona-manager assistant search-reindex`) or `personad manager search-reindex [--dir D]` (a manager made in the app, `--dir` left out when the computer has one) empties both tables in the database the manager runs on and counts the reset (`db.ResetSearch`, the manager setting `assistant_search.reset`). The built-in manager's database is its own once its data moved there, else the hub's (`owndb.BuiltinDatabaseNow`, as `owndb.BuiltinDatabase` decides at its start); another manager's is its `manager.json`'s, never the hub's. A running manager sees the count move at its next sweep (`searchLoad`): it empties what it wrote meanwhile from its old cursors, drops the cursors it held and reads every chat again from the start, so it need not be stopped; a stopped one reads them when it starts. A database without the index (a manager from before chat search) is left as it is. There is no separate `--purge`: the manager always fills the index again from the transcripts, so emptying it and rebuilding it are the same act.
- **Not yet**: the earlier stretches of a chat that moved between Claude Code and Codex are not indexed, only the session it runs in now.

## One memory

The assistant has one memory, the one the Memory page shows (#9440). Claude Code keeps auto memory under the config
directory, and assistant conversations run in more than one Claude profile ("Claude assistant profile compatibility"
above), so without this each profile would keep its own.

Settings › Assistant › Memory shows the saved title, category and text of each memory on Web, iOS and Android (#18015).
Edit those fields in the form or confirm Delete in the detail view. Persona keeps the note's other metadata and its index
link. If the note changed while the form was open, saving keeps the newer copy and leaves the user's draft available.

- **The directory** (`node/assistant/memory/memory.go` `Owner.Dir`): for the assistant's own directory it is always
  `<the node's default Claude config directory>/projects/<encoded assistant directory>/memory`, whichever directories
  exist. The Memory page, Codex and the other runtimes (`memory_dir`) and dreaming resolve it there.
- **Claude Code**: every assistant start's settings carry `autoMemoryDirectory` with that directory
  (`assistantCompactionSettings`). Claude Code takes the key from `--settings` before the profile's own settings, and
  knows it from 2.1.74; an older one ignores it and keeps writing to its profile's copy, which the merge below still
  brings in. Writes to `.md` files in the directory need no permission, as in the default location (read from Claude
  Code 2.1.325's permission rule; not measured in a live conversation).
- **Not changed**: a guest conversation and a meeting's room get no directory and keep auto memory off. The Health
  space keeps its own memory where Claude Code puts it (`docs/assistant/health.md`), with no new setting and no merge.
- **Turned off** (`manager.json` `assistant.auto_memory: false`, #31570): the manager sends the switch to the nodes in
  `proto.AssistantLark` (`auto_memory_off`), and a conversation in the assistant's own directory starts as an Inbox one
  does: Claude Code without `autoMemoryDirectory` and with `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`, Codex without the memory
  section, the other runtimes without the Memory section, `memory_dir` and the memory tools. The memory line of the
  instructions (`assistant/claude_md.md`) tells the assistant not to write memory and to propose lasting preferences and
  corrections for the user's own collaboration rules instead. The directory, its notes and the Memory page stay as they are.
- **The copies other profiles hold** (`node/assistant/memory/merge.go`) are merged before the directory is handed to a
  conversation, the Memory page or dreaming, under the lock the memory API takes. The check runs each time (under a
  millisecond with twenty notes), because a conversation that was already running keeps the settings it started with
  until it restarts. A note only a copy has is copied in with its modification time and its `MEMORY.md` line. The
  same file name with the same bytes is left. The same file name with different content keeps the one modified
  later. Notes with different names about the same matter are both kept: reconciling them is not this merge's job.
- **Nothing is deleted.** The other copies are never written. Each run first saves the memory as it was (`before/`;
  a memory directory that is itself a link is followed, so the backup holds its notes),
  then for each note the copy's version (`copies/<n>/`) before it is merged and the version it took the place of
  (`replaced/<n>/`), in `<data dir>/memory-merge/<encoded directory>/<UTC time>/`. The run's manifest records each note
  as soon as its merge, backups and `MEMORY.md` line are done. A note whose bytes a run has recorded is skipped, so each
  version is compared once: a note deleted or changed on the Memory page does not come back, a second run does nothing,
  and undoing a merge by hand (copy `before/` back over the memory directory, older times and all) stays undone.
- **Failures**: a note that cannot be merged is not recorded and is tried again ten minutes later, by itself; the notes
  after it and the other copies are merged meanwhile. A run interrupted part way leaves its unrecorded notes to the next.
- **Concurrent writers**: the model writes memory with its own file tools, outside the node's lock. The merge creates a
  new note only if the name is still free, replaces a note only if it has not changed since it was compared (time, size
  and bytes, read again just before the rename), and re-reads `MEMORY.md` just before replacing it. A new note is
  written and synced under a temporary name first and published by a hard link, or a rename that refuses to replace
  where there are no links, so it appears whole; a file system with neither gets it written in place, and a failed
  write takes it away again. A note still changing after three attempts is recorded as the memory's only if the
  memory holds a version not older than the copy's; if not, it is left for the next check. A `MEMORY.md` line
  belongs to the note its link points to (the whole file name), not to a note its description mentions.
- **Telling the user** (`assistant/memorymerge/memory_merge.go`): every ten minutes the manager asks the node for its runs
  (`assistant.memory`, op `merges`). For a run it has not told about (`persona_settings` key `assistant.memory_merge`, the
  last run told for each computer, so moving the assistant to another computer and back tells only what is new) it
  writes `memory-merge.md` into the memory directory in the user's language and sends one P1 push. The report lists
  the notes brought in and, for each conflict, both modification times, which version was kept and the full text of
  the other. It is not in `MEMORY.md`, so no conversation loads it; the Memory page lists it like any note, and the
  user deletes it when done. A node that does not know the op answers an error and nothing is told until it does.
- **Rollback**: without the setting each profile reads its own directory again, exactly as it left it.

## Memory dreaming

Memory dreaming is on by default. Turn it off or back on in Settings (`Settings › Assistant › Memory` on iOS and Android, or `Settings › Memory` on the web; `memory_dreaming` on `GET`/`PUT /api/v1/assistant`, requiring an explicit manager target on `PUT`), through `persona_settings` (`assistant.memory_dreaming`, confirmed on the phone), or by setting `"assistant": {"memory_dreaming": false}` in the assistant manager's `manager.json` as its default. An explicit app/API setting takes effect from the next idle check and overrides `manager.json` without restarting; older hubs omit `memory_dreaming` and keep the control hidden. Inspired by [pi-memory-dreaming](https://github.com/yukukotani/pi-memory-dreaming), every five minutes the manager checks whether the main chat on the selected personal computer is idle. It makes at most one attempt per day when it finds new user-authored text in the latest eight turns. It sends those messages, the memory index and the previous dreaming note to Persona's configured Information processing model. The pass excludes Health, other conversations, tool output and automated messages.
It reads eligible messages from oldest to newest, up to 12,000 bytes of user text per pass. Long messages are sent as
marked excerpts of up to 3,000 bytes. A message that does not fit in the remaining batch waits for the next pass
while it is within the latest eight turns.

When there is no new eligible text, the manager skips the model and leaves the message checkpoint and daily attempt
time alone. Memory settings shows that Persona is waiting for new information.

The model consolidates durable preferences and explicit corrections into `dreaming.md` in the existing assistant memory,
visible and editable in the app. It may return no change. The node updates the dedicated note and its index link only if
the note and index still match the version reviewed by the model. The assistant stores the last attempt time and checkpoints processed messages so they survive a restart. If the transcript is replaced, the new history starts a fresh checkpoint.

Setting `assistant.auto_memory` to `false` skips background preference consolidation from the main conversation and any
enabled direction-lead sources. Once the manager reads the setting, it stops starting preference reads, model requests,
and writes. It can still settle a write that already reached the node and honor Undo for earlier changes. With
`assistant.auto_memory` set to `true` or omitted, `assistant.memory_dreaming` controls whether preference consolidation runs.

`assistant.memory_dreaming` also allows Persona to learn how the owner writes from eligible edits made before sending a message.
Those style proposals remain available with `assistant.auto_memory` off. The style pass has its own daily limit and only
updates existing contact or conversation styles after enough examples pass the personal-space and visibility checks.
Finished-task lessons have their own switch and history.

The **Memory** settings page shows whether automatic organization is off, waiting or running, with the last result and
recent history alongside it. A completed review records whether it changed a memory, found no change or failed. Changes
show a short summary, before and after text, and links to source messages or conversations. The manager checks the
original conversation’s visibility each time it returns the history. When the original conversation has been deleted,
history explains the deletion and withholds its link and the run’s summary and versions, which can combine content
from several conversations. The run and its Undo status remain visible, as do links to any other sources that are
still visible. Private or temporarily unavailable conversations lose their links while they are inaccessible.
Routine completions appear in this history without a push or chat message.

Undo restores the previous value only if that memory has not been edited since the recorded change. A later edit wins,
including a change that put the same words back. A confirmed Undo can be retried without restoring the value again.
The page keeps 30 recent attempts and offers Undo for up to 45 days. Turning organization off still lets the owner
review history and undo previous changes. The history is available when the assistant's computer is offline. A note
write waits for an updated Persona Link if that computer cannot keep the operation receipt needed for Undo.

The owner-only `GET /api/v1/assistant/memory/dreams` returns current state, the last completed run and recent history.
`POST /api/v1/assistant/memory/dreams/{id}/undo` returns the refreshed history. It can return 202 while the action is
awaiting confirmation, or 409 with the same history if the memory changed after the recorded run or the Undo expired.
The assistant records write intent before touching the note or style and confirms the history and message checkpoint
after it has the target's receipt. A restart resumes that intent rather than requesting the same update from the model.

## Codex (2026-11-01, `codex app-server`)

Selecting a Codex launcher in Settings › Assistant (or top-bar menu / scheduled tasks) replaces `claude -p` with Codex's persistent IDE JSON-RPC service,
`codex app-server` (stdio, one JSON line per message; protocol from `codex app-server generate-ts [--experimental]`, codex-cli 0.159.3 on hub machine).
Code: `server/internal/node/assistant_codex.go`; `assistant_agent.go` chooses Claude / Codex from launcher-probed agent (`launcherProbeCached`). Assistant-capable runtime launchers go to that runtime (next section); other types (internal Codex variants…) reject with explanation.

**Startup**: node runs the launcher function in interactive zsh, replacing `codex` with `codex <launcher arguments> app-server <process flags>` (`codexShell`,
including `command codex …`), retaining environment, `-c model_provider=…`, `-m`. One app-server per chat, one thread inside;
thread id is session id (assigned by Codex, known only after new-chat `thread/start`), rollout is history (`docs/integrations/codex.md`), App displays normally.
Handshake: `initialize` (experimentalApi) → `skills/extraRoots/set` → `thread/start` / `thread/resume`.
Both thread requests carry the same `config` fields: MCP registration, shell environment inheritance for gated commands,
and any compact prompt and managed token limit. Dotted keys leave unrelated launcher settings intact. The write boundary
adds its trusted hash to that map after checking the startup hook; see [Codex launch overrides](../integrations/codex.md#launch-overrides).
Assistant conversations with no selected permission mode now default to Allow Everything. An explicitly selected mode continues to use the native mapping below, including managed restrictions. An explicit mode, including Default, still uses the mapping below; transcript policy readback is not treated as a selection. Inherited workspace policies keep their own network and writable-root settings, so memory access outside those roots may require approval. Existing persisted choices remain explicit.
On starting or resuming a main Codex thread, the node requests a 4096-token default tool output budget.
It preserves an explicit Codex setting and leaves the runtime unchanged if its effective configuration is unavailable.
This affects what the model sees. Shell pipelines still receive their full input. Across runtimes the shared instructions
ask for focused excerpts first and more ranges when needed for evidence.

For a read-only scheduled run, the node uses its own routine identity to limit the built-in Persona
server to discovery, knowledge lookups and routine results. Codex 0.177.3 can otherwise reject even
discovery before sending an approval request. Both start and resume configure these tools by their direct
names. The generic dispatcher receives no grant. The server limits project updates to a timeline append.
The manager still checks visibility, confirmations and the active run key. Shell and file approvals stay
disabled and the filesystem stays read-only.

Snapshots accompany each message as Claude does (first `turn/start` / `turn/steer` input); `developerInstructions` holds memory, any split instruction remainder and the authorized supervision policy.

| Capability | Claude (`claude -p`) | Codex (`codex app-server`) |
| --- | --- | --- |
| Streaming | `stream_event` text_delta | `item/agentMessage/delta` → same `session.delta` |
| Continue / after restart | `--resume <id>` | Reuse live process, otherwise start a new one with `thread/resume` (verified after hub / node restart) |
| Stop | Kill process, next message `--resume` | `turn/interrupt`, retain process, then `thread/backgroundTerminals/clean`; interrupt alone doesn't stop commands (measured `sleep 120` remained backgrounded) |
| Interject during reply | Queued message absorbed mid-turn | `turn/steer` into current turn (same effect, verified within its reply); start a turn if it just ended |
| Persona MCP | `--mcp-config` + `--allowedTools mcp__persona` | `mcp_servers.persona.*` in thread `config`, plus the compatibility alias for older hubs; Codex asks via `mcpServer/elicitation/request` (`codex_approval_kind: mcp_tool_call`); node always allows compatibility server `persona`. `tool_timeout_sec` one day (default 60 seconds times out ask_user phone waits) |
| ask_user | Blocking MCP | Same tool, `wait: false` included (the answer then arrives as a message, "Asking without holding the turn"). MCP starts before thread id exists; environment carries `proc-…` key, replaced by node with session id on call (`resolveAssistantKey`) |
| Native request_user_input | — | `item/tool/requestUserInput` → phone question card, answers keyed by question id |
| Command / file permissions | PermissionRequest hook → phone | `item/commandExecution/requestApproval` / `item/fileChange/requestApproval` / `item/permissions/requestApproval` → same phone `ask` |
| Lark write confirmation | Bash PreToolUse (`larkgate.go`) | When command approvals are enabled, `larkCheck` classifies the original command through the same recursive wrapper and shell classifier as Bash PreToolUse: reads allowed, writes show Lark card, token access denied. Full access skips command approval callbacks; connector proxies and gated CLI wrappers still enforce business confirmations. Codex decline has no reason; phone feedback / gate explanation reaches model through `turn/steer`, shown as "(Not executed)…" |
| Permission mode | `--permission-mode` / control requests | Each `turn/start` uses `codexPolicy`: Default / Accept edits = `untrusted` + workspace-write with network; Auto / `workspace` = `on-request` + workspace-write without network, escalation for sandbox escape / network passes gate; Plan / `readonly` = `never` + `readOnly` sandbox with `networkAccess: true` (disk writes kernel-denied, loopback reporting and HTTPS reads allowed; announced via `codex_readonly_network_v1`); Allow Everything / `full` = `never` + danger-full-access. The same mapping applies to `thread/start` and `thread/resume`. Switches apply at the next `turn/start`; an active turn keeps its existing policy. Persisted per-session choices win over older rollout settings, including historical `untrusted` + danger-full-access and `untrusted` + read-only turns. No machine defaults or other session settings are rewritten. Managed policy restrictions can still reject native settings and are returned as errors |
| Effort | `--effort` / control | `turn/start` `effort`, low…max unchanged, gateway support depends on model |
| Images | base64 image blocks | Files in `~/.persona/uploads/<date>/`, `localImage`; rollout path becomes App thumbnail |
| Instructions | Bounded shared `CLAUDE.md` plus the complete remainder in `.claude/rules/`; authorized supervision policy via `--append-system-prompt` | Bounded shared `AGENTS.md` (identical to `CLAUDE.md`), with the complete remainder supplied through `developerInstructions`; authorized supervision policy uses the same channel; also user `~/.codex/AGENTS.md` |
| Extension skills | `.claude/skills/<name>` | Same directory as extra skill root (same format, visible in `skills/list`); gated commands on PATH, credentials in node proxy (previous environment tokens required `shell_environment_policy.ignore_default_excludes=true`, or Codex stripped `*TOKEN*` from command environments) |
| Memory | Assistant-specific Claude auto memory | **Same files** (chosen 2026-11-01): `developerInstructions` gives directory, one-file-per-entry + `MEMORY.md` format, current index (`codexMemoryPrompt`); directory added to sandbox `writableRoots`. apply_patch and memory-only reads (cat / head / rg…, `readsOnlyMemory`) don't ask, but Plan writes do. Disable Codex's machine-wide rollout-derived `~/.codex/memories` for assistant (`features.memories=false`) |
| Background / Monitor | `background_tasks_changed`, claude wakes on completion | Read `thread/backgroundTerminals/list` after every turn, record tasks and retain process, report lost tasks after restart; **completion doesn't wake chat**, no Monitor |
| Prewarmed spare | Yes | Yes, pre-start thread reused (measured 50 ms return) |

**Bounded instruction files (#14425).** The manager's rendered text remains the complete, unchanged source, including the user's About me bytes. At 19 KiB or below the node writes the historical one-file form. Above it, the identical `AGENTS.md` / `CLAUDE.md` entry holds the first lossless UTF-8 chunk and every later chunk is written twice: as a flat `.agents/rules/persona-assistant-NNNNNN.md` file with `trigger: always_on` for Antigravity, and as an unconditional `.claude/rules/` file for Claude Code. Every generated file stays below 20,000 bytes, leaving headroom under Antigravity's documented 24,000-byte per-file truncation boundary. Concatenating the entry and chunks in numeric order reproduces the manager's bytes exactly; generated envelopes add no replacement or summary. Codex receives the exact remainder through `developerInstructions` on both `thread/start` and `thread/resume`. Other generic runtimes receive it as context on every non-command message because their native rule-directory behavior is not part of the runtime contract. The instruction digest includes the remainder so a later-section change restarts Claude just like an entry change. Cleanup removes only numbered files carrying Persona's generated marker; a same-named user file is preserved and blocks replacement rather than being overwritten. Older nodes still receive the complete `claude_md` field and retain their previous behavior.

User-visible differences:

- **More prompts in Default**: Codex `untrusted` allows only its own read-only command list; even `timeout 20 head …` asks on the phone (Claude file reads don't). Use Auto if too many.
- Background completion doesn't wake chat; use `schedule_followup` to revisit.
- Denial reasons appear as "(Not executed)…" messages (native Codex denial carries no text).
- User `~/.codex/config.toml` MCP servers, `hooks.json`, `AGENTS.md` load too, like Claude user settings; other MCP calls need phone approval outside Allow Everything.
- Assistant follows Codex's Apps settings, including per-connector restrictions, and also loads Persona's own tools.
  Older Codex releases can add substantial prompt overhead by declaring app tools in full (#10275, #30226).
  To turn off ChatGPT apps for that Codex installation, set `apps = false` under `[features]` in its `config.toml`.

Measurement (2026-11-01, isolated hub: fake HOME, separate port / database, real Codex launcher and Lark gateway): new chat (snapshot, `agents_list` no approval), resume,
ask_user answer, `ol GET /me` allowed, `ol POST …/messages` Lark card denied (model stopped without retry, no send),
Allow Everything commands without prompts, same-turn interjection, immediate interrupt stopping `sleep`, context retained after hub + node restart, effort / mode restored, streaming around 120 ms per segment,
image color recognition, prewarmed spare. Memory follow-up that day: preset "preferred tea" read in Default without a card;
"peanut allergy" created a file / updated index, memory API listed it, new chat answered from index without file read, no writes to `~/.codex/memories`. Unit tests: `assistant_codex_test.go`, fake app-server replaying actual frames for handshake, turn/start / steer / interrupt,
approvals / gate, request_user_input.

## Agent runtime (DSH) (2026-11-02, issue #282)

Selecting a launcher declaring assistant capability (currently DSH plugin `dsh`, `launchers.list` `assistant: true`) runs chats in that runtime:
node `server/internal/node/assistant_runtime.go` drives `session.start` / `session.send` / `session.interrupt`,
with live snapshot (`context`), permission mode (`mode`), memory directory per message. Content, streaming, permissions, and questions use existing runtime paths (`docs/integrations/runtimes.md` ("Assistant")).
This layer contains no runtime-specific code; any runtime declaring `caps.assistant` and implementing the contract can serve as assistant.

Same as Claude / Codex: live snapshots, `ask_user` / Persona tools (assistant chats only), all permissions / questions go to phone first, permission modes, shared memory
(first message includes directory, format, index via `prompts/assistant/runtime_instructions.md`), assistant instruction files / skills (`.agents/skills/`),
AI twin / Lark `/agent` / scheduled tasks (all `assistant.send`).

Differences:

- **Lark**: credentials never enter runtime. Model uses extension-gate declared tools (`proto.CommandGate.Tool`, arguments are command words); node applies `larkCheck`, then
  runs skill scripts locally, credentials only in node proxy. Direct shell commands can't obtain credentials or bypass gates.
- **Model / effort** selected in runtime (DSH Web GUI); model configuration doesn't select a specific model for these launchers. **Prewarming** unnecessary (persistent runtime).
- Closing stops only the current turn, leaving the chat in runtime. Changing between runtime and Claude / Codex requires a new chat; another launcher specified on send still goes to the original runtime (`assistantResumeLauncher`).
- Disconnected runtime (`dsh web` not running) returns `runtime_away` without sending anything.

DSH details (permission preset mapping, persistent `dsh web`): `docs/integrations/dsh.md` ("Assistant"); end-to-end `integrations/dsh/e2e/assistant.mjs`.

## Profile and avatar

- Persona tab top-right avatar opens `AssistantProfileView`: identity / machine, Online / Working, three "Up Next" items,
  proactive work (scheduled tasks, run history), knowing you (About Me, memory), settings (Skills, Run on, Working directory;
  next-message suggestions on a supporting hub, off by default and hidden when the field is absent; model in Settings › Model
  Configuration › Main chat, #1291), accessible data. Settings › Assistant opens the same page.
- Scheduled tasks: "Up Next" timeline (large times on the left, like Reminders), "Scheduled tasks" (daily / interval, natural rules "Every weekday at 09:00", "Every 30 minutes"; a daily rule's time is 24-hour in every language, like the next run under it and the web, #7499),
  "One-time follow-ups"; rows show icon, next run, nondefault execution ("claude-fast · Auto · Low effort", Allow Everything red), last result, switch; swipe delete, long-press Run now,
  recent runs. Shared editor: repeat (Once / Daily / Interval), prompt, execution (model, permission, effort), Continue original chat (toggle off for new chats each run),
  Run now, history.
- Task-created chats live on Scheduled tasks (#2838, same web #2824 rules, `AssistantTaskChats`): iOS / Mac Recent excludes them (except the open chat,
  which keeps a row; pinned unchanged). Each task shows up to 3 links like "Today 09:03". Identify by `run_session_id` / `last_session_id`
  and `/assistant/runs` `session_id`, excluding task `session_id` (continued originating chats are user-owned). History retains 200 runs; older chats match hub titles
  `MMDD | Scheduled | Task name` (mutual prefixes accepted for truncated names; Scheduled alone isn't enough, since model can classify user chats that way). Reread tasks / runs on sidebar appearance and chat-count changes.
- Avatar is SwiftUI (`AssistantAvatar`), not bitmap. Default since 2026-11-03 is **Mochi** (white waving dumpling in the App icon, icon colors independent of theme; `docs/apple/persona.md` ("Built-in drawing"));
  the alternatives below follow theme accent. Four earlier candidates (`-tab assistant -openAssistantPage avatars` compares):
  **Visor** (default before 2026-11-03, now optional: accent disc + dark mask, two glowing eyes, upper-right spark echoing App icon; working eyes scan side to side),
  **Circuit** (B2 selected from tech-style icon candidates 2026-10-31, made optional not default 11-01: on a dark accent circle, traces from three left pads
  flow into a two-eyed core, representing computer Agents converging in Persona; working signals flow along traces),
  Spark (App-icon spark in a dark circle, too similar to the icon and button-like small), Halo (broken HUD ring + glowing core, cool but cold, details blur at 28pt).
  Not beside messages (full-width assistant replies would lose a column), nor notifications (requires Notification Service Extension + communication notification, separate work).
- Since 2026-10-31 avatar / name can change (Settings › Appearance › Avatar, `docs/apple/persona.md`; avatar colors used only with "Match Avatar" theme). Visor is default, Circuit next and selectable. Both animate by top-bar state:
  idle blinks, thinking looks up with thought bubble, working Visor scans / Circuit signals flow along three traces, Needs you red breathing outer ring, offline gray.

## Android entry points

Android management lives in Settings › Assistant (`docs/android/android.md` ("Assistant settings")): Settings "Assistant › Persona", Persona title-menu "Assistant settings", top-right avatar, and drawer "Profile" all open it. Content: Run on (machine, working directory, machine switch; launcher / model in Model Configuration › Main chat, #1291), data location, knowing you (About Me, memory), timezone (phone default), accessible data; proactive work (scheduled tasks, follow-ups, run history) is separate, added here after integration.

Unlike iOS, Android can switch the assistant machine. Warn "Memory and chat history stay on the old computer and won't follow", and send `"main":"-"` in the same `PUT /api/v1/assistant` to clear main chat. hub doesn't change `main` on machine changes; without clearing, the App combines old `main` with the new machine and seeks nonexistent history.

## Tests

Running them is in `docs/operations/testing.md`; the scheduler's tests are in `server/internal/assistant/schedule_test.go`
(`TestNextRun`, `TestParseWhen`, `TestScheduleAcrossHubRestart`), the app's in `AssistantScheduleTests`, `AssistantRoutinesModelTests`
and the UI suite `AssistantProfileTests`, and the 2026-10-26 to 2026-10-30 measurements in `docs/archive/assistant/assistant-records.md`.

A user can ask main chat to cancel and archive an Agent stuck at a terminal confirmation. `agent_archive` with
`force: true` closes that blocked Agent and rejects or cancels its pending confirmations, without approving a tool
or plan. It preserves the transcript and refuses other busy states. Normal archive behavior is unchanged.

### Assistant permission defaults

Non-guest assistant conversations start in `bypassPermissions` when the manager has no configured default. Main chats, leader conversations and the assistant's own scheduled-task chats use this default; ordinary Agents dispatched with `task_plan` keep their existing task permission selection. `default_permission_mode` in the manager settings overrides it for new conversations and stopped Claude Code resumes without an explicit conversation choice. A conversation or task with an explicit mode keeps that choice, a live process is not interrupted by a default change, non-Claude launchers retain their legacy resume precedence, and guest tool restrictions remain unchanged. Resumed turns with no persisted selection also use bypass, including `schedule_routine` and `schedule_followup` turns.

The command gate honors bypass for classified reads and ordinary writes without creating a tool permission card or persisting an Always grant. It still confirms outbound sends as the user (messages, replies, comments and mail), deletion and writes it cannot classify. It extracts individual calls from compound commands when possible; all must be classified as reads or ordinary writes to bypass confirmation. Proxy-authenticated writes must be standalone, parseable calls so credentials remain isolated. The sent-as-user ledger records `let_through.kind: "permission_mode"` for a proxied call allowed by bypass. Credential guards, explicit deny rules and the health space's separate confirmation rules still apply. Ordinary Agent sessions retain their existing permission behavior.

Bypass controls tool execution, not authorization for an action. The assistant must use `ask_user` before production writes, external sends, deletion or spending unless the user has already authorized that exact action. These questions remain pending until the user answers; bypass does not answer them or make an irreversible recommendation take effect at a deadline.


### Main conversation execution on the web

The welcome and main conversation headers, and Settings › Assistant's **Runs on** group, read
`GET /api/v1/assistant?view=main-runtime`, with the same manager selection and access as the ordinary assistant view.
Its `machine_id` and the optional `main_machine_id` in the ordinary view are routing identities. The main route is kept separately from the default for new conversations.
Execution location is reported separately: a native process uses its execution environment's hostname; a deployment
can explicitly name its container via `PERSONA_EXECUTION_CONTAINER` on that node. The hostname alone does not prove
the presence of a container. An external runtime can opt in with `caps.execution` and answer
`session.execution {session_id}` with `{state, location?: {host?, container?}}` for that exact session. The connecting
node is never substituted for the runtime's execution location. Older nodes and runtimes can leave the location
unknown. A stopped or offline main can show its last observed location; a missing observation remains unknown.

The header line is for everyday people (super rules 0 and 4): the product's name for the conversation, **Main chat**
(`主对话`, `メインチャット`), as the sidebar and Settings call it, and its state in plain words: "Main chat · Running",
"Main chat · Offline", "Main chat · Stopped" or "Main chat · Starting…". Where and with what it runs (the execution
host or container, a proxy, Claude Code / Codex) is engineering detail, so it is not on that screen:
Settings › Assistant's **Runs on** group lists it under the computer, as **Main chat runs in** (the container or host;
"Last ran on <location>" while stopped or offline; "Via <proxy>" for a proxy without a location, never named as the
location) and **Main chat runs with** (the harness). What is not known is left out rather than reported as missing: no
location, no row for it. When nothing about the main chat's execution is known (an older hub without the view, a failed
read, a report for another conversation or routed through another node, the `unknown` state) the header line is not
drawn at all and Settings adds no row. The line used to read "Main conversation · Runtime not reported" to everyday
users, and named the host, container and harness when they were known (web usability audit 2026-11-14, item 80;
`web/src/lib/main-runtime.ts`, `web/src/views/assistant/MainRuntimeBadge.tsx`,
`web/src/views/settings/AssistantSettings.tsx`).


### Hiding ambient Agent sessions

For people using Agents with noisy workspace trees, `agents.hidden_dirs` holds reversible per-computer Agent
folder rules, shared across runtimes: the parallel list to `agents.blocked_claude_dirs`, with the same pattern syntax
and get / add / remove. Each rule blocks (the default for a new rule: that computer stops collecting the sessions, so
nothing of them reaches Persona, #10053) or hides (nothing stops being collected). Rules are kept with each computer
in the devices layer, live in advanced Agent settings and default to empty.
For a hide rule, and for a block rule on a node that does not block yet, the manager retains all sessions but
excludes matched ambient sessions from Assistant observations and reminders. Open supervised task agents remain visible, preserving the supervisor's completion and approval
flow; after supervision ends, the rule applies again. See `docs/protocol/protocol.md` ("Agent directory visibility")
for matching, persistence, app inspection and the confirmed `persona_settings` contract.

## Conversation Topics

Conversation Topics gives an Assistant conversation a review of what was discussed, decided and still needs action. The manager owns organization and all shared state: `assistant_conversation_topic_boards` holds the logical conversation's goal, optimistic version, public history watermark and generation fence, freshness and stable failure code; `assistant_conversation_topics` holds at most 30 live source-anchored topics (owner deletion tombstones stay persisted without consuming live capacity). Conversation deletion cascades through both tables. The hub remains a transport boundary.

Automatic topic organization after a settled turn is off by default. Set `assistant.conversation_topics_auto` to `true` to schedule one idempotent pass per logical conversation, with one trailing pass if content or an owner write arrives meanwhile. The owner can view, edit and refresh the board with either setting, and briefings can read already stored eligible progress. Raw `session.items` marks an existing board stale before other consumers filter the items. The worker reads incremental logical history after its public sequence; when a generation changes, it checks whether the covered anchor item is still intact before resetting, and cold-start passes on very long conversations start from a bounded recent window instead of sequence 0. When automatic organization merges duplicates (`removed_topic_ids`) or reaches the 30 live-topic cap, obsolete automatic topics are pruned transactionally (preferring omitted/oldest `resolved` rows first) without touching `user_override` rows or tombstones. Partial pages and clipped input remain `incomplete`, failures remain `error`, and greetings or silent supervision create no empty board. The background prompt is never injected into `<persona-context>`.

The three states are `needs_action`, `handed_off` and `resolved`. A resolution is required for the last. Handoff requires an existing valid to-do or live destination-transcript evidence for the original `conversation_send`; queued, Later, deferred and in-doubt sends are not handed off. The read reuses the canonical to-do projection. Owner writes are synchronous and authoritative: `user_override` and `deleted_at` are checked in the merge and again in PostgreSQL, inside the same expected-version transaction as the board and topic changes. A late model write cannot replace a correction or revive a tombstone.

The four routes and the one-second-coalesced `conversation_topics` invalidation are in `docs/protocol/protocol.md`. Older managers and unready stores are explicitly unavailable, not empty. Source links are projected only after exact public-item validation. For conversation-list discovery (#18847 Phase 2, #22180), `GET /api/v1/assistant` attaches an optional `topic_summary` (`needs_action`, `handed_off`, `resolved`, `total`, `freshness`, `version`) in one batched database read only when a durable board exists for the non-deleted logical conversation in that machine and space; conversations without a board, extension-role reads, and unavailable stores omit `topic_summary` rather than fabricating zero counts. `GET /api/v1/assistant?topics=needs_action` filters to conversations with `needs_action > 0` and fails closed with 503 when topic summaries are unavailable. The separate `assistant.conversation_topics_context` setting controls whether open topics appear in turn context and compaction recovery.

Fresh progress is an additive informational sidecar, not topic or to-do lifecycle authority. The same organizer call may attach bounded `changed` / `why` / conversation-only `next` text with exact new-history evidence IDs; linked to-dos instead carry canonical Journey next-action, active-blocker and bounded milestone facts. `assistant_conversation_topic_progress` stores latest and last-briefed semantic fingerprints plus the bounded payload. Hashes exclude prose wording, board versions, display ages and retries; owner edits and tombstones delete pending progress, and history/reopen fences prevent old completion evidence from becoming fresh. Only live, automatic, unbriefed rows on the current fresh or incomplete board generation enter the existing morning/evening facts, feed, card and deterministic fallback, and successful feed persistence acknowledges the exact fingerprint. Stale and error boards remain ineligible. Incomplete coverage remains `incomplete` for coverage and archive decisions; admitting its source-valid informational rows does not weaken the exact evidence, generation, todo or reopen fences. No immediate topic-message push, scheduler, reconcile decision or lifecycle write is added.

## Durable assistant history (#11936)

For people using Assistant, history remains available from the manager's database when a runtime is away. The
manager stores normalized messages from main, supervisor and side assistant conversations, archived conversations
included. Ordinary coding-Agent sessions are not enrolled: their project transcripts need a separate retention,
access and quota decision. Runtime kind does not decide enrollment.

Database-first history is enabled when the `assistant.history` setting is absent. The full-role advanced endpoint
`GET /api/v1/assistant/history` reports its effective `enabled` value and aggregate `stats`; PUT with
`{"enabled":false}` is the rollback switch, and `{"enabled":true}` resumes collection and catch-up. This setting
changes neither a launcher nor a model. An in-flight ingestion transaction may finish during rollback; later pages
check the setting again. Rollback retains the tables and original runtime files; it never removes runtime history.

The manager pulls unfolded pages after a durable source cursor, woken by session revisions and item notifications,
without subscribing to every chat or requiring an open app. Each sweep reads at most eight pages of a conversation;
the next sweep continues a long import. A periodic source probe also detects rewrites with unchanged byte counts.
Notifications are only hints: replaying an old notification cannot restore an abandoned generation. Covered ranges,
the known source end and item completeness are distinct; a page answering a cursor past the source's end records
that end, never the cursor. Missing older ranges fall back to the runtime; a cached
offline page says `partial` when coverage or freshness is uncertain. Durable fallback pages served while the machine
is offline or after a source read fails also carry `fallback`, which the web client uses to show **Not live**. A fresh
page can carry `partial` alone because of truncated content, lazy images, or missing older ranges. Source failures
never manufacture complete empty history. The disposable text-search index can be rebuilt without deleting durable messages.
A node/runtime that omits the protocol's history-generation token keeps the runtime read path; the manager does not
invent durable coverage that could mix a rewritten transcript with an older one. It can be indexed once its
normalized source contract is available. This is a source-data compatibility fallback, not an engine-kind restriction.

**What the copy reaches (#28304).** The sweep copies a conversation while its computer lists it, and a read of one
with no copy yet imports it, under the same source IDs. A computer lists a quiet conversation for only a week (at most
100 of them), and Claude Code deletes a transcript left unchanged for `cleanupPeriodDays` (30 days by default) when
it starts. So the sweep also reads each computer's assistant history scan (`sessions.history` with `assistant: true`,
every transcript in the assistant's own directories) at most once an hour and copies the conversations found there
that the computer no longer lists: the longest quiet first, four a sweep, each through the same bounded pages, and
none while durable reads are held back. The manager judges each as it judges a listed conversation, so a coding
Agent's session is never copied; the health space's conversations are copied only while listed
(`server/internal/assistant/durablehistory/quiet.go`). Readers therefore reach what is still on the assistant's
computers plus the durable copy: everything stored since durable history began on 2026-11-20 and every assistant
conversation still on a computer's disk when the sweep reaches it. A transcript deleted before that is lost.
`assistant.conversations` and `assistant.messages` also find a conversation of the manager's origin book, in no
space, whose only remaining source is the copy, and read it from there (`conversationhistory.Keeper`).

Historical reads and main handoffs prefer covered database content. Handoffs retain the source engine's stored
compaction summary and bounded recent complete messages; no model is called to populate this store. An incomplete
cached window or handoff tries the source first; a source failure retains available data marked `partial`.
Handoffs require both covered history and a verified summary checkpoint before bypassing an available source. Strict source
exports and user-input position projections still use the runtime. A stale source revision is checked before old
coverage is reused. Database failures retain the runtime read path.

A page asked for by `turns` costs what its turns hold, not what is stored behind them (#39833): the row limit (2,000, or
10,000 for a background-folded read) only caps how far back the turns may reach. `logread.WithTurnWindow` tells the
store how many page prompts the reader keeps, and `logread.ReadBatches` reads batches of 64, 128, then 256 rows from the
newest end until those prompts and one older line are loaded. The older line proves that there is more to page to. A
store that ignores the hint returns more rows and the same page. A logical conversation takes each segment's page as
durable history built it (`durablehistory.WithPageTaker`) instead of decoding the JSON the same process has just
encoded; the items are shared, so a reader copies one before changing it.

A conversation being written is always a revision behind in the database, so its reads go to the source. Such a read
waits at most 300 ms (`historyStoreWait`) for its page to be stored; a slower store (which may read cut items whole
from the node, one by one) finishes after the answer, one store per conversation at a time, and a page arriving while
one runs is left to the sweep (#19306: an 80 MB transcript's newest page used to wait 10–30 s for its own store, past
the hub's 30 s deadline).
Identical page requests in flight share one source read and one decode (`historySharedRead`,
`server/internal/assistant/histguard`), bounded and detached from the reader that started it; each reader gets its own
copy of the items and still stops at its own deadline, and one conversation has at most two distinct source page reads
in flight. When durable reads run out of their bound three times within a minute, the background page stores and the
history sweep wait 30 s, doubling up to 5 minutes while the timeouts go on (#23433): they would add writes to a database
already too slow for its readers. A page or checkpoint equal to the stored one is not
written again. A page read whose client went away is logged by the hub as 499, not as its own 502.

Each stored item has a 64 KiB serialized JSON limit enforced in the application and database. Raw JSON bytes retain
tool parameters and output, including escaped NUL. Larger tools/attachments or nested metadata keep bounded
previews, provenance and a source item reference marked incomplete. Lazy attachments and runtime-truncated text
are also incomplete; a reference is not a promise of offline access. The existing full-item/image routes recover
source content when available. Complete stored copies cannot be downgraded by replaying a preview.

`stats.conversations` counts stored runtime histories, `items` counts distinct source item IDs within them,
`payload_bytes` counts stored normalized-item JSON bytes, `summary_bytes` counts source compaction-summary bytes,
and `incomplete` counts item references whose complete content is not stored. These are not tokens, physical
database size, WAL or backups. Logical conversations add several runtime segments.
Deleting an assistant conversation deletes its message rows, coverage, compaction summary and references in the
same transaction as its deletion marker. Concurrent or late ingestion cannot recreate deleted content, and a read
that overlaps deletion discards its response before returning it.

## Logical assistant conversations

A conversation keeps its public machine/session identity, task origins and supervision role while its execution
moves between engines or computers. When the active segment runs on a different physical computer than the logical
`machine_id`, the session projection sets the optional sparse field `execution_machine_id` to that active segment's
computer while leaving `machine_id` and `session_id` unchanged for routing, URLs, A2A and permissions (omitted when
running on `machine_id`). Clients display `execution_machine_id || machine_id` as the active computer in conversation
lists, chat headers, session info and the model/computer switcher. The manager stores physical segments, source generations and frozen physical line ranges in
Postgres. Integer transcript cursors compose those ranges; only later segments namespace item IDs. Reads, full/image
references, live events, subscriptions, reconnect backlog, inventory and the derived search index use that same
logical projection. Retired tails remain physical history and never shift later offsets.
A source that renumbers its lines under a new history (agy, when a turn's export replaces its live steps) can leave
a reader's cursor past its end. The projection reads the source's answer to that cursor as an empty span at the
source's end, so the page, live event or reconnect backlog still reaches the reader with the conversation's new
history, and readers, the search index included, start over instead of failing. The search index also starts over
after a read that the history moved under on every try (#14354).

When configured device entries for one computer are absorbed into another entry, authenticated callbacks resolve
through the current physical fleet aliases. Durable segment/history keys and the public conversation identity stay
unchanged. Conflicting roots fail closed; absorbed aliases cannot reveal private segments or bypass deletion markers.
Provider scopes still compare physical computers, independently of retained public transport identities.

The explicit `assistant_segments` operation is separate from ordinary model picks. It prepares an empty execution
session, freezes the source, and activates the target through a database epoch comparison. Pending approvals or active
work make a switch retryably busy. Permission mode carries over; unknown engines and unsupported supervision policy
are refused before preparation. The first queued input carries policy and handoff together, with the original client
message ID. Source compaction summaries take priority; the fallback uses the manager's existing model chain and waits
through provider pauses. When knowledge processing has no usable model (`model_unavailable`), retrying cannot help, so
the switch goes ahead without a new summary: the recent turns and any earlier summary carry over, marked partial.
Bounded or incomplete history is marked partial.

An idle target can take a permission or effort change before its first message (#39295). The manager applies the
change to that segment under the execution lease. The source stays recoverable until the target accepts its first
turn or the owner explicitly switches again. In the latter case the manager confirms the unused target and starts
the next switch in one transaction, retaining the handoff for the next preparation. The new request names only
the current epoch as usual. The manager supplies the previous operation ID internally and checks it under the
conversation lock. Queued or unresolved input, pending approvals and active execution still block a new switch.
Batch operations keep their own settlement rules below.

A definite first-turn refusal restores the source at a
new epoch, invalidates the abandoned target's history projection and releases the unsent queue there; an ambiguous
start/send requires a positive receipt and is never blindly
repeated. Retired callers lose manager tool authority immediately. Physical approval/timer work must settle before
activation; the node's retirement latch prevents recovery and idle-compaction work on that segment. Closure is retried
when offline nodes reconnect. Deleting a conversation cascades through segment history and queue content, retaining
only deletion markers and minimal offline closure identities.

Each manager advances at most four conversations at a time, rotating across the remaining work on later sweeps.
Preparation and receipt calls run after Postgres releases its connection. The durable start claim and operation ID
prevent duplicate starts, and mapping the candidate rechecks the current operation and epoch under the row lock.
If a cancellation or deletion wins during a node call, the sweep uses the saved candidate identity to close the
unused session.

`conversations_switch` and `POST /api/v1/assistant/conversation-switches` coordinate an explicit set of these logical
switches without adding another engine protocol. The settings-backed batch stores each conversation's before-image,
target, expected epoch and operation ID before starting anything. Busy items wait for their current turn and pending
work; no interrupt or synthetic message completes a batch. When an activated batch item has no durable input pending,
the coordinator accepts the completed switch immediately and keeps its handoff for the conversation's next input
(#14488): that input goes through the queue, which attaches the handoff once, so the target still learns what went
before. If real input is pending, the first-turn acceptance/refusal rules above remain unchanged. A first-turn batch
(`first_turn`, the ones the usage-limit fallback makes, `docs/assistant/agent-work.md` "Usage limits: a backup
launcher") is never accepted idle: its activated items wait for their next input, which carries the handoff, and that
input's acceptance or refusal settles them. A late preparation failure cannot return an activated operation to
`in_doubt`; reconciliation continues from the activated state. The existing history loop and session-list changes wake
queued items after a restart.

The handoff summary never holds a switch up: `logicalSwitchHandoff` prefers the source engine's own compaction summary
(Antigravity `CHECKPOINT.content`, Claude Code and Codex transcript compaction summaries, and the durable history
summary, each capped at 24 KiB of valid UTF-8 through the shared `textfmt.HandoffSummaryMaxBytes` ceiling) before
falling back to `summarizeLogicalHandoff`, which makes one call to the knowledge-processing model within `logicalSummaryTimeout`
(60 seconds). When that model is paused, not set up, fails, returns nothing or does not answer in time, the switch goes
on at once with the recent turns, the earlier summary if any, and the handoff marked partial, so the new session is told
some history is missing. Handoff batch items expose optional `summary_source` (`runtime`, `persisted`, `model`,
`previous`, or `none`) and `summary_fallback` (non-empty when fallback degradation occurred) once handoff preparation
completes. Waiting out a paused model used to keep switches
`preparing` for hours while their conversations refused every message. The summary prompt names open or in-flight work,
unresolved decisions or waits, tool evidence and key file references. Before the handoff is persisted or rendered, `boundLogicalHandoff` and `renderLogicalHandoff` strip any nested or
escaped `<persona-context>`, `<persona-view-errors>`, and `<system-reminder>` blocks (preventing recursive snowball
growth or duplication with live snapshots, Conversation Topics, and `RecoveryOnly` compaction recovery across repeated
rotations) and enforce UTF-8 safe byte ceilings: at most 24 KiB for the summary, 1,200 bytes per recent turn,
6,000 bytes across recent turns, and a whole rendered `<persona-context>` block ceiling sized to hold those
components plus open to-dos, execution metadata and the localized template (about 36 KiB), without ever
truncating the user's message. The node transcript reader and durable-summary writer apply the same 24 KiB summary
ceiling before this bounding, so no earlier rune-only 12,000-character gate remains on the summary path; the separate
recent-message budget still clips each turn, not the summary. Any truncation keeps valid UTF-8, appends the trailing
ellipsis, and marks the handoff partial.

A switch that has not activated its target (`preparing`, `prepared`, or a preparation whose receipt stays unknown,
`in_doubt` at the expected epoch) is bounded (#15317). Its retries keep the latest failure on the operation; 5 minutes
after the operation started (`logicalSwitchPrepareLimit`, counted from its creation, so retries and restarts do not
extend it) the sweep rejects it through the ordinary `rejected` outcome, and writes one notice into the main
conversation (and into the switched conversation when that is another one) saying the switch was rolled back and the
conversation takes messages again (`logicalSwitchExpiredNotice`). Non-timeout deterministic rejections — preparation
refused/unavailable (`ResolveConversationPreparation` with `"rejected"`) and terminal first-turn delivery rejections —
write one equivalent idempotent notice per operation (`logicalSwitchRejectedNotice`) so failed switches never stay silent. Thirty minutes, the earlier limit, let a stuck switch
keep a conversation unreachable with nobody told. The source stays active at the same epoch, a
prepared target is abandoned and closed, the source's node is told it is not retired, and a batch item waiting on it
becomes `refused` with a reason naming the phase and the last error. The cancel shares the conversation's row lock and
epoch fence with activation, so an activation that wins is left alone. Activated switches, first-turn delivery and
ambiguous input delivery are never timed out.

The batch response distinguishes queued, switching, switched and refused items; one refusal does not cancel independent
items. Each report also carries read-only `settled` (`true` once no item is `ready`, `queued` or `switching`) and an
optional `note`, and each non-preview item exposes read-only `phase` projected from the underlying switch operation
(`preparing`, `prepared`, `active`, `accepted`, `rejected`, `in_doubt`, or `accepted`/`rejected` for synchronously
settled items). A forward request with `fresh_segment: true` explicitly selects the handoff path even when every execution
dimension is unchanged, including on `agy`. It prepares an empty new segment under the same public conversation. An
explicit request during a running turn queues until the turn ends. If the conversation requests its own rotation,
it should finish the turn after reporting that the switch is queued. The batch checks again before starting the
handoff. An offline source with no pending interaction or switch is allowed because the new segment does not depend on
the old process. Starting work, a blocked turn, background work, queued input, running compaction, a pending interaction
or switch and an unknown state still return `refused`, with `code` naming the precise reason (`needs_you`,
`pending_switch`, `unknown`, `blocked` or `state_unavailable`; `busy` is reserved for durable database contention). Automatic rotations remain idle-only.
The per-item intent is durable, so `restore_batch_id` also makes a real handoff segment toward the saved before-image
rather than turning a same-execution restore into an in-place pick. Omitting `fresh_segment` preserves the ordinary
classifier and queue behavior.

#### Automatic idle fresh-segment rotation

Owners can opt into automatic new sections for long-running main and active direction lead chats in Web settings.
Operators can supply values in `assistant.auto_fresh_segment` in `manager.json` (`docs/operations/config.md`). The feature
defaults to off. It uses `conversations_switch` and `logical_switch` to open a new physical segment in the same logical
conversation, which keeps supervision ownership, deep links, and history.

A conversation must be idle and have no active or starting turn, compaction, terminal pane, queued or pending input,
interaction card, or switch. The manager must be active, segment switching enabled, and the launcher usable. At least one
threshold must be reached. The manager checks recent compactions, the active segment's history position (default 1,000),
and reported tokens when configured (default 0). After a task ends, the shorter idle window applies to the compaction and
token checks. History positions can exceed the 500-item probe page. Operators can scope eligible targets by role (`include_main`,
`include_leaders`), restrict to an explicit allowlist (`session_ids`), or always exclude specific conversations
(`exclude_session_ids`, taking highest precedence). Completed rotations enforce `cooldown_minutes`; refused or failed
attempts leave the original segment active without blocking subsequent messages and back off exponentially from
`failure_cooldown_minutes` (honoring persisted settled `AutoFresh` batches across manager restarts). When preparing a
cross-segment handoff, any open to-dos owned by or linked to that conversation/direction are also appended as a concise
pointer list (ID, status, title, and blocker when present), strictly bounded to `<= 2048` valid UTF-8 bytes with an
explicit omitted count when truncated and omitted entirely when no open to-dos exist.
`restore_batch_id` creates a new, itself-restorable batch toward the original per-conversation settings rather
than a global default. It only includes completed items whose current epoch and execution still match that batch's
target. An item still `switching` whose operation has not activated is restored by cancelling that operation instead:
only while the conversation is at the item's expected epoch, on its saved before-image, with the operation's source
still active. The restore item (`cancel`) is saved with its batch before the cancel runs, so a restart finishes it
once; the restore batch reports it `switched` with a reason, the original item becomes `refused`, and nothing
is prepared. If the switch activates first (or while the MCP confirmation is open), the item is refused and the switch
finishes; restore it again afterwards. The usage-limit fallback's automatic restore does not cancel. A
conversation changed independently is reported and left alone. Empty requested model/effort retain launcher-
default behavior, while a saved empty permission mode restores explicit `default` instead of inheriting the fallback.
Preview creates neither state nor a phone confirmation; MCP execution uses one existing whole-batch outbound
confirmation and the caller's space-scoped conversation lookup. Full-role HTTP routes and batch status are documented in
[../protocol/protocol.md](../protocol/protocol.md).

`GET/PUT /api/v1/assistant/segments` controls **new switches**, enabled by default. Disabling it keeps segment routing,
reads and recovery running. A manager binary from before segment routing is **not a safe downgrade after a switch**:
it could resume the retired first segment and fork the conversation. Roll back with a segment-aware manager and the
switch setting disabled. The phase-1 history-read setting does not disable logical routing.

Logical-segment queue retention: an accepted input keeps its client ID, SHA-256
content digest, delivery state and ordering metadata; its duplicate payload and
transport provenance are removed after the receipt commits. A rejected first
input that rollback requeues keeps its payload until the restored source accepts
it. Ambiguous deliveries retain their content for positive-receipt reconciliation.
Terminal switch records discard their handoff summary, except the one an idle
acceptance keeps until the conversation's next input is accepted, or a later
switch is. Deleting the logical chat
cascades to receipts, segments, inputs and switch context. Physical device aliases
are locked together during first adoption, preventing concurrent managers from
creating two logical roots for the same physical chat.

## Idle cache keepalive (#12786)

Idle cache keepalive is managed automatically and has no Web settings controls. Only the main
conversation and ids registered in `assistant.leaders` may refresh a provider
cache. Background supervision, ordinary conversations, workers and subagents are
excluded. Native Claude-family launchers are supported; Codex and other runtimes
are not supported yet. The default interval is 55 minutes (1–55), with at most 24
consecutive requests (1–144). Genuine input resets the count.

The node resolves the launcher's original endpoint using its existing configuration
resolution, then places a loopback `ANTHROPIC_BASE_URL` in that process's environment
and final settings env. Policy or launcher settings that override it simply bypass
the proxy and cannot produce refreshes. A Persona-managed launcher's `personad launch`
puts the provider's own `ANTHROPIC_BASE_URL` back into the process environment, so on
such a launcher only the settings env names the proxy; check the start's settings file
(`launcher-settings/assistant-compact-<id>.json`) or the node's loopback listeners, not
the process environment, to see whether a conversation is proxied.

The proxy is mounted only when a process starts, so the role must come with whatever
starts it. The manager attests it on every send it makes into an existing conversation
(`assistant.send`, `session.send`, `session.send_once`, A2A delivery): the owner's
messages, relays, a leader's supervision digests and Inbox continuations alike. Any
value a caller put there is replaced. A cold compaction restart reads the current role
from `assistant.model`. A process started without the role (by an older manager)
runs unproxied until its next start. The manager reads a node's retained inventory to
revoke ids that are no longer root assistant conversations; a node never sets
`Session.Assistant` in its own rows (only the hub's decorated list does), so the row is
judged by its directory, as agent naming does (#13879). Ordinary API requests and streamed replies
are forwarded without changing payload bytes. Provider errors are returned as-is;
transport failures return a generic 502 without logging upstream error text.

Only a successful request with a reported cache read/write and exclusively one-hour
cache declarations can be retained. Claude Code declares a one-hour cache only for a
subscriber or with `ENABLE_PROMPT_CACHING_1H`; on an API key or a gateway it sends a
bare five-minute `{"type":"ephemeral"}`. A start that mounts the proxy therefore also
sets `ENABLE_PROMPT_CACHING_1H=1` in its settings env; other starts keep the CLI's
default. The proxy asks the provider for identity encoding on `/messages`, since a
compressed event stream would hide `message_start` from the response tap. Mixed TTL requests
are skipped to avoid rewriting an expired five-minute history behind a cache hit on
the system prefix.
The provider response's message id must also appear on the CLI's root `message_start`;
a child Agent's `parent_tool_use_id` never confirms a snapshot. This prevents warming
an inherited subagent request. Request bodies and necessary headers stay in memory,
never in a transcript or log. Idle CLI release does not discard the snapshot; explicit
close, archive, compaction, role removal, or changed model/launcher does. Before
refreshing, the node rechecks the manager's current role, policy and execution.
Missing authorization stops refreshes. Compaction requires a subsequent genuine input
to rearm capture. A restarted node starts empty.

Refreshes replay the captured bytes with only top-level `max_tokens` and `stream`
changed, preserving whitespace and every tools/system/messages/thinking/cache_control
byte. No prompt is sent to the CLI, no output is executed, and no conversation,
notification or supervision event is emitted. Disabled or adaptive thinking uses
`max_tokens: 1`. Manual thinking keeps the exact budget and uses `budget_tokens + 1`:
a 32,768-token budget can therefore spend up to **32,769 output tokens per refresh**,
or **786,456 across 24 refreshes**. This is an upper bound, not an observed charge.
Unknown or unsupported request shapes are skipped. No retry is made after a refresh
error or a response without a positive cache read; a genuine request must rearm it.

Refresh requests carry `X-Persona-Request-Kind: cache-keepalive`. The node log contains
only `cache_keepalive`, session id, UTC time, and cache-read/cache-creation/output token
counts. The TTL clock starts at provider request start. Expired snapshots are never
refreshed. Linux fake-upstream tests prove transport and isolation; actual provider
cache hits require post-deployment gateway usage evidence and are not inferred from
those tests.

Provider references: [prompt caching](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)
and [manual thinking constraints](https://platform.claude.com/docs/en/build-with-claude/extended-thinking).

## Scoped Agent communication grants

Who this serves: owners delegating an ongoing conversation to one coding Agent. The built-in
`assistant.agent_communication` setting defaults to **false**. Enabling it does not create a grant.

A standing message grant may carry `messages.delegation`: exact `machine_id` and `session_id`, optional
`todo_id`, nonempty exact `recipients`, a one-sentence `topic`, `expires_at` within the next 24 hours,
`allow_groups` and `allow_everyone` (both false by default). The message scope supplies `channel`,
`identity` (`user` or `bot`), `scenario: assistant_message` and the reserved legacy `target: agent_communication`.
That non-`oc_` value is rejected by older builds, which would otherwise interpret an empty target as every chat in
the channel; it is not a destination. Recipients come only from `delegation.recipients`. A recipient may be an
exact conversation id or a connector-verified user id. For a user id, the send tool still matches the original
identifier against the grant and may use only the unique canonical direct conversation returned by the same
read-only prepare call; group aliases and conflicting or unverified redirects are rejected. Audit target metadata
records both the actual chat and the original recipient. The outer grant
allows only reversible `send`, with no computer/directory actions or unverified conditions. Existing grant IDs
cannot be edited; changed scope receives a new ID and requires another owner approval.

Only the main conversation may propose the complete scope through `persona_settings`. Alternatively,
`agent_send.communication_scope` creates a durable phone permission card for that exact Agent and returns
`pending_owner_approval` without dispatching. After the owner confirms, retry `agent_send` without the scope,
optionally naming `communication_authorization_id`. An Agent cannot approve that card or issue itself a grant.

`agent_communication` lists the caller's active grants, sends a scoped message, or reads the newest page of
messages since approval. The authenticated caller supplies its identity; arguments cannot impersonate another
session. Every operation checks the default-off switch, grant existence, exact session, deadline, recipient
and optional task completion. When `todo_id` is present, the exact session must still be actively attached to that
same task; detaching or reassigning the Agent ends usability even if the task remains open. Unknown grants,
revocation, expiry and out-of-scope recipients fail with a reason;
there is no fallback to per-message confirmation. Reads verify the destination, strip quoted history and other
chat metadata, and recheck revocation and current conversation privacy policy before returning data. Groups and everyone mentions need explicit permission; unknown chat types fail closed.

Sending uses the existing identity-aware connector prepare/send protocol, visibility and privacy checks,
idempotency claim and durable sent-as-user audit. Every attempt is recorded before transport, with authorization,
Agent, recipient, identity, content and outcome; database time records when it happened. Audit failure prevents
delivery. Authorization is rechecked after audit persistence immediately before transport, and after visibility
queries immediately before returning read results. Final authorization checks and delivery serialize with revocation. The topic describes the owner's
purpose; it is not a semantic classifier or a guarantee that arbitrary model text stays on topic. The grant
exposes only message sending and reading, never spending, deletion or approval actions.

Web Settings reuses Outward messages and Standing authorizations. Task details expose matching grants under
Agent communication; an Agent's Session info exposes grants for its exact manager, computer and session. The
scope lists recipients, topic, identity, deadline and group/everyone permission, with the existing confirmation
before revocation. The switch stays off until the owner confirms and the effective setting is read back. The existing phone permission card confirms the complete scope. Other native settings
surfaces do not yet have the new toggle or scope panel; the phone can still answer the existing approval card.
Tests use fake recipients and transports; local test evidence does not establish deployed delivery.

## Space conversation registration and backfill internals

These detailed design notes live here while the assistant root package is held line-flat; the code keeps short behavior comments beside the implementation.

### `server/internal/assistant/conversation_space.go`

#### noteConversationSpaces

noteConversationSpaces notes rows (each a conversation's computer, session and space): in the store, and once
written in the book. One noted already as it is now, or in a space other than the assistant's own, is not written
again. A failed write is tried again with the next list; a space it noted is known all the same, since that only
hides. A conversation named in two spaces is noted in the stricter (the store takes the first of them).

#### adoptSpaceConversations

adoptSpaceConversations adopts rows whose durable history is known. historySync retries rows whose first page has
not arrived; the database makes repeated and concurrent adoption idempotent.

#### listedSpace

listedSpace is the space of assistant conversation c as a computer lists it (its own space or its directory's, a
directory inside a space counting as the space: runSpace), and false for a row that is no conversation of this
manager's assistant, or a deleted one's.

#### isAssistantSpaceMachine

isAssistantSpaceMachine reports whether machine is one of the computers the assistant runs or ran on
(spaceBackfillMachines).

#### spaceMachineAllowed

spaceMachineAllowed reports whether machine may tell a non-strict space (such as the assistant's default space "")
for conversation id: one of the assistant's own computers (spaceBackfillMachines), or the computer recorded when
the manager started id (originByStart). Another computer may only tell a strict/hidden space, so an unrelated
computer cannot un-hide a never-noted chat by listing an assistant row under its id (#12216).

#### conversationSpacesListed

conversationSpacesListed notes the space of each assistant conversation in machine's list (SessionsChanged). A space
other than the assistant's own is known at once; the store is written off the list's way (writeListedSpaces), so a store that does not answer
holds up no list: while it is written, a conversation listed is told by the list. Only the assistant's own computers
(spaceBackfillMachines) and the computer recorded when a conversation started (originByStart) may note a non-strict
space; any other computer's row is accepted only when its space has the strictest policy (which only hides).

#### writeListedSpaces

writeListedSpaces notes what the lists left to write (conversationSpacesListed), one write at a time, until none is
left.

#### notedSpaces

notedSpaces are the spaces noted of conversations ids, by session id: from the book, and those it has not seen read
from the store in one query. One noted nowhere is left out, and so are those the store could not be read for.

#### conversationSpaces

conversationSpaces are the spaces of the conversations ids a to-do or a feed names ("" the assistant's own, as for
no conversation), each told once: a task leader's agent (task_leader.go, whose workers' to-dos it opens and
supervises) as its run's (leaderSpace); an assistant conversation as the manager noted it (from its book, and one
read of the store for those it has not seen), which is what its computer listed or what it was started in, so the
computer is not asked; one never noted as the assistant's computer lists it (one call for all those), or, when that
list cannot be read, as the computer answers for each, else as the computer its origin record names lists it (one
call a computer: the Lark agent's, the Inbox AI twin's); the main conversation as the computer it is routed to lists
it (Settings.mainRouteMachine: one kept on the assistant's former computer); else as the record of its deletion
keeps it (one read for all). A row listed under the id tells it only as the assistant's conversation (isAssistantRow,
as a note is taken: listedSpace) or as one in a space (which only hides): a session started under the id
in a terminal is not the chat the id names. One none of them tells (quiet since before its space was noted, the
store unreadable) is not told.

#### deletedConversationsOf

deletedConversationsOf are the records of machine's conversations ids that were deleted, by id: in one read where the
store can, else one at a time. An unreadable one is left out.

#### file header

The space each of the assistant's conversations is in, as the manager noted it (#10941, docs/extensions/extensions.md
"Never shown to extensions"): what keeps the health space's words from an extension (todo_scope.go, assistant/feed)
tells a conversation by its space, and a computer lists a quiet assistant conversation only for a week and only its
100 newest, and nothing before it is back after a restart. So the space is noted when the manager starts a
conversation (startConversationOn) and whenever a computer lists one (SessionsChanged), kept in the store
(db.NoteConversationSpaces), and read when no computer lists it (conversationSpaces). A conversation noted in the
space other than the assistant's own stays there. One a to-do names that was quiet since before spaces were noted is listed again for it to
be noted (conversation_space_backfill.go); one never noted is still not told (its transcript gone): the rule fails
closed for it.


### `server/internal/assistant/conversation_space_backfill.go`

#### spaceBackfillScanSoon

spaceBackfillScanSoon has the to-dos read for the backfill (spaceBackfillScan) on their own, once a run of the
manager, and again spaceBackfillRescan after a read that failed: the read takes every to-do's conversations from the
store, and the profile that asks is on a publish's way, which every owner's write that publishes waits behind. Once
the batch holds any, the next profile keeps them.

#### spaceBackfillListed

spaceBackfillListed marks the conversations of the batch that list (a computer's, SessionsChanged) has as assistant
conversations: a computer has their transcripts, so they are never given up, and stay kept until their notes are
written (a write that failed is tried again with the next list).

#### spaceBackfillComputers

spaceBackfillComputers says which computers are on (on), as the hub's list of them says: one it lists, when online;
one it does not, when it is not the assistant's own and is no longer the hub's (the list complete without it, as
machineRemoved reads it; one the hub has moved out of the manager's list, or a list that is not complete, counts as
off). false when the list cannot be read.

#### spaceBackfillCheck

spaceBackfillCheck goes through the batch. A conversation a computer listed stays until its note is written. While
the assistant's computer is off, the others' waits start again. One kept spaceBackfillWait and still not listed is
given up once every computer it is kept on (spaceBackfillMachines and its origin's) has been on for the whole wait,
and parked while one of them is off (those on do not have it); what is parked is kept again, first, once every one
it is kept on is. It fills the batch again, tells the computers, and checks again while the batch or what is parked
holds any.

#### originMachines

originMachines are the computers the origins book places conversations ids on (originSet: the one it was started on),
by id: none for one it has no start record of, or while it cannot be read. Backfilled origins from arbitrary
computers' session lists are excluded so another computer cannot claim a never-noted conversation (#12216).

#### spaceBackfillScan

spaceBackfillScan reads the conversations every to-do names (the open ones' first) and takes up those never noted
and with no deletion record; it says whether the batch took any. One that fails leaves the to-dos to be read again.

#### spaceBackfillWant

spaceBackfillWant takes up the conversations a verdict could not tell (todoVerdicts: never noted, not listed, no
deletion record), for their computers to list them; a batch with room asks for them at once.

#### spaceBackfillGaveUp

spaceBackfillGaveUp keeps ids, just given up, in the setting (best effort: a manager that starts again without it
keeps them once more).
