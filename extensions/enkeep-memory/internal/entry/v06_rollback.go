package entry

// StripV06Fields reverts e to what a 0.5.4 reader expects and reports whether it changed:
//
//   - memory_class_v06, observed_scene_types and observed_user_weeks are cleared;
//   - an entry the v0.6 classifier put in env_procedure or workflow_policy (or whose legacy memory_class carries one
//     of those v0.6-only values) keeps legacy memory_class = ops_runbook, so 0.5.4's ClassifyOpsRunbook and its exit
//     gate keep it out of standing;
//   - an ephemeral entry keeps legacy memory_class = ephemeral when it had none.
//
// Every other field (text, user edits, verdicts, evidence, ledger_ref, tombstones) is left untouched.
func StripV06Fields(e *Entry) bool {
	if e == nil {
		return false
	}
	changed := false
	v06 := e.MemoryClassV06
	switch {
	case v06 == ClassEnvProcedure || v06 == ClassWorkflowPolicy || v06 == ClassOpsRunbook ||
		e.MemoryClass == ClassEnvProcedure || e.MemoryClass == ClassWorkflowPolicy:
		if e.MemoryClass != ClassOpsRunbook {
			e.MemoryClass = ClassOpsRunbook
			changed = true
		}
	case v06 == ClassEphemeral && e.MemoryClass == "":
		e.MemoryClass = ClassEphemeral
		changed = true
	}
	if e.MemoryClassV06 != "" || len(e.ObservedSceneTypes) > 0 || len(e.ObservedUserWeeks) > 0 {
		e.MemoryClassV06 = ""
		e.ObservedSceneTypes = nil
		e.ObservedUserWeeks = nil
		changed = true
	}
	return changed
}

// HasV06Fields reports whether e still carries a v0.6-only field or a v0.6-only legacy class value.
func HasV06Fields(e *Entry) bool {
	if e == nil {
		return false
	}
	return e.MemoryClassV06 != "" || len(e.ObservedSceneTypes) > 0 || len(e.ObservedUserWeeks) > 0 ||
		e.MemoryClass == ClassEnvProcedure || e.MemoryClass == ClassWorkflowPolicy
}
