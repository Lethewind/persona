package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	CodeWorkflowBudgetPaused           = "workflow_budget_paused"
	WorkflowBudgetPolicySettingKey     = "workflow_budget.policy"
	WorkflowBudgetLastDigestSettingKey = "workflow_budget.last_digest_at"
)

type (
	WorkflowID      string
	BudgetMode      string
	BudgetState     string
	BudgetDimension string
	BudgetScopeKind string
)

const (
	BudgetModeShadow          BudgetMode      = "shadow"
	BudgetModeEnforce         BudgetMode      = "enforce"
	BudgetModeOff             BudgetMode      = "off"
	BudgetStateActive         BudgetState     = "active"
	BudgetStatePaused         BudgetState     = "paused"
	BudgetStateCompleted      BudgetState     = "completed"
	BudgetDimNone             BudgetDimension = ""
	BudgetDimTokens           BudgetDimension = "tokens"
	BudgetDimCostUSD          BudgetDimension = "cost_usd"
	BudgetDimDeadline         BudgetDimension = "deadline"
	BudgetDimAttempts         BudgetDimension = "attempts"
	BudgetDimDepth            BudgetDimension = "depth"
	BudgetDimChildren         BudgetDimension = "children"
	BudgetDimGlobalDailySpend BudgetDimension = "global_daily_spend"
	BudgetScopeTodoTree       BudgetScopeKind = "todo_tree"
	BudgetScopeA2ATree        BudgetScopeKind = "a2a_tree"
	BudgetScopeLineage        BudgetScopeKind = "lineage"
)

type WorkflowBudgetPolicy struct {
	Mode                   BudgetMode `json:"mode,omitempty"`
	MaxTokens              int64      `json:"max_tokens,omitempty"`
	MaxCostUSD             float64    `json:"max_cost_usd,omitempty"`
	DefaultDeadlineSeconds int64      `json:"default_deadline_seconds,omitempty"`
	MaxAttempts            int        `json:"max_attempts,omitempty"`
	MaxDepth               int        `json:"max_depth,omitempty"`
	MaxChildren            int        `json:"max_children,omitempty"`
}

type WorkflowBudgetSnapshot struct {
	WorkflowID          WorkflowID             `json:"workflow_id"`
	LineageID           rpc.LineageID          `json:"lineage_id,omitempty"`
	RootTodoID          wireids.TodoID         `json:"root_todo_id,omitempty"`
	OriginConversation  wireids.ConversationID `json:"origin_conversation,omitempty"`
	ScopeKind           BudgetScopeKind        `json:"scope_kind"`
	State               BudgetState            `json:"state"`
	PausedDimension     BudgetDimension        `json:"paused_dimension,omitempty"`
	PausedReason        string                 `json:"paused_reason,omitempty"`
	PausedAt            time.Time              `json:"paused_at,omitzero"`
	PauseNoticeSent     bool                   `json:"pause_notice_sent,omitempty"`
	MaxTokens           int64                  `json:"max_tokens,omitempty"`
	MaxCostUSD          float64                `json:"max_cost_usd,omitempty"`
	DeadlineAt          time.Time              `json:"deadline_at,omitzero"`
	MaxAttempts         int                    `json:"max_attempts,omitempty"`
	MaxDepth            int                    `json:"max_depth,omitempty"`
	MaxChildren         int                    `json:"max_children,omitempty"`
	InputTokens         int64                  `json:"input_tokens"`
	OutputTokens        int64                  `json:"output_tokens"`
	CacheReadTokens     int64                  `json:"cache_read_tokens"`
	CacheWriteTokens    int64                  `json:"cache_write_tokens"`
	TotalTokens         int64                  `json:"total_tokens"`
	ReservedTokens      int64                  `json:"reserved_tokens"`
	EstimatedCostUSD    float64                `json:"estimated_cost_usd"`
	AttemptsUsed        int                    `json:"attempts_used"`
	MaxDepthSeen        int                    `json:"max_depth_seen"`
	ChildrenSpawned     int                    `json:"children_spawned"`
	ShadowBreachCount   int                    `json:"shadow_breach_count,omitempty"`
	ShadowLastDimension BudgetDimension        `json:"shadow_last_dimension,omitempty"`
	ShadowLastAt        time.Time              `json:"shadow_last_at,omitzero"`
	Revision            int64                  `json:"revision"`
	CreatedAt           time.Time              `json:"created_at,omitzero"`
	UpdatedAt           time.Time              `json:"updated_at,omitzero"`
}

type WorkflowBudgetResumeRequest struct {
	AddTokens             int64   `json:"add_tokens,omitempty"`
	AddCostUSD            float64 `json:"add_cost_usd,omitempty"`
	AddAttempts           int     `json:"add_attempts,omitempty"`
	AddDepth              int     `json:"add_depth,omitempty"`
	AddChildren           int     `json:"add_children,omitempty"`
	ExtendDeadlineSeconds int64   `json:"extend_deadline_seconds,omitempty"`
	Note                  string  `json:"note,omitempty"`
}

type WorkflowBudgetListResponse struct {
	Policy WorkflowBudgetPolicy     `json:"policy"`
	Items  []WorkflowBudgetSnapshot `json:"items"`
}

var workflowBudgetRoutes = []string{
	"GET /api/v1/settings/workflow-budget",
	"PUT /api/v1/settings/workflow-budget",
	"GET /api/v1/assistant/budgets",
	"GET /api/v1/assistant/budgets/{workflow_id}",
	"POST /api/v1/assistant/budgets/{workflow_id}/resume",
}

func init() { Routes = append(Routes, workflowBudgetRoutes...) }
