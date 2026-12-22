package transcript

import (
	"bytes"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// clone returns a deep copy of m with no shared maps, slices, or pointed-to structs so snapshots
// returned by File.Meta stay isolated from concurrent File.Refresh mutations.
func (m Meta) clone() Meta {
	m.Ultracode = cloneBoolPtr(m.Ultracode)
	m.ultracodeCommand = cloneBoolPtr(m.ultracodeCommand)
	if v := m.ContextStats.inventory; v != nil {
		m.ContextStats.inventory = &contextInventory{deferred: maps.Clone(v.deferred), rules: slices.Clone(v.rules)}
	}
	m.ContextStats.Native = m.ContextStats.Native.Clone()
	m.Queue = slices.Clone(m.Queue)
	m.queued = slices.Clone(m.queued)
	m.Background = cloneBackgroundTasks(m.Background)
	m.BackgroundEnded = cloneBackgroundTasks(m.BackgroundEnded)
	m.bgPending = cloneBackgroundTaskMap(m.bgPending)
	m.bgPendingIDs = cloneByteSlices(m.bgPendingIDs)
	m.fgBash = cloneBackgroundTaskMap(m.fgBash)
	m.Workflows = cloneWorkflows(m.Workflows)
	m.WorkflowScripts = maps.Clone(m.WorkflowScripts)
	if m.Loop != nil {
		cp := *m.Loop
		m.Loop = &cp
	}
	m.loopPending = maps.Clone(m.loopPending)
	if m.Goal != nil {
		cp := *m.Goal
		m.Goal = &cp
	}
	m.Plan = m.Plan.Clone()
	m.planItems = slices.Clone(m.planItems)
	m.desktopPlanDeltas = slices.Clone(m.desktopPlanDeltas)
	m.planUses = maps.Clone(m.planUses)
	m.planPending = cloneByteSlices(m.planPending)
	if m.ModelFallback != nil {
		cp := *m.ModelFallback
		cp.RecoveryReset = cloneTimePtr(cp.RecoveryReset)
		m.ModelFallback = &cp
	}
	m.upstreamErrorLines = slices.Clone(m.upstreamErrorLines)
	m.turnParts = slices.Clone(m.turnParts)
	m.codexSeen = maps.Clone(m.codexSeen)
	if len(m.codexPlanCalls) > 0 {
		calls := make([]codexPlanCall, len(m.codexPlanCalls))
		for i, c := range m.codexPlanCalls {
			c.todos = bytes.Clone(c.todos)
			calls[i] = c
		}
		m.codexPlanCalls = calls
	} else {
		m.codexPlanCalls = nil
	}
	m.codexLastPlan = bytes.Clone(m.codexLastPlan)
	m.codexPending = maps.Clone(m.codexPending)
	m.codexPendingIDs = slices.Clone(m.codexPendingIDs)
	if m.LastTool != nil {
		cp := *m.LastTool
		cp.Input = bytes.Clone(cp.Input)
		m.LastTool = &cp
	}
	m.tree.raw = bytes.Clone(m.tree.raw)
	m.notified = maps.Clone(m.notified)
	m.taskCalls = maps.Clone(m.taskCalls)
	m.agentCalls = maps.Clone(m.agentCalls)
	m.handbacks = maps.Clone(m.handbacks)
	m.handbackCalls = maps.Clone(m.handbackCalls)
	return m
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneTimePtr(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBackgroundTask(t proto.BackgroundTask) proto.BackgroundTask {
	t.ExpiresAt = cloneTimePtr(t.ExpiresAt)
	t.EndedAt = cloneTimePtr(t.EndedAt)
	t.ExitCode = cloneIntPtr(t.ExitCode)
	return t
}

func cloneBackgroundTasks(in []proto.BackgroundTask) []proto.BackgroundTask {
	if in == nil {
		return nil
	}
	out := make([]proto.BackgroundTask, len(in))
	for i, t := range in {
		out[i] = cloneBackgroundTask(t)
	}
	return out
}

func cloneBackgroundTaskMap(in map[string]proto.BackgroundTask) map[string]proto.BackgroundTask {
	if in == nil {
		return nil
	}
	out := make(map[string]proto.BackgroundTask, len(in))
	for k, t := range in {
		out[k] = cloneBackgroundTask(t)
	}
	return out
}

func cloneByteSlices(in [][]byte) [][]byte {
	if in == nil {
		return nil
	}
	out := make([][]byte, len(in))
	for i, b := range in {
		out[i] = bytes.Clone(b)
	}
	return out
}

func cloneWorkflows(in []proto.Workflow) []proto.Workflow {
	if in == nil {
		return nil
	}
	out := make([]proto.Workflow, len(in))
	for i, w := range in {
		w.Phases = slices.Clone(w.Phases)
		w.PhaseStats = slices.Clone(w.PhaseStats)
		if w.Agents != nil {
			agents := make([]proto.WorkflowAgent, len(w.Agents))
			for j, a := range w.Agents {
				if a.LatestTool != nil {
					cp := *a.LatestTool
					a.LatestTool = &cp
				}
				agents[j] = a
			}
			w.Agents = agents
		}
		out[i] = w
	}
	return out
}
