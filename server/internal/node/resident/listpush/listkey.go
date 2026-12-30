// Package listpush owns the session list bytes the hub last received, patch bases,
// answer epochs, incomplete-list throttling and coalesced build scheduling.
//
//persona:layer application
package listpush

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ListKey ignores fields that churn without meaning. Preallocate the previous key's length
// when known. Lists change little between publishes.
func ListKey(list []proto.Session, size int) string {
	return ListKeyWithCompleteness(list, size, false)
}

// ListKeyWithCompleteness is ListKey prefixed when incomplete so transitioning from an incomplete
// list to a complete list with identical rows still publishes.
func ListKeyWithCompleteness(list []proto.Session, size int, incomplete bool) string {
	var w keyWriter
	w.b.Grow(size)
	if incomplete {
		w.b.WriteString("incomplete:")
	}
	for i := range list {
		s := &list[i]
		w.str(s.SessionID, '|')
		w.str(s.Status, '|')
		w.str(s.Title, '|')
		w.str(s.PaneID, '|')
		w.str(s.SpaceName, '|')
		if s.SpaceRole != proto.SessionSpaceOrdinary { // a space becomes the home space under the same id and label
			w.str(string(s.SpaceRole.PaneSpaceRole()), '|')
		}
		w.str(s.ParentSpaceID, '|')
		w.str(s.SlotName, '|')
		w.str(s.LastText, '|')
		if s.NativeTurnVerified {
			w.b.WriteString("native-turn-verified|")
		}
		w.int(s.UpdatedAt.Unix()/10, '|')
		w.quotes(s.Queued)
		if h := s.Hierarchy; h != nil && len(h.QueuedUnconfirmed) > 0 {
			fmt.Fprintf(&w.b, "unconfirmed:%v", h.QueuedUnconfirmed)
		}
		if h := s.Hierarchy; h != nil && len(h.WithdrawnQueuedIDs) > 0 {
			w.b.WriteString("withdrawn-queued:")
			for _, id := range h.WithdrawnQueuedIDs {
				w.quote(string(id), ',')
			}
		}
		w.b.WriteByte('|')
		w.str(s.Suggestion, '|')
		if s.NativeSuggestionPending() {
			w.b.WriteString("sug-pending|")
		}
		w.str(s.SpawnFrom, '\n')
		w.b.WriteString("hierarchy:")
		w.quote(s.ParentThreadID, '/')
		w.quote(s.ParentSessionID, '/')
		w.quote(s.ParentAgentID(), '/')
		w.quote(s.RootSessionID, '/')
		w.str(strconv.FormatBool(s.IsSubagent), '/')
		w.quote(s.RepoRoot, '/')
		w.quote(s.Worktree, '/')
		w.quote(s.Branch, '/')
		w.quote(s.SpaceID, '/')
		w.quote(s.SpaceKind, '\n')
		if h := s.Hierarchy; h != nil && (h.CurrentCwd != "" || h.CurrentWorktree != "" || h.CurrentBranch != "") {
			w.b.WriteString("current-place:")
			w.quote(h.CurrentCwd, '/')
			w.quote(h.CurrentWorktree, '/')
			w.quote(h.CurrentBranch, '\n')
		}
		if h := s.Hierarchy; h != nil { // the node's of it: when it began, the parent a blocked runtime child asks for
			w.b.WriteString("lineage:")
			w.quote(h.AskingParentSessionID, '/')
			w.int(unixOf(&h.StartedAt), '/')
			// Keep the existing key for ordinary rows and encode each runtime hint independently.
			if h.RuntimeFollowup || h.RuntimeDispatch || h.ScheduledRun {
				w.str(strconv.FormatBool(h.RuntimeFollowup), '/')
				w.str(strconv.FormatBool(h.RuntimeDispatch), '/')
				w.str(strconv.FormatBool(h.ScheduledRun), '/')
			}
			if h.QuietEnd {
				w.b.WriteString("quiet:")
				w.int(unixOf(&h.SaidAt), '/')
				w.int(unixOf(&h.RuntimeReadAt), '/')
			}
			if bot := s.Bot(); bot != nil {
				w.b.WriteString("bot:")
				w.quote(string(bot.ID), '/')
				w.quote(bot.Name, '/')
				w.str(strconv.FormatBool(bot.Home), '/')
				if bot.Untitled {
					w.str("untitled", '/')
				}
			}
			w.str(strconv.FormatBool(h.AgentIntroduced), '\n')
		}
		if a := s.Aliases(); len(a) > 0 { // the ids its conversation went by, which the manager finds it by (agyaliases.go)
			w.b.WriteString("aliases:")
			w.quotes(a)
			w.b.WriteByte('\n')
		}
		if s.TitleSource != proto.TitleSourceUnknown || s.TitleManual || s.OutputTokensValue() != 0 {
			w.b.WriteString("naming:")
			w.quote(s.TitleSource.String(), '/')
			w.str(strconv.FormatBool(s.TitleManual), '/')
			w.int(int64(s.OutputTokensValue()), '\n')
		}
		writeContextBreakdownKey(&w, s.ContextBreakdown())
		writeUltracodeKey(&w, s)
		if q := s.PendingModelValue(); q != nil {
			w.b.WriteString("pending_model:")
			w.quote(q.Model, '/')
			w.quote(q.Effort, '/')
			w.int(q.At.UnixNano(), '/')
			w.quote(q.Error, '\n')
		}
		if s.ServiceTier != "" || len(s.ServiceTiers) > 0 {
			fmt.Fprintf(&w.b, "speed:%q/%v\n", s.ServiceTier, s.ServiceTiers)
		}
		// A late runtime probe can classify an idle turn without a new revision
		// or a known code. Keep diagnostics out of this long-lived comparison key.
		if s.TurnError != "" || s.TurnErrorKind != "" {
			fmt.Fprintf(&w.b, "turn-error:%x/%q/%t/%d\n", sha256.Sum256([]byte(s.TurnError)), s.TurnErrorKind, s.TurnErrorAfterWork, unixOf(s.TurnErrorResetsAt))
		}
		// A completed background scan can discover a fallback without a new transcript revision or status.
		if s.ModelFallback != nil || s.TurnErrorCode != "" {
			writeModelFallbackKey(&w, s.ModelFallback, s.TurnErrorCode)
		}
		if s.ModelRestore != nil { // a restore asked (model_restore.go): no new revision says so
			w.b.WriteString("model-restore:")
			w.quote(s.ModelRestore.State, '/')
			w.quote(s.ModelRestore.To, '/')
			w.int(s.ModelRestore.At.UnixNano(), '\n')
		}
		if s.Activity != "" { // a new step shows at once, not with the next 10 s of updated_at
			w.b.WriteString("activity:")
			w.str(s.Activity, '/')
			w.str(s.ActivityOriginal(), '/') // words past the line's 40 characters (#24758)
			w.int(unixOf(s.ActivityAt), '\n')
		}
		// Restored runtime metadata changes assistant classification without a new runtime event. An engine runtime's
		// session names the workspace it is in (runtimeworkspaces.go): a move to another is a change.
		if s.SourceKind == "runtime" {
			w.b.WriteString("runtime-state:")
			w.quote(s.Cwd, '/')
			w.quote(s.Launcher, '/')
			w.str(strconv.FormatBool(s.StartedByPersona), '/')
			w.quote(s.WorkspaceID, '\n')
			// A manual reminder or a new receipt target can leave the transcript revision unchanged.
			if turn := s.RuntimeReadTurn(); turn != "" {
				w.b.WriteString("runtime-read:")
				w.quote(turn, '/')
				w.str(strconv.FormatBool(s.RuntimeMarkedUnread()), '\n')
			}
		}
		// A new reason or link alone is a change.
		w.b.WriteString("attention:")
		w.quote(s.AttentionReason, '/')
		w.quote(s.FailureReason, '/')
		w.str(s.ExternalURL, '\n')
		// A topic dispatched or a session's chat known: the todos follow it at once.
		if s.Chat != "" || len(s.Dispatched) > 0 || s.BotmuxExternalTrigger() {
			w.b.WriteString("botmux:")
			w.str(s.Chat, '/')
			w.str(s.Topic, '/')
			w.quotes(s.Dispatched)
			if s.BotmuxExternalTrigger() {
				w.b.WriteString("/ext:")
				w.b.WriteString(string(s.BotmuxExternalTriggerReason()))
			}
			w.b.WriteByte('\n')
		}
		// The pane's place in its tab, present or not: a swap or a closed shell pane changes only this (and 0 is not none).
		w.b.WriteString("pane:")
		w.str(s.SlotID, '/')
		w.int(int64(s.SlotIndex), '/')
		if s.PaneIndex != nil {
			w.int(int64(*s.PaneIndex), '\n')
		} else {
			w.str("none", '\n')
		}
		if c := s.Compaction; c != nil {
			w.b.WriteString("compaction:")
			w.str(c.State, '/')
			w.int(c.StartedAt.Unix(), '\n')
		}
		if s.ContextRestartRecommended {
			w.b.WriteString("context-restart\n")
		}
		// A Codex thread's effort, which may change on the computer without a turn (codex_effort.go).
		if len(s.Efforts) > 0 {
			fmt.Fprintf(&w.b, "effort:%s/%v\n", s.Effort, s.Efforts)
		}
		// The model, mode and effort the phone just switched show at once (#6334): such a change alone comes with no new
		// revision or status, and updated_at counts only in steps of 10 s.
		if s.Model != "" || s.PermissionMode != "" || s.Effort != "" {
			w.b.WriteString("modes:")
			w.quote(s.Model, '/')
			w.quote(s.PermissionMode, '/')
			w.quote(s.Effort, '\n')
		}
		if s.PendingEffort != nil {
			w.b.WriteString("pending-effort:")
			w.quote(*s.PendingEffort, '/')
			w.str(strconv.FormatBool(s.EffortChangeFailed), '\n')
		}
		if s.OffLauncher { // the scan of running claudes flips it with no turn of the agent (offlauncher.go)
			w.b.WriteString("off-launcher\n")
		}
		w.b.WriteString("source:")
		w.str(s.SourceKind, '/')
		w.str(s.SourceThreadID, '/')
		w.str(s.SourceInstanceID, '/')
		w.str(s.ReadOnlyReason, '/')
		w.caps(s.Capabilities)
		w.b.WriteByte('/')
		w.str(strconv.FormatBool(s.Attached), '/')
		w.str(s.CodexRoute, '/')
		w.str(s.CodexRouteNote, '\n')
		for _, t := range s.Background {
			w.str(string(t.ID), ',')
			w.str(strconv.FormatBool(t.Daemon), ',')
		}
		w.str(strconv.FormatBool(s.BackgroundWaiting), ',')
		w.str(strconv.FormatUint(uint64(s.BackgroundStalledSince), 10), '\n') // a stall that begins or ends changes the row; its time is fixed while it lasts
		if s.ForegroundStalledSince != 0 {
			w.b.WriteString("foreground-stalled:")
			w.int(int64(s.ForegroundStalledSince), '\n')
		}
		for _, t := range s.BackgroundEnded() {
			w.b.WriteString("ended:")
			w.str(string(t.ID), '/')
			w.str(string(t.Status), '/')
			w.int(unixOf(t.EndedAt), '\n')
		}
		// Workflow journals advance without changing the main transcript's rev, and so do its agents: each one's
		// latest tool call (its name, and its calls to tell one Read from the next) goes out as often as the
		// workflow cache reads them (workflowReadInterval). Tokens and the last text ride along. Each agent's id too:
		// a retried agent replaces its earlier attempt without changing any count (#2323).
		for _, run := range s.Workflows {
			w.b.WriteString("workflow:")
			w.str(run.TaskID.String(), '/')
			w.str(string(run.Status), '/')
			w.quote(run.Phase.String(), '/')
			w.int(int64(run.AgentsDone), '/')
			w.int(int64(run.AgentsStarted), '/')
			w.int(int64(run.AgentsRunning), '/')
			w.int(int64(run.AgentsFailed), '\n')
			for _, a := range run.Agents {
				w.str(a.ID.String(), '/')
				if a.LatestTool != nil {
					w.b.WriteString(a.LatestTool.Name)
				}
				w.b.WriteByte('/')
				w.int(int64(a.Calls), ',')
			}
		}
		if loop := s.ToolLoop; loop != nil {
			w.b.WriteString("tool-loop:")
			w.quote(loop.Tool, '/')
			w.int(int64(loop.Count), '/')
			w.str(loop.Since.Format(time.RFC3339Nano), '\n')
		}
		if s.Loop != nil {
			w.b.WriteString("loop")
			w.tmp = strconv.AppendInt(w.tmp[:0], s.Loop.NextAt.Unix(), 10)
			w.b.Write(w.tmp)
		}
		if g := s.Goal; g != nil {
			w.b.WriteString("goal:")
			w.str(g.Status, '/')
			w.quote(g.Objective, '/')
			w.quote(g.Reason, '\n')
		}
		if p := s.Plan; p != nil { // a step done or started is pushed when it happens
			w.b.WriteString("plan:")
			w.int(int64(p.Done), '/')
			w.int(int64(p.Total), '/')
			if len(p.Items) == 0 {
				w.quote(p.Current, '\n')
			} else {
				w.quote(p.Current, '/')
				for _, it := range p.Items {
					w.str(string(it.Status), ':')
					w.quote(it.Text, ',')
				}
				w.b.WriteByte('\n')
			}
		}
		// A subagent's new call shows at once (its card says what it does now, #5602); the list goes out at most once a
		// second, with the poll. Its model and tokens ride along (#5030).
		for _, a := range s.Subagents {
			w.str(a.ID, ':')
			w.str(strconv.FormatBool(a.Running), ':')
			w.int(int64(a.Steps), ':')
			if a.LastTool != nil {
				w.str(a.LastTool.ID, ':')
			}
			w.int(a.UpdatedAt.Unix()/10, ',')
		}
		for _, p := range s.Ports {
			w.b.WriteString("port")
			w.int(int64(p.Port), '/')
			w.int(int64(p.PID), '/')
			w.str(p.Title, ',')
		}
	}
	return w.b.String()
}

