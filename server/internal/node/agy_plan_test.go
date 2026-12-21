//go:build !node_shard || node_agy

package node

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRuntimePlanSanitizationAndForwarding(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	at := time.Date(2026, 12, 1, 22, 30, 0, 0, loc)
	longTitle := strings.Repeat("🚀", 125) + "\nsecond line"

	h := &runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Name: "Antigravity"}}
	rows := normalizeRuntimeSessions(h, []proto.Session{
		{
			SessionID: "agy-valid",
			Status:    proto.StatusWorking,
			Cwd:       "/tmp/work",
			Plan: &proto.PlanInfo{
				Done:    2,
				Total:   5,
				Current: "  Run tests \r\nignored",
				At:      at,
				Items: []proto.PlanStep{
					{Text: "  Build  \nignored", Status: proto.PlanStepDone},
					{Text: "Dropped bad status", Status: proto.PlanStepStatus("bogus")},
					{Text: "   ", Status: proto.PlanStepPending},
					{Text: longTitle, Status: proto.PlanStepInProgress},
					{Text: "Skipped item", Status: proto.PlanStepSkipped},
					{Text: "Failed item", Status: proto.PlanStepFailed},
				},
			},
		},
		{
			SessionID: "agy-empty",
			Status:    proto.StatusWorking,
			Cwd:       "/tmp/work",
			Plan:      &proto.PlanInfo{Done: 0, Total: 0, Current: "bad", At: at},
		},
		{
			SessionID: "agy-none",
			Status:    proto.StatusWorking,
			Cwd:       "/tmp/work",
		},
		{
			SessionID: "agy-clamped",
			Status:    proto.StatusWorking,
			Cwd:       "/tmp/work",
			Plan:      &proto.PlanInfo{Done: 9, Total: 3, Current: longTitle, At: at},
		},
		{
			SessionID: "agy-negative",
			Status:    proto.StatusWorking,
			Cwd:       "/tmp/work",
			Plan:      &proto.PlanInfo{Done: -2, Total: 4, Current: "", At: at},
		},
	})

	byID := map[string]proto.Session{}
	for _, s := range rows {
		byID[s.SessionID] = s
	}

	valid := byID["agy-valid"].Plan
	if valid == nil || valid.Done != 2 || valid.Total != 5 || valid.Current != "Run tests" || !valid.At.Equal(at.UTC()) || valid.At.Location() != time.UTC {
		t.Fatalf("valid runtime plan = %+v", valid)
	}
	if len(valid.Items) != 4 || valid.Items[0] != (proto.PlanStep{Text: "Build", Status: proto.PlanStepDone}) ||
		valid.Items[2] != (proto.PlanStep{Text: "Skipped item", Status: proto.PlanStepSkipped}) ||
		valid.Items[3] != (proto.PlanStep{Text: "Failed item", Status: proto.PlanStepFailed}) {
		t.Fatalf("sanitized runtime plan items = %+v", valid.Items)
	}
	if r := []rune(valid.Items[1].Text); len(r) != proto.PlanCurrentMaxRunes || r[len(r)-1] != '…' || strings.ContainsAny(valid.Items[1].Text, "\r\n") {
		t.Fatalf("clipped runtime plan item = %q (%d runes)", valid.Items[1].Text, len(r))
	}
	// > 12 items are windowed to PlanItemsMax on runtimePlan sanitization.
	bigSteps := make([]proto.PlanStep, 18)
	for i := range bigSteps {
		st := proto.PlanStepPending
		if i < 6 {
			st = proto.PlanStepDone
		} else if i == 6 {
			st = proto.PlanStepInProgress
		}
		bigSteps[i] = proto.PlanStep{Text: fmt.Sprintf("Task %d", i+1), Status: st}
	}
	bigOut := runtimePlan(&proto.PlanInfo{Done: 6, Total: 18, Current: "Task 7", Items: bigSteps, At: at})
	if bigOut == nil || bigOut.Total != 18 || len(bigOut.Items) != proto.PlanItemsMax || bigOut.Items[0].Text != "Task 4" || bigOut.Items[3].Text != "Task 7" {
		t.Fatalf("windowed runtime plan = %+v", bigOut)
	}
	if byID["agy-empty"].Plan != nil {
		t.Fatalf("empty runtime plan should be dropped: %+v", byID["agy-empty"].Plan)
	}
	// Dropping an empty plan produces the same listKey as a row that never had a plan (no churn).
	emptyAsSameID := byID["agy-empty"]
	emptyAsSameID.SessionID = byID["agy-none"].SessionID
	emptyAsSameID.UpdatedAt = byID["agy-none"].UpdatedAt
	if listKey([]proto.Session{emptyAsSameID}) != listKey([]proto.Session{byID["agy-none"]}) {
		t.Fatalf("empty runtime plan changed listKey relative to nil plan")
	}
	clamped := byID["agy-clamped"].Plan
	if clamped == nil || clamped.Done != 3 || clamped.Total != 3 {
		t.Fatalf("clamped runtime plan counts = %+v", clamped)
	}
	if r := []rune(clamped.Current); len(r) != 120 || r[len(r)-1] != '…' || strings.ContainsAny(clamped.Current, "\r\n") {
		t.Fatalf("clamped runtime plan current (%d runes) = %q", len(r), clamped.Current)
	}
	neg := byID["agy-negative"].Plan
	if neg == nil || neg.Done != 0 || neg.Total != 4 || neg.Current != "" {
		t.Fatalf("negative done runtime plan = %+v", neg)
	}
}

