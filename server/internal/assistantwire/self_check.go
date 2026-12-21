package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// selfCheckRoutes are the daily interruption & stagnation self-check routes relayed by the hub
// (assistant/self_check.go).
var selfCheckRoutes = []string{
	"GET /api/v1/assistant/self-check",
}

func init() { Routes = append(Routes, selfCheckRoutes...) }

// SelfCheckRecCode identifies a deterministic recommendation emitted by the daily self-check.
type SelfCheckRecCode string

const (
	SelfCheckRecStandingAuthBot    SelfCheckRecCode = "standing_auth_bot_candidate"
	SelfCheckRecModelFallback      SelfCheckRecCode = "model_purpose_fallback"
	SelfCheckRecCardLedgerBugs     SelfCheckRecCode = "card_ledger_non_decision"
	SelfCheckRecStalledBacklog     SelfCheckRecCode = "stalled_task_backlog"
	SelfCheckRecAutoReviewBlocked  SelfCheckRecCode = "auto_review_permission_blocked"
	SelfCheckRecKeepManualBoundary SelfCheckRecCode = "keep_manual_boundary"
	SelfCheckRecHealthyDay         SelfCheckRecCode = "healthy_day"
	SelfCheckRecInstructionBloat   SelfCheckRecCode = "instruction_bloat"
	SelfCheckRecAutopullInactive   SelfCheckRecCode = "autopull_inactive"
	SelfCheckRecAutopullQuotaLimit SelfCheckRecCode = "autopull_quota_limit"
)

// Valid reports whether c is a supported self-check recommendation code.
func (c SelfCheckRecCode) Valid() bool {
	switch c {
	case SelfCheckRecStandingAuthBot, SelfCheckRecModelFallback, SelfCheckRecCardLedgerBugs,
		SelfCheckRecStalledBacklog, SelfCheckRecAutoReviewBlocked, SelfCheckRecKeepManualBoundary,
		SelfCheckRecHealthyDay, SelfCheckRecInstructionBloat,
		SelfCheckRecAutopullInactive, SelfCheckRecAutopullQuotaLimit:
		return true
	default:
		return false
	}
}

// StalledTodoState is the supervised stagnation state counted by the daily self-check.
type StalledTodoState string

const (
	StalledStateParked    StalledTodoState = "parked"
	StalledStateNeedsUser StalledTodoState = "needs_user"
)

// Valid reports whether s is a supported stalled todo state.
func (s StalledTodoState) Valid() bool {
	return s == StalledStateParked || s == StalledStateNeedsUser
}

// SelfCheckApprovalKind identifies the interaction kind bucket for a self-check intervention breakdown row.
type SelfCheckApprovalKind string

const (
	SelfCheckApprovalQuestion   SelfCheckApprovalKind = "question"
	SelfCheckApprovalPermission SelfCheckApprovalKind = "permission"
	SelfCheckApprovalPlan       SelfCheckApprovalKind = "plan"
	SelfCheckApprovalOther      SelfCheckApprovalKind = "other"
)

// Valid reports whether k is a supported self-check approval kind.
func (k SelfCheckApprovalKind) Valid() bool {
	switch k {
	case SelfCheckApprovalQuestion, SelfCheckApprovalPermission, SelfCheckApprovalPlan, SelfCheckApprovalOther:
		return true
	default:
		return false
	}
}

// SelfCheckCategoryCount counts manual vs auto-authorized confirmations for one tool or card kind.
type SelfCheckCategoryCount struct {
	Category       string                `json:"category"`
	Kind           SelfCheckApprovalKind `json:"kind,omitempty"`
	Manual         int                   `json:"manual"`
	AutoAuthorized int                   `json:"auto_authorized"`
}