// keyWriter writes ListKey's fields, each followed by its separator; tmp is the scratch numbers and quotes go
// through.
type keyWriter struct {
	b   strings.Builder
	tmp []byte
}

func (w *keyWriter) str(s string, sep byte) {
	w.b.WriteString(s)
	w.b.WriteByte(sep)
}

func (w *keyWriter) int(v int64, sep byte) {
	w.tmp = strconv.AppendInt(w.tmp[:0], v, 10)
	w.b.Write(w.tmp)
	w.b.WriteByte(sep)
}

// quote writes s as %q would.
func (w *keyWriter) quote(s string, sep byte) {
	w.tmp = strconv.AppendQuote(w.tmp[:0], s)
	w.b.Write(w.tmp)
	w.b.WriteByte(sep)
}

// caps writes a session's capabilities by value, as %v would print them with Modes dereferenced ("<nil>" when absent).
// Never through fmt: Modes is a pointer, and a fresh one each poll would print a new address and change the key every
// second.
func (w *keyWriter) caps(c *proto.SessionCapabilities) {
	if c == nil {
		w.b.WriteString("<nil>")
		return
	}
	w.b.WriteString("&{")
	for _, v := range [...]bool{c.Read, c.Send, c.Interrupt, c.Approve, c.Terminal, c.Attach} {
		w.str(strconv.FormatBool(v), ' ')
	}
	if c.Modes == nil {
		w.b.WriteString("<nil>")
	} else {
		w.b.WriteString(strconv.FormatBool(*c.Modes))
	}
	if c.Model != nil {
		w.b.WriteString(" model=" + strconv.FormatBool(*c.Model))
	}
	if c.ModelQueue {
		w.b.WriteString(" model_queue=true")
	}
	if c.Close != nil {
		w.b.WriteString(" close=" + strconv.FormatBool(*c.Close))
	}
	if c.Rename != nil {
		w.b.WriteString(" rename=" + strconv.FormatBool(*c.Rename))
	}
	if c.Rewind != nil {
		w.b.WriteString(" rewind=" + strconv.FormatBool(*c.Rewind))
	}
	if c.RewindCode != nil {
		w.b.WriteString(" rewind_code=" + strconv.FormatBool(*c.RewindCode))
	}
	if c.QueueEdit != nil {
		w.b.WriteString(" queue_edit=" + strconv.FormatBool(*c.QueueEdit))
	}
	if c.QueueSendNow != nil {
		w.b.WriteString(" queue_send_now=" + strconv.FormatBool(*c.QueueSendNow))
	}
	if c.QueueWithdraw != nil {
		w.b.WriteString(fmt.Sprintf(" queue_withdraw=%q", *c.QueueWithdraw))
	}
	if c.EditInPlace {
		w.b.WriteString(" edit_in_place=true")
	}
	if c.QueueUnverified {
		w.b.WriteString(" queue_unverified")
	}
	if c.QueueRevision != "" {
		w.b.WriteString(" queue_revision=" + c.QueueRevision)
	}
	if c.QueueExpected {
		w.b.WriteString(" queue_expected=true")
	}
	if c.PluginInput {
		w.b.WriteString(" plugin_input=true")
	}
	if c.SupervisionPolicy {
		w.b.WriteString(" supervision_policy=true")
	}
	w.b.WriteByte('}')
}

