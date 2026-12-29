package supervisepure

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// SpinAfter is how long a task that should take expect minutes may go with only waits before its supervisor hears of it.
func SpinAfter(expect int) time.Duration {
	return max(30*time.Minute, time.Duration(expect)*time.Minute*3/2)
}

type workflowProgressSnap struct {
	status        proto.WorkflowStatus
	running       bool
	phase         proto.WorkflowPhase
	phaseIndex    int
	agentsStarted int
	agentsDone    int
	agentsFailed  int
	calls         int
	updatedAt     time.Time
	endedAt       time.Time
}

type subagentProgressSnap struct {
	running   bool
	steps     int
	updatedAt time.Time
}

type BgProgressSnap struct {
	workflows map[string]workflowProgressSnap
	subagents map[string]subagentProgressSnap
	tasks     map[string]time.Time
}

func workflowSnapKey(w proto.Workflow, idx int) string {
	return cmp.Or(string(w.RunID), string(w.TaskID), string(w.ToolUseID), w.Name, fmt.Sprintf("idx:%d", idx))
}

func workflowSnapshot(w proto.Workflow, running func(proto.Workflow) bool) workflowProgressSnap {
	updated := w.UpdatedAt
	for _, a := range w.Agents {
		if a.StartedAt.After(updated) {
			updated = a.StartedAt
		}
		if a.UpdatedAt.After(updated) {
			updated = a.UpdatedAt
		}
		if !a.EndedAt.IsZero() && a.EndedAt.After(updated) {
			updated = a.EndedAt
		}
	}
	var ended time.Time
	if !w.EndedAt.IsZero() {
		ended = w.EndedAt
	}
	return workflowProgressSnap{status: w.Status, running: running(w), phase: w.Phase, phaseIndex: w.PhaseIndex,
		agentsStarted: w.AgentsStarted, agentsDone: w.AgentsDone, agentsFailed: w.AgentsFailed, calls: w.Calls, updatedAt: updated,
		endedAt: ended}
}

func BackgroundProgressSnapshot(c proto.Session, running func(proto.Workflow) bool) BgProgressSnap {
	var snap BgProgressSnap
	if len(c.Workflows) > 0 {
		snap.workflows = make(map[string]workflowProgressSnap, len(c.Workflows))
		for i, w := range c.Workflows {
			snap.workflows[workflowSnapKey(w, i)] = workflowSnapshot(w, running)
		}
	}
	if len(c.Subagents) > 0 {
		snap.subagents = make(map[string]subagentProgressSnap, len(c.Subagents))
		for i, a := range c.Subagents {
			key := cmp.Or(a.ID, a.SessionID, a.ToolUseID, fmt.Sprintf("idx:%d", i))
			snap.subagents[key] = subagentProgressSnap{running: a.Running, steps: a.Steps, updatedAt: a.UpdatedAt}
		}
	}
	i := 0
	for t := range c.BlockingBackground() {
		if snap.tasks == nil {
			snap.tasks = make(map[string]time.Time)
		}
		key := cmp.Or(string(t.ID), string(t.RunID))
		if key == "" {
			// Index only the blocking tasks so starting or stopping a daemon
			// cannot make an anonymous command look new.
			key = fmt.Sprintf("%s:%s:%s:%d", t.Kind, t.Command, t.Description, i)
		}
		snap.tasks[key] = t.StartedAt
		i++
	}
	return snap
}

func BackgroundProgressed(prev, cur BgProgressSnap) bool {
	for k, w := range cur.workflows {
		p, ok := prev.workflows[k]
		if !ok {
			if w.running || w.status != proto.WorkflowStalled {
				return true
			}
			continue
		}
		if w.phase != p.phase || w.phaseIndex > p.phaseIndex || w.agentsStarted > p.agentsStarted ||
			w.agentsDone > p.agentsDone || w.agentsFailed > p.agentsFailed || w.calls > p.calls ||
			w.updatedAt.After(p.updatedAt) || w.endedAt.After(p.endedAt) ||
			(p.running && !w.running && w.status != proto.WorkflowStalled) {
			return true
		}
	}
	for k, a := range cur.subagents {
		p, ok := prev.subagents[k]
		if !ok {
			if a.running {
				return true
			}
			continue
		}
		if a.steps > p.steps || a.updatedAt.After(p.updatedAt) {
			return true
		}
	}
	for k, started := range cur.tasks {
		prevStarted, ok := prev.tasks[k]
		if !ok || started.After(prevStarted) {
			return true
		}
	}
	return false
}

