package goalpause

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTransition(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    string
		waiting   bool
		resumable bool
		want      string
		ok        bool
	}{
		{"waiting active pauses", proto.GoalActive, true, false, "pause", true},
		{"waiting paused stays", proto.GoalPaused, true, false, "", false},
		{"user pause is not resumed", proto.GoalPaused, false, false, "", false},
		{"guard pause resumes after wake", proto.GoalPaused, false, true, "resume", true},
		{"active after manual resume is untouched", proto.GoalActive, false, true, "", false},
		{"missing goal stays absent", "", true, false, "", false},
		{"blocked is Codex owned", proto.GoalBlocked, true, false, "", false},
		{"complete is Codex owned", proto.GoalComplete, true, false, "", false},
		{"usage limit is Codex owned", proto.GoalUsageLimited, true, false, "", false},
		{"budget limit is Codex owned", proto.GoalBudgetLimited, true, false, "", false},
		{"a wake never resumes a limited goal", proto.GoalUsageLimited, false, true, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Transition(tc.status, tc.waiting, tc.resumable)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Transition(%q, waiting=%v, resumable=%v) = %q,%v; want %q,%v", tc.status, tc.waiting, tc.resumable, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// The ledger keeps the guard's pause, the owner's pause and "nothing known" apart, and only a live hub wake resumes
// the last one (#33849).
func TestResumableTellsGuardOwnerAndUnknownPausesApart(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ledger      string
		owned, live bool
		want        bool
	}{
		{"guard pause, ordinary sync", Guard, false, false, true},
		{"guard pause, live wake", Guard, false, true, true},
		{"guard pause known only in memory", Unknown, true, false, true},
		{"unknown pause, ordinary sync", Unknown, false, false, false},
		{"unknown pause, live wake", Unknown, false, true, true},
		{"owner pause, ordinary sync", Released, false, false, false},
		{"owner pause, live wake", Released, false, true, false},
	} {
		if got := Resumable(tc.ledger, tc.owned, tc.live); got != tc.want {
			t.Errorf("%s: Resumable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A stored record is the guard's pause when it names one, whatever else it says: an older node writes only the
// generation and digest, and never the release.
func TestLedgerOf(t *testing.T) {
	for _, tc := range []struct {
		guardPause, released bool
		want                 string
	}{
		{false, false, Unknown},
		{true, false, Guard},
		{false, true, Released},
		{true, true, Guard},
	} {
		if got := LedgerOf(tc.guardPause, tc.released); got != tc.want {
			t.Errorf("LedgerOf(%v, %v) = %q, want %q", tc.guardPause, tc.released, got, tc.want)
		}
	}
}

func TestNextLedger(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		ledger, action, status string
		want                   string
		changed                bool
	}{
		{"guard pauses", Released, assistantwire.GoalSyncPaused, proto.GoalPaused, Guard, true},
		{"guard resumes its pause", Guard, assistantwire.GoalSyncResumed, proto.GoalActive, Released, true},
		{"first look at an active goal", Unknown, assistantwire.GoalSyncUnchanged, proto.GoalActive, Released, true},
		{"the owner resumed the guard's pause", Guard, assistantwire.GoalSyncUnchanged, proto.GoalActive, Released, true},
		{"already released", Released, assistantwire.GoalSyncUnchanged, proto.GoalActive, Released, false},
		{"owner pause stays the owner's", Released, assistantwire.GoalSyncUnchanged, proto.GoalPaused, Released, false},
		{"unknown pause stays unknown", Unknown, assistantwire.GoalSyncUnchanged, proto.GoalPaused, Unknown, false},
		{"no goal", Unknown, assistantwire.GoalSyncUnchanged, "", Unknown, false},
		{"blocked keeps the guard's record", Guard, assistantwire.GoalSyncUnchanged, proto.GoalBlocked, Guard, false},
	} {
		if got, changed := Next(tc.ledger, tc.action, tc.status); got != tc.want || changed != tc.changed {
			t.Errorf("%s: Next = %q,%v; want %q,%v", tc.name, got, changed, tc.want, tc.changed)
		}
	}
}

func TestAfterAndNormalizeStatus(t *testing.T) {
	if got := After(assistantwire.GoalSyncPaused, proto.GoalActive); got != proto.GoalPaused {
		t.Fatalf("after pause = %q", got)
	}
	if got := After(assistantwire.GoalSyncResumed, proto.GoalPaused); got != proto.GoalActive {
		t.Fatalf("after resume = %q", got)
	}
	if got := After(assistantwire.GoalSyncUnchanged, proto.GoalBlocked); got != proto.GoalBlocked {
		t.Fatalf("after unchanged = %q", got)
	}
	if got := After("", proto.GoalPaused); got != proto.GoalPaused {
		t.Fatalf("after a failed resume = %q, want the status read", got)
	}
	if got := NormalizeStatus("usageLimited"); got != proto.GoalUsageLimited {
		t.Fatalf("usageLimited = %q", got)
	}
	if got := NormalizeStatus("budgetLimited"); got != proto.GoalBudgetLimited {
		t.Fatalf("budgetLimited = %q", got)
	}
}
