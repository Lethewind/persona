-- Companion to model_usage. Only counted rows share its call denominator.
CREATE TABLE IF NOT EXISTS inbox_judge_hourly (
    bucket timestamptz NOT NULL,
    operation text NOT NULL CHECK (operation IN ('done_auto', 'done_manual', 'link_auto', 'link_manual', 'dispatch_reuse', 'acceptance', 'other')),
    round text NOT NULL CHECK (round IN ('first', 'immediate', 'deferred_1', 'deferred_2', 'deferred_3', 'deferred_4', 'recovery', 'json_retry', 'other')),
    effort text NOT NULL CHECK (effort IN ('default', 'off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra', 'low_optional', 'unknown')),
    latency text NOT NULL CHECK (latency IN ('lt_1s', 'lt_10s', 'lt_30s', 'lt_90s', 'ge_90s', 'unknown')),
    result text NOT NULL CHECK (result IN ('ok', 'timeout_fallback', 'error_max_turns', 'deadline', 'canceled', 'quota', 'rate_limit', 'unavailable', 'refused', 'empty', 'response_decode', 'context_limit', 'http_4xx', 'http_5xx', 'paused', 'unconfigured', 'other')),
    stage text NOT NULL CHECK (stage IN ('call', 'decode', 'evidence', 'decision', 'other')),
    state text NOT NULL CHECK (state IN ('counted', 'excluded', 'retrying', 'judged', 'unjudged', 'discarded', 'fallback', 'other')),
    events bigint NOT NULL,
    failures bigint NOT NULL,
    PRIMARY KEY (bucket, operation, round, effort, latency, result, stage, state)
);
