package proto

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// IsCodexSubagent identifies delegated tasks from source metadata, even when
// their parent is not in the current session list. Titles never imply ancestry.
func (s Session) IsCodexSubagent() bool {
	if s.Agent != "codex" && !strings.HasPrefix(s.SourceKind, "codex_") {
		return false
	}
	return s.IsSubagent || s.ParentSessionID != "" || s.ParentThreadID != "" ||
		(s.RootSessionID != "" && s.RootSessionID != s.SessionID)
}

// IsSubtask says whether a session is listed and counted under the session that started it rather than on its own:
// a Codex subagent, or a runtime's own session that names its parent, whichever agent it runs (SourceRuntime: an
// agent another Paseo agent created, #4494). Unlike a Codex subagent, which its parent drives, such a runtime session
// can need the user. While it does it is no subtask: every place that counts sessions has it, and none folds it
// away. (The node lists it without its parent then; a card can still reach the hub before that row does.)
func (s Session) IsSubtask() bool {
	if s.SourceKind == SourceRuntime {
		return (s.IsSubagent || s.ParentSessionID != "") && s.State != StateNeedsYou
	}
	return s.IsCodexSubagent()
}

// SessionHierarchy is a Session's place among the sessions that started one another (docs/protocol/protocol.md
// "Session hierarchy"), when it began, its completed task ownership, recent command outcomes, and rare lifecycle
// metadata. Each member is a top-level wire key. A Session holds it by pointer (Session.Hierarchy, nil when every
// member is empty): these sparse fields inline would take every row past its size class (TestSessionFitsItsSizeClass).
// The Deleted flag describes no ancestry; it shares this storage to preserve the allocation budget for ordinary rows.
type SessionHierarchy struct {
	QuotaScope string `json:"quota_scope,omitempty"` // opaque account instance of a usage-limited turn
	// HiddenByDirectory is manager-owned visibility, not collection or archive state.
	HiddenByDirectory bool `json:"hidden_by_directory,omitempty"`
	// SessionHidden is manager-owned per-session visibility (hidden without archiving or closing).
	SessionHidden bool `json:"session_hidden,omitempty"`
	// RuntimeReadTurn is an opaque receipt target for the finished turn. The manager echoes it only to the
	// runtime that supplied it. RuntimeMarkedUnread is an explicit user choice for that same turn.
	RuntimeReadTurn     string `json:"runtime_read_turn,omitempty"`
	RuntimeMarkedUnread bool   `json:"runtime_marked_unread,omitempty"`
	// RuntimeReadAt goes with a finished turn the user has not read in the runtime's own app: how far they had read the
	// session there. An earlier answer may be read though this turn is not, and it is all a quiet end shows (QuietEnd).
	RuntimeReadAt time.Time `json:"runtime_read_at,omitzero"`
	// CompletedTodo is display-only task ownership. Keep this sparse reference out of every Session's hot row.
	CompletedTodo *TodoRef `json:"completed_todo,omitempty"`
	// ParentAgentID is the session on the same machine a side session was started from (docs/protocol/protocol.md
	// "Session hierarchy"). Unlike parent_session_id it makes no child: the session keeps its own state, sends and
	// unread, and is no subagent. The manager folds it under that session's topmost listed row as a side session
	// (FoldedAsSide, #7944). Set by the node: a Claude desktop app's side session names the session it was started from,
	// while that one is listed too (claudedesktop.go, #5935).
	ParentAgentID string `json:"parent_agent_id,omitempty"`
	// StartedAt is when the session began: its transcript's first line, a runtime's created time. Set by the node where
	// it knows it (Codex rollouts, runtime rows); zero when it does not.
	StartedAt time.Time `json:"started_at,omitzero"`
	// CreationID correlates an assistant-dispatched start with its pre-created to-do, including when the start's answer is
	// lost. Empty for manually opened and older sessions (#5732). Set by the node from its persisted creation record.
	CreationID string `json:"creation_id,omitempty"`
	// AskingParentSessionID names the parent of a runtime child that waits for the user (status blocked). Such a row
	// has is_subagent, parent_session_id and root_session_id cleared, so that apps which fold every child under its
	// parent still list it while it needs the user (#4494); this keeps its parent known to those that fold it as a card
	// in the parent's chat. Set by the node.
	AskingParentSessionID string `json:"asking_parent_session_id,omitempty"`
	// FoldedUnder is the listed session this child folds under: its topmost listed ancestor (on the same machine when
	// FoldedUnderMachineID is empty, or on FoldedUnderMachineID when cross-machine). Set by the manager (fleet_fold.go);
	// empty for a session that is not a child, an orphan and a member of a cycle.
	FoldedUnder string `json:"folded_under,omitempty"`
	// FoldedUnderMachineID is the machine of FoldedUnder when the parent lives on another computer; empty when on the
	// same machine as the session itself. Set by the manager beside FoldedUnder.
	FoldedUnderMachineID string `json:"folded_under_machine_id,omitempty"`
	// FoldedAs says why a row that is no child folds under FoldedUnder: FoldedAsWorker for a worker of a tab's lead
	// (#5180), FoldedAsSide for a side session (#7944). Set by the manager beside FoldedUnder; empty for a child, whose
	// own fields say why.
	FoldedAs string `json:"folded_as,omitempty"`
	// FoldedSide is the nearest side session a folded row belongs to when it folds through one and is not itself that
	// side (a side's own Codex children): its card and child card belong to that side's chat, not FoldedUnder's (#7944).
	// Set by the manager beside FoldedUnder.
	FoldedSide string `json:"folded_side,omitempty"`
	// ParentMachineID is the machine of ParentSessionID when the parent lives on another computer; empty when on the
	// same machine as the session itself. Set by the manager for cross-machine subagents (e.g. A2A / dispatch).
	ParentMachineID string `json:"parent_machine_id,omitempty"`
	// A2ATaskID is the durable A2A task that launched this subagent session, when started via A2A or A2A-backed dispatch.
	// Empty for ordinary A2A peer messages to existing sessions and non-A2A subagents. Set by the manager.
	A2ATaskID string `json:"a2a_task_id,omitempty"`
	// SubagentOrigin classifies how a subagent session was created: SubagentOriginNative, SubagentOriginA2A,
	// SubagentOriginDispatch, SubagentOriginRuntime or SubagentOriginSpawned. Set by the manager.
	SubagentOrigin string `json:"subagent_origin,omitempty"`
	// Children counts the sessions folded under this one, all depths, by their own states. Set by the manager on the
	// topmost listed ancestor only.
	Children *SessionChildren `json:"children,omitempty"`
	// EngineHistory is the conversation's earlier stretches, oldest first, when it moved between Claude Code and Codex
	// (#5054, docs/protocol/protocol.md "Switching a running Agent to another engine"): the session that ran each and
	// when it was switched away from. Only the session running the conversation now carries it; the sessions it names
	// are left out of the machine's list (one conversation, one row), and their transcripts stay readable and resumable.
	// A session may be named more than once (switched back to and away again), each time for another stretch. Set by
	// the node.
	EngineHistory []EngineLeg `json:"engine_history,omitempty"`
	// Aliases are the other session ids its machine knows this row's conversation by, none of which it lists beside it
	// (one conversation, one row): the Claude session holding the conversation of a runtime's session listed under an
	// id of its own, and the sessions that one was forked from, newest first (docs/integrations/paseo.md "Session
	// IDs", #8131), then the Claude sessions the runtime says that conversation ran in before (a T3 Code thread whose
	// provider thread was replaced, #26214); the transcripts a Claude desktop app session went on from, newest first, on
	// the row of the one it runs now (#14394). The manager shows no archive record under one of them: the conversation
	// was listed under it once, and its archived row repeated the row listed now. Set by the node.
	Aliases []string `json:"aliases,omitempty"`
	// BackgroundEnded retains recent shell / Monitor outcomes separately from Session.Background, so older clients keep
	// counting only running work. Oldest first, at most eight; the node lists entries from the last day. Sparse storage
	// keeps ordinary Session rows in their allocation size class.
	BackgroundEnded []BackgroundTask `json:"background_ended,omitempty"`
	// ContextBreakdown splits current context window occupancy by category with an exact/estimated honesty marker.
	// Stored here so ordinary Session rows stay inside their 1,536-byte allocation size class; encoded as a top-level
	// "context_breakdown" wire key.
	ContextBreakdown *ContextBreakdown `json:"context_breakdown,omitempty"`
	Deleted          bool              `json:"deleted,omitempty"` // Permanent manager tombstone; use Session.IsDeleted/SetDeleted.
	// OutputTokens is cumulative generated output, not the latest context size or transcript revision.
	// Stored here so ordinary Session rows stay inside their 1,536-byte allocation size class.
	OutputTokens int32 `json:"output_tokens,omitempty"`
	// QueuedUnconfirmed lists zero-based positions in Queued that may already have been delivered.
	// These inputs are available for review and withdrawal, never for automatic replay.
	QueuedUnconfirmed []int `json:"queued_unconfirmed,omitempty"`
	// QueuedInternal is the number of this runtime's own waiting inputs omitted from Queued because
	// Persona created them for internal delivery. They remain real queued work for delivery,
	// cancellation, settlement and restart guards, but have no composer index and their text is
	// never sent to clients. Manager-held relays are counted by QueuedRelayed instead.
	QueuedInternal uint16 `json:"queued_internal,omitempty"`
	// QueuedInternalUnconfirmed counts hidden entries whose delivery outcome is unknown. They remain
	// real work for review but do not hold automatic settlement/ready guards, like visible unconfirmed entries.
	QueuedInternalUnconfirmed uint16 `json:"queued_internal_unconfirmed,omitempty"`
	// WithdrawnQueuedIDs lists recent client_msg_ids of messages that entered a session's native queue and were later
	// removed without entering the transcript (for example deleted from Codex's queue outside Persona or via
	// session.queue.edit, #32509). Stored here so ordinary Session rows stay inside their 1,536-byte allocation size
	// class; encoded as top-level "withdrawn_queued_ids" only when non-empty. Clients use it only to settle optimistic
	// local pending/outbox bubbles and send feedback; it never hides real transcript items.
	WithdrawnQueuedIDs []wireids.ClientMsgID `json:"withdrawn_queued_ids,omitempty"`
	// View is the session as every client draws it: one of five phases, why, whether its row counts in the Agents
	// list's Needs you, and its rank (docs/protocol/agent-states.md "Five phases", #15397), encoded as the top-level
	// "view" key. The manager computes it on the lists it publishes (assistant/agentview); state and status stay as
	// they are for older clients. Here rather than on Session, which has no room left (TestSessionFitsItsSizeClass).
	// Use Session.View / SetView.
	View *agentviewwire.AgentView `json:"view,omitempty"`
	// BotmuxExternalTrigger: on a botmux session whose botmux instance was probed and does not advertise ownerActor
	// (an older botmux without GET /api/sessions/:id/turns or without actor:"owner"), sends go through the untrusted
	// external-event trigger; clients show a one-line notice in the composer. Stored here so ordinary Session rows
	// stay inside their 1,536-byte allocation size class; encoded as top-level "botmux_external_trigger".
	BotmuxExternalTrigger bool `json:"botmux_external_trigger,omitempty"`
	// BotmuxExternalTriggerReason says why, when BotmuxExternalTrigger is set: botmux needs an upgrade, or no BotMux
	// Owner Union ID is set (proto.BotmuxTriggerOwnerUnset). Empty from an older node; encoded as top-level
	// "botmux_external_trigger_reason".
	BotmuxExternalTriggerReason BotmuxExternalTriggerReason `json:"botmux_external_trigger_reason,omitempty"`
	// PromptCache is when the agent's prompt cache most likely expires and how much the next message writes to it
	// again (#18249, NewPromptCache): set by the node on a Claude Code session whose context is at least
	// PromptCacheMinTokens. Here so ordinary Session rows stay inside their 1,536-byte allocation size class; encoded as
	// top-level "prompt_cache". Use Session.PromptCache / SetPromptCache.
	PromptCache *PromptCache `json:"prompt_cache,omitempty"`
	// ContextSampleAt is the runtime request/reply sample behind ContextTokens, not a session revision time.
	ContextSampleAt time.Time `json:"context_sample_at,omitzero"`
	// Routes lists the Persona-side routes reaching this session when more than one exists on its computer (#12604).
	// Stored here so ordinary single-route rows stay inside Session's 1,536-byte allocation size class; encoded as
	// the top-level "routes" key. Use Session.Routes / SetRoutes.
	Routes []SessionRoute `json:"routes,omitempty"`
	// RouteLease is the devices manager's current write lease for this session when more than one route exists
	// or when an owner pin is unavailable (#12604). Stored here so ordinary single-route rows stay inside Session's
	// 1,536-byte allocation size class; encoded as the top-level "route_lease" key. Use Session.RouteLease / SetRouteLease.
	RouteLease *SessionRouteLease `json:"route_lease,omitempty"`
	// ExternalTurn reports that the session's active turn was started outside Persona (e.g. a desktop app or direct
	// terminal input, #12604). Stored here so ordinary rows stay inside Session's 1,536-byte allocation size class;
	// encoded as the top-level "external_turn" key only when true. Use Session.ExternalTurn / SetExternalTurn.
	ExternalTurn bool `json:"external_turn,omitempty"`
	// GoalTurn: the latest Codex turn was the thread goal's own continuation, not a user or supervisor wake.
	// Encoded as the top-level "goal_turn" key; kept here to preserve Session's allocation size class.
	GoalTurn bool `json:"goal_turn,omitempty"`
	// ArchiveSource records who or what archived the session (docs/protocol/protocol.md "Agent session archives").
	// Stored here so ordinary rows stay inside Session's 1,536-byte allocation size class; encoded as the top-level
	// "archive_source" key only when set. Use Session.ArchiveSource / SetArchiveSource.
	ArchiveSource *ArchiveSource `json:"archive_source,omitempty"`
	// AgentIntroduced marks Agent-introduced sessions (#19545); encoded as top-level "agent_introduced" when true.
	AgentIntroduced bool `json:"agent_introduced,omitempty"`
	// ListedInAgents marks an eligible Lark-originated assistant conversation moved from Persona chats into the Agents
	// sidebar section (#37843); encoded as top-level "listed_in_agents" when true.
	ListedInAgents bool `json:"listed_in_agents,omitempty"`
	// HiddenInAgents marks a conversation-dispatched Agent hidden from the Agents list while remaining reachable under
	// its owning conversation and task (#40686); encoded as top-level "hidden_in_agents" when true.
	HiddenInAgents bool `json:"hidden_in_agents,omitempty"`
	// ScheduledRun is a runtime hint about a structured scheduler launch, never a session identity.
	ScheduledRun bool `json:"scheduled_run,omitempty"`
	// RuntimeDispatch is a one-turn worker template corroborated by its independent title.
	// Like ScheduledRun, this is a display hint only. It never implies ownership.
	RuntimeDispatch bool `json:"runtime_dispatch,omitempty"`
	// RuntimeFollowup is evidence of subsequent input, even outside Persona.
	RuntimeFollowup bool `json:"runtime_followup,omitempty"`
	// QuietEnd: the agent's latest turn ended with nothing to say (a bot's NO_REPLY in Orca, #41190), so its end is
	// nothing to read. SaidAt is when the agent last said something before that turn, zero when that is not known: only
	// words from then that nobody has seen leave the session unread. Set by the node, through Session.SetQuietEnd.
	QuietEnd bool      `json:"quiet_end,omitempty"`
	SaidAt   time.Time `json:"said_at,omitzero"`
	// BackgroundUnread is the manager's list projection for selective Unread (#34961).
	BackgroundUnread OptionalBool `json:"background_unread,omitempty"`
	// TopicSummary carries the lightweight Conversation Topics rollup on assistant conversation list rows when a
	// durable board exists (#18847 Phase 2). Stored here so ordinary Session rows stay inside their 1,536-byte
	// allocation size class; encoded as top-level "topic_summary" only when non-nil. Use Session.TopicSummary /
	// SetTopicSummary.
	TopicSummary *ConversationTopicSummary `json:"topic_summary,omitempty"`
	// ExecutionMachineID is the physical computer running a logical conversation's active segment when it differs from
	// MachineID (cross-machine switch or automatic failover). Empty when running on MachineID or not a switched logical
	// conversation. Stored here so ordinary Session rows stay inside their 1,536-byte allocation size class; encoded as
	// top-level "execution_machine_id" only when set. Use Session.ExecutionMachineID / SetExecutionMachineID.
	ExecutionMachineID wireids.MachineID `json:"execution_machine_id,omitempty"`
	// ActivitySummary is Activity in the owner's language without the Agent's own words, and ActivityOriginal those
	// words as the line quotes them (#24549, transcript.ActivityParts): a fixed line or a step on something named is
	// its summary alone ("Running tests", "Reading tasks.go"); a step quoting the Agent (a command's description or the
	// command, a subtask's description, a web search, a search pattern) says what kind of step it is ("Running a
	// command") and keeps the words apart. Set by the manager, only on a row with an activity; no summary for a line it
	// does not know. The line clips the words at 40 characters: a node sends them whole as ActivityOriginal, its first
	// line up to 400 characters (transcript.ActivityWords, #24758), and the manager keeps those; an older node's row has
	// none and the manager takes the line's. Use Session.ActivitySummary / ActivityOriginal / SetActivityParts.
	ActivitySummary  string `json:"activity_summary,omitempty"`
	ActivityOriginal string `json:"activity_original,omitempty"`
	// CurrentCwd is the directory the agent is working in now, when it differs from the row's start Cwd (an agent ran
	// `cd` into a linked worktree). Cwd/WorkspaceCwd/RepoRoot/Worktree/Branch keep the start placement and the
	// #2368 grouping anchor; these current_* fields drive the composer's branch line and the Git panel's scope
	// (#26986). Stored here so ordinary Session rows stay inside their 1,536-byte allocation size class; encoded as the
	// top-level "current_cwd" key. Empty when the current place equals the start place or is unknown.
	CurrentCwd string `json:"current_cwd,omitempty"`
	// CurrentWorktree is the top of the git working tree CurrentCwd is in, physical like Worktree.
	CurrentWorktree string `json:"current_worktree,omitempty"`
	// CurrentBranch is the branch checked out at CurrentCwd ("" when detached or unknown).
	CurrentBranch string `json:"current_branch,omitempty"`
	// Bot marks a session owned by an autonomous bot runtime: its opaque bot id, display name, and whether this row is
	// the bot's open Home Chat (docs/protocol/protocol.md, #42034). Absent on every non-bot session. Stored here so
	// ordinary Session rows stay inside their 1,536-byte allocation size class; encoded as top-level "bot".
	Bot *BotRef `json:"bot,omitempty"`
	// ReportedModels maps configured provider model IDs (and tier aliases pointing at them) on this session's launcher
	// to their known upstream echoed model ID (ProviderModel.ReportedModel), only for entries where one is configured
	// (#43195). Stored here so ordinary Session rows stay inside their 1,536-byte allocation size class; encoded as
	// top-level "reported_models" only when non-empty. Use Session.ReportedModels / SetReportedModels.
	ReportedModels map[string]string `json:"reported_models,omitempty"`
	// SnoozedUntil is the future UTC deadline until which the owner deferred this Agent session (#44352). Omitted when
	// unset or expired; older clients safely ignore it. Stored here so ordinary Session rows stay inside their
	// 1,536-byte allocation size class; encoded as top-level "snoozed_until" only when non-zero. Use Session.SnoozedUntil
	// / SetSnoozedUntil.
	SnoozedUntil time.Time `json:"snoozed_until,omitzero"`
	// RestartGone is computed fresh by the node on each sessions.list (never persisted to node state) to prove that
	// this StatusInterrupted session has no live pane or process remaining after the restart, verified only after the
	// session's terminal host answered and a complete Claude process scan succeeded (#47641). The hub passes it through
	// unchanged; non-restart-interrupted sources (such as runtimes) must keep it false. Stored here so ordinary Session
	// rows stay inside their 1,536-byte allocation size class; encoded as top-level "restart_gone" only when true.
	// Use Session.RestartGone / SetRestartGone.
	RestartGone bool `json:"restart_gone,omitempty"`
	// NativeSuggestionPending reports that the node is currently awaiting an asynchronous native next-message
	// prediction for this completed turn (Claude headless `--prompt-suggestions` or Codex app-server `thread/sample`).
	// While true, the Hub holds off its `suggest.next` fallback model call until either the native suggestion arrives
	// or the node clears this flag (failed/unsupported/empty/timed out), preventing duplicate model calls and UI flicker.
	// Stored here to preserve Session's allocation size class; encoded as top-level "native_suggestion_pending" when true.
	NativeSuggestionPending bool `json:"native_suggestion_pending,omitempty"`
}