// SelfCheckInterventions answers Q1: how often the owner intervened in the window and why.
type SelfCheckInterventions struct {
	Unknown        bool                     `json:"unknown,omitempty"`
	CardsUnknown   bool                     `json:"cards_unknown,omitempty"`
	Manual         int                      `json:"manual"`
	AutoAuthorized int                      `json:"auto_authorized"`
	AutoRate       float64                  `json:"auto_rate"`
	CardsPushed    int                      `json:"cards_pushed"`
	CardsHeld      int                      `json:"cards_held"`
	CardBugs       int                      `json:"card_bugs"`
	TopCardBug     string                   `json:"top_card_bug,omitempty"`
	TopCardBugN    int                      `json:"top_card_bug_count,omitempty"`
	ByCategory     []SelfCheckCategoryCount `json:"by_category"`
}

// SelfCheckPurposeFailure describes one failing or circuit-tripped background API model purpose.
type SelfCheckPurposeFailure struct {
	Purpose        string              `json:"purpose"`
	Provider       string              `json:"provider,omitempty"`
	Model          string              `json:"model,omitempty"`
	Calls          int64               `json:"calls"`
	Failures       int64               `json:"failures"`
	FailureRate    float64             `json:"failure_rate"`
	CircuitState   PurposeCircuitState `json:"circuit_state"`
	ActiveFallback string              `json:"active_fallback,omitempty"`
}

// SelfCheckStalledTask names one open task stuck in parked or needs_user.
type SelfCheckStalledTask struct {
	TodoID   wireids.TodoID   `json:"todo_id"`
	Title    string           `json:"title"`
	State    StalledTodoState `json:"state"`
	AgeHours int              `json:"age_hours"`
}

// SelfCheckStalledSummary counts stalled supervised tasks and lists the oldest samples.
type SelfCheckStalledSummary struct {
	Unknown       bool                   `json:"unknown,omitempty"`
	Total         int                    `json:"total"`
	Parked        int                    `json:"parked"`
	NeedsUser     int                    `json:"needs_user"`
	PendingReview int                    `json:"pending_review"`
	Unattended    int                    `json:"unattended"`
	Unassigned    int                    `json:"unassigned,omitempty"`
	Samples       []SelfCheckStalledTask `json:"samples"`
}

// SelfCheckHotspots answers Q2: top repeated approvals, failing background purposes, and stalled tasks.
type SelfCheckHotspots struct {
	TopManualApprovals []SelfCheckCategoryCount  `json:"top_manual_approvals"`
	FailingPurposes    []SelfCheckPurposeFailure `json:"failing_purposes"`
	StalledTasks       SelfCheckStalledSummary   `json:"stalled_tasks"`
}

// SelfCheckRecommendation answers Q3: one concrete, factual rule/config action.
type SelfCheckRecommendation struct {
	Code     SelfCheckRecCode `json:"code"`
	Target   string           `json:"target,omitempty"`
	Scenario string           `json:"scenario,omitempty"`
	Count    int              `json:"count,omitempty"`
	Message  string           `json:"message"`
}

// SelfCheckMachineThroughput summarizes bounded 24h and 7d token and turn throughput for one machine.
type SelfCheckMachineThroughput struct {
	MachineID   wireids.MachineID `json:"machine_id"`
	MachineName string            `json:"machine_name,omitempty"`
	Tokens24h   int64             `json:"tokens_24h"`
	Tokens7d    int64             `json:"tokens_7d"`
	Turns24h    int64             `json:"turns_24h"`
	Turns7d     int64             `json:"turns_7d"`
}

// SelfCheckEngineThroughput summarizes bounded 24h and 7d token and turn throughput for one agent engine.
type SelfCheckEngineThroughput struct {
	Engine    string `json:"engine"`
	Tokens24h int64  `json:"tokens_24h"`
	Tokens7d  int64  `json:"tokens_7d"`
	Turns24h  int64  `json:"turns_24h"`
	Turns7d   int64  `json:"turns_7d"`
}

// SelfCheckDayNightSplit compares daytime vs nighttime turns and tokens using the configured
// todos_v2_quiet_hours night window (or the default 23:00-08:59 local fallback).
type SelfCheckDayNightSplit struct {
	DayTurns        int64   `json:"day_turns"`
	NightTurns      int64   `json:"night_turns"`
	DayTokens       int64   `json:"day_tokens"`
	NightTokens     int64   `json:"night_tokens"`
	NightTurnRatio  float64 `json:"night_turn_ratio"`
	NightTokenRatio float64 `json:"night_token_ratio"`
}

