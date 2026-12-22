package taskapp

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestReadonlyReuseNeedsExplicitScopeChange(t *testing.T) {
	writable := "acceptEdits"
	for _, tc := range []struct {
		name, why, capability string
		mode                  *string
		approval              bool
	}{
		{name: "omitted readonly and permission", why: "continue the work"},
		{name: "reuse without continuation", mode: &writable},
		{name: "generated continuation reason", why: "continuation", mode: &writable},
		{name: "explicit continuation", why: "implement the diagnosed fix", mode: &writable, approval: true},
		{name: "explicit capability", why: "implement the diagnosed fix", capability: "workspace", approval: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approval, err := CheckReadonlyReuse("todo_example", tc.why, tc.mode, tc.capability)
			if approval != tc.approval || tc.approval && err != nil || !tc.approval && (err == nil || !strings.Contains(err.Error(), "todo_example")) {
				t.Fatalf("approval = %v, error = %v", approval, err)
			}
		})
	}
}

func TestOwnerReadonlyApproval(t *testing.T) {
	at := time.Now().UTC()
	scoped := db.TodoDecisionRow{Source: db.DecisionCard, CreatedAt: at.Add(time.Minute), ExecutionMode: "default"}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{scoped}, at); ok {
		t.Fatal("a scoped permission cannot authorize an unrelated writable assignment")
	}
	for _, tc := range []struct {
		name           string
		source         string
		question       string
		choice, reason string
		at             time.Time
		want           bool
	}{
		{name: "writable option", source: db.DecisionManual, choice: "Approve and use a writable Agent", at: at.Add(time.Minute), want: true},
		{name: "implementation words", source: db.DecisionThread, choice: "Investigation done", reason: "直接修复并提交", at: at.Add(time.Minute), want: true},
		{name: "card yes to writable scope", source: db.DecisionCard, question: "Allow a writable implementation Agent?", choice: "Yes", at: at.Add(time.Minute), want: true},
		{name: "agent note", source: db.DecisionAgent, choice: "Use writable permissions", at: at.Add(time.Minute)},
		{name: "outcome", source: db.DecisionOutcome, choice: "Approved writable implementation", at: at.Add(time.Minute)},
		{name: "any current effective owner decision", source: db.DecisionManual, question: "Which region?", choice: "Production", at: at.Add(time.Minute), want: true},
		{name: "owner keeps readonly still records an owner decision", source: db.DecisionManual, choice: "Keep investigating", reason: "Do not edit yet", at: at.Add(time.Minute), want: true},
		{name: "before start", source: db.DecisionManual, choice: "Approve writable implementation", at: at.Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := tc.at
			if created.IsZero() {
				created = at
			}
			_, got := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: tc.source, Question: tc.question, Choice: tc.choice,
				Reason: tc.reason, CreatedAt: created}}, at)
			if got != tc.want {
				t.Fatalf("approved = %v, want %v", got, tc.want)
			}
		})
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionManual, Choice: "Approve writable Agent",
		CreatedAt: at.Add(time.Minute)}}, time.Time{}); ok {
		t.Fatal("legacy read-only start without a timestamp must fail closed")
	}
}

func TestPersistedReadonlyTaskModes(t *testing.T) {
	if !IsReadonlyTask(true, "bypassPermissions", "") || !IsReadonlyTask(false, "plan", "") || !IsReadonlyTask(false, "", "readonly") ||
		IsReadonlyTask(false, "default", "workspace") {
		t.Fatal("persisted read-only task markers were interpreted incorrectly")
	}
}

func TestReadonlyPermissionKeepsExplicitPlan(t *testing.T) {
	plan, defaultMode := "plan", "default"
	if ReadonlyPermission(true, &plan) != "plan" || ReadonlyPermission(true, &defaultMode) != "default" ||
		ReadonlyPermission(true, nil) != "default" || ReadonlyPermission(false, nil) != "plan" {
		t.Fatal("read-only permission did not retain the requested sandbox")
	}
}

func TestAdvanceReadonlyFallbackIgnoresAnswerResume(t *testing.T) {
	start := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	approved := start.Add(10 * time.Minute)
	resumed := approved.Add(time.Second)

	got := time.Time{}
	got = AdvanceReadonlyFallback(got, "role_pipeline", start)
	got = AdvanceReadonlyFallback(got, "answer_resume", resumed)
	if !got.Equal(start) {
		t.Fatalf("readonly fallback = %v, want %v (answer_resume must not advance readonlyAt)", got, start)
	}
	if _, ok := OwnerReadonlyApproval([]db.TodoDecisionRow{{Source: db.DecisionManual, Choice: "Apply fix", CreatedAt: approved}}, got); !ok {
		t.Fatal("owner decision after original start must approve writable continuation after answer_resume relink")
	}
}