// BotID is the opaque identifier a host runtime gives one of its bots (SessionHierarchy.Bot).
type BotID string

// BotRef identifies the bot a session belongs to on the wire: {"id": string, "name": string, "home": bool}.
// Home is true for the bot's open Home Chat and false for its side chats, runs, and earlier Home Chats. Untitled says that
// nobody has named the chat: the session's title is then the placeholder of the app the bot runs in ("Home" on an earlier
// Home Chat, "<Agent> Chat" on a new one), and a client shows words of its own. A chat somebody named like that is not
// Untitled. Blocked: a rule of the computer's blocks the bot's folder, so nothing can be read, sent or answered here
// (CodeBotBlocked).
type BotRef struct {
	ID       BotID  `json:"id"`
	Name     string `json:"name"`
	Home     bool   `json:"home"`
	Untitled bool   `json:"untitled,omitempty"`
	Blocked  bool   `json:"blocked,omitempty"`
}

// Clone returns an independent copy of b, or nil when b is nil.
func (b *BotRef) Clone() *BotRef {
	if b == nil {
		return nil
	}
	cp := *b
	return &cp
}

// Equal reports whether b and other describe the same bot mark.
func (b *BotRef) Equal(other *BotRef) bool {
	if b == nil || other == nil {
		return b == other
	}
	return *b == *other
}