// SelfCheckEfficiency summarizes read-only 24h and 7d output and token efficiency derived from existing todos,
// terminal auto-review outcomes, and usage totals. AutoReviewEffectivePassRate7d and AutoReviewCoverage7d count valid
// terminal auto-reviews (clean or blocking), including same-model fallback reviews (surfaced separately via
// same_model_warning). It never affects SelfCheckReport.Actionable().
type SelfCheckEfficiency struct {
	Unknown                       bool     `json:"unknown,omitempty"`
	TodosCompleted24h             int      `json:"todos_completed_24h"`
	TodosCompleted7d              int      `json:"todos_completed_7d"`
	PRDeliverables24h             int      `json:"pr_deliverables_24h"`
	PRDeliverables7d              int      `json:"pr_deliverables_7d"`
	UniquePRDeliverables24h       int      `json:"unique_pr_deliverables_24h"`
	UniquePRDeliverables7d        int      `json:"unique_pr_deliverables_7d"`
	AutoReviewClean7d             int      `json:"auto_review_clean_7d"`
	AutoReviewBlocking7d          int      `json:"auto_review_blocking_7d"`
	AutoReviewFailed7d            int      `json:"auto_review_failed_7d"`
	AutoReviewCleanRate7d         float64  `json:"auto_review_clean_rate_7d"`
	AutoReviewEffectivePassRate7d *float64 `json:"auto_review_effective_pass_rate_7d,omitempty"`
	AutoReviewCoverage7d          *float64 `json:"auto_review_coverage_7d,omitempty"`
	TokensPerCompletedTodo7d      int64    `json:"tokens_per_completed_todo_7d"`
}

// SelfCheckThroughput is the read-only, observational 24h/7d throughput dashboard attached to SelfCheckReport.
// It never affects SelfCheckReport.Actionable().
type SelfCheckThroughput struct {
	Timezone                   string                       `json:"timezone"`
	NightWindow                string                       `json:"night_window"`
	UsageUnknown               bool                         `json:"usage_unknown,omitempty"`
	WorkersUnknown             bool                         `json:"workers_unknown,omitempty"`
	InterventionsUnknown       bool                         `json:"interventions_unknown,omitempty"`
	TotalTokens24h             int64                        `json:"total_tokens_24h"`
	TotalTokens7d              int64                        `json:"total_tokens_7d"`
	AvgDailyTokens7d           int64                        `json:"avg_daily_tokens_7d"`
	ByMachine                  []SelfCheckMachineThroughput `json:"by_machine"`
	ByEngine                   []SelfCheckEngineThroughput  `json:"by_engine"`
	DayNight24h                SelfCheckDayNightSplit       `json:"day_night_24h"`
	DayNight7d                 SelfCheckDayNightSplit       `json:"day_night_7d"`
	PeakConcurrentWorkers24h   int                          `json:"peak_concurrent_workers_24h"`
	PeakConcurrentWorkers7d    int                          `json:"peak_concurrent_workers_7d"`
	CurrentActiveWorkers       int                          `json:"current_active_workers"`
	HumanInterventions24h      int                          `json:"human_interventions_24h"`
	HumanInterventions7d       int                          `json:"human_interventions_7d"`
	TotalTurns24h              int64                        `json:"total_turns_24h"`
	TotalTurns7d               int64                        `json:"total_turns_7d"`
	InterventionsPer1kTurns24h float64                      `json:"interventions_per_1k_turns_24h"`
	InterventionsPer1kTurns7d  float64                      `json:"interventions_per_1k_turns_7d"`
	Efficiency                 *SelfCheckEfficiency         `json:"efficiency,omitempty"`
}

// SelfCheckAutopullOutcome identifies the latest idle-direction autopull sweep outcome or skip reason.
type SelfCheckAutopullOutcome string

