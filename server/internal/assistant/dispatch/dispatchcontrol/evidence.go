package dispatchcontrol

import (
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// dispatchEvidence joins a validated session binding and one request. No
// launcher default, selected candidate or session label proves actual service.
func Evidence(a db.TodoAgentRow, todo, attempt, key string, when time.Time, want, got Receipt, source string) (map[string]any, bool) {
	if todo == "" || a.TodoID != "" && a.TodoID != todo || attempt == "" || key == "" || a.SessionID == "" || a.MachineID == "" || a.StartError != "" || a.DismissedAt != nil || a.LinkedAt.IsZero() || when.Before(a.LinkedAt) || a.ReleasedAt != nil && !when.Before(*a.ReleasedAt) {
		return nil, false
	}
	row := bindingDetail(todo, attempt, key, want)
	row["machine_id"], row["session_id"], row["started_at"] = a.MachineID, a.SessionID, a.LinkedAt.UTC().Format(time.RFC3339Nano)
	if a.ReleasedAt != nil {
		row["ended_at"] = a.ReleasedAt.UTC().Format(time.RFC3339Nano)
	}
	if want.Request == "" {
		return row, true
	}
	row["request_id"] = "r_" + Digest(want.Request)
	if want.Request == got.Request && (got.Model != "" || got.Effort != "") && (source == "header" || source == "usage_event") {
		if got.Model != "" {
			row["served_model"] = got.Model
		}
		if got.Effort != "" {
			row["served_effort"] = got.Effort
		}
		row["evidence"], row["match"] = source, Match(want, got)
	}
	return row, true
}

func bindingDetail(todo, attempt, key string, want Receipt) map[string]any {
	row := map[string]any{"todo_id": todo, "attempt_id": attempt, "action_key": key, "ended_at": nil, "request_id": nil, "requested_model": nil, "requested_effort": nil, "served_model": nil, "served_effort": nil, "evidence": "none", "match": "unknown"}
	if want.Model != "" {
		row["requested_model"] = want.Model
	}
	if want.Effort != "" {
		row["requested_effort"] = want.Effort
	}
	return row
}
