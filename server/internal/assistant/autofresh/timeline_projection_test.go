package autofresh

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

func TestTimelineEntriesAutoAndManualBoundaries(t *testing.T) {
	at := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	got := timelineEntries([]db.FreshSessionBoundary{
		{Ordinal: 2, Kind: "auto", StartedAt: at},
		{Ordinal: 3, Kind: "manual", StartedAt: at.Add(time.Minute)},
		{Ordinal: 0, Kind: "auto", StartedAt: at},
	})
	if len(got) != 2 {
		t.Fatalf("entries = %d, want only durable ordinals: %+v", len(got), got)
	}
	auto, manual := got[0], got[1]
	if auto.Eligibility != timelinewire.TimelineEligibilityMovable || auto.Anchor.BoundaryOrdinal != 2 ||
		auto.Anchor.SourceKind != timelinewire.TimelineSourceKindAutofresh {
		t.Fatalf("auto entry = %+v", auto)
	}
	if manual.Eligibility != timelinewire.TimelineEligibilityLockedOutside ||
		manual.LockReason != timelinewire.TimelineLockReasonUnknown || manual.Anchor.BoundaryOrdinal != 3 {
		t.Fatalf("manual entry = %+v", manual)
	}
}
