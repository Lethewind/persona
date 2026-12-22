package settle

// Exported views of the place line and the correction log rules, for
// read-only callers (the exit audit) that must judge exactly as the replay
// does without keeping a copy of its rules. Each one calls the replay's own
// function and adds no rule of its own.

// PlaceCovers reports whether place a is proven to be at place b or above it
// on the place line, both read as explicit targets (a correction's place).
func PlaceCovers(a, b Place) bool {
	return placeCovers(explicitPlaceNode(a), explicitPlaceNode(b))
}

// PlaceSameLine reports whether places a and b are proven to lie on one line
// (one at or above the other), both read as explicit targets.
func PlaceSameLine(a, b Place) bool {
	return placeSameLine(explicitPlaceNode(a), explicitPlaceNode(b))
}

// ApplicabilityLogDimension resolves the dimension a log event acts on, as
// the replay does: an explicit dimension case-insensitively, else inferred
// from its actor. A non-empty unknown dimension returns false: the replay
// ignores the event.
func ApplicabilityLogDimension(ev ApplicabilityLogEvent) (CorrectionDimension, bool) {
	return correctionDimension(toApplicabilityCorrection(ev))
}

// ApplicabilityLogRevoked returns the indexes of the events an effective
// revoke cancels, resolved from the end as the replay does (a revoked revoke
// cancels nothing; a revoke cancels only earlier events).
func ApplicabilityLogRevoked(events []ApplicabilityLogEvent) map[int]bool {
	cs := make([]ApplicabilityCorrection, len(events))
	for i, ev := range events {
		cs[i] = toApplicabilityCorrection(ev)
	}
	return resolveRevokedIndices(cs)
}
