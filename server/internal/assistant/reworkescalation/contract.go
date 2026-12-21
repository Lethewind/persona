package reworkescalation

// ExecutionFields returns the authoritative execution-phase fields the rework line
// hands the hub to merge into the dispatch.decide request (shared contract batch 3,
// tool dispatchpolicy_decide batch 6). Keys are snake_case exactly as the contract.
//
// The returned map is a plain data shape (no exported record on this library): the
// hub maps it onto its own validated snapshot. quality_failures is OMITTED when the
// count is missing so the wire keeps "missing" distinct from an explicit zero;
// stall_confirmed is always present because it is a boolean bit. The rework line is
// the authority for these counts; the stateless plugin never accumulates them and
// the hub does not add to them.
func ExecutionFields(o Observation) map[string]any {
	out := map[string]any{
		"phase":           "execution",
		"signal":          o.signal,
		"stall_confirmed": o.stallConfirm,
		"trigger_id":      o.triggerID,
		"failure_id":      o.failureID,
	}
	if o.qualityCount != nil {
		out["quality_failures"] = *o.qualityCount
	}
	return out
}

// ProposalFields renders the evaluation as the contract's proposal vocabulary the
// hub validates against dispatchcontrol. The route is intentionally absent: the
// rework line proposes the action (retry/handoff/keep) and the hub resolves the
// whitelisted next route from its own allowed_routes and current route.
func ProposalFields(e Evaluation) map[string]any {
	out := map[string]any{
		"action":     e.action,
		"reason":     e.reason,
		"trigger_id": e.triggerID,
		"failure_id": e.failureID,
		"escalate":   e.escalate,
		"consumed":   e.consumed,
	}
	if n, ok := e.QualityFailures(); ok {
		out["quality_failures"] = n
	}
	return out
}
