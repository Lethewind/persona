package inboxcontext

import (
	"slices"
	"testing"
)

func TestAppendSpawnedTodoID(t *testing.T) {
	var ids []string
	ids = AppendSpawnedTodoID(ids, "")
	ids = AppendSpawnedTodoID(ids, "  ")
	if len(ids) != 0 {
		t.Fatalf("expected empty, got %v", ids)
	}
	ids = AppendSpawnedTodoID(ids, "todo_1")
	ids = AppendSpawnedTodoID(ids, "todo_1")
	ids = AppendSpawnedTodoID(ids, "todo_2")
	if !slices.Equal(ids, []string{"todo_1", "todo_2"}) {
		t.Fatalf("got %v, want [todo_1 todo_2]", ids)
	}
	for i := 3; i <= MaxSpawnedTodoIDs+4; i++ {
		ids = AppendSpawnedTodoID(ids, "todo_"+string(rune('a'+i)))
	}
	if len(ids) != MaxSpawnedTodoIDs {
		t.Fatalf("len = %d, want cap %d", len(ids), MaxSpawnedTodoIDs)
	}
}

func TestSettleReasonKey(t *testing.T) {
	if got := SettleReasonKey(TriggerReplied); got != "assistant-todos.inbox_settled_replied" {
		t.Errorf("replied key = %q", got)
	}
	if got := SettleReasonKey(TriggerArchived); got != "assistant-todos.inbox_settled_archived" {
		t.Errorf("archived key = %q", got)
	}
	if got := SettleReasonKey("unknown"); got != "" {
		t.Errorf("unknown key = %q, want empty", got)
	}
}

func TestEvaluateSettleGuards(t *testing.T) {
	base := NewSettleCandidate("todo_1", "lark:c1:1", TriggerReplied, true, true, true, true, false, false, false)
	if dec := EvaluateSettle(base); !dec.Settle() || dec.Reason() != "ok" {
		t.Fatalf("base candidate should settle: settle=%v reason=%q", dec.Settle(), dec.Reason())
	}

	archived := NewSettleCandidate("todo_1", "lark:c1:1", TriggerArchived, true, true, true, true, false, false, false)
	if dec := EvaluateSettle(archived); !dec.Settle() || dec.Reason() != "ok" {
		t.Fatalf("archived candidate should settle: settle=%v reason=%q", dec.Settle(), dec.Reason())
	}

	cases := []struct {
		name       string
		cand       SettleCandidate
		wantReason string
	}{
		{
			"invalid trigger",
			NewSettleCandidate("todo_1", "lark:c1:1", "", true, true, true, true, false, false, false),
			"invalid_trigger",
		},
		{
			"already closed",
			NewSettleCandidate("todo_1", "lark:c1:1", TriggerReplied, false, true, true, true, false, false, false),
			"not_open",
		},
		{
			"not inbox origin (main conversation task)",
			NewSettleCandidate("todo_1", "lark:c1:1", TriggerReplied, true, false, true, true, false, false, false),
			"not_inbox_origin",
		},
		{
			"not recorded on item",
			NewSettleCandidate("todo_1", "lark:c1:1", TriggerReplied, true, true, false, true, false, false, false),
			"not_recorded_for_item",
		},
		{
			"non-standalone task (plan/concern/personal/etc)",
			NewSettleCandidate("todo_1", "lark:c1:1", TriggerReplied, true, true, true, false, false, false, false),
			"non_standalone_task",
		},
		{
			"active working agent",
			NewSettleCandidate("todo_1", "lark:c1:1", TriggerReplied, true, true, true, true, true, false, false),
			"active_agent",
		},
		{
			"unmerged delivery PR",
			NewSettleCandidate("todo_1", "lark:c1:1", TriggerReplied, true, true, true, true, false, true, false),
			"unmerged_pr",
		},
		{
			"shared by another open inbox item",
			NewSettleCandidate("todo_1", "lark:c1:1", TriggerReplied, true, true, true, true, false, false, true),
			"shared_with_other_inbox_item",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := EvaluateSettle(tc.cand)
			if dec.Settle() {
				t.Fatalf("%s: expected settle=false, got true", tc.name)
			}
			if dec.Reason() != tc.wantReason {
				t.Fatalf("%s: reason = %q, want %q", tc.name, dec.Reason(), tc.wantReason)
			}
		})
	}
}

func TestHasUnmergedPR(t *testing.T) {
	norm := func(u string) string { return u }
	if HasUnmergedPR(false, nil, nil, nil, nil, norm) {
		t.Fatal("empty PR state should not block settlement")
	}
	if !HasUnmergedPR(true, nil, nil, nil, nil, norm) {
		t.Fatal("waitsForOwner must block settlement")
	}
	if !HasUnmergedPR(false, []string{"https://github.com/o/r/pull/1"}, nil, nil, nil, norm) {
		t.Fatal("unmerged delivery PR must block settlement")
	}
	if HasUnmergedPR(false, []string{"https://github.com/o/r/pull/1"}, []string{"https://github.com/o/r/pull/1"}, nil, nil, norm) {
		t.Fatal("merged delivery PR should allow settlement")
	}
	if !HasUnmergedPR(false, nil, nil, nil, []PRStateInput{NewPRStateInput("https://github.com/o/r/pull/2", "open")}, norm) {
		t.Fatal("open observed PR must block settlement")
	}
	if !HasUnmergedPR(false, nil, nil, []string{"https://forge.example.com/team/repo/-/merge_requests/9"}, nil, norm) {
		t.Fatal("unobserved legacy PR URL must block settlement")
	}
	if HasUnmergedPR(false, nil, nil, []string{"https://forge.example.com/team/repo/-/merge_requests/9"},
		[]PRStateInput{NewPRStateInput("https://forge.example.com/team/repo/-/merge_requests/9", "merged")}, norm) {
		t.Fatal("merged observed legacy PR URL should allow settlement")
	}
}
