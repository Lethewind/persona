package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A spawned subagent calling report_to_supervisor(done) while a primary agent is still active on the
// same task must be downgraded to progress so it never completes the parent task. Once no active
// primary agent remains (or when the primary agent itself reports done), done reports proceed normally.
func TestSpawnedSubagentDoneReportDowngradedWhilePrimaryActive(t *testing.T) {
	st := newFleetMem()
	e := newRouteEnv(t, st, true)
	now := time.Now().UTC()

	td := Todo{
		ID:          e.todo.ID,
		Title:       "Parent task",
		Supervision: &Supervision{Supervisor: "conv1"},
		Agents: []TodoAgent{
			{MachineID: "mac", SessionID: "worker-1", Title: "Primary"},
			{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned, Via: "mac/worker-1"},
		},
	}

	out, err := e.s.reportNow(context.Background(), td, "mac", "sub-1", upReportDone, "sub-part finished", nil, 0, 0, now, false)
	if err != nil {
		t.Fatalf("reportNow for spawned subagent failed: %v", err)
	}
	if !strings.Contains(out, "subagent progress") {
		t.Fatalf("spawned subagent done was not downgraded to subagent progress: %q", out)
	}
	if updated, ok := e.s.todoNow(e.todo.ID); ok && updated.Supervision != nil && updated.Supervision.Progress != nil && updated.Supervision.Progress.Kind == upReportDone {
		t.Fatalf("parent task progress was marked done by spawned subagent: %+v", updated.Supervision.Progress)
	}

	// Primary agent reporting done is NOT downgraded.
	primaryOut, err := e.s.reportNow(context.Background(), td, "mac", "worker-1", upReportDone, "parent task complete", nil, 0, 0, now.Add(time.Second), false)
	if err != nil {
		t.Fatalf("reportNow for primary agent failed: %v", err)
	}
	if strings.Contains(primaryOut, "subagent progress") {
		t.Fatalf("primary agent done report was unexpectedly downgraded: %q", primaryOut)
	}
	if updated, ok := e.s.todoNow(e.todo.ID); !ok || updated.Supervision == nil || updated.Supervision.Progress == nil || updated.Supervision.Progress.Kind != upReportDone {
		t.Fatalf("primary agent done report did not record done progress: %+v", updated.Supervision)
	}

	// If the primary agent is released, the spawned subagent's done report is not downgraded.
	releasedAt := now.Add(2 * time.Second)
	tdReleased := td
	tdReleased.Agents = []TodoAgent{
		{MachineID: "mac", SessionID: "worker-1", Title: "Primary", ReleasedAt: &releasedAt},
		{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned, Via: "mac/worker-1"},
	}
	soloOut, err := e.s.reportNow(context.Background(), tdReleased, "mac", "sub-1", upReportDone, "remaining work finished", nil, 0, 0, now.Add(3*time.Second), false)
	if err != nil {
		t.Fatalf("reportNow for solo spawned subagent failed: %v", err)
	}
	if strings.Contains(soloOut, "subagent progress") {
		t.Fatalf("spawned subagent done report downgraded despite no active primary agent: %q", soloOut)
	}
}

func TestLastAgentPrefersPrimaryOverSpawnedSubagent(t *testing.T) {
	now := time.Now().UTC()
	if ag := lastAgent(Todo{}); ag.SessionID != "" {
		t.Fatalf("empty agents picked %+v, want zero", ag)
	}
	tdActivePrimary := Todo{
		Agents: []TodoAgent{
			{MachineID: "mac", SessionID: "worker-1", Title: "Primary"},
			{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned, Via: "mac/worker-1"},
		},
	}
	if ag := lastAgent(tdActivePrimary); ag.SessionID != "worker-1" {
		t.Fatalf("lastAgent with active primary picked %q, want worker-1", ag.SessionID)
	}
	tdReleasedPrimary := Todo{
		Agents: []TodoAgent{
			{MachineID: "mac", SessionID: "worker-1", Title: "Primary", ReleasedAt: &now},
			{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned, Via: "mac/worker-1"},
		},
	}
	if ag := lastAgent(tdReleasedPrimary); ag.SessionID != "worker-1" {
		t.Fatalf("lastAgent with released primary picked %q, want worker-1", ag.SessionID)
	}
	tdSubagentOnly := Todo{
		Agents: []TodoAgent{
			{MachineID: "mac", SessionID: "sub-1", Title: "Subagent", Source: sourceSpawned},
		},
	}
	if ag := lastAgent(tdSubagentOnly); ag.SessionID != "sub-1" {
		t.Fatalf("lastAgent with only spawned subagent picked %q, want sub-1", ag.SessionID)
	}
}
