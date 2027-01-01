package proto

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"hash/fnv"
	"reflect"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/wireids"
)

// A session is encoded on every list and push the hub sends, and the reflect encoder spent most of that time walking
// its hundred-odd fields, most of them empty. appendSession writes the same bytes field by field. sessionWire, with
// encoding/json's options, stays the reference: TestSessionWireMatchesReflect compares the two for each field, each
// kind of value and each way a session is encoded, so a field added to Session without a line here fails there.

// sessionWireLayout is the hash (sessionLayout) of the Session fields appendSession is written for. While Session's
// fields differ from them (a field added, renamed, retyped or retagged by a change that did not update this file),
// appendSession leaves every session to the reflect encoder: the session is sent whole, only slower, until its line
// here and this hash are brought up to date. TestSessionWireMatchesReflect fails meanwhile and prints the new hash.
// Derive the merged layout only after proving that it is the union of both incoming
// schemas. Removing either new field must reproduce the layout from the branch that
// did not add it. Any subsequent Session change still fails the layout comparison.
var sessionWireLayout = uint64(0xb8882e8568ca1de9)

var sessionWireCurrent = sessionLayout() == sessionWireLayout && hierarchyLayout() == hierarchyWireLayout

// sessionLayout hashes the name, type and tag of each of Session's fields, in order.
func sessionLayout() uint64 {
	return typeLayout(reflect.TypeFor[Session]())
}

// The nested values sessions carry most, background tasks and subagents (with their latest tool), are written by hand
// too, each type under its own layout hash: while one's fields differ from the ones written here, its values are left to
// the reflect encoder (value), the rest of the session still written here.
const (
	backgroundWireLayout   = 0x85eb0f1b026c3856
	subagentWireLayout     = 0xbf84f2ee699de074
	workflowToolWireLayout = 0x56c71f2c71223998
)

// hierarchyWireLayout is the layout hash of SessionHierarchy, SessionChildren and BotRef, whose members appendSession
// writes on the row: while any differs, appendSession leaves every session to the reflect encoder, as for sessionWireLayout.
const hierarchyWireLayout = 0x3c8ebc71b5f9950e

// hierarchyLayout hashes SessionHierarchy's fields, then SessionChildren's, then BotRef's.
func hierarchyLayout() uint64 {
	return (typeLayout(reflect.TypeFor[SessionHierarchy]())*31+typeLayout(reflect.TypeFor[SessionChildren]()))*31 +
		typeLayout(reflect.TypeFor[BotRef]())
}

var (
	backgroundWireCurrent = typeLayout(reflect.TypeFor[BackgroundTask]()) == backgroundWireLayout
	subagentWireCurrent   = typeLayout(reflect.TypeFor[Subagent]()) == subagentWireLayout &&
		typeLayout(reflect.TypeFor[WorkflowTool]()) == workflowToolWireLayout
)

// typeLayout hashes the name, type and tag of each of a struct type's fields, in order.
func typeLayout(t reflect.Type) uint64 {
	h := fnv.New64a()
	for i := range t.NumField() {
		f := t.Field(i)
		h.Write([]byte(f.Name + " " + f.Type.String() + " " + string(f.Tag) + "\n"))
	}
	return h.Sum64()
}