// quotes writes a list of strings as %q would ([] when empty, the rare others through fmt).
func (w *keyWriter) quotes(list []string) {
	if len(list) == 0 {
		w.b.WriteString("[]")
		return
	}
	fmt.Fprintf(&w.b, "%q", list)
}

func unixOf(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.Unix()
}

func writeContextBreakdownKey(w *keyWriter, bd *proto.ContextBreakdown) {
	if bd == nil {
		return
	}
	w.b.WriteString("ctxbd:")
	w.str(bd.Source, '/')
	for _, p := range [...]*int{bd.SystemAndRules, bd.ToolsAndMCP, bd.Conversation, bd.ToolOutputs, bd.Free, bd.AutoCompactThreshold} {
		if p == nil {
			w.b.WriteString("-/")
		} else {
			w.int(int64(*p), '/')
		}
	}
	for _, server := range bd.MCPServers {
		w.quote(server.Name, '/')
		w.int(int64(server.EagerTools), '/')
		w.int(int64(server.LazyTools), '/')
		w.int(int64(server.EstimatedTokens), '/')
		w.str(strconv.FormatBool(server.ConfiguredOnly), '/')
	}
	for _, source := range bd.RuleSources {
		w.quote(source.Label, '/')
		w.int(int64(source.EstimatedTokens), '/')
	}
	w.b.WriteByte('\n')
}

