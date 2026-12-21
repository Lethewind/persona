package machinefile

// EditCASDecision reports whether a text save may replace the file on disk.
// The node writeText path applies the same rule: a non-forced save must match
// the opened revision, or (when the revision drifted because the file was only
// touched) the opened SHA-256. Force always proceeds.

// EditCASInput is the observed version state used by the decision.
type editCASInput struct {
	Force           bool
	OpenedRevision  string
	CurrentRevision string
	OpenedSHA       string
	CurrentSHA      string
}

// EditCASInput is the construction alias for editCASInput.
type EditCASInput = editCASInput

// EditCASAllowed reports whether the replacement is safe. The decision is a
// pure function so the editor's optimistic-concurrency contract is testable
// without a Node or filesystem.
func EditCASAllowed(in EditCASInput) bool {
	if in.Force {
		return true
	}
	if in.OpenedRevision != "" && in.OpenedRevision == in.CurrentRevision {
		return true
	}
	// A coarse mtime can advance the revision without changing bytes: accept
	// when the content hash still matches what the editor opened.
	if in.OpenedSHA != "" && in.OpenedSHA == in.CurrentSHA {
		return true
	}
	return false
}
