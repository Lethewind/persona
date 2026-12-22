package db

import (
	"context"
	"encoding/json"
	"sort"
	"time"
)

// ---- model_usage (docs/assistant/model-config.md "Counting") ----

// ModelUsageKeep is how many days of model usage are kept.
const ModelUsageKeep = 60

// ModelCall is one finished model call of a purpose and what it spent.
type ModelCall struct {
	Judge                           JudgeSample
	Purpose, Route, Provider, Model string
	Failed                          bool
	InputTokens                     int64
	OutputTokens                    int64
	CacheReadInputTokens            int64
	CacheCreationInputTokens        int64
}

// ModelUsage is what a purpose's calls added up to.
type ModelUsage struct {
	Calls                    int64 `json:"calls"`
	Failures                 int64 `json:"failures"`
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

func utcDay(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// ModelUsageDelta is a batch of finished calls for one UTC day and usage key.
type ModelUsageDelta struct {
	At                              time.Time
	Judge                           JudgeSample
	Purpose, Route, Provider, Model string
	Calls, Failures                 int64
	InputTokens                     int64
	OutputTokens                    int64
	CacheReadInputTokens            int64
	CacheCreationInputTokens        int64
}

// AddModelCall adds c to at's UTC day. Callers with many finished calls should aggregate them into
// ModelUsageDelta values and use AddModelUsage once per batch.
func (d *DB) AddModelCall(ctx context.Context, at time.Time, c ModelCall) error {
	failed := int64(0)
	if c.Failed {
		failed = 1
	}
	return d.AddModelUsage(ctx, []ModelUsageDelta{{
		At: at, Judge: c.Judge, Purpose: c.Purpose, Route: c.Route, Provider: c.Provider, Model: c.Model,
		Calls: 1, Failures: failed, InputTokens: c.InputTokens, OutputTokens: c.OutputTokens,
		CacheReadInputTokens: c.CacheReadInputTokens, CacheCreationInputTokens: c.CacheCreationInputTokens,
	}})
}

// AddModelUsage adds pre-aggregated call counters and drops days older than ModelUsageKeep. Rows are merged by
// usage key and sorted before one INSERT ... ON CONFLICT, so a burst of calls updates each hot day/key row once in a
// consistent lock order instead of making every call contend for the same index tuple. Pruning follows the newest
// day in the batch, matching AddModelCall for a single call.
func (d *DB) AddModelUsage(ctx context.Context, rows []ModelUsageDelta) error {
	type key struct {
		day                             time.Time
		purpose, route, provider, model string
	}
	merged := make(map[key]ModelUsageDelta, len(rows))
	var newest time.Time
	var samples []judgeRow
	for _, r := range rows {
		if r.Calls == 0 && r.Failures == 0 && r.InputTokens == 0 && r.OutputTokens == 0 &&
			r.CacheReadInputTokens == 0 && r.CacheCreationInputTokens == 0 {
			continue
		}
		if r.Purpose == "inbox.judge" && r.Calls > 0 {
			r.Judge.Stage, r.Judge.State = "call", "counted"
			samples = append(samples, r.Judge.row(r.At, r.Calls, r.Failures))
		}
		r.At = utcDay(r.At)
		k := key{day: r.At, purpose: r.Purpose, route: r.Route, provider: r.Provider, model: r.Model}
		if old, ok := merged[k]; ok {
			r.Calls += old.Calls
			r.Failures += old.Failures
			r.InputTokens += old.InputTokens
			r.OutputTokens += old.OutputTokens
			r.CacheReadInputTokens += old.CacheReadInputTokens
			r.CacheCreationInputTokens += old.CacheCreationInputTokens
		}
		merged[k] = r
		if r.At.After(newest) {
			newest = r.At
		}
	}
	if len(merged) == 0 {
		return nil
	}
	ordered := make([]ModelUsageDelta, 0, len(merged))
	for _, r := range merged {
		ordered = append(ordered, r)
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		if a.Purpose != b.Purpose {
			return a.Purpose < b.Purpose
		}
		if a.Route != b.Route {
			return a.Route < b.Route
		}
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		return a.Model < b.Model
	})
	n := len(ordered)
	days := make([]time.Time, n)
	purposes, routes, providers, models := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	calls, failures, input, output, cacheRead, cacheCreate := make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n)
	for i, r := range ordered {
		days[i], purposes[i], routes[i], providers[i], models[i] = r.At, r.Purpose, r.Route, r.Provider, r.Model
		calls[i], failures[i] = r.Calls, r.Failures
		input[i], output[i], cacheRead[i], cacheCreate[i] = r.InputTokens, r.OutputTokens, r.CacheReadInputTokens, r.CacheCreationInputTokens
	}
	args := []any{newest.AddDate(0, 0, -ModelUsageKeep), days, purposes, routes, providers, models, calls, failures,
		input, output, cacheRead, cacheCreate}
	prefix := `WITH gone AS (DELETE FROM model_usage WHERE day < $1)`
	if len(samples) > 0 {
		// The hourly breakdown and daily counts must either both commit or both fail.
		encoded, err := json.Marshal(samples)
		if err != nil {
			return err
		}
		args = append(args, encoded)
		prefix += `, samples AS (SELECT * FROM jsonb_to_recordset($13::jsonb)` + judgeColumns + judgeUpsert
	}
	return d.execNonReplayableWrite(ctx, prefix+`
		INSERT INTO model_usage (day, purpose, route, provider, model, calls, failures, input_tokens, output_tokens,
			cache_read_input_tokens, cache_creation_input_tokens)
		SELECT v.day, v.purpose, v.route, v.provider, v.model, v.calls, v.failures, v.input_tokens, v.output_tokens,
			v.cache_read_input_tokens, v.cache_creation_input_tokens
			FROM unnest($2::date[], $3::text[], $4::text[], $5::text[], $6::text[], $7::bigint[], $8::bigint[],
			$9::bigint[], $10::bigint[], $11::bigint[], $12::bigint[])
			AS v(day, purpose, route, provider, model, calls, failures, input_tokens, output_tokens,
				cache_read_input_tokens, cache_creation_input_tokens)
		WHERE v.day >= $1
		ORDER BY v.day, v.purpose, v.route, v.provider, v.model
		ON CONFLICT (day, purpose, route, provider, model) DO UPDATE SET calls = model_usage.calls + EXCLUDED.calls,
			failures = model_usage.failures + EXCLUDED.failures,
			input_tokens = model_usage.input_tokens + EXCLUDED.input_tokens,
			output_tokens = model_usage.output_tokens + EXCLUDED.output_tokens,
			cache_read_input_tokens = model_usage.cache_read_input_tokens + EXCLUDED.cache_read_input_tokens,
			cache_creation_input_tokens = model_usage.cache_creation_input_tokens + EXCLUDED.cache_creation_input_tokens`, args...)
}

// ModelUsageByPurpose adds up each purpose's calls over the last days UTC days up to now's (today included).
func (d *DB) ModelUsageByPurpose(ctx context.Context, now time.Time, days int) (map[string]ModelUsage, error) {
	rows, err := d.pool.Query(ctx, `SELECT purpose, sum(calls)::bigint, sum(failures)::bigint, sum(input_tokens)::bigint,
		sum(output_tokens)::bigint, sum(cache_read_input_tokens)::bigint, sum(cache_creation_input_tokens)::bigint FROM model_usage WHERE day >= $1 GROUP BY purpose`,
		utcDay(now).AddDate(0, 0, 1-days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ModelUsage{}
	for rows.Next() {
		var purpose string
		var u ModelUsage
		if err := rows.Scan(&purpose, &u.Calls, &u.Failures, &u.InputTokens, &u.OutputTokens, &u.CacheReadInputTokens,
			&u.CacheCreationInputTokens); err != nil {
			return nil, err
		}
		out[purpose] = u
	}
	return out, rows.Err()
}