// Sanitized returns a trimmed copy of b, or nil when b carries neither an id nor a name.
func (b *BotRef) Sanitized() *BotRef {
	if b == nil {
		return nil
	}
	id := BotID(strings.TrimSpace(string(b.ID)))
	name := strings.TrimSpace(b.Name)
	if id == "" && name == "" {
		return nil
	}
	return &BotRef{ID: id, Name: name, Home: b.Home, Untitled: b.Untitled, Blocked: b.Blocked}
}

// ConversationTopicSummary is the lightweight Conversation Topics rollup attached to an assistant conversation row
// when a durable review board exists for that logical conversation (#18847 Phase 2). Omitted when no board exists or
// when the manager/store cannot provide topic summaries, so ordinary short chats stay quiet and unknown/older peers
// are never misreported as having zero needs_action topics.
type ConversationTopicSummary struct {
	NeedsAction int    `json:"needs_action"`
	HandedOff   int    `json:"handed_off,omitempty"`
	Resolved    int    `json:"resolved,omitempty"`
	Total       int    `json:"total"`
	Freshness   string `json:"freshness"`
	Version     int64  `json:"version,omitempty"`
}

// Clone returns an independent copy of c, or nil when c is nil.
func (c *ConversationTopicSummary) Clone() *ConversationTopicSummary {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

// Equal reports whether c and other describe the same topic summary.
func (c *ConversationTopicSummary) Equal(other *ConversationTopicSummary) bool {
	if c == nil || other == nil {
		return c == other
	}
	return *c == *other
}

// View is the session's five-phase view, nil from a hub that does not send one (FeatureAgentView) and on a row the
// manager did not compute it for. Shared with the row's other copies: not to be modified in place.
func (s *Session) View() *agentviewwire.AgentView {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.View
}

// SetView replaces the session's view without changing other copies of the row; nil takes it away. The view is
// shared from then on: the caller does not change it after.
func (s *Session) SetView(v *agentviewwire.AgentView) {
	if v == nil && s.View() == nil {
		return
	}
	h := s.hierarchy()
	h.View = v
	s.setHierarchy(h)
}

// ContextBreakdown returns the session's structured context window breakdown, or nil when unavailable.
// Shared with the row's other copies: not to be modified in place.
func (s *Session) ContextBreakdown() *ContextBreakdown {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.ContextBreakdown
}

// SetContextBreakdown replaces the session's context breakdown without changing other copies of the row.
func (s *Session) SetContextBreakdown(b *ContextBreakdown) {
	if s.ContextBreakdown().Equal(b) {
		return
	}
	h := s.hierarchy()
	h.ContextBreakdown = b.Clone()
	s.setHierarchy(h)
}

// BackgroundEnded returns recent shell / Monitor outcomes, oldest first; nil when none are retained.
// Shared with the row's other copies: not to be changed.
func (s *Session) BackgroundEnded() []BackgroundTask {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.BackgroundEnded
}

// SetBackgroundEnded replaces the retained command outcomes without changing other copies of the row.
func (s *Session) SetBackgroundEnded(tasks []BackgroundTask) {
	if len(tasks) == 0 && len(s.BackgroundEnded()) == 0 {
		return
	}
	h := s.hierarchy()
	h.BackgroundEnded = slices.Clone(tasks)
	s.setHierarchy(h)
}

// EngineLeg is one earlier stretch of a conversation (SessionHierarchy.EngineHistory): the session that ran it, its
// engine ("claude" or "codex"), and when the conversation was switched away from it. The stretch began when the one
// before it ended (the first: when its session began).
type EngineLeg struct {
	SessionID string    `json:"session_id"`
	Agent     string    `json:"agent"`
	Until     time.Time `json:"until"`
}

// SameEngineHistory: a and b name the same stretches.
func SameEngineHistory(a, b []EngineLeg) bool {
	return slices.EqualFunc(a, b, func(x, y EngineLeg) bool {
		return x.SessionID == y.SessionID && x.Agent == y.Agent && x.Until.Equal(y.Until)
	})
}

// FoldedAsWorker is SessionHierarchy.FoldedAs for a worker of a tab team: another running Agent, one an Agent or Persona
// introduced, in the tab whose first pane runs the lead it folds under (docs/protocol/protocol.md "Session hierarchy",
// #5180, #42305).
const FoldedAsWorker = "worker"

// FoldedAsSide is SessionHierarchy.FoldedAs for a side session (a Claude desktop app's side chat, /btw question or
// spawned session, parent_agent_id): its own step up is a side link, and it lives in the chat of the row it folds under
// (docs/protocol/protocol.md "Session hierarchy", #7944).
const FoldedAsSide = "side"

// SubagentOrigin values for SessionHierarchy.SubagentOrigin.
const (
	SubagentOriginNative   = "native"
	SubagentOriginA2A      = "a2a"
	SubagentOriginDispatch = "dispatch"
	SubagentOriginRuntime  = "runtime"
	SubagentOriginSpawned  = "spawned"
)

// SessionChildren is the rollup a parent row carries of the children folded under it (SessionHierarchy.Children).
type SessionChildren struct {
	Total    int `json:"total"`
	Working  int `json:"working,omitempty"`
	NeedsYou int `json:"needs_you,omitempty"`
	// Workers is how many of them are the row's tab workers (folded_as "worker"), counted in Total too.
	Workers int `json:"workers,omitempty"`
	// Sides is how many of them are side sessions (folded_as "side"), counted in Total too; SidesWorking,
	// SidesNeedsYou and SidesUnread count those sides by their own states (#7944).
	Sides         int `json:"sides,omitempty"`
	SidesWorking  int `json:"sides_working,omitempty"`
	SidesNeedsYou int `json:"sides_needs_you,omitempty"`
	SidesUnread   int `json:"sides_unread,omitempty"`
}

func (h *SessionHierarchy) empty() bool {
	return h.QuotaScope == "" && !h.HiddenByDirectory && !h.SessionHidden && h.RuntimeReadTurn == "" && !h.RuntimeMarkedUnread && h.RuntimeReadAt.IsZero() &&
		h.ParentAgentID == "" && h.StartedAt.IsZero() && h.CreationID == "" && h.AskingParentSessionID == "" &&
		h.FoldedUnder == "" && h.FoldedUnderMachineID == "" && h.FoldedAs == "" && h.FoldedSide == "" &&
		h.ParentMachineID == "" && h.A2ATaskID == "" && h.SubagentOrigin == "" &&
		h.Children == nil && len(h.EngineHistory) == 0 && h.CompletedTodo == nil && len(h.Aliases) == 0 &&
		len(h.BackgroundEnded) == 0 && h.ContextBreakdown == nil && h.OutputTokens == 0 && len(h.QueuedUnconfirmed) == 0 && h.QueuedInternal == 0 && h.QueuedInternalUnconfirmed == 0 && len(h.WithdrawnQueuedIDs) == 0 && !h.Deleted && h.View == nil && !h.BotmuxExternalTrigger &&
		h.BotmuxExternalTriggerReason == "" && h.PromptCache == nil && h.ContextSampleAt.IsZero() && len(h.Routes) == 0 && h.RouteLease == nil && !h.ExternalTurn && !h.GoalTurn && h.ArchiveSource == nil && !h.AgentIntroduced && !h.ListedInAgents && !h.HiddenInAgents && !h.ScheduledRun && !h.RuntimeDispatch && !h.RuntimeFollowup && !h.QuietEnd && h.SaidAt.IsZero() && h.BackgroundUnread == BoolUnset && h.TopicSummary == nil && h.ExecutionMachineID == "" &&
		h.ActivitySummary == "" && h.ActivityOriginal == "" &&
		h.CurrentCwd == "" && h.CurrentWorktree == "" && h.CurrentBranch == "" &&
		h.Bot == nil && len(h.ReportedModels) == 0 && h.SnoozedUntil.IsZero() && !h.RestartGone && !h.NativeSuggestionPending
}

// OutputTokensValue is the cumulative generated output recorded for the row.
func (s Session) OutputTokensValue() int32 {
	if s.Hierarchy == nil {
		return 0
	}
	return s.Hierarchy.OutputTokens
}

// SetOutputTokens records cumulative generated output without growing the ordinary Session row.
func (s *Session) SetOutputTokens(n int) {
	if s.OutputTokensValue() == Tokens32(n) {
		return
	}
	h := s.hierarchy()
	h.OutputTokens = Tokens32(n)
	s.setHierarchy(h)
}

// BotmuxExternalTrigger reports whether this botmux session's sends fall back to the untrusted external-event trigger.
func (s *Session) BotmuxExternalTrigger() bool {
	return s.Hierarchy != nil && s.Hierarchy.BotmuxExternalTrigger
}

// BotmuxExternalTriggerReason says why this botmux session's sends fall back to the external-event trigger, "" when
// they do not or the node did not say.
func (s *Session) BotmuxExternalTriggerReason() BotmuxExternalTriggerReason {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.BotmuxExternalTriggerReason
}

// SetBotmuxExternalTrigger updates the sparse external-trigger flag without mutating shared copies of the row. A
// reason other than "" sets the flag and says why; "" clears both.
func (s *Session) SetBotmuxExternalTrigger(reason BotmuxExternalTriggerReason) {
	if s.BotmuxExternalTrigger() == (reason != "") && s.BotmuxExternalTriggerReason() == reason {
		return
	}
	h := s.hierarchy()
	h.BotmuxExternalTrigger, h.BotmuxExternalTriggerReason = reason != "", reason
	s.setHierarchy(h)
}

// RuntimeReadTurn identifies the result that a read receipt can acknowledge. Empty keeps the legacy protocol.
func (s *Session) RuntimeReadTurn() string {
	if s.Hierarchy == nil || s.SourceKind != SourceRuntime || s.Status != StatusDone {
		return ""
	}
	return s.Hierarchy.RuntimeReadTurn
}

// RuntimeMarkedUnread distinguishes a deliberate reminder from a runtime that simply reports done.
func (s *Session) RuntimeMarkedUnread() bool {
	return s.RuntimeReadTurn() != "" && s.Hierarchy.RuntimeMarkedUnread
}

// RuntimeReadAt is how far the user has read the session in the runtime's own app; zero when that is not known.
func (s *Session) RuntimeReadAt() time.Time {
	if s.Hierarchy == nil {
		return time.Time{}
	}
	return s.Hierarchy.RuntimeReadAt
}

// QuietEnd reports that the agent's latest turn ended with nothing to say.
func (s *Session) QuietEnd() bool { return s.Hierarchy != nil && s.Hierarchy.QuietEnd }

// SaidAt is when the agent last said something before a quiet end; zero when that is not known.
func (s *Session) SaidAt() time.Time {
	if s.Hierarchy == nil {
		return time.Time{}
	}
	return s.Hierarchy.SaidAt
}

// SetQuietEnd records or clears a quiet end without changing other copies of the row.
func (s *Session) SetQuietEnd(quiet bool, saidAt time.Time) {
	if !quiet {
		saidAt = time.Time{}
	}
	if s.QuietEnd() == quiet && s.SaidAt().Equal(saidAt) {
		return
	}
	h := s.hierarchy()
	h.QuietEnd, h.SaidAt = quiet, saidAt
	s.setHierarchy(h)
}

// HiddenByDirectory reports the manager's directory visibility without growing every session row.
func (s *Session) HiddenByDirectory() bool {
	return s.Hierarchy != nil && s.Hierarchy.HiddenByDirectory
}

// SetHiddenByDirectory preserves sparse metadata shared by session copies.
func (s *Session) SetHiddenByDirectory(hidden bool) {
	if s.HiddenByDirectory() == hidden {
		return
	}
	h := s.hierarchy()
	h.HiddenByDirectory = hidden
	s.setHierarchy(h)
}

// SessionHidden reports whether this session is individually hidden (without being archived).
func (s *Session) SessionHidden() bool {
	return s.Hierarchy != nil && s.Hierarchy.SessionHidden
}

// SetSessionHidden preserves sparse metadata shared by session copies.
func (s *Session) SetSessionHidden(hidden bool) {
	if s.SessionHidden() == hidden {
		return
	}
	h := s.hierarchy()
	h.SessionHidden = hidden
	s.setHierarchy(h)
}

// IsHidden reports whether the session is hidden from default views (by folder rule or per-session visibility).
func (s *Session) IsHidden() bool {
	return s.HiddenByDirectory() || s.SessionHidden()
}

// TodoIDs are the to-dos the row names, each once: the one it is on, open or completed, and those it was started for (CreationID)
// and archived with (ArchiveSource).
func (s *Session) TodoIDs() []string {
	var ids []string
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if s.Todo != nil {
		add(s.Todo.ID)
	}
	if done := s.CompletedTodo(); done != nil {
		add(done.ID)
	}
	add(s.CreationID())
	if src := s.ArchiveSource(); src != nil {
		add(string(src.TodoID))
	}
	return ids
}

// WithTodos is the row naming only the to-dos named says of (TodoIDs), and whether it is not the row itself: one on another to-do
// reads as one on none, neither started for one nor archived with one. The row itself is not changed.
func (s Session) WithTodos(named func(id string) bool) (_ Session, changed bool) {
	if s.Todo != nil && !named(s.Todo.ID) {
		s.Todo, changed = nil, true
	}
	if done := s.CompletedTodo(); done != nil && !named(done.ID) {
		s.SetCompletedTodo(nil)
		changed = true
	}
	if id := s.CreationID(); id != "" && !named(id) {
		s.SetCreationID("")
		changed = true
	}
	if src := s.ArchiveSource(); src != nil && src.TodoID != "" && !named(string(src.TodoID)) {
		src = src.Clone()
		src.TodoID = ""
		s.SetArchiveSource(src)
		changed = true
	}
	return s, changed
}

// CompletedTodo is the last completed association for navigation, never active work.
func (s *Session) CompletedTodo() *TodoRef {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.CompletedTodo
}

// SetCompletedTodo preserves the copy-on-write sparse metadata shared by session copies.
func (s *Session) SetCompletedTodo(todo *TodoRef) {
	if s.CompletedTodo() == todo {
		return
	}
	h := s.hierarchy()
	h.CompletedTodo = todo
	s.setHierarchy(h)
}

// hierarchy is a copy of s's hierarchy to set members of. What its members point to is shared with the one s holds, and
// so with the row's other copies: a setter replaces a member, never writes into one (deepHierarchy).
func (s *Session) hierarchy() SessionHierarchy {
	if s.Hierarchy == nil {
		return SessionHierarchy{}
	}
	h := *s.Hierarchy
	h.QueuedUnconfirmed = slices.Clip(h.QueuedUnconfirmed) // ApplyLegacyQueuedInternal appends to it
	h.ArchiveSource = h.ArchiveSource.Clone()              // nil for an empty one
	return h
}

// deepHierarchy is a copy of the hierarchy s holds (not nil) to decode into. A decoder writes into the slices and values it
// finds, so the members below are copied too; PromptCache, View, CompletedTodo and ReportedModels are still shared.
func (s *Session) deepHierarchy() SessionHierarchy {
	h := *s.Hierarchy
	if h.Children != nil {
		c := *h.Children
		h.Children = &c
	}
	h.EngineHistory = slices.Clone(h.EngineHistory)
	h.Aliases = slices.Clone(h.Aliases)
	h.QueuedUnconfirmed = slices.Clone(h.QueuedUnconfirmed)
	h.WithdrawnQueuedIDs = slices.Clone(h.WithdrawnQueuedIDs)
	h.BackgroundEnded = slices.Clone(h.BackgroundEnded)
	h.ContextBreakdown = h.ContextBreakdown.Clone()
	h.Routes = slices.Clone(h.Routes)
	h.RouteLease = h.RouteLease.Clone()
	h.ArchiveSource = h.ArchiveSource.Clone()
	h.TopicSummary = h.TopicSummary.Clone()
	h.Bot = h.Bot.Clone()
	return h
}

// setHierarchy makes h the session's, nil when it is empty.
func (s *Session) setHierarchy(h SessionHierarchy) {
	if h.empty() {
		s.Hierarchy = nil
		return
	}
	s.Hierarchy = &h
}

// IsDeleted reports the permanent manager tombstone. Ordinary rows allocate no lifecycle metadata.
func (s *Session) IsDeleted() bool { return s.Hierarchy != nil && s.Hierarchy.Deleted }

// SetDeleted uses copy-on-write, like the other rare fields: copies of a
// Session share Hierarchy, so changing one must never change another.
func (s *Session) SetDeleted(deleted bool) {
	if s.IsDeleted() == deleted {
		return
	}
	h := s.hierarchy()
	h.Deleted = deleted
	s.setHierarchy(h)
}

// RestartGone reports whether the node explicitly proved no pane or process remains for a restart-interrupted session.
func (s Session) RestartGone() bool { return s.Hierarchy != nil && s.Hierarchy.RestartGone }

// SetRestartGone uses copy-on-write so ordinary rows allocate no lifecycle metadata and shared copies stay isolated.
func (s *Session) SetRestartGone(gone bool) {
	if s.RestartGone() == gone {
		return
	}
	h := s.hierarchy()
	h.RestartGone = gone
	s.setHierarchy(h)
}

// NativeSuggestionPending reports whether the node is awaiting an asynchronous native engine prediction for this turn.
func (s Session) NativeSuggestionPending() bool {
	return s.Hierarchy != nil && s.Hierarchy.NativeSuggestionPending
}

// SetNativeSuggestionPending records whether a native engine prediction is currently pending for this turn.
func (s *Session) SetNativeSuggestionPending(pending bool) {
	if s.NativeSuggestionPending() == pending {
		return
	}
	h := s.hierarchy()
	h.NativeSuggestionPending = pending
	s.setHierarchy(h)
}

// ActivitySummary is Activity in the owner's language without the Agent's own words, and ActivityOriginal those words
// (SessionHierarchy.ActivitySummary); "" for none.
func (s *Session) ActivitySummary() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.ActivitySummary
}

