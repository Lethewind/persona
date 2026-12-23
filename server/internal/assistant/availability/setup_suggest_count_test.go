package availability

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestMemoizeConversationFlagDeduplicatesSameConversation(t *testing.T) {
	if MemoizeConversationFlag(nil) != nil {
		t.Fatal("MemoizeConversationFlag(nil) must return nil")
	}
	calls := map[string]int{}
	flags := map[string]bool{
		"conv-a": true,
		"conv-b": false,
	}
	cached := MemoizeConversationFlag(func(conv string) bool {
		calls[conv]++
		return flags[conv]
	})

	for range 5 {
		if !cached("conv-a") {
			t.Fatal("expected conv-a to remain true")
		}
		if cached("conv-b") {
			t.Fatal("expected conv-b to remain false")
		}
	}
	if calls["conv-a"] != 1 || calls["conv-b"] != 1 {
		t.Fatalf("underlying lookup counts = %v, want 1 per distinct conversation", calls)
	}
}

func TestWalkConversationsDeduplicatesAndStopsOnCancel(t *testing.T) {
	type planItem struct {
		conv    string
		started bool
	}
	plans := []planItem{
		{conv: "conv-1", started: true},
		{conv: "conv-1", started: true},
		{conv: "conv-1", started: false}, // skipped before health lookup
		{conv: "conv-2", started: true},
		{conv: "conv-2", started: true},
		{conv: "conv-3", started: true},
	}

	healthCalls := map[string]int{}
	var visited []int
	completed := WalkConversations(
		context.Background(),
		len(plans),
		func(i int) bool { return !plans[i].started },
		func(i int) string { return plans[i].conv },
		func(conv string) bool {
			healthCalls[conv]++
			return conv == "conv-2"
		},
		func(i int) { visited = append(visited, i) },
	)
	if !completed {
		t.Fatal("expected WalkConversations to complete with active context")
	}
	if healthCalls["conv-1"] != 1 || healthCalls["conv-2"] != 1 || healthCalls["conv-3"] != 1 {
		t.Fatalf("health lookup counts = %v, want 1 per distinct started conversation", healthCalls)
	}
	if len(visited) != 3 || visited[0] != 0 || visited[1] != 1 || visited[2] != 5 {
		t.Fatalf("visited = %v, want [0 1 5]", visited)
	}

	// Pre-cancelled context aborts immediately without invoking health or visit.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	preCalls := 0
	if WalkConversations(
		cancelledCtx,
		len(plans),
		func(i int) bool { return !plans[i].started },
		func(i int) string { return plans[i].conv },
		func(string) bool { preCalls++; return false },
		func(int) { preCalls++ },
	) {
		t.Fatal("expected WalkConversations to return false on cancelled context")
	}
	if preCalls != 0 {
		t.Fatalf("pre-cancelled context invoked callbacks %d times, want 0", preCalls)
	}

	// Mid-walk cancellation stops before remaining entries.
	midCtx, cancelMid := context.WithCancel(context.Background())
	midHealthCalls := 0
	var midVisited []int
	if WalkConversations(
		midCtx,
		len(plans),
		func(i int) bool { return !plans[i].started },
		func(i int) string { return plans[i].conv },
		func(string) bool { midHealthCalls++; return false },
		func(i int) {
			midVisited = append(midVisited, i)
			cancelMid()
		},
	) {
		t.Fatal("expected WalkConversations to stop early when context is cancelled mid-walk")
	}
	if len(midVisited) != 1 || midVisited[0] != 0 || midHealthCalls != 1 {
		t.Fatalf("mid-walk cancel visited=%v healthCalls=%d, want [0] and 1", midVisited, midHealthCalls)
	}
}

func TestCountSetupEventsRespectsContextCancellation(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	since := now.Add(-7 * 24 * time.Hour)
	events := []db.WorkEvent{
		{At: now.Add(-time.Hour), Kind: "resumed", Detail: map[string]any{"hand": "auto_continue"}},
		{At: now.Add(-2 * time.Hour), Kind: "resumed", Detail: map[string]any{"hand": "decide"}},
		{At: now.Add(-3 * time.Hour), Kind: "review_rework", Detail: map[string]any{"judged_done": true}},
	}

	counts := map[string]int{}
	if !CountSetupEvents(context.Background(), events, since, now, func(id string, _ float64) { counts[id]++ }) {
		t.Fatal("expected CountSetupEvents to finish with active context")
	}
	if counts["triage_auto_continue"] != 1 || counts["triage_decide"] != 1 || counts["independent_review"] != 1 {
		t.Fatalf("counts = %v, want 1 for each mechanism", counts)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stoppedCounts := map[string]int{}
	ok := CountSetupEvents(ctx, events, since, now, func(id string, _ float64) {
		stoppedCounts[id]++
		cancel()
	})
	if ok {
		t.Fatal("expected CountSetupEvents to return false after cancellation")
	}
	if len(stoppedCounts) != 1 || stoppedCounts["triage_auto_continue"] != 1 {
		t.Fatalf("stoppedCounts = %v, want only the first event before cancel", stoppedCounts)
	}
}