func TestRuntimeSessionsEventForwardsAndClearsPlan(t *testing.T) {
	n, _ := runtimeNode(t)
	h := dialRuntime(t, n, map[string]any{"runtime": agyRuntimeID, "agent": agyAgent, "name": "Antigravity"})
	at := time.Date(2026, 12, 1, 14, 35, 36, 0, time.UTC)

	// Empty plan when no prior plan exists stays nil.
	_ = h.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{
			"session_id": "agy-plan-1",
			"cwd":        "/tmp/work",
			"status":     "working",
			"plan":       map[string]any{"done": 0, "total": 0},
		}},
	})
	waitFor(t, "runtime session with empty initial plan listed", func() bool {
		s, ok := listed(t, n)["agy-plan-1"]
		return ok && s.Plan == nil
	})
	keyBefore := listKey([]proto.Session{listed(t, n)["agy-plan-1"]})

	// Non-empty plan is forwarded and changes listKey.
	_ = h.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{
			"session_id": "agy-plan-1",
			"cwd":        "/tmp/work",
			"status":     "working",
			"plan": map[string]any{
				"done":    1,
				"total":   4,
				"current": "Implement update_steps mapping",
				"at":      at.Format(time.RFC3339),
				"items": []map[string]any{
					{"text": "Inspect protocol", "status": "done"},
					{"text": "Implement update_steps mapping", "status": "in_progress"},
					{"text": "Bad status dropped", "status": "invalid"},
					{"text": "Verify checks", "status": "pending"},
				},
			},
		}},
	})
	waitFor(t, "runtime session with plan listed", func() bool {
		s, ok := listed(t, n)["agy-plan-1"]
		return ok && s.Plan != nil && s.Plan.Done == 1 && s.Plan.Total == 4
	})
	gotRow := listed(t, n)["agy-plan-1"]
	got := gotRow.Plan
	if got == nil || got.Done != 1 || got.Total != 4 || got.Current != "Implement update_steps mapping" || !got.At.Equal(at) {
		t.Fatalf("forwarded runtime Session.plan = %+v", got)
	}
	if len(got.Items) != 3 || got.Items[0] != (proto.PlanStep{Text: "Inspect protocol", Status: proto.PlanStepDone}) ||
		got.Items[1] != (proto.PlanStep{Text: "Implement update_steps mapping", Status: proto.PlanStepInProgress}) ||
		got.Items[2] != (proto.PlanStep{Text: "Verify checks", Status: proto.PlanStepPending}) {
		t.Fatalf("forwarded runtime Session.plan.items = %+v", got.Items)
	}
	if listKey([]proto.Session{gotRow}) == keyBefore {
		t.Fatalf("setting Session.plan did not change listKey")
	}

	// Explicit empty plan (total: 0) drops the prior plan back to nil.
	_ = h.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{
			"session_id": "agy-plan-1",
			"cwd":        "/tmp/work",
			"status":     "working",
			"plan":       map[string]any{"done": 0, "total": 0},
		}},
	})
	waitFor(t, "runtime session plan cleared by total 0", func() bool {
		s, ok := listed(t, n)["agy-plan-1"]
		return ok && s.Plan == nil
	})

	// Re-setting a plan and then omitting plan (as the companion does after empty update_steps) also clears Session.plan to nil.
	_ = h.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{
			"session_id": "agy-plan-1",
			"cwd":        "/tmp/work",
			"status":     "working",
			"plan": map[string]any{
				"done":    2,
				"total":   4,
				"current": "Run checks",
				"at":      at.Add(time.Minute).Format(time.RFC3339),
			},
		}},
	})
	waitFor(t, "runtime session with second plan listed", func() bool {
		s, ok := listed(t, n)["agy-plan-1"]
		return ok && s.Plan != nil && s.Plan.Done == 2 && s.Plan.Total == 4
	})
	_ = h.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{
			"session_id": "agy-plan-1",
			"cwd":        "/tmp/work",
			"status":     "working",
		}},
	})
	waitFor(t, "runtime session plan cleared when omitted", func() bool {
		s, ok := listed(t, n)["agy-plan-1"]
		return ok && s.Plan == nil
	})
}