func (s *Session) ActivityOriginal() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.ActivityOriginal
}

// SetActivityParts sets ActivitySummary and ActivityOriginal, copy-on-write like the other rare fields.
func (s *Session) SetActivityParts(summary, original string) {
	if s.ActivitySummary() == summary && s.ActivityOriginal() == original {
		return
	}
	h := s.hierarchy()
	h.ActivitySummary, h.ActivityOriginal = summary, original
	s.setHierarchy(h)
}

// CurrentGitPlace is the agent's present working-tree place (#26986): the physical cwd it runs in now, its git
// working-tree top and the branch checked out there. Empty strings mean "unknown / same as start". The start
// placement fields (Cwd/Worktree/Branch) stay untouched so #2368 grouping keeps anchoring the conversation where it
// began. Copy-on-write like the other sparse fields.
func (s *Session) CurrentGitPlace() (cwd, worktree, branch string) {
	if s.Hierarchy == nil {
		return "", "", ""
	}
	return s.Hierarchy.CurrentCwd, s.Hierarchy.CurrentWorktree, s.Hierarchy.CurrentBranch
}

func (s *Session) SetCurrentGitPlace(cwd, worktree, branch string) {
	if s.Hierarchy != nil && s.Hierarchy.CurrentCwd == cwd &&
		s.Hierarchy.CurrentWorktree == worktree && s.Hierarchy.CurrentBranch == branch {
		return
	}
	h := s.hierarchy()
	h.CurrentCwd, h.CurrentWorktree, h.CurrentBranch = cwd, worktree, branch
	s.setHierarchy(h)
}

