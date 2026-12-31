package fleetinventory

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// wordless is row without what was said, asked or done in its chat and what that is called. How it stands stays, since when, whose it is
// and where it works, as who may see it goes by the folder too. Nothing that row points to is changed: the archive has it as well.
func wordless(row proto.Session) proto.Session {
	row.Title, row.LastText, row.AgentName, row.Branch, row.SpaceName, row.SlotName = "", "", "", "", "", ""
	row.Asks, row.AttentionReason, row.Activity, row.Suggestion, row.FailureReason = "", "", "", "", ""
	row.Topic, row.Chat, row.ExternalURL, row.CodexRouteNote, row.UltracodeNote = "", "", "", "", ""
	row.Dispatched, row.Channels, row.Tags, row.Ports, row.StartErrorArgs = nil, nil, nil, nil, nil
	row.StartError = failed(row.StartError, row.StartErrorCode)
	row.TurnError = failed(row.TurnError, cmp.Or(row.TurnErrorCode, row.TurnErrorKind))
	row.Queued = each(row.Queued, func(string) string { return "" })
	row.Undelivered = with(row.Undelivered, func(kept *[]proto.UndeliveredMessage) {
		*kept = each(*kept, func(m proto.UndeliveredMessage) proto.UndeliveredMessage {
			m.Text, m.BackgroundTasks = "", nil
			return m
		})
	})
	row.Capabilities = with(row.Capabilities, func(c *proto.SessionCapabilities) {
		c.QueueWithdraw = with(c.QueueWithdraw, func(queued *[]proto.QueuedInput) {
			*queued = each(*queued, func(q proto.QueuedInput) proto.QueuedInput { q.Text = ""; return q })
		})
	})
	row.Background = each(row.Background, wordlessTask)
	row.Subagents = each(row.Subagents, func(a proto.Subagent) proto.Subagent {
		a.Type, a.Description, a.LastText, a.LastTool = "", "", "", nil
		return a
	})
	row.Workflows = each(row.Workflows, func(w proto.Workflow) proto.Workflow {
		w.Name, w.Summary, w.Phase, w.Error, w.Phases, w.PhaseStats, w.Agents = "", "", "", "", nil, nil, nil
		return w
	})
	row.ToolLoop = with(row.ToolLoop, func(l *proto.ToolLoop) { l.Tool = "" })
	row.Loop = with(row.Loop, func(l *proto.LoopInfo) { l.Prompt, l.Reason = "", "" })
	row.Goal = with(row.Goal, func(g *proto.GoalInfo) { g.Objective, g.Reason = "", "" })
	row.Plan = with(row.Plan, func(p *proto.PlanInfo) { p.Current, p.Items = "", nil })
	row.ModelFallback = with(row.ModelFallback, func(r *proto.ModelRefusal) { r.Explanation, r.Text, r.Raw = "", "", "" })
	row.Compaction = with(row.Compaction, func(c *proto.Compaction) { c.Error = "" })
	row.NativeArchive = with(row.NativeArchive, func(a *proto.NativeArchive) { a.Error = "" })
	row.Hierarchy = with(row.Hierarchy, func(h *proto.SessionHierarchy) {
		h.ActivitySummary, h.ActivityOriginal, h.CurrentBranch, h.ContextBreakdown = "", "", "", nil
		h.BackgroundEnded = each(h.BackgroundEnded, wordlessTask)
		h.ArchiveSource = with(h.ArchiveSource, func(s *proto.ArchiveSource) { s.Reason = "" })
		h.View = with(h.View, func(v *agentviewwire.AgentView) {
			v.Reason = with(v.Reason, func(r *agentviewwire.AgentReason) { r.Question, r.Args = "", nil })
		})
	})
	row.Work = with(row.Work, func(w *proto.WorkState) {
		// Older archive records keep full work reports. Keep timing, counts and the distinction between a named external wait and background work.
		if w.Line, w.Then = "", ""; w.Wait != "" {
			w.Wait = "…"
		}
		w.Questions, w.Link, w.Artifacts = nil, nil, nil
		w.Agent = with(w.Agent, func(a *proto.WorkAgent) { *a = proto.WorkAgent{} })
		w.CI = with(w.CI, func(ci *proto.WorkCI) { *ci = proto.WorkCI{FallbackAt: ci.FallbackAt} })
		w.Closeout = with(w.Closeout, func(c *proto.Closeout) { *c = proto.Closeout{Status: c.Status} })
	})
	return row
}

func wordlessTask(t proto.BackgroundTask) proto.BackgroundTask {
	t.Description, t.Command, t.OutputFile = "", "", ""
	return t
}

// failed is what stands for the words of an error, "" when there is none.
func failed(words, code string) string {
	if words == "" {
		return ""
	}
	return cmp.Or(code, "error")
}

// with is a copy of v that change has changed, nil when v is.
func with[V any](v *V, change func(*V)) *V {
	if v == nil {
		return nil
	}
	kept := *v
	change(&kept)
	return &kept
}

// each is list with each of its values as told, in a list of its own.
func each[V any](list []V, told func(V) V) []V {
	list = slices.Clone(list)
	for i := range list {
		list[i] = told(list[i])
	}
	return list
}
