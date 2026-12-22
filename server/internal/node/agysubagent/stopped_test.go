package agysubagent

import "testing"

func TestShouldMarkStopped(t *testing.T) {
	for _, tc := range []struct {
		name              string
		statusStopped     bool
		starting          bool
		desktop           bool
		localAgyCompanion bool
		acpKnown          bool
		acpActive         bool
		lockFreeOrMissing bool
		want              bool
	}{
		{name: "active companion keeps running", localAgyCompanion: true, acpKnown: true, acpActive: true, lockFreeOrMissing: true, want: false},
		{name: "crashed companion with missing or free lock stops", localAgyCompanion: true, acpKnown: true, acpActive: false, lockFreeOrMissing: true, want: true},
		{name: "external holder keeps running", localAgyCompanion: true, acpKnown: true, acpActive: false, lockFreeOrMissing: false, want: false},
		{name: "older companion without acp report stays conservative", localAgyCompanion: true, acpKnown: false, acpActive: false, lockFreeOrMissing: true, want: false},
		{name: "desktop row stays conservative", desktop: true, localAgyCompanion: true, acpKnown: true, acpActive: false, lockFreeOrMissing: true, want: false},
		{name: "starting row stays conservative", starting: true, localAgyCompanion: true, acpKnown: true, acpActive: false, lockFreeOrMissing: true, want: false},
		{name: "stopped status always stops", statusStopped: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldMarkStopped(tc.statusStopped, tc.starting, tc.desktop, tc.localAgyCompanion, tc.acpKnown, tc.acpActive, tc.lockFreeOrMissing); got != tc.want {
				t.Fatalf("ShouldMarkStopped = %v, want %v", got, tc.want)
			}
		})
	}
}
