package timelinewire

import (
	"testing"

	"pgregory.net/rapid"
)

// A generated combination of source facts can never turn an owner, pending, failure, unconfirmed, incomplete or
// unknown record into a movable one. The exact reason order is pinned too so a mutation that drops one lock fails.
func TestDecideNeverMovesBlockedOrUnknownEntriesRapid(t *testing.T) {
	classes := append([]TimelineEntryClass(nil), TimelineEntryClasses...)
	classes = append(classes, TimelineEntryClass("future_class"))
	rapid.Check(t, func(rt *rapid.T) {
		class := rapid.SampledFrom(classes).Draw(rt, "class")
		facts := SafetyFacts{
			OwnerContent:   rapid.Bool().Draw(rt, "owner"),
			Pending:        rapid.Bool().Draw(rt, "pending"),
			FailureOrAlert: rapid.Bool().Draw(rt, "failure"),
			Unconfirmed:    rapid.Bool().Draw(rt, "unconfirmed"),
			Incomplete:     rapid.Bool().Draw(rt, "incomplete"),
			Unknown:        rapid.Bool().Draw(rt, "unknown"),
		}
		eligibility, reason := Decide(class, facts)
		blocked := facts.OwnerContent || facts.Pending || facts.FailureOrAlert || facts.Unconfirmed ||
			facts.Incomplete || facts.Unknown || class == TimelineEntryClassProtected ||
			class == TimelineEntryClassUnknown || !class.Valid()
		if blocked && eligibility != TimelineEligibilityLockedOutside {
			rt.Fatalf("class %q facts %+v: got %q, want locked_outside", class, facts, eligibility)
		}
		if !blocked && eligibility != TimelineEligibilityMovable {
			rt.Fatalf("class %q facts %+v: got %q, want movable", class, facts, eligibility)
		}
		if eligibility == TimelineEligibilityLockedOutside && !reason.Valid() {
			rt.Fatalf("class %q facts %+v: invalid lock reason %q", class, facts, reason)
		}
		if eligibility == TimelineEligibilityMovable && reason != "" {
			rt.Fatalf("movable class %q facts %+v carries reason %q", class, facts, reason)
		}

		wantReason := TimelineLockReason("")
		switch {
		case !class.Valid() || class == TimelineEntryClassUnknown:
			wantReason = TimelineLockReasonUnknown
		case facts.OwnerContent:
			wantReason = TimelineLockReasonOwnerContent
		case facts.Pending:
			wantReason = TimelineLockReasonPending
		case facts.FailureOrAlert:
			wantReason = TimelineLockReasonFailureOrAlert
		case facts.Unconfirmed:
			wantReason = TimelineLockReasonUnconfirmed
		case facts.Incomplete || facts.Unknown || class == TimelineEntryClassProtected:
			wantReason = TimelineLockReasonUnknown
		}
		if reason != wantReason {
			rt.Fatalf("class %q facts %+v: reason %q, want %q", class, facts, reason, wantReason)
		}

		meta := Meta("entry", class, TimelineAnchor{SourceKind: TimelineSourceKindFeed}, facts)
		if meta.Eligibility != eligibility || meta.LockReason != reason {
			rt.Fatalf("Meta %+v disagrees with Decide %q/%q", meta, eligibility, reason)
		}
	})
}