// appendSession appends to b what encoding sessionWire for s with encoding/json's options gives; false when s holds a
// value it leaves to that encoder (a time outside the years 0-9999, a nested value that does not encode), or when
// Session's fields are not the ones it was written for (sessionWireLayout), which then encodes s itself (the same
// bytes, or the same error).
func appendSession(b []byte, s *Session) ([]byte, bool) {
	if !sessionWireCurrent {
		return b, false
	}
	w := wireWriter{b: append(b, '{'), first: true, ok: true}
	if s.ToolLoop != nil {
		w.value(`"tool_loop":`, s.ToolLoop)
	}
	w.str(`"manager":`, s.Manager, true)
	w.str(`"machine_id":`, s.MachineID, false)
	w.str(`"session_id":`, s.SessionID, false)
	w.str(`"source_kind":`, s.SourceKind, true)
	w.str(`"source_thread_id":`, s.SourceThreadID, true)
	w.str(`"source_instance_id":`, s.SourceInstanceID, true)
	w.str(`"parent_thread_id":`, s.ParentThreadID, true)
	w.str(`"parent_session_id":`, s.ParentSessionID, true)
	w.str(`"root_session_id":`, s.RootSessionID, true)
	w.str(`"read_only_reason":`, s.ReadOnlyReason, true)
	if s.Capabilities != nil {
		w.value(`"capabilities":`, s.Capabilities)
	}
	w.boolean(`"is_subagent":`, s.IsSubagent, true)
	w.boolean(`"attached":`, s.Attached, true)
	w.boolean(`"can_fork":`, s.CanFork, true)
	w.boolean(`"started_by_persona":`, s.StartedByPersona, false)
	w.boolean(`"assistant":`, s.Assistant, false)
	w.boolean(`"archived":`, s.Archived, true)
	w.boolean(`"title_manual":`, s.TitleManual, true)
	w.boolean(`"bypass_available":`, s.BypassAvailable, true)
	if s.Tags != nil { // omitempty on *[]string drops only a nil pointer; a non-nil one is written, even when its slice is nil or empty (as the reflect encoder does)
		if len(*s.Tags) == 0 {
			w.key(`"tags":`)
			if *s.Tags == nil {
				w.b = append(w.b, "null"...)
			} else {
				w.b = append(w.b, '[', ']')
			}
		} else {
			w.strs(`"tags":`, *s.Tags)
		}
	}
	w.str(`"title":`, s.Title, false)
	w.str(`"cwd":`, s.Cwd, false)
	w.str(`"workspace_cwd":`, s.WorkspaceCwd, true)
	w.str(`"repo_root":`, s.RepoRoot, true)
	w.str(`"worktree":`, s.Worktree, true)
	w.str(`"branch":`, s.Branch, true)
	w.str(`"status":`, s.Status, false)
	w.str(`"pane_id":`, s.PaneID, true)
	w.str(`"tab_id":`, s.TabID, true)
	w.str(`"workspace_id":`, s.WorkspaceID, true)
	w.str(`"agent_name":`, s.AgentName, true)
	w.str(`"codex_route":`, s.CodexRoute, true)
	w.str(`"codex_route_note":`, s.CodexRouteNote, true)
	w.str(`"agent":`, s.Agent, true)
	w.str(`"agent_label":`, s.AgentLabel, true)
	w.str(`"agent_surface":`, s.AgentSurface, true)
	w.str(`"launcher":`, s.Launcher, true)
	w.str(`"model":`, s.Model, true)
	if s.RequestedModel != nil {
		w.str(`"requested_model":`, *s.RequestedModel, false)
	}
	w.str(`"permission_mode":`, s.PermissionMode, true)
	w.str(`"effort":`, s.Effort, true)
	if s.PendingEffort != nil {
		w.str(`"pending_effort":`, *s.PendingEffort, false)
	}
	w.boolean(`"effort_change_failed":`, s.EffortChangeFailed, true)
	w.boolean(`"context_restart_recommended":`, s.ContextRestartRecommended, true)
	w.boolean(`"off_launcher":`, s.OffLauncher, true)
	w.boolean(`"native_turn_verified":`, s.NativeTurnVerified, true)
	w.boolean(`"auto_degraded":`, s.AutoDegraded, true)
	w.boolean(`"unseen_result":`, s.UnseenResult, true)
	if s.SpaceRole != SessionSpaceOrdinary {
		w.str(`"space_role":`, string(s.SpaceRole.PaneSpaceRole()), false)
	}
	if s.BackgroundStalledSince != 0 {
		w.time(`"background_stalled_since":`, s.BackgroundStalledSince.Time())
	}
	if s.ForegroundStalledSince != 0 {
		w.time(`"foreground_stalled_since":`, s.ForegroundStalledSince.Time())
	}
	if s.Ultracode != nil {
		w.boolean(`"ultracode":`, *s.Ultracode, false)
	}
	w.str(`"ultracode_note":`, s.UltracodeNote, true)
	if s.UltracodeLostAt != nil {
		w.time(`"ultracode_lost_at":`, *s.UltracodeLostAt)
	}
	if s.SessionPending != nil {
		if s.PendingPermissionMode != nil {
			w.str(`"pending_permission_mode":`, *s.PendingPermissionMode, false)
		}
		w.boolean(`"permission_change_failed":`, s.PermissionChangeFailed, true)
		w.boolean(`"updates_paused":`, s.UpdatesPaused, true)
		w.integer(`"updates_paused_count":`, int64(s.UpdatesPausedCount), true)
	}
	if pending := s.PendingSwitchValue(); pending != nil {
		w.value(`"pending_switch":`, pending)
	}
	if pending := s.PendingModelValue(); pending != nil {
		w.value(`"pending_model":`, pending)
	}
	w.integer(`"context_tokens":`, int64(s.ContextTokens), true)
	w.integer(`"context_window":`, int64(s.ContextWindow), true)
	w.strs(`"efforts":`, s.Efforts)
	w.str(`"service_tier":`, s.ServiceTier, true)
	if len(s.ServiceTiers) > 0 {
		w.value(`"service_tiers":`, s.ServiceTiers)
	}
	w.str(`"space":`, s.Space, true)
	if s.ModelPick != nil {
		w.value(`"model_pick":`, s.ModelPick)
	}
	if s.ArchiveChangedAt != nil {
		w.time(`"archive_changed_at":`, *s.ArchiveChangedAt)
	}
	if s.NativeArchive != nil {
		w.value(`"native_archive":`, s.NativeArchive)
	}
	w.str(`"origin":`, s.Origin, true)
	w.str(`"origin_ref":`, s.OriginRef, true)
	w.str(`"opened_by":`, s.OpenedBy, true)
	if s.Compaction != nil {
		w.value(`"compaction":`, s.Compaction)
	}
	w.strs(`"channels":`, s.Channels)
	w.str(`"space_kind":`, s.SpaceKind, true)
	w.str(`"space_id":`, s.SpaceID, true)
	w.str(`"space_name":`, s.SpaceName, true)
	w.integer(`"space_index":`, int64(s.SpaceIndex), true)
	w.integer(`"slot_index":`, int64(s.SlotIndex), true)
	w.str(`"parent_space_id":`, s.ParentSpaceID, true)
	w.str(`"slot_id":`, s.SlotID, true)
	w.str(`"slot_name":`, s.SlotName, true)
	if s.PaneIndex != nil {
		w.integer(`"pane_index":`, int64(*s.PaneIndex), false)
	}
	w.str(`"state":`, s.State, false)
	w.boolean(`"background_working":`, s.BackgroundWorking, true)
	w.boolean(`"background_waiting":`, s.BackgroundWaiting, true)
	w.boolean(`"woke_by_task":`, s.WokeByTask, true)
	w.boolean(`"starting":`, s.Starting, true)
	w.boolean(`"quiet":`, s.Quiet, true)
	w.boolean(`"awaiting_first_message":`, s.AwaitingFirstMessage, true)
	w.integer(`"queued_relayed":`, int64(s.QueuedRelayed), true)
	w.time(`"seen_at":`, s.SeenAt) // time.Time is a struct, never empty, so omitempty keeps it
	w.time(`"state_since":`, s.StateSince)
	w.strs(`"queued":`, s.Queued)
	if s.Undelivered != nil {
		w.value(`"undelivered":`, s.Undelivered)
	}
	if len(s.Background) > 0 {
		if backgroundWireCurrent {
			w.key(`"background":`)
			w.backgroundTasks(s.Background)
		} else {
			w.value(`"background":`, &s.Background)
		}
	}
	if len(s.Subagents) > 0 {
		if subagentWireCurrent {
			w.key(`"subagents":`)
			w.subagents(s.Subagents)
		} else {
			w.value(`"subagents":`, &s.Subagents)
		}
	}
	if len(s.Workflows) > 0 {
		w.value(`"workflows":`, &s.Workflows)
	}
	if s.Loop != nil {
		w.value(`"loop":`, s.Loop)
	}
	if s.Goal != nil {
		w.value(`"goal":`, s.Goal)
	}
	if s.Plan != nil {
		w.value(`"plan":`, s.Plan)
	}
	if len(s.Ports) > 0 {
		w.value(`"ports":`, &s.Ports)
	}
	w.time(`"updated_at":`, s.UpdatedAt)
	w.str(`"last_text":`, s.LastText, true)
	w.str(`"asks":`, s.Asks, true)
	w.boolean(`"ultracode_pending":`, s.UltracodePending, true)
	w.boolean(`"asks_read":`, s.AsksRead, true)
	w.boolean(`"awaits_reply":`, s.AwaitsReply, true)
	w.boolean(`"turn_error_resumes":`, s.TurnErrorResumes, true)
	w.boolean(`"turn_error_after_work":`, s.TurnErrorAfterWork, true)
	if s.TitleSource != TitleSourceUnknown {
		w.str(`"title_source":`, s.TitleSource.String(), false)
	}
	w.boolean(`"suggestion_risky":`, s.SuggestionRisky, true)
	w.boolean(`"bypass_pending":`, s.BypassPending, true)
	w.str(`"turn_error":`, s.TurnError, true)
	w.str(`"turn_error_kind":`, s.TurnErrorKind, true)
	if s.TurnErrorResetsAt != nil {
		w.time(`"turn_error_resets_at":`, *s.TurnErrorResetsAt)
	}
	w.str(`"turn_error_code":`, s.TurnErrorCode, true)
	if s.ModelFallback != nil {
		w.value(`"model_fallback":`, s.ModelFallback)
	}
	if s.ModelRestore != nil {
		w.value(`"model_restore":`, s.ModelRestore)
	}
	if s.Work != nil {
		w.value(`"work":`, s.Work)
	}
	w.str(`"activity":`, s.Activity, true)
	if s.ActivityAt != nil {
		w.time(`"activity_at":`, *s.ActivityAt)
	}
	w.integer(`"rev":`, s.Rev, true)
	w.integer(`"pending_interactions":`, int64(s.PendingInteractions), false)
	w.str(`"suggestion":`, s.Suggestion, true)
	w.str(`"start_error":`, s.StartError, true)
	w.str(`"start_error_code":`, s.StartErrorCode, true)
	if len(s.StartErrorArgs) > 0 {
		w.value(`"start_error_args":`, &s.StartErrorArgs)
	}
	if s.Todo != nil {
		w.value(`"todo":`, s.Todo)
	}
	w.str(`"spawn_from":`, s.SpawnFrom, true)
	w.str(`"attention_reason":`, s.AttentionReason, true)
	w.str(`"failure_reason":`, s.FailureReason, true)
	w.str(`"external_url":`, s.ExternalURL, true)
	w.str(`"chat":`, s.Chat, true)
	w.str(`"topic":`, s.Topic, true)
	w.strs(`"dispatched":`, s.Dispatched)
	w.strs(`"also_open_in":`, s.AlsoOpenIn)
	w.str(`"host":`, s.Host, true)
	if h := s.Hierarchy; h != nil { // sessionWire's hierarchy members, keys of the row itself (compatibility.go)
		w.str(`"quota_scope":`, h.QuotaScope, true)
		w.boolean(`"hidden_by_directory":`, h.HiddenByDirectory, true)
		w.boolean(`"session_hidden":`, h.SessionHidden, true)
		w.str(`"runtime_read_turn":`, h.RuntimeReadTurn, true)
		w.boolean(`"runtime_marked_unread":`, h.RuntimeMarkedUnread, true)
		if !h.RuntimeReadAt.IsZero() {
			w.time(`"runtime_read_at":`, h.RuntimeReadAt)
		}
		if h.CompletedTodo != nil {
			w.value(`"completed_todo":`, h.CompletedTodo)
		}
		w.str(`"parent_agent_id":`, h.ParentAgentID, true)
		if !h.StartedAt.IsZero() {
			w.time(`"started_at":`, h.StartedAt)
		}
		w.str(`"creation_id":`, h.CreationID, true)
		w.str(`"asking_parent_session_id":`, h.AskingParentSessionID, true)
		w.str(`"folded_under":`, h.FoldedUnder, true)
		w.str(`"folded_under_machine_id":`, h.FoldedUnderMachineID, true)
		w.str(`"folded_as":`, h.FoldedAs, true)
		w.str(`"folded_side":`, h.FoldedSide, true)
		w.str(`"parent_machine_id":`, h.ParentMachineID, true)
		w.str(`"a2a_task_id":`, h.A2ATaskID, true)
		w.str(`"subagent_origin":`, h.SubagentOrigin, true)
		if c := h.Children; c != nil {
			w.key(`"children":`)
			w.open()
			w.integer(`"total":`, int64(c.Total), false)
			w.integer(`"working":`, int64(c.Working), true)
			w.integer(`"needs_you":`, int64(c.NeedsYou), true)
			w.integer(`"workers":`, int64(c.Workers), true)
			w.integer(`"sides":`, int64(c.Sides), true)
			w.integer(`"sides_working":`, int64(c.SidesWorking), true)
			w.integer(`"sides_needs_you":`, int64(c.SidesNeedsYou), true)
			w.integer(`"sides_unread":`, int64(c.SidesUnread), true)
			w.close()
		}
		if len(h.EngineHistory) > 0 {
			w.value(`"engine_history":`, &h.EngineHistory)
		}
		w.strs(`"aliases":`, h.Aliases)
		if len(h.BackgroundEnded) > 0 {
			if backgroundWireCurrent {
				w.key(`"background_ended":`)
				w.backgroundTasks(h.BackgroundEnded)
			} else {
				w.value(`"background_ended":`, &h.BackgroundEnded)
			}
		}
		if h.ContextBreakdown != nil {
			w.value(`"context_breakdown":`, h.ContextBreakdown)
		}
		w.boolean(`"deleted":`, h.Deleted, true)
		w.integer(`"output_tokens":`, int64(h.OutputTokens), true)
		if len(h.QueuedUnconfirmed) > 0 {
			w.value(`"queued_unconfirmed":`, &h.QueuedUnconfirmed)
		}
		w.integer(`"queued_internal":`, int64(h.QueuedInternal), true)
		w.integer(`"queued_internal_unconfirmed":`, int64(h.QueuedInternalUnconfirmed), true)
		w.clientMsgIDs(`"withdrawn_queued_ids":`, h.WithdrawnQueuedIDs)
		if h.View != nil {
			w.value(`"view":`, h.View)
		}
		w.boolean(`"botmux_external_trigger":`, h.BotmuxExternalTrigger, true)
		w.str(`"botmux_external_trigger_reason":`, string(h.BotmuxExternalTriggerReason), true)
		if h.PromptCache != nil {
			w.value(`"prompt_cache":`, h.PromptCache)
		}
		if !h.ContextSampleAt.IsZero() {
			w.time(`"context_sample_at":`, h.ContextSampleAt)
		}
		if len(h.Routes) > 0 {
			w.value(`"routes":`, &h.Routes)
		}
		if h.RouteLease != nil {
			w.value(`"route_lease":`, h.RouteLease)
		}
		w.boolean(`"external_turn":`, h.ExternalTurn, true)
		w.boolean(`"goal_turn":`, h.GoalTurn, true)
		if h.ArchiveSource != nil {
			w.value(`"archive_source":`, h.ArchiveSource)
		}
		w.boolean(`"agent_introduced":`, h.AgentIntroduced, true)
		w.boolean(`"listed_in_agents":`, h.ListedInAgents, true)
		w.boolean(`"hidden_in_agents":`, h.HiddenInAgents, true)
		w.boolean(`"scheduled_run":`, h.ScheduledRun, true)
		w.boolean(`"runtime_dispatch":`, h.RuntimeDispatch, true)
		w.boolean(`"runtime_followup":`, h.RuntimeFollowup, true)
		w.boolean(`"quiet_end":`, h.QuietEnd, true)
		if !h.SaidAt.IsZero() {
			w.time(`"said_at":`, h.SaidAt)
		}
		if h.BackgroundUnread != BoolUnset {
			w.boolean(`"background_unread":`, h.BackgroundUnread == BoolTrue, false)
		}
		if h.TopicSummary != nil {
			w.value(`"topic_summary":`, h.TopicSummary)
		}
		w.str(`"execution_machine_id":`, string(h.ExecutionMachineID), true)
		w.str(`"activity_summary":`, h.ActivitySummary, true)
		w.str(`"activity_original":`, h.ActivityOriginal, true)
		w.str(`"current_cwd":`, h.CurrentCwd, true)
		w.str(`"current_worktree":`, h.CurrentWorktree, true)
		w.str(`"current_branch":`, h.CurrentBranch, true)
		if b := h.Bot; b != nil {
			w.key(`"bot":`)
			w.open()
			w.str(`"id":`, string(b.ID), false)
			w.str(`"name":`, b.Name, false)
			w.boolean(`"home":`, b.Home, false)
			w.boolean(`"untitled":`, b.Untitled, true)
			w.boolean(`"blocked":`, b.Blocked, true)
			w.close()
		}
		if len(h.ReportedModels) > 0 {
			w.value(`"reported_models":`, h.ReportedModels)
		}
		if !h.SnoozedUntil.IsZero() {
			w.time(`"snoozed_until":`, h.SnoozedUntil)
		}
		w.boolean(`"restart_gone":`, h.RestartGone, true)
		w.boolean(`"native_suggestion_pending":`, h.NativeSuggestionPending, true)
	}
	w.currentSummary(s)
	return append(w.b, '}'), w.ok
}

