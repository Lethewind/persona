package runtime

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// SessionReader is the manager's bounded current-session lookup for the linked sessions on one computer.
type SessionReader func(context.Context, string, map[string]bool) ([]proto.Session, error)

// BackgroundRunning reports actual background work, matching the manager's existing triage predicate.
func BackgroundRunning(session proto.Session) bool {
	for range session.BlockingBackground() {
		return true
	}
	for _, agent := range session.Subagents {
		if agent.Running {
			return true
		}
	}
	for _, workflow := range session.Workflows {
		if workflow.Running {
			return true
		}
	}
	return false
}

// SessionActive reports observed current work, never mere session existence or an unreleased to-do link.
func SessionActive(session proto.Session) bool {
	state := session.State
	if state == "" && session.Status == proto.StatusWorking {
		state = proto.StateWorking
	}
	return state == proto.StateWorking || session.Starting || session.BackgroundWorking || BackgroundRunning(session) ||
		session.Children().Working > 0 || session.Work != nil && session.Work.Phase == proto.WorkWorking
}

// currentJourneyRun reports whether a link can represent current work rather than retained history.
func currentJourneyRun(agent assistantwire.TodoJourneyAgent) bool {
	return agent.ReleasedAt.IsZero() && agent.DismissedAt.IsZero() && strings.TrimSpace(string(agent.StartError)) == ""
}

// ObserveJourneyRuns adds current-session evidence to journey links. Missing, archived, idle and unreadable sessions
// stay inactive; released, dismissed and failed links are history and do not trigger a session read.
func ObserveJourneyRuns(ctx context.Context, in *assistantwire.TodoJourneyInput, read SessionReader) {
	if in == nil {
		return
	}
	want := map[string]map[string]bool{}
	for i := range in.Todo.Agents {
		agent := &in.Todo.Agents[i]
		agent.ObservedActive = false
		if read == nil || !currentJourneyRun(*agent) {
			continue
		}
		machine, session := string(agent.MachineID), string(agent.SessionID)
		if machine == "" || session == "" {
			continue
		}
		if want[machine] == nil {
			want[machine] = map[string]bool{}
		}
		want[machine][session] = true
	}
	active := map[[2]string]bool{}
	for machine, ids := range want {
		sessions, err := read(ctx, machine, ids)
		if err != nil {
			continue
		}
		for _, session := range sessions {
			if SessionActive(session) {
				active[[2]string{machine, session.SessionID}] = true
			}
		}
	}
	for i := range in.Todo.Agents {
		agent := &in.Todo.Agents[i]
		if !currentJourneyRun(*agent) {
			continue
		}
		agent.ObservedActive = active[[2]string{string(agent.MachineID), string(agent.SessionID)}]
	}
}

// CarriesWork rejects an idle binding and an apparently busy session
// whose activity has stalled or is just a repeated poll.
func CarriesWork(session proto.Session, progressRecent, spinning bool) bool {
	return !spinning && (session.Starting || progressRecent && SessionActive(session))
}

// CleanlyStopped reports a session that has stopped cleanly with no pending interactions,
// queued follow-ups, background work, or active wake.
func CleanlyStopped(c proto.Session) bool {
	w := c.Work
	return (c.State == proto.StateIdle || c.State == proto.StateUnread) &&
		(c.Status == proto.StatusIdle || c.Status == proto.StatusDone) &&
		!c.Starting && c.PendingInteractions == 0 && !c.AwaitsReply &&
		len(c.Queued) == 0 && c.Loop == nil && !c.TurnErrorResumes &&
		!c.BackgroundWorking && !c.BackgroundWaiting && !BackgroundRunning(c) &&
		(w == nil || w.Phase != proto.WorkBlocked && w.InteractionID == "" && w.WakeAt.IsZero())
}

