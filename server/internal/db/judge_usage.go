package db

import (
	"context"
	"encoding/json"
	"time"
)

// JudgeSample contains only bounded dimensions. Normalize again before serialization
// so an unknown operation or model-specific effort cannot become a stored label.
type JudgeSample struct {
	Operation string `json:"operation"`
	Round     string `json:"round"`
	Effort    string `json:"effort"`
	Latency   string `json:"latency"`
	Result    string `json:"result"`
	Stage     string `json:"stage"`
	State     string `json:"state"`
}

type judgeRow struct {
	JudgeSample
	Bucket   time.Time `json:"bucket"`
	Events   int64     `json:"events"`
	Failures int64     `json:"failures"`
}

func (j JudgeSample) row(at time.Time, events, failures int64) judgeRow {
	switch j.Operation {
	case "done_auto", "done_manual", "link_auto", "link_manual", "dispatch_reuse", "acceptance":
	default:
		j.Operation = "other"
	}
	switch j.Round {
	case "first", "immediate", "deferred_1", "deferred_2", "deferred_3", "deferred_4", "recovery", "json_retry":
	default:
		j.Round = "other"
	}
	switch j.Effort {
	case "default", "off", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "low_optional":
	default:
		j.Effort = "unknown"
	}
	switch j.Latency {
	case "lt_1s", "lt_10s", "lt_30s", "lt_90s", "ge_90s":
	default:
		j.Latency = "unknown"
	}
	switch j.Result {
	case "ok", "timeout_fallback", "error_max_turns", "deadline", "canceled", "quota", "rate_limit", "unavailable", "refused", "empty", "response_decode", "context_limit", "http_4xx", "http_5xx", "paused", "unconfigured":
	default:
		j.Result = "other"
	}
	switch j.Stage {
	case "call", "decode", "evidence", "decision":
	default:
		j.Stage = "other"
	}
	switch j.State {
	case "counted", "excluded", "retrying", "judged", "unjudged", "discarded", "fallback":
	default:
		j.State = "other"
	}
	return judgeRow{j, at.UTC().Truncate(time.Hour), events, failures}
}

// Sort keys in the same order in every writer. Group before upserting: concurrent
// completions in the same usage batch can share a bucket. Keep seven full UTC days
// plus the current day, pruning on writes as model_usage does.
const judgeUpsert = `
    expired AS (DELETE FROM inbox_judge_hourly WHERE bucket <
        (SELECT date_trunc('day', max(bucket), 'UTC') - interval '168 hours' FROM samples)),
    added AS (
        INSERT INTO inbox_judge_hourly (bucket, operation, round, effort, latency, result, stage, state, events, failures)
        SELECT bucket, operation, round, effort, latency, result, stage, state, sum(events), sum(failures)
        FROM samples
        WHERE bucket >= (SELECT date_trunc('day', max(bucket), 'UTC') - interval '168 hours' FROM samples)
        GROUP BY 1,2,3,4,5,6,7,8 ORDER BY 1,2,3,4,5,6,7,8
        ON CONFLICT (bucket, operation, round, effort, latency, result, stage, state)
        DO UPDATE SET events = inbox_judge_hourly.events + EXCLUDED.events,
                      failures = inbox_judge_hourly.failures + EXCLUDED.failures)`

const judgeColumns = ` AS v(bucket timestamptz, operation text, round text, effort text,
    latency text, result text, stage text, state text, events bigint, failures bigint)),`

// AddJudgeOutcome records a business decision or an excluded attempt, never a model call.
func (d *DB) AddJudgeOutcome(ctx context.Context, at time.Time, sample JudgeSample) error {
	if sample.State == "counted" {
		sample.State = "other"
	}
	rows, err := json.Marshal([]judgeRow{sample.row(at, 1, 0)})
	if err != nil {
		return err
	}
	return d.execNonReplayableWrite(ctx, `WITH samples AS (SELECT * FROM jsonb_to_recordset($1::jsonb)`+judgeColumns+judgeUpsert+` SELECT 1`, rows)
}