const (
	SelfCheckAutopullWoken             SelfCheckAutopullOutcome = "woken"
	SelfCheckAutopullReplenishWoken    SelfCheckAutopullOutcome = "replenish_woken"
	SelfCheckAutopullNoReadyTodos      SelfCheckAutopullOutcome = "no_ready_todos"
	SelfCheckAutopullAllRestOrExternal SelfCheckAutopullOutcome = "all_rest_or_external"
	SelfCheckAutopullNoBoundRepo       SelfCheckAutopullOutcome = "no_bound_repo"
	SelfCheckAutopullAtCap             SelfCheckAutopullOutcome = "at_cap"
	SelfCheckAutopullCooldown          SelfCheckAutopullOutcome = "cooldown"
	SelfCheckAutopullQualityBackoff    SelfCheckAutopullOutcome = "quality_backoff"
	SelfCheckAutopullLeaderBusy        SelfCheckAutopullOutcome = "leader_busy"
	SelfCheckAutopullPendingDecision   SelfCheckAutopullOutcome = "pending_decision"
	SelfCheckAutopullQuotaLimit        SelfCheckAutopullOutcome = "quota_limit"
	SelfCheckAutopullNoHeadroom        SelfCheckAutopullOutcome = "no_headroom"
	SelfCheckAutopullLeaderOffline     SelfCheckAutopullOutcome = "leader_offline"
	SelfCheckAutopullPolicyBlocked     SelfCheckAutopullOutcome = "policy_blocked"
	SelfCheckAutopullTickCap           SelfCheckAutopullOutcome = "tick_cap"
	SelfCheckAutopullDisabled          SelfCheckAutopullOutcome = "disabled"
	SelfCheckAutopullNotYetSwept       SelfCheckAutopullOutcome = "not_yet_swept"
)

// Valid reports whether o is a supported self-check autopull outcome.
func (o SelfCheckAutopullOutcome) Valid() bool {
	switch o {
	case SelfCheckAutopullWoken, SelfCheckAutopullReplenishWoken, SelfCheckAutopullNoReadyTodos,
		SelfCheckAutopullAllRestOrExternal, SelfCheckAutopullNoBoundRepo, SelfCheckAutopullAtCap,
		SelfCheckAutopullCooldown, SelfCheckAutopullQualityBackoff, SelfCheckAutopullLeaderBusy,
		SelfCheckAutopullPendingDecision, SelfCheckAutopullQuotaLimit, SelfCheckAutopullNoHeadroom,
		SelfCheckAutopullLeaderOffline, SelfCheckAutopullPolicyBlocked, SelfCheckAutopullTickCap,
		SelfCheckAutopullDisabled, SelfCheckAutopullNotYetSwept:
		return true
	default:
		return false
	}
}

// SelfCheckAutopullDirection summarizes one active direction's live backlog watermark,
// repository binding, replenishment cooldown/backoff state, and latest autopull sweep outcome.
type SelfCheckAutopullDirection struct {
	DirectionID             wireids.ConversationID   `json:"direction_id"`
	Name                    string                   `json:"name"`
	Active                  int                      `json:"active"`
	Cap                     int                      `json:"cap"`
	ReadyCount              int                      `json:"ready_count"`
	OpenCount               int                      `json:"open_count"`
	RestOrExternalCount     int                      `json:"rest_or_external_count"`
	HasBoundRepo            bool                     `json:"has_bound_repo"`
	BoundRepoCount          int                      `json:"bound_repo_count,omitempty"`
	ReplenishCooldownActive bool                     `json:"replenish_cooldown_active,omitempty"`
	ReplenishCooldownUntil  time.Time                `json:"replenish_cooldown_until,omitzero"`
	ReplenishCooldownHours  int                      `json:"replenish_cooldown_hours,omitempty"`
	QualityBackoffActive    bool                     `json:"quality_backoff_active,omitempty"`
	QualityBackoffStreak    int                      `json:"quality_backoff_streak,omitempty"`
	QualityBackoffReason    string                   `json:"quality_backoff_reason,omitempty"`
	LastOutcome             SelfCheckAutopullOutcome `json:"last_outcome"`
	LastSweepAt             time.Time                `json:"last_sweep_at,omitzero"`
	LastWakeAt              time.Time                `json:"last_wake_at,omitzero"`
	LastReplenishWakeAt     time.Time                `json:"last_replenish_wake_at,omitzero"`
}

