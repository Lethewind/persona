package entry

import (
	"slices"
	"strings"
)

// Band 0 ([热]) secondary gate exclusion reasons.
const (
	Band0ExcludeInactive           = "inactive"
	Band0ExcludeOneOff             = "one_off"
	Band0ExcludeEphemeral          = "ephemeral"
	Band0ExcludeAdhocShell         = "adhoc_shell"
	Band0ExcludeGrantOrRelax       = "grant_or_relax"
	Band0ExcludeAssistantNote      = "assistant_note"
	Band0ExcludeNotCorrectionOrDur = "not_correction_or_durable"
)

// IsOneOffEntry reports whether e is explicitly marked or scoped as a one-off instruction
// (Leverage.Reach == "one_off", flag "one_off", or type "one_off") that must not occupy Band 0 hot slots.
// Intentional raw-field heuristic for Band 0 ranking/classification, not applicability admission.
func IsOneOffEntry(e *Entry) bool {
	if e == nil {
		return false
	}
	if e.Leverage != nil && strings.EqualFold(strings.TrimSpace(e.Leverage.Reach), ReachOneOff) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(e.Type), ReachOneOff) {
		return true
	}
	return hasFlagFold(e.Flags, ReachOneOff)
}

// IsDirectSelfCorrectionEvidence reports whether a single evidence row is an un-reported direct self-correction.
func IsDirectSelfCorrectionEvidence(ev Evidence) bool {
	return !ev.Reported && ev.Authority == AuthDirectSelfCorrection
}

// HasDirectSelfCorrectionWithFlag is HasDirectSelfCorrection using a precomputed evidence flag.
func HasDirectSelfCorrectionWithFlag(e *Entry, hasDirectSelfCorrEv bool) bool {
	if e == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(e.Type), "correction") {
		return true
	}
	return hasDirectSelfCorrEv
}

// HasDirectSelfCorrection reports whether e is a direct user self-correction
// (evidence carrying AuthDirectSelfCorrection without Reported, or entry Type == "correction").
func HasDirectSelfCorrection(e *Entry) bool {
	if e == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(e.Type), "correction") {
		return true
	}
	for _, ev := range e.Evidence {
		if IsDirectSelfCorrectionEvidence(ev) {
			return true
		}
	}
	return false
}

// IsDurableEntry reports whether e carries the explicit "durable" flag.
func IsDurableEntry(e *Entry) bool {
	if e == nil {
		return false
	}
	return hasFlagFold(e.Flags, "durable")
}

// Band0ExclusionReasonWithFlag is Band0ExclusionReason using a precomputed direct self-correction flag.
func Band0ExclusionReasonWithFlag(e *Entry, hasDirectSelfCorrEv bool) string {
	if e == nil || e.Deleted || !e.Live() {
		return Band0ExcludeInactive
	}
	if IsOneOffEntry(e) {
		return Band0ExcludeOneOff
	}
	if IsEphemeral(e) || e.MemoryClass == ClassEphemeral || e.MemoryClassV06 == ClassEphemeral || e.Clock == ClockEphemeral {
		return Band0ExcludeEphemeral
	}
	if IsAdhocIncidentShell(e) || hasFlagFold(e.Flags, "adhoc_shell") {
		return Band0ExcludeAdhocShell
	}
	if ClassifyEntryPermissionPolarity(e, "") == PermissionGrantOrRelax || hasFlagFold(e.Flags, PermissionGrantOrRelax) {
		return Band0ExcludeGrantOrRelax
	}
	if IsAssistantNote(e.Origin) || IsAssistantReportingScript(e) {
		return Band0ExcludeAssistantNote
	}
	if !HasDirectSelfCorrectionWithFlag(e, hasDirectSelfCorrEv) && !IsDurableEntry(e) {
		return Band0ExcludeNotCorrectionOrDur
	}
	return ""
}

// Band0ExclusionReason evaluates the Band 0 ([热]) secondary gate for e.
// Returns "" when e passes; otherwise returns a canonical Band0Exclude* reason.
//
// Admission contract:
//   - Must be live and not deleted.
//   - Must exclude one_off, ephemeral, adhoc_shell, grant_or_relax, and assistant notes/scripts.
//   - Must carry a positive Band 0 signal: direct self-correction (AuthDirectSelfCorrection or type=correction)
//     OR explicit durable=true ("durable" flag).
//
// Entries failing this gate never occupy Band 0's 4 hot slots (remaining recallable via recall / Tier C pools).
func Band0ExclusionReason(e *Entry) string {
	if e == nil {
		return Band0ExcludeInactive
	}
	return Band0ExclusionReasonWithFlag(e, HasDirectSelfCorrection(e))
}

// PassesBand0SecondaryGate reports whether e satisfies the Band 0 secondary gate.
func PassesBand0SecondaryGate(e *Entry) bool {
	return Band0ExclusionReason(e) == ""
}

func hasFlagFold(flags []string, want string) bool {
	return slices.ContainsFunc(flags, func(f string) bool {
		return strings.EqualFold(strings.TrimSpace(f), want)
	})
}
