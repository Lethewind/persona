package db

import (
	"context"
	"time"
)

// UsageBucketRow is one raw machine_usage row as stored (minute/ten-minute/hour
// rollups coexist by step). Unlike UsageSpans it keeps the bucket start so the
// task-attribution core can match binding intervals per bucket. The caller must
// not sum across steps: rollup deletes the finer rows it folds, so within a
// window every fact appears once at its current step.
type UsageBucketRow struct {
	MachineID  string
	Ts         time.Time
	Step       int16
	Model      string
	Launcher   string
	Agent      string
	Dir        string
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
	Requests   int
}

// UsageBucketsRange reads every machine_usage row whose start is in [from, to),
// optionally narrowed by machine/model/agent/dir filters (empty slices mean no
// filter). It is the attribution universe for the task-outcomes API; it reuses
// the same table and counters as the usage page, never a second ledger.
func (d *DB) UsageBucketsRange(ctx context.Context, from, to time.Time, machines, models, agents, dirs []string) ([]UsageBucketRow, error) {
	// A nil filter slice encodes SQL NULL and keeps every row; a non-nil empty
	// slice encodes '{}' and matches nothing (used when a project key resolves
	// to no directories).
	rows, err := d.pool.Query(ctx, `SELECT machine_id, ts, step, model, launcher, agent, dir,
			input, cache_write, cache_read, output, requests
		FROM machine_usage
		WHERE ts >= $1 AND ts < $2
		  AND ($3::text[] IS NULL OR machine_id = ANY($3))
		  AND ($4::text[] IS NULL OR model = ANY($4))
		  AND ($5::text[] IS NULL OR agent = ANY($5))
		  AND ($6::text[] IS NULL OR dir = ANY($6))
		ORDER BY ts, machine_id, model, launcher, agent, dir`,
		from, to, machines, models, agents, dirs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageBucketRow
	for rows.Next() {
		var r UsageBucketRow
		if err := rows.Scan(&r.MachineID, &r.Ts, &r.Step, &r.Model, &r.Launcher, &r.Agent, &r.Dir,
			&r.Input, &r.CacheWrite, &r.CacheRead, &r.Output, &r.Requests); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UsageSessionShardRow is one persisted node session decomposition of a minute
// bucket (usage_session_shards). It carries the session identity the aggregated
// machine_usage row lacks; task attribution matches it to todo_agents.
type UsageSessionShardRow struct {
	MachineID  string
	Ts         time.Time
	Model      string
	Launcher   string
	Agent      string
	Dir        string
	SessionID  string
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
	Requests   int
}

// UsageSessionShardsRange reads session shards whose parent minute starts in
// [from, to). They are a split of machine_usage and must never be summed as
// additional usage.
func (d *DB) UsageSessionShardsRange(ctx context.Context, from, to time.Time, machines []string) ([]UsageSessionShardRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT machine_id, ts, model, launcher, agent, dir, session_id,
			input, cache_write, cache_read, output, requests
		FROM usage_session_shards
		WHERE ts >= $1 AND ts < $2
		  AND ($3::text[] IS NULL OR machine_id = ANY($3))
		ORDER BY ts, machine_id, session_id, model`,
		from, to, machines)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageSessionShardRow
	for rows.Next() {
		var r UsageSessionShardRow
		if err := rows.Scan(&r.MachineID, &r.Ts, &r.Model, &r.Launcher, &r.Agent, &r.Dir, &r.SessionID,
			&r.Input, &r.CacheWrite, &r.CacheRead, &r.Output, &r.Requests); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteUsageSessionShardsBefore keeps shard retention aligned with the minute
// rows; it is called by the same prune path as machine_usage.
func (d *DB) DeleteUsageSessionShardsBefore(ctx context.Context, before time.Time) (int64, error) {
	tag, err := d.pool.Exec(ctx, `DELETE FROM usage_session_shards WHERE ts < to_timestamp($1)`, before.Unix())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// TodoSupervisionReviewsByIDs returns the supervision review ledger columns
// needed by usage task outcomes for the requested todo IDs. Narrowing by the
// primary-key ANY($1) set and skipping unrelated JSON columns (owner_work,
// criteria, waits, auto_review, investigation_findings) avoids full-table scans
// of historical supervision ledgers.
func (d *DB) TodoSupervisionReviewsByIDs(ctx context.Context, todoIDs []string) ([]TodoSupervisionRow, error) {
	if len(todoIDs) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT todo_id, state, round, reviews, updated_at
		FROM todo_supervision
		WHERE todo_id = ANY($1)`, todoIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TodoSupervisionRow, 0, len(todoIDs))
	for rows.Next() {
		var r TodoSupervisionRow
		if err := rows.Scan(&r.TodoID, &r.State, &r.Round, &r.Reviews, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
