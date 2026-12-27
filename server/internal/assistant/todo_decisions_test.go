//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only the actual parent chain belongs to a handoff. Same-brief siblings and unrelated briefs do not, and damaged
// links end the walk rather than looping or crossing into another piece of work.
func TestContinuationTodosFollowOnlyActualAncestors(t *testing.T) {
	e := newTodoEnv(t, nil)
	ctx := context.Background()
	a, b, c := e.create("阶段 A").ID, e.create("阶段 B").ID, e.create("阶段 C").ID
	branch, leader, independent := e.create("分支").ID, e.create("无关 leader").ID, e.create("独立 brief").ID
	brief, err := e.s.putTaskBrief(ctx, briefRecord{Goal: "同一份工作"}, a)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range []struct{ todo, continues string }{{b, a}, {c, b}, {branch, a}, {leader, ""}} {
		if err := e.s.linkTaskBrief(ctx, brief.ID, link.todo, link.continues, "交接"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.s.putTaskBrief(ctx, briefRecord{Goal: "另一份工作"}, independent); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		id   string
		want []string
	}{
		{"three generations", c, []string{a, b, c}},
		{"branch has its own chain", branch, []string{a, branch}},
		{"same brief without a parent is not an ancestor", leader, []string{leader}},
		{"independent brief", independent, []string{independent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := e.s.continuationTodos(tc.id); !slices.Equal(got, tc.want) {
				t.Fatalf("chain = %v, want %v", got, tc.want)
			}
		})
	}

	setContinues := func(id, parent string) {
		e.s.tbriefs.mu.Lock()
		link := e.s.tbriefs.links[id]
		link.Continues = parent
		e.s.tbriefs.links[id] = link
		e.s.tbriefs.mu.Unlock()
	}
	setContinues(c, independent)
	if got := e.s.continuationTodos(c); !slices.Equal(got, []string{c}) {
		t.Fatalf("cross-brief damage imported %v", got)
	}
	setContinues(c, "todo_missing")
	if got := e.s.continuationTodos(c); !slices.Equal(got, []string{c}) {
		t.Fatalf("missing-parent damage imported %v", got)
	}
	setContinues(c, b)
	setContinues(a, c)
	if got := e.s.continuationTodos(c); !slices.Equal(got, []string{a, b, c}) {
		t.Fatalf("cycle repeated or lost a to-do: %v", got)
	}
}

func TestContinuationDecisionsPersistAndReachFirstPrompts(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	e.f.setSessions("box")
	ctx := context.Background()
	a, b, c := e.create("Phase A").ID, e.create("Phase B").ID, e.create("Phase C").ID
	branch, leader, independent := e.create("分支").ID, e.create("无关 leader").ID, e.create("独立 brief").ID
	brief, err := e.s.putTaskBrief(ctx, briefRecord{Goal: "同一份工作"}, a)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range []struct{ todo, continues string }{{b, a}, {c, b}, {branch, a}, {leader, ""}} {
		if err := e.s.linkTaskBrief(ctx, brief.ID, link.todo, link.continues, "交接"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.s.putTaskBrief(ctx, briefRecord{Goal: "另一份工作"}, independent); err != nil {
		t.Fatal(err)
	}
	if err := e.s.linkTodoAgent(ctx, b, "box", "agent-b", "B Agent", "/code", "claude"); err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 11, 14, 8, 0, 0, 0, time.UTC)
	insert := func(row db.TodoDecisionRow) {
		t.Helper()
		if inserted, err := database.InsertTodoDecision(ctx, row); err != nil || !inserted {
			t.Fatalf("insert %s: inserted=%v err=%v", row.ID, inserted, err)
		}
	}
	insert(db.TodoDecisionRow{ID: "dec_a_old", TodoID: a, Question: "Platform?", Choice: "iOS only", Reason: "Old reason", Source: db.DecisionManual, CreatedAt: base})
	insert(db.TodoDecisionRow{ID: "dec_a_live", TodoID: a, Question: "Platform?", Choice: "Android", Reason: "Existing users first", Source: db.DecisionManual,
		SupersedesID: "dec_a_old", CreatedAt: base.Add(time.Minute)})
	insert(db.TodoDecisionRow{ID: "dec_b_card", TodoID: b, Question: "Platform?", Choice: "All platforms", Reason: "Avoid rework", Source: db.DecisionCard,
		SourceMachine: "box", SourceSession: "agent-b", SourceMessage: "ix-b", CreatedAt: base.Add(2 * time.Minute)})
	insert(db.TodoDecisionRow{ID: "dec_c_agent", TodoID: c, Question: "Verify how?", Choice: "Real device", Reason: "Simulator limits", Source: db.DecisionAgent,
		SourceMachine: "box", SourceSession: "agent-c", SourceMessage: "note-c", CreatedAt: base.Add(3 * time.Minute)})
	for i, row := range []db.TodoDecisionRow{
		{ID: "dec_branch", TodoID: branch, Question: "Branch question", Choice: "Branch answer", Source: db.DecisionManual},
		{ID: "dec_leader", TodoID: leader, Question: "Leader question", Choice: "Leader answer", Source: db.DecisionManual},
		{ID: "dec_independent", TodoID: independent, Question: "Independent question", Choice: "Independent answer", Source: db.DecisionManual},
	} {
		row.CreatedAt = base.Add(time.Duration(i+4) * time.Minute)
		insert(row)
	}

	for _, prompt := range []string{
		e.s.withTodoDecisions(ctx, c, "继续"),
		func() string {
			res, err := e.s.TodoHandoff(ctx, TodoHandoff{TodoID: c, Text: "继续"})
			if err != nil {
				t.Fatal(err)
			}
			return res.Text
		}(),
	} {
		assertContinuationDecisionPrompt(t, e.s, prompt)
	}
	// Card delegation still reads only the current to-do: carrying history to a new Agent creates no new auto-answer grant.
	own := e.s.todoDecisionsContext(ctx, c)
	if !strings.Contains(own, "Real device") || strings.Contains(own, "earlier task") || strings.Contains(own, "All platforms") {
		t.Fatalf("single-todo delegation context changed: %q", own)
	}

	for _, retry := range []bool{false, true} {
		if _, _, err := e.s.startTaskAgent(ctx, &PlanTask{TodoID: c, Prompt: "计划继续", Machine: "box", Cwd: "/code", Readonly: true}, retry); err != nil {
			t.Fatalf("startTaskAgent(retry=%v): %v", retry, err)
		}
	}
	if _, err := e.s.startTaskSuccessor(ctx, todoNow(e.s, c), proto.Session{MachineID: "box", SessionID: "old", Cwd: "/code", Launcher: "claude", Agent: "claude", LastText: "做到一半"}, "用户继续"); err != nil {
		t.Fatalf("startTaskSuccessor: %v", err)
	}
	e.f.mu.Lock()
	starts := append([]map[string]any(nil), e.f.starts...)
	e.f.mu.Unlock()
	if len(starts) != 3 {
		t.Fatalf("got %d Agent starts, want start, retry and successor", len(starts))
	}
	for _, start := range starts {
		prompt, _ := start["prompt"].(string)
		assertContinuationDecisionPrompt(t, e.s, prompt)
	}
	if prompt, _ := starts[2]["prompt"].(string); !strings.HasSuffix(prompt, "用户继续") {
		t.Fatalf("successor lost the user's text: %q", prompt)
	}

	// A new manager reads both the links and the original rows from Postgres; it neither copies nor flattens them.
	restarted := newServiceOn(t, e.f, database)
	res, err := restarted.TodoHandoff(ctx, TodoHandoff{TodoID: c, Text: "重载后继续"})
	if err != nil {
		t.Fatal(err)
	}
	assertContinuationDecisionPrompt(t, restarted, res.Text)
	if rows, err := database.ListTodoDecisions(ctx, c, true); err != nil || len(rows) != 1 || rows[0].ID != "dec_c_agent" {
		t.Fatalf("continuation copied decisions onto the current todo: %+v, %v", rows, err)
	}
}

func assertContinuationDecisionPrompt(t *testing.T, s *Service, prompt string) {
	t.Helper()
	base := time.Date(2026, 11, 14, 8, 0, 0, 0, time.UTC)
	loc := s.location(context.Background())
	when := func(d time.Duration) string { return base.Add(d).In(loc).Format("01-02 15:04") }
	for _, want := range []string{
		"1. Platform?\n   Chose: Android\n   Reason: Existing users first\n   (" + when(time.Minute) + "; earlier task “Phase A”)",
		"2. Platform?\n   Chose: All platforms\n   Reason: Avoid rework\n   (" + when(2*time.Minute) + ", the user's answer to a question from “B Agent”; earlier task “Phase B”)",
		"3. Verify how?\n   Chose: Real device\n   Reason: Simulator limits\n   (" + when(3*time.Minute) + ", recorded by the Agent during the work, not decided by the user)",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt is missing %q:\n%s", want, prompt)
		}
	}
	if strings.Count(prompt, "Platform?") != 2 {
		t.Errorf("the two effective, conflicting answers must each appear once:\n%s", prompt)
	}
	for _, unwanted := range []string{"iOS only", "Old reason", "Branch question", "Leader question", "Independent question"} {
		if strings.Contains(prompt, unwanted) {
			t.Errorf("prompt contains %q:\n%s", unwanted, prompt)
		}
	}
}

func TestRenderTodoDecisionsContextBounded(t *testing.T) {
	ctx := context.Background()
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	tid := e.create("海量决策限额").ID
	base := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	rationale := strings.Repeat("只读检索放行记录-", 40)
	for i := range 220 {
		if inserted, err := database.InsertTodoDecision(ctx, db.TodoDecisionRow{
			ID:        fmt.Sprintf("dec_%03d", i),
			TodoID:    tid,
			Question:  fmt.Sprintf("决策步骤 %03d", i),
			Choice:    "已允许",
			Reason:    rationale,
			Source:    db.DecisionAgent,
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}); err != nil || !inserted {
			t.Fatalf("insert dec_%03d: inserted=%v err=%v", i, inserted, err)
		}
	}
	got := e.s.todoDecisionsContext(ctx, tid)
	if got == "" {
		t.Fatal("todoDecisionsContext returned empty")
	}
	if len(got) > 40*1024 {
		t.Fatalf("todoDecisionsContext exceeded byte cap: len=%d", len(got))
	}
	if strings.Contains(got, "决策步骤 000") {
		t.Fatalf("expected oldest decisions beyond window to be trimmed:\n%s", got[:300])
	}
	if !strings.Contains(got, "决策步骤 219") {
		t.Fatalf("expected newest decision to be retained")
	}
}
