// Package queuetest checks rendered supervision deliveries across transport paths.
//
//persona:layer testkit
package queuetest

import (
	"strings"
	"testing"
)

// RecoveryReplies repeats each phase across a manager restart.
func RecoveryReplies(mode string) []string {
	if mode == "leader-cut-pending" || mode == "leader-cut-moved" {
		return []string{mode, mode, "retire", "retire"}
	}
	return []string{mode, mode}
}

// CheckReports counts the original member separately from its unbound successors.
func CheckReports(t testing.TB, messages []string, original, mode, outcome string, third bool) {
	t.Helper()
	const secondBody = "second distinct blocker"
	const thirdBody = "third distinct blocker"
	text := strings.Join(messages, "\n")
	var want [3]int
	if mode != "leader-cut-moved" {
		want[1] = 1
	}
	if outcome != "leader-cut-pending" && outcome != "leader-cut-moved" {
		want[0] = 1
	}
	if third {
		want[2] = 1
	}
	got := [3]int{strings.Count(text, original), strings.Count(text, secondBody), strings.Count(text, thirdBody)}
	if got != want {
		t.Fatalf("leader report counts (original, second, third) = %v, want %v", got, want)
	}
	if third && !strings.Contains(strings.Join(strings.Fields(text), " "), secondBody+" — "+thirdBody) {
		t.Fatal("unbound reports did not merge in arrival order")
	}
}

// CheckReassigned requires both report keys to reach the new supervisor.
func CheckReassigned(t testing.TB, sends []map[string]any, original string) {
	t.Helper()
	var messages []string
	for _, send := range sends {
		text, _ := send["text"].(string)
		messages = append(messages, text)
	}
	CheckReports(t, messages, original, "leader-cut-ordinary", "retire", false)
}
