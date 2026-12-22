package timelinewire

// MetaQuery opts one read into optional timeline_entries. FoldClassesQuery is the optional comma-separated hint of
// classes the client has selected for background compression; producers re-check every entry independently.
const (
	MetaQuery        = "timeline_meta"
	FoldClassesQuery = "fold_classes"
)

// SafetyFacts are the source-authoritative conditions that keep one timeline entry outside a background group. Every
// field is deliberately positive: a producer sets only a condition it has proved, and an absent or incomplete source
// must set Unknown or Incomplete rather than leaving the zero value to imply safety.
type SafetyFacts struct {
	OwnerContent   bool
	Pending        bool
	FailureOrAlert bool
	Unconfirmed    bool
	Incomplete     bool
	Unknown        bool
}

// Blocked reports whether any source fact requires the entry to stay outside.
func (f SafetyFacts) Blocked() bool {
	return f.OwnerContent || f.Pending || f.FailureOrAlert || f.Unconfirmed || f.Incomplete || f.Unknown
}

// Merge adds every proved fact from other into f.
func (f *SafetyFacts) Merge(other SafetyFacts) {
	f.OwnerContent = f.OwnerContent || other.OwnerContent
	f.Pending = f.Pending || other.Pending
	f.FailureOrAlert = f.FailureOrAlert || other.FailureOrAlert
	f.Unconfirmed = f.Unconfirmed || other.Unconfirmed
	f.Incomplete = f.Incomplete || other.Incomplete
	f.Unknown = f.Unknown || other.Unknown
}

// Decide applies the same hard-lock order to every source. Owner content is the strongest lock, followed by things
// waiting for the owner, failures or alerts, unconfirmed delivery, and finally incomplete or unrecognized evidence.
// A movable result requires a recognized configurable class and no blocking fact; protected and unknown never move.
func Decide(class TimelineEntryClass, facts SafetyFacts) (TimelineEligibility, TimelineLockReason) {
	if !class.Valid() || class == TimelineEntryClassUnknown {
		return TimelineEligibilityLockedOutside, TimelineLockReasonUnknown
	}
	switch {
	case facts.OwnerContent:
		return TimelineEligibilityLockedOutside, TimelineLockReasonOwnerContent
	case facts.Pending:
		return TimelineEligibilityLockedOutside, TimelineLockReasonPending
	case facts.FailureOrAlert:
		return TimelineEligibilityLockedOutside, TimelineLockReasonFailureOrAlert
	case facts.Unconfirmed:
		return TimelineEligibilityLockedOutside, TimelineLockReasonUnconfirmed
	case facts.Incomplete || facts.Unknown:
		return TimelineEligibilityLockedOutside, TimelineLockReasonUnknown
	case class == TimelineEntryClassProtected:
		return TimelineEligibilityLockedOutside, TimelineLockReasonUnknown
	default:
		return TimelineEligibilityMovable, ""
	}
}

// Meta builds one entry from an already stable source id and anchor. It adds no source facts of its own.
func Meta(id string, class TimelineEntryClass, anchor TimelineAnchor, facts SafetyFacts) TimelineEntryMeta {
	eligibility, reason := Decide(class, facts)
	return TimelineEntryMeta{ID: TimelineEntryID(id), ClassID: class, Eligibility: eligibility, LockReason: reason, Anchor: anchor}
}