func writeUltracodeKey(w *keyWriter, s *proto.Session) {
	if s.Ultracode == nil && s.UltracodeNote == "" && !s.UltracodePending && s.UltracodeLostAt == nil {
		return
	}
	w.b.WriteString("ultracode:")
	switch {
	case s.Ultracode == nil:
		w.str("unknown", '/')
	case *s.Ultracode:
		w.str("on", '/')
	default:
		w.str("off", '/')
	}
	w.quote(s.UltracodeNote, '/')
	if s.UltracodePending {
		w.b.WriteByte('p')
	}
	if s.UltracodeLostAt != nil {
		w.int(s.UltracodeLostAt.UnixNano(), '/')
	}
	w.b.WriteByte('\n')
}

func writeModelFallbackKey(w *keyWriter, mf *proto.ModelRefusal, errCode string) {
	w.b.WriteString("model-fallback:")
	if mf != nil {
		w.quote(mf.Subtype, '/')
		w.quote(mf.OriginalModel, '/')
		w.quote(mf.FallbackModel, '/')
		w.quote(mf.Category, '/')
		w.quote(mf.Scope, '/')
		w.quote(mf.Explanation, '/')
		w.quote(mf.Text, '/')
		w.int(unixOf(mf.RecoveryReset), '/')
		w.str(strconv.FormatBool(mf.RecoveryExhausted), '/')
		w.str(strconv.FormatBool(mf.RecoveryReturning), '/')
		w.quote(mf.RecoveryTried, '/')
		w.str(strconv.FormatBool(mf.FallbackAnswered), '/')
	} else {
		w.b.WriteString("-/")
	}
	w.quote(errCode, '\n')
}
