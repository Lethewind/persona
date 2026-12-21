package compactbeforeinput

import "testing"

// The main/leads-only switch must change only the proactive idle backstop for one-off Assistant conversations.
// Main and direction leads keep it; task Agents are outside the assistant branch; the warm/pre-input path is unaffected.
func TestMainLeadsOnlyIdleBackstopDecision(t *testing.T) {
	cases := []struct {
		name            string
		switchOn        bool
		assistant       bool
		mainLead        bool
		wantBackstopOff bool
	}{
		{name: "switch off keeps every backstop", switchOn: false, assistant: true, mainLead: false, wantBackstopOff: false},
		{name: "switch on ordinary assistant skips backstop", switchOn: true, assistant: true, mainLead: false, wantBackstopOff: true},
		{name: "switch on main keeps backstop", switchOn: true, assistant: true, mainLead: true, wantBackstopOff: false},
		{name: "switch on lead keeps backstop", switchOn: true, assistant: true, mainLead: true, wantBackstopOff: false},
		{name: "switch on task agent never suppressed here", switchOn: true, assistant: false, mainLead: false, wantBackstopOff: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MainLeadsOnlyIdleBackstop(tc.switchOn, tc.assistant, tc.mainLead); got != tc.wantBackstopOff {
				t.Fatalf("MainLeadsOnlyIdleBackstop = %v, want %v", got, tc.wantBackstopOff)
			}
		})
	}
}

// The release-time compaction gate mirrors the same role split for Claude-style processes: only an ordinary
// Assistant chat with no task id is released directly; main, lead and task Agent keep compacting first.
func TestReleaseCompactionSuppressedDecision(t *testing.T) {
	cases := []struct {
		name         string
		switchOn     bool
		isMain       bool
		isLeader     bool
		hasTask      bool
		wantSuppress bool
	}{
		{name: "switch off never suppresses", switchOn: false, isMain: false, isLeader: false, hasTask: false, wantSuppress: false},
		{name: "switch on ordinary side chat suppressed", switchOn: true, isMain: false, isLeader: false, hasTask: false, wantSuppress: true},
		{name: "main not suppressed", switchOn: true, isMain: true, wantSuppress: false},
		{name: "leader not suppressed", switchOn: true, isLeader: true, wantSuppress: false},
		{name: "task agent not suppressed", switchOn: true, hasTask: true, wantSuppress: false},
		{name: "leader with task id not suppressed", switchOn: true, isLeader: true, hasTask: true, wantSuppress: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReleaseCompactionSuppressed(tc.switchOn, tc.isMain, tc.isLeader, tc.hasTask); got != tc.wantSuppress {
				t.Fatalf("ReleaseCompactionSuppressed = %v, want %v", got, tc.wantSuppress)
			}
		})
	}
}

func TestIdleThresholdPrecedence(t *testing.T) {
	if got := IdleThreshold(0, 0, 300); got != 300 {
		t.Fatalf("default threshold = %d, want 300", got)
	}
	if got := IdleThreshold(400, 0, 300); got != 400 {
		t.Fatalf("window threshold = %d, want 400", got)
	}
	if got := IdleThreshold(400, 200, 300); got != 200 {
		t.Fatalf("release token threshold = %d, want 200", got)
	}
}

func TestIdleCompactEligibility(t *testing.T) {
	if !IdleCompactEligible("claude", false, false, false, 300, 300) {
		t.Fatal("claude at threshold must be eligible")
	}
	if IdleCompactEligible("agy", false, false, false, 999, 300) {
		t.Fatal("only claude processes use this release gate")
	}
	if IdleCompactEligible("claude", true, false, false, 999, 300) {
		t.Fatal("supervision round must not be release-compacted")
	}
	for _, field := range []struct {
		name                  string
		compacting, compacted bool
	}{{"compacting", true, false}, {"compacted", false, true}} {
		if IdleCompactEligible("claude", false, field.compacting, field.compacted, 999, 300) {
			t.Fatalf("%s process must not be eligible", field.name)
		}
	}
	if IdleCompactEligible("claude", false, false, false, 299, 300) {
		t.Fatal("context below threshold must not be eligible")
	}
}