// wireWriter writes an object's members, as the reflect encoder does with encoding/json's options; ok turns false on
// a value it does not write.
type wireWriter struct {
	b         []byte
	first, ok bool
}

// key starts a member; k is its quoted name and colon.
func (w *wireWriter) key(k string) {
	if !w.first {
		w.b = append(w.b, ',')
	}
	w.first = false
	w.b = append(w.b, k...)
}

func (w *wireWriter) str(k, v string, omitEmpty bool) {
	if omitEmpty && v == "" {
		return
	}
	w.key(k)
	w.b = appendWireString(w.b, v)
}

func (w *wireWriter) boolean(k string, v, omitEmpty bool) {
	if omitEmpty && !v {
		return
	}
	w.key(k)
	w.b = strconv.AppendBool(w.b, v)
}

func (w *wireWriter) integer(k string, v int64, omitEmpty bool) {
	if omitEmpty && v == 0 {
		return
	}
	w.key(k)
	w.b = strconv.AppendInt(w.b, v, 10)
}

// strs writes a []string under omitempty: nothing for an empty one.
func (w *wireWriter) strs(k string, v []string) {
	if len(v) == 0 {
		return
	}
	w.key(k)
	w.b = append(w.b, '[')
	for i, s := range v {
		if i > 0 {
			w.b = append(w.b, ',')
		}
		w.b = appendWireString(w.b, s)
	}
	w.b = append(w.b, ']')
}