// ParentAgentID is the session this one is drawn under while staying its own (SessionHierarchy.ParentAgentID); "" when
// none.
func (s *Session) ParentAgentID() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.ParentAgentID
}

// SetParentAgentID sets the session this one is drawn under ("" for none), with no new hierarchy when it already is.
func (s *Session) SetParentAgentID(id string) {
	if s.ParentAgentID() == id {
		return
	}
	h := s.hierarchy()
	h.ParentAgentID = id
	s.setHierarchy(h)
}

// StartedAt is when the session began (SessionHierarchy.StartedAt); zero when not known.
func (s *Session) StartedAt() time.Time {
	if s.Hierarchy == nil {
		return time.Time{}
	}
	return s.Hierarchy.StartedAt
}

// QuotaScope identifies the node's execution account instance for a limited turn.
func (s *Session) QuotaScope() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.QuotaScope
}

func (s *Session) SetQuotaScope(scope string) {
	if s.QuotaScope() != scope {
		h := s.hierarchy()
		h.QuotaScope = scope
		s.setHierarchy(h)
	}
}

// CreationID is the identity the node recorded for an assistant-dispatched start; "" for any other session.
func (s *Session) CreationID() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.CreationID
}

// SetCreationID records an assistant-dispatched start's identity ("" when there is none).
func (s *Session) SetCreationID(id string) {
	if s.CreationID() == id {
		return
	}
	h := s.hierarchy()
	h.CreationID = id
	s.setHierarchy(h)
}

