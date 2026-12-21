-- Expand-only Manager tables for durable workflow/lineage budget accounting and global spendcap windows.
-- Enum CHECK values match assistantwire constants: BudgetScope*, BudgetState*, BudgetDim*, BudgetSource*, SpendCapWindowKind*, SpendCapBreach*.
CREATE TABLE IF NOT EXISTS workflow_budgets (
    workflow_id           text PRIMARY KEY CHECK (length(workflow_id) BETWEEN 1 AND 128),
    lineage_id            text NOT NULL DEFAULT '' CHECK (length(lineage_id) <= 128),
    root_todo_id          text NOT NULL DEFAULT '' CHECK (length(root_todo_id) <= 128),
    origin_conversation   text NOT NULL DEFAULT '' CHECK (length(origin_conversation) <= 128),
    scope_kind            text NOT NULL CHECK (scope_kind IN ('todo_tree', 'a2a_tree', 'lineage')),
    state                 text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'paused', 'completed')),
    paused_dimension      text NOT NULL DEFAULT '' CHECK (paused_dimension IN ('', 'tokens', 'cost_usd', 'deadline', 'attempts', 'depth', 'children', 'global_daily_spend')),
    paused_reason         text NOT NULL DEFAULT '' CHECK (length(paused_reason) <= 512),
    paused_at             timestamptz,
    pause_notice_sent     boolean NOT NULL DEFAULT false,
    max_tokens            bigint NOT NULL DEFAULT 0 CHECK (max_tokens >= 0),
    max_cost_microusd     bigint NOT NULL DEFAULT 0 CHECK (max_cost_microusd >= 0),
    deadline_at           timestamptz,
    max_attempts          integer NOT NULL DEFAULT 0 CHECK (max_attempts >= 0),
    max_depth             integer NOT NULL DEFAULT 0 CHECK (max_depth >= 0),
    max_children          integer NOT NULL DEFAULT 0 CHECK (max_children >= 0),
    input_tokens          bigint NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens         bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    cache_read_tokens     bigint NOT NULL DEFAULT 0 CHECK (cache_read_tokens >= 0),
    cache_write_tokens    bigint NOT NULL DEFAULT 0 CHECK (cache_write_tokens >= 0),
    total_tokens          bigint NOT NULL DEFAULT 0 CHECK (total_tokens >= 0),
    reserved_tokens       bigint NOT NULL DEFAULT 0 CHECK (reserved_tokens >= 0),
    cost_microusd         bigint NOT NULL DEFAULT 0 CHECK (cost_microusd >= 0),
    attempts_used         integer NOT NULL DEFAULT 0 CHECK (attempts_used >= 0),
    max_depth_seen        integer NOT NULL DEFAULT 0 CHECK (max_depth_seen >= 0),
    children_spawned      integer NOT NULL DEFAULT 0 CHECK (children_spawned >= 0),
    shadow_breach_count   integer NOT NULL DEFAULT 0 CHECK (shadow_breach_count >= 0),
    shadow_last_dimension text NOT NULL DEFAULT '' CHECK (shadow_last_dimension IN ('', 'tokens', 'cost_usd', 'deadline', 'attempts', 'depth', 'children', 'global_daily_spend')),
    shadow_last_at        timestamptz,
    revision              bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at            timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at            timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS idx_workflow_budgets_state_updated ON workflow_budgets (state, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_workflow_budgets_lineage ON workflow_budgets (lineage_id) WHERE lineage_id <> '';

CREATE TABLE IF NOT EXISTS workflow_budget_watermarks (
    workflow_id        text NOT NULL REFERENCES workflow_budgets(workflow_id) ON DELETE CASCADE,
    source_kind        text NOT NULL CHECK (source_kind IN ('node_session', 'transcript_session')),
    machine_id         text NOT NULL CHECK (machine_id <> ''),
    session_id         text NOT NULL CHECK (session_id <> ''),
    input_tokens       bigint NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens      bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    cache_read_tokens  bigint NOT NULL DEFAULT 0 CHECK (cache_read_tokens >= 0),
    cache_write_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_write_tokens >= 0),
    total_tokens       bigint NOT NULL DEFAULT 0 CHECK (total_tokens >= 0),
    cost_microusd      bigint NOT NULL DEFAULT 0 CHECK (cost_microusd >= 0),
    updated_at         timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (workflow_id, machine_id, session_id, source_kind)
);

CREATE TABLE IF NOT EXISTS spendcap_windows (
    window_kind        text NOT NULL CHECK (window_kind IN ('daily', 'monthly')),
    period_start       timestamptz NOT NULL,
    resets_at          timestamptz NOT NULL CHECK (resets_at > period_start),
    calls              bigint NOT NULL DEFAULT 0 CHECK (calls >= 0),
    model_calls        bigint NOT NULL DEFAULT 0 CHECK (model_calls >= 0),
    agent_runs         bigint NOT NULL DEFAULT 0 CHECK (agent_runs >= 0),
    input_tokens       bigint NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens      bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    cache_read_tokens  bigint NOT NULL DEFAULT 0 CHECK (cache_read_tokens >= 0),
    cache_write_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_write_tokens >= 0),
    total_tokens       bigint NOT NULL DEFAULT 0 CHECK (total_tokens >= 0),
    cost_microusd      bigint NOT NULL DEFAULT 0 CHECK (cost_microusd >= 0),
    breached           boolean NOT NULL DEFAULT false,
    breach_metric      text NOT NULL DEFAULT '' CHECK (breach_metric IN ('', 'cost_usd', 'tokens', 'calls')),
    owner_notified     boolean NOT NULL DEFAULT false,
    owner_notified_at  timestamptz,
    updated_at         timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (window_kind, period_start)
);