// clientMsgIDs writes a []wireids.ClientMsgID under omitempty: nothing for an empty one.
func (w *wireWriter) clientMsgIDs(k string, v []wireids.ClientMsgID) {
	if len(v) == 0 {
		return
	}
	w.key(k)
	w.b = append(w.b, '[')
	for i, id := range v {
		if i > 0 {
			w.b = append(w.b, ',')
		}
		w.b = appendWireString(w.b, string(id))
	}
	w.b = append(w.b, ']')
}

// currentSummary writes the derived one-line progress text without allocating. A Session does not store the field:
// it is omitted for every non-working row and for a working row with no visible activity or last text.
func (w *wireWriter) currentSummary(s *Session) {
	src := currentSummarySource(s)
	if src == "" {
		return
	}
	var buf [currentSummaryMax * utf8.UTFMax]byte
	text := appendCurrentSummaryText(buf[:0], src)
	w.key(`"current_summary":`)
	w.b = appendWireBytes(w.b, text)
}

// time writes t as time.Time's MarshalJSON does (RFC 3339 with nanoseconds); a year it refuses is left to it.
func (w *wireWriter) time(k string, t time.Time) {
	if y := t.Year(); y < 0 || y > 9999 {
		w.ok = false
		return
	}
	if _, off := t.Zone(); off <= -24*60*60 || off >= 24*60*60 {
		w.ok = false
		return
	}
	w.key(k)
	w.b = append(t.AppendFormat(append(w.b, '"'), time.RFC3339Nano), '"')
}