// AskingParentSessionID is the parent of a blocked runtime child (SessionHierarchy.AskingParentSessionID).
func (s *Session) AskingParentSessionID() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.AskingParentSessionID
}

// FoldedUnder is the listed session this one folds under (SessionHierarchy.FoldedUnder); "" when none.
func (s *Session) FoldedUnder() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.FoldedUnder
}

// FoldedUnderMachineID is the machine of FoldedUnder when cross-machine (SessionHierarchy.FoldedUnderMachineID); "" when same machine or none.
func (s *Session) FoldedUnderMachineID() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.FoldedUnderMachineID
}

// ParentMachineID is the machine of ParentSessionID when cross-machine (SessionHierarchy.ParentMachineID); "" when same machine or none.
func (s *Session) ParentMachineID() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.ParentMachineID
}

// SetParentMachineID sets the parent's machine ID ("" for same machine / none).
func (s *Session) SetParentMachineID(id string) {
	if s.ParentMachineID() == id {
		return
	}
	h := s.hierarchy()
	h.ParentMachineID = id
	s.setHierarchy(h)
}

// A2ATaskID is the A2A task that launched this subagent session (SessionHierarchy.A2ATaskID); "" when none.
func (s *Session) A2ATaskID() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.A2ATaskID
}

// SetA2ATaskID sets the A2A task ID that launched this subagent ("" for none).
func (s *Session) SetA2ATaskID(id string) {
	if s.A2ATaskID() == id {
		return
	}
	h := s.hierarchy()
	h.A2ATaskID = id
	s.setHierarchy(h)
}

// SubagentOrigin is how this subagent session was created (SessionHierarchy.SubagentOrigin); "" when unset.
func (s *Session) SubagentOrigin() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.SubagentOrigin
}

// SetSubagentOrigin sets the subagent origin ("" for unset).
func (s *Session) SetSubagentOrigin(origin string) {
	if s.SubagentOrigin() == origin {
		return
	}
	h := s.hierarchy()
	h.SubagentOrigin = origin
	s.setHierarchy(h)
}

// SetSubagentProvenance updates parent_machine_id, a2a_task_id and subagent_origin in one copy-on-write step.
func (s *Session) SetSubagentProvenance(parentMachine, a2aTaskID, origin string) {
	if s.ParentMachineID() == parentMachine && s.A2ATaskID() == a2aTaskID && s.SubagentOrigin() == origin {
		return
	}
	h := s.hierarchy()
	h.ParentMachineID, h.A2ATaskID, h.SubagentOrigin = parentMachine, a2aTaskID, origin
	s.setHierarchy(h)
}

// FoldedAs says why this row folds under FoldedUnder when it is no child (SessionHierarchy.FoldedAs); "" otherwise.
func (s *Session) FoldedAs() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.FoldedAs
}

// FoldedSide is the side session this folded row belongs to when it is not that side (SessionHierarchy.FoldedSide);
// "" when none.
func (s *Session) FoldedSide() string {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.FoldedSide
}

// Children is the rollup of the sessions folded under this one; the zero value when none are.
func (s *Session) Children() SessionChildren {
	if s.Hierarchy == nil || s.Hierarchy.Children == nil {
		return SessionChildren{}
	}
	return *s.Hierarchy.Children
}

// EngineHistory is the conversation's earlier stretches this session continues (SessionHierarchy.EngineHistory),
// oldest first; nil when it never moved between engines. Shared with the row's other copies: not to be changed.
func (s *Session) EngineHistory() []EngineLeg {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.EngineHistory
}

// SetEngineHistory sets the conversation's earlier stretches (nil: none), with no new hierarchy when it already has
// them.
func (s *Session) SetEngineHistory(legs []EngineLeg) {
	if SameEngineHistory(s.EngineHistory(), legs) {
		return
	}
	h := s.hierarchy()
	h.EngineHistory = slices.Clone(legs)
	s.setHierarchy(h)
}

// ConversationID is the machine-local ID used for archive and deletion records.
// An identified Antigravity pane lists its conversation's own ID first among its aliases.
// Other rows, including panes from older nodes without aliases, use their exact session ID.
func (s *Session) ConversationID() string {
	if aliases := s.Aliases(); s.Agent == "agy" && s.PaneID != "" && len(aliases) > 0 {
		return aliases[0]
	}
	return s.SessionID
}

