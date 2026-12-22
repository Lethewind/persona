package entry

import (
	"slices"
	"strings"
)

// selfFactTypes are the persona types that are facts about the person rather than views or habits: one plain
// statement of the user's own settles them (the prompt's keys, and the class names they are filed under).
var selfFactTypes = []string{"role", "responsibility", "situation", "current_work", "goal", "background",
	"角色", "职位", "职责", "处境", "在做的事", "目标", "背景"}

// SelfFact: a ⑥ entry stating a fact about the user (role, responsibility, situation, current work, a goal, the
// background) in the user's own words: a line by the user, not a bare agreement. It needs no second sighting; a view,
// a value, a preference or a habit does.
//
// Evidence-local pure helper (zero external SessionQuoteHint): enforces the unified
// ClassifyOwnerQuote predicate on ev fields without store access; SeenSession-only
// correction metadata requires a store-backed caller.
// SelfFactEvidenceMatch reports whether a single evidence row satisfies SelfFact's
// owner-quote predicate (used by both SelfFact and store lazy-evidence metadata).
func SelfFactEvidenceMatch(x Evidence) bool {
	return x.Who == WhoSelf && IsOwnerQuote(x, SessionQuoteHint{}, ProfileDefault) && x.HasQuote()
}

// SelfFactWithFlag is SelfFact using a precomputed hasSelfFactQuote bit (e.g. from lazy evidence metadata).
func SelfFactWithFlag(e *Entry, hasSelfFactQuote bool) bool {
	if e == nil || !hasSelfFactQuote {
		return false
	}
	if e.Facet != Persona || e.Inferred || !slices.Contains(selfFactTypes, strings.ToLower(strings.TrimSpace(e.Type))) {
		return false
	}
	return true
}

// SelfFactWithEvidence is SelfFact evaluated over an explicit evidence slice.
func SelfFactWithEvidence(e *Entry, evs []Evidence) bool {
	if e == nil || e.Facet != Persona || e.Inferred || !slices.Contains(selfFactTypes, strings.ToLower(strings.TrimSpace(e.Type))) {
		return false
	}
	return slices.ContainsFunc(evs, SelfFactEvidenceMatch)
}

func SelfFact(e *Entry) bool {
	if e == nil {
		return false
	}
	return SelfFactWithEvidence(e, e.Evidence)
}

// PersonFactEvidenceMatch reports whether a single evidence row satisfies PersonFact's quote predicate.
func PersonFactEvidenceMatch(x Evidence) bool {
	return x.HasQuote() && !x.Reported
}

// PersonFactWithFlag is PersonFact using a precomputed hasPersonFactQuote bit.
func PersonFactWithFlag(e *Entry, hasPersonFactQuote bool) bool {
	if e == nil || !hasPersonFactQuote {
		return false
	}
	if e.Facet != People || e.Inferred || e.ReportedOnly || (e.Part != PartFact && e.Part != PartCommitment) {
		return false
	}
	return true
}

// PersonFactWithEvidence is PersonFact evaluated over an explicit evidence slice.
func PersonFactWithEvidence(e *Entry, evs []Evidence) bool {
	if e == nil || e.Facet != People || e.Inferred || e.ReportedOnly || (e.Part != PartFact && e.Part != PartCommitment) {
		return false
	}
	return slices.ContainsFunc(evs, PersonFactEvidenceMatch)
}

// PersonFact: a ⑤′ fact or commitment about someone, on that person's own line or the user's (not only what others
// said, not a reading): it needs no second sighting. Evaluations and inferences do.
func PersonFact(e *Entry) bool {
	if e == nil {
		return false
	}
	return PersonFactWithEvidence(e, e.Evidence)
}