// SelfCheckAutopullQuotaLimitDetail identifies the launcher, model, and optional reset time
// when autopull is blocked by a quota limit. It never carries raw error text or credentials.
type SelfCheckAutopullQuotaLimitDetail struct {
	Launcher string    `json:"launcher,omitempty"`
	Model    string    `json:"model,omitempty"`
	ResetAt  time.Time `json:"reset_at,omitzero"`
}

// SelfCheckStallRecovery exposes counts and delivery times without card content.
type SelfCheckStallRecovery struct {
	EvaluatedAt      time.Time `json:"evaluated_at"`
	Reason           string    `json:"reason"`
	Guardrails       int       `json:"guardrails"`
	TerminalCards    int       `json:"terminal_cards"`
	LastWakeAt       time.Time `json:"last_wake_at,omitzero"`
	LastEscalationAt time.Time `json:"last_escalation_at,omitzero"`
}

// SelfCheckIdleCapacity describes the most recent platform idle evaluation.
type SelfCheckIdleCapacity struct {
	EvaluatedAt  time.Time `json:"evaluated_at"`
	Reason       string    `json:"reason"`
	Candidates   int       `json:"candidates"`
	Ready        int       `json:"ready"`
	FreeMachines int       `json:"free_machines"`
	LastWakeAt   time.Time `json:"last_wake_at,omitzero"`
	LastTargets  int       `json:"last_targets"`
}

// SelfCheckAutopullStatus is the read-only, fail-open idle-direction autopull and
// replenishment observability summary attached to SelfCheckReport.
// It never affects SelfCheckReport.Actionable().
type SelfCheckAutopullStatus struct {
	StallRecovery       *SelfCheckStallRecovery            `json:"stall_recovery,omitempty"`
	IdleCapacity        *SelfCheckIdleCapacity             `json:"idle_capacity,omitempty"`
	Enabled             bool                               `json:"enabled"`
	ReplenishEnabled    bool                               `json:"replenish_enabled"`
	OrchestrationPolicy string                             `json:"orchestration_policy"`
	SupervisionMode     string                             `json:"supervision_mode"`
	Active              bool                               `json:"active"`
	ReplenishActive     bool                               `json:"replenish_active"`
	Unknown             bool                               `json:"unknown,omitempty"`
	LastSweepAt         time.Time                          `json:"last_sweep_at,omitzero"`
	LastSweepOutcome    SelfCheckAutopullOutcome           `json:"last_sweep_outcome,omitempty"`
	QuotaLimitDetail    *SelfCheckAutopullQuotaLimitDetail `json:"quota_limit_detail,omitempty"`
	Directions          []SelfCheckAutopullDirection       `json:"directions"`
}

// SelfCheckBloatSeverity classifies one audited notes or instruction file against its byte thresholds.
type SelfCheckBloatSeverity string

const (
	SelfCheckBloatOK       SelfCheckBloatSeverity = "ok"
	SelfCheckBloatWarn     SelfCheckBloatSeverity = "warn"
	SelfCheckBloatCritical SelfCheckBloatSeverity = "critical"
)

// Valid reports whether s is a supported instruction-bloat severity.
func (s SelfCheckBloatSeverity) Valid() bool {
	switch s {
	case SelfCheckBloatOK, SelfCheckBloatWarn, SelfCheckBloatCritical:
		return true
	default:
		return false
	}
}

// SelfCheckBloatKind identifies the instruction or notes surface audited for bloat.
type SelfCheckBloatKind string

const (
	SelfCheckBloatAssistantNotes        SelfCheckBloatKind = "assistant_notes"
	SelfCheckBloatDirectionNotes        SelfCheckBloatKind = "direction_notes"
	SelfCheckBloatRepoInstruction       SelfCheckBloatKind = "repo_instruction"
	SelfCheckBloatExtensionInstructions SelfCheckBloatKind = "extension_instructions"
)