// SessionNamesID reports whether row is id or names id as another of its machine-known ids.
// Node existence probes and manager inventory matching share this exact alias contract.
func SessionNamesID(row Session, id string) bool {
	if row.SessionID == id {
		return true
	}
	return slices.Contains(row.Aliases(), id)
}

// UniqueSessionNamed resolves an exact ID or alias on its original machine.
// Multiple different sessions claiming the same name are inconclusive.
func UniqueSessionNamed(rows []Session, machine, id string) (Session, bool) {
	var found Session
	for _, row := range rows {
		if row.MachineID != machine || row.SessionID == "" || !SessionNamesID(row, id) {
			continue
		}
		if found.SessionID != "" && found.SessionID != row.SessionID {
			return Session{}, false
		}
		found = row
	}
	return found, found.SessionID != ""
}

// Aliases are the other session ids the row's conversation is known by on its machine (SessionHierarchy.Aliases);
// nil when none. Shared with the row's other copies: not to be changed.
func (s *Session) Aliases() []string {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.Aliases
}

// SetAliases sets the other ids the row's conversation is known by (nil: none), with no new hierarchy when it already
// has them.
func (s *Session) SetAliases(ids []string) {
	if slices.Equal(s.Aliases(), ids) {
		return
	}
	h := s.hierarchy()
	h.Aliases = slices.Clone(ids)
	s.setHierarchy(h)
}

// SetStartedAt sets when the session began (zero: not known), with no new hierarchy when it is already so.
func (s *Session) SetStartedAt(t time.Time) {
	if s.StartedAt().Equal(t) && s.StartedAt().Location() == t.Location() {
		return
	}
	h := s.hierarchy()
	h.StartedAt = t
	s.setHierarchy(h)
}

// SetAskingParentSessionID sets the parent a blocked runtime child names ("" for none).
func (s *Session) SetAskingParentSessionID(id string) {
	if s.AskingParentSessionID() == id {
		return
	}
	h := s.hierarchy()
	h.AskingParentSessionID = id
	s.setHierarchy(h)
}

// SetFold sets what folding says of the session on its own machine: the session it folds under ("" for none), why
// when it is no child (as: FoldedAsWorker or FoldedAsSide, "" for none), the side session it belongs to when it is not
// that side (side, "" for none) and the rollup of those folded under it (nil for none). Nothing new is made when the
// session already says so.
func (s *Session) SetFold(under, as, side string, children *SessionChildren) {
	s.SetFoldWithMachine("", under, as, side, children)
}

// SetFoldWithMachine is SetFold with an optional cross-machine parent machine ID (empty for same machine or none).
func (s *Session) SetFoldWithMachine(underMachine, under, as, side string, children *SessionChildren) {
	if under == "" {
		underMachine = ""
	}
	cur := s.Hierarchy
	if cur == nil && underMachine == "" && under == "" && as == "" && side == "" && children == nil {
		return
	}
	if cur != nil && cur.FoldedUnderMachineID == underMachine && cur.FoldedUnder == under && cur.FoldedAs == as && cur.FoldedSide == side &&
		(cur.Children == nil) == (children == nil) && (children == nil || *cur.Children == *children) {
		return
	}
	h := s.hierarchy()
	h.FoldedUnderMachineID, h.FoldedUnder, h.FoldedAs, h.FoldedSide = underMachine, under, as, side
	h.Children = nil
	if children != nil {
		c := *children
		h.Children = &c
	}
	s.setHierarchy(h)
}

// IsChild says whether the session was started by another one, as the hierarchy reads it: a subagent, a session that
// names its parent (also while it waits for the user, AskingParentSessionID) or a root other than itself.
func (s *Session) IsChild() bool {
	return s.IsSubagent || s.ParentSessionID != "" || s.AskingParentSessionID() != "" ||
		(s.RootSessionID != "" && s.RootSessionID != s.SessionID)
}

// FoldedState is the state a row shows with its folded children (docs/protocol/protocol.md "Session hierarchy"): it
// needs the user when it or one of them does; it works when one of them works, unless it has a result not looked at
// yet or awaits the user's reply; it is unread when one of its side sessions is and it does not work itself (sides
// only: a Codex child's or a worker's result is its parent's to report, #7944); otherwise its own.
func (s *Session) FoldedState() string {
	c := s.Children()
	switch {
	case s.State == StateNeedsYou || c.NeedsYou > 0:
		return StateNeedsYou
	case c.Working > 0 && s.State != StateUnread && !(s.State == StateIdle && s.AwaitsReply):
		return StateWorking
	case c.SidesUnread > 0 && s.State != StateWorking:
		return StateUnread
	}
	return s.State
}

// ContextSampleTime is the runtime sample behind ContextTokens; zero means an older or unmeasured peer.
func (s Session) ContextSampleTime() time.Time {
	if s.Hierarchy == nil {
		return time.Time{}
	}
	return s.Hierarchy.ContextSampleAt
}

// SetContextSampleTime replaces request sampling evidence without mutating shared row copies.
func (s *Session) SetContextSampleTime(at time.Time) {
	if s.ContextSampleTime().Equal(at) {
		return
	}
	h := s.hierarchy()
	h.ContextSampleAt = time.Time{}
	if !at.IsZero() {
		at = at.UTC()
		h.ContextSampleAt = at
	}
	s.setHierarchy(h)
}

// SnoozedUntil returns the session's active snooze deadline (zero when unset or expired).
func (s *Session) SnoozedUntil() time.Time {
	if s == nil || s.Hierarchy == nil {
		return time.Time{}
	}
	return s.Hierarchy.SnoozedUntil
}

// IsSnoozedAt reports whether the session is actively snoozed at now.
func (s *Session) IsSnoozedAt(now time.Time) bool {
	until := s.SnoozedUntil()
	return !until.IsZero() && until.After(now)
}

// SetSnoozedUntil replaces the session's snooze deadline without mutating shared row copies.
func (s *Session) SetSnoozedUntil(until time.Time) {
	if until.IsZero() {
		if s.SnoozedUntil().IsZero() {
			return
		}
		h := s.hierarchy()
		h.SnoozedUntil = time.Time{}
		s.setHierarchy(h)
		return
	}
	until = until.UTC().Round(0)
	if s.SnoozedUntil().Equal(until) {
		return
	}
	h := s.hierarchy()
	h.SnoozedUntil = until
	s.setHierarchy(h)
}

func (s *Session) AgentIntroduced() bool { return s.Hierarchy != nil && s.Hierarchy.AgentIntroduced }

func (s *Session) SetAgentIntroduced(introduced bool) {
	if s.AgentIntroduced() == introduced {
		return
	}
	h := s.hierarchy()
	h.AgentIntroduced = introduced
	s.setHierarchy(h)
}

// IsListedInAgents reports whether an assistant conversation is placed in the Agents sidebar section (#37843).
func (s *Session) IsListedInAgents() bool {
	return s != nil && s.Hierarchy != nil && s.Hierarchy.ListedInAgents
}

// SetListedInAgents sets whether an assistant conversation is placed in the Agents sidebar section (#37843).
func (s *Session) SetListedInAgents(listed bool) {
	if s.IsListedInAgents() == listed {
		return
	}
	h := s.hierarchy()
	h.ListedInAgents = listed
	s.setHierarchy(h)
}

// IsHiddenInAgents reports whether a conversation-dispatched Agent is hidden from the Agents list (#40686).
func (s *Session) IsHiddenInAgents() bool {
	return s != nil && s.Hierarchy != nil && s.Hierarchy.HiddenInAgents
}

// SetHiddenInAgents sets whether a conversation-dispatched Agent is hidden from the Agents list (#40686).
func (s *Session) SetHiddenInAgents(hidden bool) {
	if s.IsHiddenInAgents() == hidden {
		return
	}
	h := s.hierarchy()
	h.HiddenInAgents = hidden
	s.setHierarchy(h)
}

// BackgroundUnread reports a list-only classification. It never grants or revokes access.
func (s *Session) BackgroundUnread() bool {
	return s.Hierarchy != nil && s.Hierarchy.BackgroundUnread == BoolTrue
}