// activity kinds, for the watch
const (
	CallNeutral = iota
	CallWait
	CallProgress
)

var (
	waitActivities = []string{"act_waiting", "act_waiting_task", "act_ci"}
	// act_pr_create is deliberately not progress: a failed or dry-run create has no PR identity and must not reset the
	// ordinary window. A recorded open delivery PR changes later reads to waits through bindPostPR.
	progressActivities = []string{"act_edit", "act_write", "act_commit", "act_push", "act_pr_merge", "act_release", "act_deploy", "act_test", "act_build"}
)

func ActivityKey(line string) string {
	key, _ := transcript.ActivityKey(line)
	if key == "" {
		if verb, _, ok := strings.Cut(line, " "); ok {
			key, _ = transcript.ActivityKey(verb)
		}
	}
	return key
}

// ActivityCall is what kind of call an activity line (transcript.Activity) says: its fixed line, or its verb.
func ActivityCall(line string) int {
	key := ActivityKey(line)
	switch {
	case slices.Contains(waitActivities, key):
		return CallWait
	case slices.Contains(progressActivities, key):
		return CallProgress
	}
	return CallNeutral
}

// SupervisionInput classifies the opening separately from its delivery ID.
const (
	UnknownInput = iota
	OrdinaryInput
	RelayInput
	WakeInput
	StartupInput
	InterruptedInput
)

// SupervisionInput distinguishes a complete ordinary input and a task wake
// from an unreadable opening. An end can wait in the bus or for recipient
// readiness while the next turn takes over the latest page.
func SupervisionInput(closed *proto.Session, observed time.Time, read func(int, int) ([]proto.Item, bool)) (string, int) {
	var before int
	var until time.Time
	var passedEnd, interrupted bool
	turns := 1
	for {
		items, ok := read(turns, before)
		// A node may return an overlapping tail. Only examine rows
		// strictly before the previous page, even if the new page includes it.
		for before > 0 && len(items) > 0 && items[len(items)-1].Seq >= before {
			items = items[:len(items)-1]
		}
		if !ok || len(items) == 0 || before > 0 && items[0].Seq >= before {
			return "", UnknownInput
		}
		first := items[0].Seq
		if closed != nil && until.IsZero() {
			for len(items) > 0 && items[len(items)-1].TS.After(observed) {
				items = items[:len(items)-1]
			}
			if len(items) > 0 {
				key, at := transcript.LastTurnEndForSession(*closed, items)
				if key == "" || at.IsZero() || at.After(observed) {
					return "", UnknownInput
				}
				until = at
			}
		}
		for i := len(items) - 1; i >= 0; i-- {
			it := items[i]
			stop := it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice
			if stop && closed == nil {
				return "", OrdinaryInput
			}
			if it.Wake {
				return "", WakeInput
			}
			if closed != nil && (stop || it.Kind == "turn_duration") {
				if passedEnd || !it.TS.Equal(until) {
					return "", UnknownInput
				}
				passedEnd, interrupted = true, stop
				continue
			}
			opening := transcript.SupervisionRoundOpeningInput(items, i)
			if len(opening) == 0 {
				continue
			}
			if closed != nil && (it.TS.IsZero() || it.TS.After(until)) {
				return "", UnknownInput
			}
			id, supervision := transcript.SupervisionRoundRelayID(opening)
			switch {
			case !supervision:
				return "", OrdinaryInput
			case interrupted:
				return id, InterruptedInput
			case id == "":
				return "", StartupInput
			default:
				return id, RelayInput
			}
		}
		if closed == nil {
			return "", OrdinaryInput
		}
		// An exclusive cursor can split a long closed turn. Keep its end
		// across pages and stop at the previous turn boundary.
		if first > 1 {
			before = first
			continue
		}
		// Without a usable sequence cursor, widen a newer-only page.
		if before != 0 || !until.IsZero() || turns >= 128 {
			return "", UnknownInput
		}
		turns *= 2
	}
}
