package schedule

// OriginSessions groups each run's originating conversation by its task ref id. FreshEachRun
// starts a new conversation per run while the run record keeps the source conversation, so a
// follow-up is matched to its source leader through this map rather than the task's current
// SessionID alone (#33595).
func OriginSessions(runs []ScheduleRun) map[string][]string {
	out := map[string][]string{}
	for _, r := range runs {
		if r.OriginSessionID != "" {
			out[r.RefID] = append(out[r.RefID], r.OriginSessionID)
		}
	}
	return out
}