// open and close write a nested object around its members, after its key.
func (w *wireWriter) open() {
	w.b = append(w.b, '{')
	w.first = true
}

func (w *wireWriter) close() {
	w.b = append(w.b, '}')
	w.first = false
}

// backgroundTasks writes a non-empty []BackgroundTask as the reflect encoder does.
func (w *wireWriter) backgroundTasks(list []BackgroundTask) {
	w.b = append(w.b, '[')
	for i := range list {
		if i > 0 {
			w.b = append(w.b, ',')
		}
		t := &list[i]
		w.open()
		w.str(`"id":`, string(t.ID), false)
		w.str(`"kind":`, string(t.Kind), false)
		w.str(`"description":`, t.Description, true)
		w.str(`"command":`, t.Command, true)
		w.str(`"output_file":`, t.OutputFile, true)
		w.time(`"started_at":`, t.StartedAt)
		if t.ExpiresAt != nil {
			w.time(`"expires_at":`, *t.ExpiresAt)
		}
		w.str(`"run_id":`, string(t.RunID), true)
		w.str(`"status":`, string(t.Status), true)
		if t.EndedAt != nil {
			w.time(`"ended_at":`, *t.EndedAt)
		}
		if t.ExitCode != nil {
			w.integer(`"exit_code":`, int64(*t.ExitCode), false)
		}
		w.boolean(`"moved_from_foreground":`, t.MovedFromForeground, true)
		w.boolean(`"daemon":`, t.Daemon, true)
		w.close()
	}
	w.b = append(w.b, ']')
}