// RecentlyActive reports whether an idle or just-finished linked session had observed
// activity within grace, preventing false unattended-matter alarms while turn completion
// or handoff is settling.
func RecentlyActive(session proto.Session, now time.Time, grace time.Duration) bool {
	if grace <= 0 {
		return false
	}
	latest := session.UpdatedAt
	if session.StateSince.After(latest) {
		latest = session.StateSince
	}
	if session.ActivityAt != nil && session.ActivityAt.After(latest) {
		latest = *session.ActivityAt
	}
	if session.Work != nil && session.Work.TurnAt.After(latest) {
		latest = session.Work.TurnAt
	}
	return !latest.IsZero() && now.Sub(latest) < grace
}

// SilentRow reports that c stopped on the hub's own word that its turn had no output (#10187):
// not finished, and the owner's to continue.
func SilentRow(c proto.Session) bool {
	return c.TurnError != "" && proto.SilentTurnKind(c.TurnErrorKind) && (c.State == proto.StateUnread || c.State == proto.StateIdle)
}

// UpstreamRow reports that c stopped on an exhausted upstream account pool or consecutive
// no-work upstream 5xx turns (#13372).
func UpstreamRow(c proto.Session) bool {
	return c.TurnError != "" && c.TurnErrorCode == proto.TurnErrorUpstreamUnavailable &&
		(c.State == proto.StateUnread || c.State == proto.StateIdle)
}

// AgyTerminalSession reports a terminal-hosted Antigravity session.
func AgyTerminalSession(c proto.Session) bool {
	return c.Agent == "agy" && c.PaneID != "" && c.SourceKind != "runtime"
}

// UnverifiedAgyTurn reports a terminal-hosted Antigravity session whose active turn is not yet natively verified.
func UnverifiedAgyTurn(c proto.Session) bool {
	return AgyTerminalSession(c) && !c.NativeTurnVerified && (c.State == proto.StateWorking || c.State == proto.StateUnread)
}

// AgentsListState is c's state as agents_list filters and sorts it: a silentRow or upstreamRow is
// needs_you, never "done, not seen" or hidden under idle.
func AgentsListState(c proto.Session) string {
	if SilentRow(c) || UpstreamRow(c) {
		return proto.StateNeedsYou
	}
	if UnverifiedAgyTurn(c) {
		return proto.StateUnknown
	}
	return c.State
}

// AgentsListRowHeld reports whether a row whose raw state is needs_you is only held by a supervising assistant
// (all pending cards are delegating, or AgentView already resolved to working without an owner wait).
func AgentsListRowHeld(c proto.Session, totalCards int, hasUserCard bool) bool {
	if AgentsListState(c) != proto.StateNeedsYou || SilentRow(c) || UpstreamRow(c) || hasUserCard {
		return false
	}
	if totalCards > 0 {
		return true
	}
	v := c.View()
	return v != nil && !v.Counted && v.Phase == agentviewwire.AgentPhaseWorking
}

// AgentsListLabel formats c's row state label for agents_list and agent_read.
func AgentsListLabel(c proto.Session, heldBySupervisor bool, stateNames map[string]string) string {
	switch {
	case UpstreamRow(c):
		return "上游不可用" // i18n-ignore: agents_list output for the model
	case heldBySupervisor:
		return "工作中（督办审核中）" // i18n-ignore: agents_list output for the model
	case !SilentRow(c):
		return stateNames[AgentsListState(c)]
	case c.TurnErrorKind == proto.TurnErrorStopped:
		return "被停下了，没做完" // i18n-ignore: agents_list output for the model
	}
	return "中断了，没做完" // i18n-ignore: agents_list output for the model
}

// AgentsListCardLine formats a pending card line under a session row, distinguishing supervisor-held cards from user waits.
func AgentsListCardLine(delegating bool, text string) string {
	if delegating {
		return "    由督办审核中（非等你）：" + text + "\n" // i18n-ignore: agents_list output for the model
	}
	return "    等你：" + text + "\n" // i18n-ignore: agents_list output for the model
}
