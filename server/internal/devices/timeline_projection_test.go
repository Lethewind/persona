package devices

import (
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

func TestTimelineModeChangesSafetyAndAnchors(t *testing.T) {
	at := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		change db.SessionModeChange
		class  timelinewire.TimelineEntryClass
		reason timelinewire.TimelineLockReason
	}{
		{name: "applied now", change: db.SessionModeChange{Kind: db.ModeChangeSet, To: "plan", Applied: db.ModeAppliedNow}, class: timelinewire.TimelineEntryClassModeChange},
		{name: "restart waits", change: db.SessionModeChange{Kind: db.ModeChangeSet, To: "bypassPermissions", Applied: db.ModeAppliedRestart}, class: timelinewire.TimelineEntryClassModeChange, reason: timelinewire.TimelineLockReasonPending},
		{name: "resume waits", change: db.SessionModeChange{Kind: db.ModeChangeSet, To: "plan", Applied: db.ModeAppliedResume}, class: timelinewire.TimelineEntryClassModeChange, reason: timelinewire.TimelineLockReasonPending},
		{name: "older node omitted applied", change: db.SessionModeChange{Kind: db.ModeChangeSet, To: "plan"}, class: timelinewire.TimelineEntryClassModeChange, reason: timelinewire.TimelineLockReasonUnconfirmed},
		{name: "restart done", change: db.SessionModeChange{Kind: db.ModeChangeRestartDone, To: "bypassPermissions"}, class: timelinewire.TimelineEntryClassModeChange},
		{name: "restart failed", change: db.SessionModeChange{Kind: db.ModeChangeRestartFailed}, class: timelinewire.TimelineEntryClassModeChange, reason: timelinewire.TimelineLockReasonFailureOrAlert},
		{name: "restart dropped", change: db.SessionModeChange{Kind: db.ModeChangeRestartDropped}, class: timelinewire.TimelineEntryClassModeChange, reason: timelinewire.TimelineLockReasonFailureOrAlert},
		{name: "observed complete", change: db.SessionModeChange{Kind: db.ModeChangeRuntimeObserved, From: "plan", To: "acceptEdits"}, class: timelinewire.TimelineEntryClassModeChange},
		{name: "observed incomplete", change: db.SessionModeChange{Kind: db.ModeChangeRuntimeObserved, To: "acceptEdits"}, class: timelinewire.TimelineEntryClassModeChange, reason: timelinewire.TimelineLockReasonUnknown},
		{name: "future kind", change: db.SessionModeChange{Kind: "future", To: "plan"}, class: timelinewire.TimelineEntryClassUnknown, reason: timelinewire.TimelineLockReasonUnknown},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.change.ID = int64(i + 1)
			tc.change.At = at
			got := timelineModeChanges([]db.SessionModeChange{tc.change})
			if len(got) != 1 {
				t.Fatalf("entries = %d", len(got))
			}
			entry := got[0]
			if entry.ClassID != tc.class || entry.LockReason != tc.reason || entry.Anchor.EventID.String() != strconv.Itoa(i+1) {
				t.Fatalf("entry = %+v, want class %q reason %q", entry, tc.class, tc.reason)
			}
			if entry.Anchor.SourceKind != timelinewire.TimelineSourceKindModeChange || !entry.Anchor.At.Equal(at) {
				t.Errorf("anchor = %+v", entry.Anchor)
			}
			wantEligibility := timelinewire.TimelineEligibilityMovable
			if tc.reason != "" {
				wantEligibility = timelinewire.TimelineEligibilityLockedOutside
			}
			if entry.Eligibility != wantEligibility {
				t.Errorf("eligibility = %q, want %q", entry.Eligibility, wantEligibility)
			}
		})
	}
}

func TestTimelineModeChangesWithoutDurableAnchorStayRaw(t *testing.T) {
	got := timelineModeChanges([]db.SessionModeChange{
		{Kind: db.ModeChangeRestartDone, To: "plan", At: time.Now()},
		{ID: 1, Kind: db.ModeChangeRestartDone, To: "plan"},
	})
	if len(got) != 0 {
		t.Fatalf("fabricated entries: %+v", got)
	}
}