// subagents writes a non-empty []Subagent as the reflect encoder does.
func (w *wireWriter) subagents(list []Subagent) {
	w.b = append(w.b, '[')
	for i := range list {
		if i > 0 {
			w.b = append(w.b, ',')
		}
		a := &list[i]
		w.open()
		w.str(`"id":`, a.ID, false)
		w.str(`"session_id":`, a.SessionID, false)
		w.str(`"type":`, a.Type, true)
		w.str(`"description":`, a.Description, true)
		w.str(`"tool_use_id":`, a.ToolUseID, true)
		w.str(`"parent_id":`, a.ParentID, true)
		w.boolean(`"fork":`, a.Fork, true)
		w.boolean(`"running":`, a.Running, false)
		w.boolean(`"background":`, a.Background, true)
		w.time(`"started_at":`, a.StartedAt) // omitempty keeps a time, a struct
		w.time(`"updated_at":`, a.UpdatedAt)
		w.str(`"last_text":`, a.LastText, true)
		w.integer(`"steps":`, int64(a.Steps), true)
		if t := a.LastTool; t != nil {
			w.key(`"last_tool":`)
			w.open()
			w.str(`"id":`, t.ID, true)
			w.str(`"name":`, t.Name, false)
			w.str(`"summary":`, t.Summary, false)
			w.close()
		}
		w.str(`"model":`, a.Model, true)
		w.integer(`"tokens":`, int64(a.Tokens), true)
		w.close()
	}
	w.b = append(w.b, ']')
}