// Valid reports whether k is a supported instruction-bloat kind.
func (k SelfCheckBloatKind) Valid() bool {
	switch k {
	case SelfCheckBloatAssistantNotes, SelfCheckBloatDirectionNotes, SelfCheckBloatRepoInstruction,
		SelfCheckBloatExtensionInstructions:
		return true
	default:
		return false
	}
}

// SelfCheckBloatItem reports size-only metrics (never content) for one notes or instruction file surface.
type SelfCheckBloatItem struct {
	Kind          SelfCheckBloatKind     `json:"kind"`
	Target        string                 `json:"target"`
	Bytes         int64                  `json:"bytes"`
	Lines         int                    `json:"lines"`
	WarnBytes     int64                  `json:"warn_bytes"`
	CriticalBytes int64                  `json:"critical_bytes"`
	Severity      SelfCheckBloatSeverity `json:"severity"`
}

// SelfCheckInstructionBloat is the read-only, fail-open size audit of assistant notes, active direction notes,
// and bound repository root instruction files (AGENTS.md / CLAUDE.md). It never exposes file contents and
// never affects SelfCheckReport.Actionable().
type SelfCheckInstructionBloat struct {
	Unknown          bool                 `json:"unknown,omitempty"`
	WarnCount        int                  `json:"warn_count"`
	CriticalCount    int                  `json:"critical_count"`
	RepoFilesChecked int                  `json:"repo_files_checked"`
	RepoFilesSkipped int                  `json:"repo_files_skipped,omitempty"`
	Items            []SelfCheckBloatItem `json:"items"`
}

// SelfCheckReport is the structured daily self-check payload and its localized summary lines.
type SelfCheckReport struct {
	RuleAudit        *RuleAuditSummary          `json:"rule_audit,omitempty"`
	WindowHours      int                        `json:"window_hours"`
	Since            time.Time                  `json:"since"`
	Until            time.Time                  `json:"until"`
	Language         string                     `json:"language"`
	Interventions    SelfCheckInterventions     `json:"interventions"`
	Hotspots         SelfCheckHotspots          `json:"hotspots"`
	Recommendations  []SelfCheckRecommendation  `json:"recommendations"`
	Lines            []string                   `json:"lines"`
	Throughput       *SelfCheckThroughput       `json:"throughput,omitempty"`
	AutopullStatus   *SelfCheckAutopullStatus   `json:"autopull_status,omitempty"`
	InstructionBloat *SelfCheckInstructionBloat `json:"instruction_bloat,omitempty"`
}

// Actionable reports whether the self-check observed interventions, failing background purposes, stalled tasks,
// non-decision card defects, or blocked hidden independent reviews worth surfacing in quiet daily digests.
func (r SelfCheckReport) Actionable() bool {
	if r.Interventions.Manual > 0 ||
		r.Interventions.CardBugs > 0 ||
		len(r.Hotspots.FailingPurposes) > 0 ||
		r.Hotspots.StalledTasks.Total > 0 {
		return true
	}
	for _, rec := range r.Recommendations {
		if rec.Code == SelfCheckRecAutoReviewBlocked {
			return true
		}
	}
	return false
}

// RuleAuditSummary counts unique sampled replies and their distinct rule violations in one window.
type RuleAuditSummary struct {
	Uncertain   int                `json:"uncertain,omitempty"`
	Sampled     int                `json:"sampled,omitempty"`
	Compliant   int                `json:"compliant,omitempty"`
	Violations  int                `json:"violations,omitempty"`
	TopRepeated []RuleAuditExample `json:"top_repeated,omitempty"`
	Examples    []RuleAuditExample `json:"examples,omitempty"`
}

// RuleAuditExample is the latest short explanation for one rule in the window.
type RuleAuditExample struct {
	RuleID  LedgerEntryID `json:"rule_id,omitempty"`
	Count   int           `json:"count,omitempty"`
	Summary string        `json:"summary,omitempty"`
}