// ProjectBackgroundUnread consumes node hints on the manager's copy. A false
// override lets an introduced session stay visible. Unset keeps legacy behavior.
func (s *Session) ProjectBackgroundUnread(enabled, background bool) {
	s.ProjectUnreadQuiet(enabled, enabled && background, false)
}

// ProjectUnreadQuiet projects configurable Unread quiet rules and per-session promotion onto the
// manager's copy while clearing runtime-only hints. Promoted sessions clear quiet folding (and
// force false on agent-introduced rows so broad quiet mode still shows them). Quiet sessions set
// true so all clients fold them. Selective quiet mode forces false on non-quiet
// agent-introduced rows so handoffs stay visible. Otherwise BackgroundUnread stays unset.
func (s *Session) ProjectUnreadQuiet(selective, quiet, promoted bool) {
	next := BoolUnset
	if s.State == StateUnread {
		switch {
		case promoted:
			if s.IsAgentIntroduced() {
				next = BoolFalse
			}
		case quiet:
			next = BoolTrue
		case selective && s.IsAgentIntroduced():
			next = BoolFalse
		}
	}
	if next == BoolUnset && (s.Hierarchy == nil || !s.Hierarchy.ScheduledRun && !s.Hierarchy.RuntimeDispatch && !s.Hierarchy.RuntimeFollowup && s.Hierarchy.BackgroundUnread == BoolUnset) {
		return
	}
	h := s.hierarchy()
	h.ScheduledRun, h.RuntimeDispatch, h.RuntimeFollowup, h.BackgroundUnread = false, false, false, next
	s.setHierarchy(h)
}

// IsAgentIntroduced reports explicit agent_introduced or subagent/child ancestry (#19545).
func (s *Session) IsAgentIntroduced() bool {
	return s != nil && (s.AgentIntroduced() || s.IsSubagent || s.IsCodexSubagent() ||
		s.ParentSessionID != "" || s.AskingParentSessionID() != "" ||
		s.SubagentOrigin() != "" || (s.RootSessionID != "" && s.RootSessionID != s.SessionID))
}

// IsAssistantSubagent reports whether s is a subagent/child session or an unowned
// agent-introduced session (for example an Antigravity built-in subagent spawned inside
// the assistant directory, which older companions report with agent_introduced=true and
// started_by_persona=false without setting is_subagent or parent_session_id). Such rows
// must not be classified as top-level assistant conversations.
func (s Session) IsAssistantSubagent() bool {
	return s.IsSubagent || s.ParentSessionID != "" || s.AskingParentSessionID() != "" ||
		(s.RootSessionID != "" && s.RootSessionID != s.SessionID) ||
		(s.AgentIntroduced() && !s.StartedByPersona)
}

// TopicSummary returns the lightweight Conversation Topics rollup for an assistant conversation row, or nil when no
// durable board exists or topic summaries are unavailable. Shared with other copies of the row: do not mutate in place.
func (s *Session) TopicSummary() *ConversationTopicSummary {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.TopicSummary
}

// SetTopicSummary replaces the sparse Conversation Topics summary without mutating shared copies of the row.
func (s *Session) SetTopicSummary(summary *ConversationTopicSummary) {
	if s.TopicSummary().Equal(summary) {
		return
	}
	h := s.hierarchy()
	h.TopicSummary = summary.Clone()
	s.setHierarchy(h)
}

// ExecutionMachineID is the physical computer running a logical conversation's active segment when it differs from
// MachineID (SessionHierarchy.ExecutionMachineID); "" when running on MachineID or not switched across computers.
func (s *Session) ExecutionMachineID() wireids.MachineID {
	if s.Hierarchy == nil {
		return ""
	}
	return s.Hierarchy.ExecutionMachineID
}

// SetExecutionMachineID records the active segment's physical computer when it differs from MachineID ("" to clear),
// using copy-on-write so shared Session copies are never mutated in place.
func (s *Session) SetExecutionMachineID(id wireids.MachineID) {
	if s.ExecutionMachineID() == id {
		return
	}
	h := s.hierarchy()
	h.ExecutionMachineID = id
	s.setHierarchy(h)
}

// WithdrawnQueuedIDs returns recent client_msg_ids of messages removed from a session's native queue without entering
// the transcript (SessionHierarchy.WithdrawnQueuedIDs); nil when none. Shared with the row's other copies: do not
// mutate in place.
func (s *Session) WithdrawnQueuedIDs() []wireids.ClientMsgID {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.WithdrawnQueuedIDs
}

// SetWithdrawnQueuedIDs replaces the sparse withdrawn queued client_msg_id list (nil/empty to clear) using
// copy-on-write so shared Session copies are never mutated in place.
func (s *Session) SetWithdrawnQueuedIDs(ids []wireids.ClientMsgID) {
	if slices.Equal(s.WithdrawnQueuedIDs(), ids) {
		return
	}
	h := s.hierarchy()
	if len(ids) == 0 {
		h.WithdrawnQueuedIDs = nil
	} else {
		h.WithdrawnQueuedIDs = slices.Clone(ids)
	}
	s.setHierarchy(h)
}

// Bot returns the bot mark for a bot's session, or nil for every session that is no bot's (including an empty struct
// carrying neither an id nor a name). Shared with the row's other copies: do not mutate in place.
func (s *Session) Bot() *BotRef {
	if s == nil || s.Hierarchy == nil || s.Hierarchy.Bot == nil {
		return nil
	}
	if s.Hierarchy.Bot.ID == "" && s.Hierarchy.Bot.Name == "" {
		return nil
	}
	return s.Hierarchy.Bot
}

// IsBot reports whether s belongs to a bot (Session.Bot() != nil).
func (s *Session) IsBot() bool { return s.Bot() != nil }

// FromOrca reports whether the row is of a session that ran in Orca.
func (s *Session) FromOrca() bool {
	return s.SourceKind == SourceRuntime && s.SourceInstanceID == EngineOrca
}

// NamesItsApp reports whether a source_kind is of a session that an app lists as its own. Any other is of one that is listed from what its
// agent keeps, and says at most how it runs now.
func NamesItsApp(sourceKind string) bool {
	return sourceKind == SourceRuntime || sourceKind == SourceClaudeDesktop
}

// IsBotHome reports whether s is a bot's open Home Chat (Session.Bot() != nil && Session.Bot().Home).
func (s *Session) IsBotHome() bool {
	b := s.Bot()
	return b != nil && b.Home
}

// SetBot replaces the sparse bot mark copy-on-write (nil or empty id+name clears it and releases an empty Hierarchy).
func (s *Session) SetBot(bot *BotRef) {
	clean := bot.Sanitized()
	var cur *BotRef
	if s.Hierarchy != nil {
		cur = s.Hierarchy.Bot
	}
	if cur.Equal(clean) {
		return
	}
	h := s.hierarchy()
	h.Bot = clean
	s.setHierarchy(h)
}

// ReportedModels returns the launcher's configured pick -> expected upstream echoed model map for reply-model
// comparison (#43195), or nil when none is configured. Shared with other copies of the row: do not mutate in place.
func (s *Session) ReportedModels() map[string]string {
	if s == nil || s.Hierarchy == nil || len(s.Hierarchy.ReportedModels) == 0 {
		return nil
	}
	return s.Hierarchy.ReportedModels
}

// SetReportedModels replaces the sparse reported_models map copy-on-write (nil or empty clears it and releases an empty
// Hierarchy).
func (s *Session) SetReportedModels(m map[string]string) {
	if len(m) == 0 {
		if s.Hierarchy == nil || len(s.Hierarchy.ReportedModels) == 0 {
			return
		}
		h := s.hierarchy()
		h.ReportedModels = nil
		s.setHierarchy(h)
		return
	}
	if s.Hierarchy != nil && maps.Equal(s.Hierarchy.ReportedModels, m) {
		return
	}
	h := s.hierarchy()
	h.ReportedModels = maps.Clone(m)
	s.setHierarchy(h)
}
