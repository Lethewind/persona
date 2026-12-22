package livesnapshot

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Live snapshot agent group labels.
const (
	AgentOutside  = ""
	AgentNeedsYou = "needs_you"
	AgentWorking  = "working"
	AgentAwaiting = "awaiting"
	AgentWaiting  = "waiting"
	AgentDone     = "done"
	AgentUnread   = "unread"
)

// AgentGroup returns the live snapshot category a session belongs in before muted sessions are separated.
func AgentGroup(c proto.Session, now time.Time, silent, upstream, unverifiedAgy bool) string {
	recent := now.Sub(c.UpdatedAt) < 24*time.Hour
	w := c.Work
	switch {
	case c.State == proto.StateNeedsYou, silent, upstream:
		return AgentNeedsYou
	case unverifiedAgy:
		return AgentOutside
	case c.State == proto.StateWorking:
		return AgentWorking
	case c.AwaitsReply && c.State == proto.StateIdle && recent:
		return AgentAwaiting
	case w != nil && w.Phase == proto.WorkBlocked && w.On != proto.WaitUser && c.State != proto.StateUnread && recent:
		return AgentWaiting
	case w != nil && w.Phase == proto.WorkDone && recent:
		return AgentDone
	case c.State == proto.StateUnread && recent:
		return AgentUnread
	default:
		return AgentOutside
	}
}

// UltracodeState preserves unknown separately from a switch explicitly read back as off.
func UltracodeState(v *bool) string {
	if v == nil {
		return ""
	}
	if *v {
		return "on"
	}
	return "off"
}

// AgentBuckets holds the live snapshot's categorized agent rows.
type AgentBuckets struct {
	needs, unread, awaiting, waiting, done, muted, working []prompts.SnapshotAgent
}

// AddAgent places a into the matching bucket for group (or muted when muted is true).
func (b *AgentBuckets) AddAgent(a prompts.SnapshotAgent, group string, muted bool) {
	if group == AgentOutside {
		return
	}
	if muted {
		b.muted = append(b.muted, a)
		return
	}
	switch group {
	case AgentNeedsYou:
		b.needs = append(b.needs, a)
	case AgentWorking:
		b.working = append(b.working, a)
	case AgentAwaiting:
		b.awaiting = append(b.awaiting, a)
	case AgentWaiting:
		b.waiting = append(b.waiting, a)
	case AgentDone:
		b.done = append(b.done, a)
	case AgentUnread:
		b.unread = append(b.unread, a)
	}
}

// Lists returns all seven snapshot agent slices in snapshotAgents order.
func (b *AgentBuckets) Lists() (needs, unread, awaiting, waiting, done, muted, working []prompts.SnapshotAgent) {
	return b.needs, b.unread, b.awaiting, b.waiting, b.done, b.muted, b.working
}

// BuildAgentLine returns the normalized snapshot summary line for session c.
func BuildAgentLine(c proto.Session, closeout *prompts.SnapshotAgentCloseout, upstreamLine string, silent, upstream bool) (line string, closeoutOut *prompts.SnapshotAgentCloseout, asksUser bool) {
	w := c.Work
	if w != nil && w.Phase != proto.WorkWorking {
		line, closeoutOut = w.Line, closeout
	}
	if line == "" && c.AwaitsReply {
		line = c.Asks
	}
	if silent {
		line = c.TurnError
	} else if upstream {
		line = upstreamLine
	}
	line = textfmt.Clip(textfmt.OneLine(line), 160)
	asksUser = c.AwaitsReply || w != nil && w.Phase == proto.WorkBlocked && w.On == proto.WaitUser
	return line, closeoutOut, asksUser
}

// PickTierLookupTool returns the first tool in tools matching priority order names.
func PickTierLookupTool(tools []proto.Tool, names []string) string {
	for _, name := range names {
		if slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == name }) {
			return name
		}
	}
	return ""
}
