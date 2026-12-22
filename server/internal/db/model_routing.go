package db

import (
	"context"
	"encoding/json"
	"time"
)

// ModelRoutingRow is one decision of which candidate of a model profile's tier a dispatch runs on (model_routing).
type ModelRoutingRow struct {
	ID        int64
	At        time.Time
	TodoID    string
	PlanID    string
	TaskIndex int
	SessionID string
	ProfileID string
	Active    bool // the profile in use: a dispatch that ran; false: a trial of a profile not in use
	Tier      string
	Candidate int
	Of        int
	Launcher  string
	Model     string
	Effort    string
	Reason    string
	Detail    json.RawMessage
}

// PutModelRouting records one routing decision.
func (d *DB) PutModelRouting(ctx context.Context, r ModelRoutingRow) error {
	detail := r.Detail
	if len(detail) == 0 {
		detail = json.RawMessage(`{}`)
	}
	_, err := d.pool.Exec(ctx, `INSERT INTO model_routing (at, todo_id, plan_id, task_index, session_id, profile_id, active,
		tier, candidate, of, launcher, model, effort, reason, detail) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		r.At, r.TodoID, r.PlanID, r.TaskIndex, r.SessionID, r.ProfileID, r.Active, r.Tier, r.Candidate, r.Of, r.Launcher,
		r.Model, r.Effort, r.Reason, detail)
	return err
}

// ModelRoutings are the decisions recorded since since for profile ("" every profile), oldest first.
func (d *DB) ModelRoutings(ctx context.Context, profile string, since time.Time) ([]ModelRoutingRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, at, todo_id, plan_id, task_index, session_id, profile_id, active, tier,
		candidate, of, launcher, model, effort, reason, detail FROM model_routing
		WHERE at >= $1 AND ($2 = '' OR profile_id = $2) ORDER BY at, id`, since, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelRoutingRow
	for rows.Next() {
		var r ModelRoutingRow
		if err := rows.Scan(&r.ID, &r.At, &r.TodoID, &r.PlanID, &r.TaskIndex, &r.SessionID, &r.ProfileID, &r.Active, &r.Tier,
			&r.Candidate, &r.Of, &r.Launcher, &r.Model, &r.Effort, &r.Reason, &r.Detail); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ModelRoutingsForTodo returns one todo's newest routing decisions (shadow
// trials and executed active dispatches), newest first, bounded by limit. It is
// the single detail-path read behind the task advice projection: the explicit
// todo_id predicate matches the partial index model_routing_todo, so it never
// scans the whole table. The table's time column is `at` (there is no
// created_at column); id breaks same-instant ties deterministically.
func (d *DB) ModelRoutingsForTodo(ctx context.Context, todoID string, limit int) ([]ModelRoutingRow, error) {
	if todoID == "" || limit <= 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT id, at, todo_id, plan_id, task_index, session_id, profile_id, active, tier,
		candidate, of, launcher, model, effort, reason, detail FROM model_routing
		WHERE todo_id <> '' AND todo_id = $1 ORDER BY at DESC, id DESC LIMIT $2`, todoID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelRoutingRow
	for rows.Next() {
		var r ModelRoutingRow
		if err := rows.Scan(&r.ID, &r.At, &r.TodoID, &r.PlanID, &r.TaskIndex, &r.SessionID, &r.ProfileID, &r.Active, &r.Tier,
			&r.Candidate, &r.Of, &r.Launcher, &r.Model, &r.Effort, &r.Reason, &r.Detail); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FirstActiveDispatches returns the earliest ACTIVE model_routing time for
// each requested todo, across the whole table (no window lower bound). It is a
// single batched query using the todo_id index; callers pass the candidate
// task set only, so there is no per-task SQL and no full-history scan of
// columns beyond the indexed aggregate. Missing todos are absent from the map.
func (d *DB) FirstActiveDispatches(ctx context.Context, todoIDs []string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	if len(todoIDs) == 0 {
		return out, nil
	}
	// The explicit todo_id <> '' predicate matches the partial index
	// model_routing_todo (WHERE todo_id <> ''); the ANY list only contains
	// attributed non-empty ids, so the aggregate is one index-backed query.
	rows, err := d.pool.Query(ctx, `SELECT todo_id, min(at) FROM model_routing
		WHERE active AND todo_id <> '' AND todo_id = ANY($1) GROUP BY todo_id`, todoIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}