// value writes a nested value (a struct, a list of them, a map) as encoding/json does, straight after the key: these
// have many fields of their own and are set on fewer sessions, so they are not written out by hand. v is a pointer (to
// the field, for a list or a map), so passing it allocates nothing.
func (w *wireWriter) value(k string, v any) {
	w.key(k)
	buf := nestedBuffers.Get().(*bytes.Buffer)
	*buf = *bytes.NewBuffer(w.b) // writes go on after w.b, into its room when there is some
	if jsonv2.MarshalWrite(buf, v, json.DefaultOptionsV1()) != nil {
		w.ok = false // json.Marshal's options, so the same bytes and the same failures
	}
	w.b = buf.Bytes()
	*buf = bytes.Buffer{}
	nestedBuffers.Put(buf)
}

// nestedBuffers are the bytes.Buffers value hands json/v2, which writes into one in place.
var nestedBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

const wireHex = "0123456789abcdef"

// wirePlain is the ASCII bytes appendWireString and appendWireBytes write as they are.
var wirePlain = func() (plain [256]bool) {
	for c := ' '; c < utf8.RuneSelf; c++ {
		plain[c] = c != '"' && c != '\\' && c != '<' && c != '>' && c != '&'
	}
	return plain
}()

// appendWireString appends s quoted as encoding/json writes a string: '"', '\\' and the control characters escaped
// (\b, \f, \n, \r, \t or \u00XX), '<', '>', '&', U+2028 and U+2029 as \uXXXX, and each byte that is not UTF-8 as
// U+FFFD.
func appendWireString(b []byte, s string) []byte {
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if wirePlain[c] {
				for i++; i < len(s) && wirePlain[s[i]]; i++ {
				}
				continue
			}
			b = append(b, s[start:i]...)
			switch c {
			case '"', '\\':
				b = append(b, '\\', c)
			case '\b':
				b = append(b, '\\', 'b')
			case '\f':
				b = append(b, '\\', 'f')
			case '\n':
				b = append(b, '\\', 'n')
			case '\r':
				b = append(b, '\\', 'r')
			case '\t':
				b = append(b, '\\', 't')
			default:
				b = append(b, '\\', 'u', '0', '0', wireHex[c>>4], wireHex[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			b = append(append(b, s[start:i]...), "\ufffd"...)
		case r == '\u2028' || r == '\u2029':
			b = append(append(b, s[start:i]...), '\\', 'u', '2', '0', '2', wireHex[r&0xf])
		default:
			i += n
			continue
		}
		i += n
		start = i
	}
	return append(append(b, s[start:]...), '"')
}

// appendWireBytes writes valid UTF-8 bytes as appendWireString writes the same text, without converting them to a
// string.
func appendWireBytes(b, s []byte) []byte {
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if wirePlain[c] {
				for i++; i < len(s) && wirePlain[s[i]]; i++ {
				}
				continue
			}
			b = append(b, s[start:i]...)
			switch c {
			case '"', '\\':
				b = append(b, '\\', c)
			case '\b':
				b = append(b, '\\', 'b')
			case '\f':
				b = append(b, '\\', 'f')
			case '\n':
				b = append(b, '\\', 'n')
			case '\r':
				b = append(b, '\\', 'r')
			case '\t':
				b = append(b, '\\', 't')
			default:
				b = append(b, '\\', 'u', '0', '0', wireHex[c>>4], wireHex[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, n := utf8.DecodeRune(s[i:])
		switch {
		case r == '\u2028' || r == '\u2029':
			b = append(append(b, s[start:i]...), '\\', 'u', '2', '0', '2', wireHex[r&0xf])
		default:
			i += n
			continue
		}
		i += n
		start = i
	}
	return append(append(b, s[start:]...), '"')
}