func TestAgyPaneListMergesAndClearsRuntimeRowPlan(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	a := agyTestAgent(agyTestPane, home, agyTestID)
	a["agent_status"] = proto.StatusWorking
	seedAgents(t, n, f, a)

	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime, h.hello.Agent = true, agyRuntimeID, agyAgent

	at := time.Date(2026, 12, 1, 14, 40, 0, 0, time.UTC)
	companionPlan := &proto.PlanInfo{
		Done:    2,
		Total:   5,
		Current: "Verify gate checks",
		At:      at,
		Items: []proto.PlanStep{
			{Text: "Step 1", Status: proto.PlanStepDone},
			{Text: "Verify gate checks", Status: proto.PlanStepInProgress},
		},
	}
	row := proto.Session{
		SessionID: agyAgent + "-" + agyTestID,
		Status:    proto.StatusWorking,
		Cwd:       home,
		Plan:      companionPlan,
	}
	n.runtimes.setSessions(h, normalizeRuntimeSessions(h, []proto.Session{row}))

	findPaneRow := func() *proto.Session {
		for _, s := range listSessions(t, n) {
			if s.SessionID == agyTestRow {
				cp := s
				return &cp
			}
		}
		return nil
	}

	found := findPaneRow()
	if found == nil || found.Plan == nil {
		t.Fatalf("merged AGY pane row missing Plan: %+v", found)
	}
	if found.Plan.Done != 2 || found.Plan.Total != 5 || found.Plan.Current != "Verify gate checks" || !found.Plan.At.Equal(at) {
		t.Fatalf("merged AGY pane Plan = %+v, want %+v", found.Plan, companionPlan)
	}
	// Mutating the returned copy (including Items) must not alias the runtime row's stored PlanInfo.
	if len(found.Plan.Items) != 2 || found.Plan.Items[0].Text != "Step 1" {
		t.Fatalf("merged AGY pane Plan.Items = %+v", found.Plan.Items)
	}
	found.Plan.Done = 99
	found.Plan.Items[0].Text = "Mutated"
	stored, _, ok := n.runtimes.agyPaneRuntimeRow(agyAgent + "-" + agyTestID)
	if !ok || stored.Plan == nil || stored.Plan.Done != 2 || len(stored.Plan.Items) != 2 || stored.Plan.Items[0].Text != "Step 1" {
		t.Fatalf("runtime row Plan was aliased/mutated: %+v", stored.Plan)
	}

	// Clearing the companion row's plan (total: 0 normalized to nil) clears the merged AGY pane Session.plan.
	clearedRow := proto.Session{
		SessionID: agyAgent + "-" + agyTestID,
		Status:    proto.StatusWorking,
		Cwd:       home,
		Plan:      &proto.PlanInfo{Done: 0, Total: 0},
	}
	n.runtimes.setSessions(h, normalizeRuntimeSessions(h, []proto.Session{clearedRow}))
	afterClear := findPaneRow()
	if afterClear == nil {
		t.Fatalf("merged AGY pane row missing after clear")
	}
	if afterClear.Plan != nil {
		t.Fatalf("merged AGY pane Plan should clear to nil, got %+v", afterClear.Plan)
	}
}
