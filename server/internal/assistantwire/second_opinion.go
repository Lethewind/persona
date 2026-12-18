package assistantwire

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// SecondOpinionPath is the second-opinion legacy manager-local route prefix.
const SecondOpinionPath = "/api/v1/modules/second-opinion"

// SecondOpinionDirectionID identifies the direction bucket used for per-direction daily quota accounting.
type SecondOpinionDirectionID string

func init() {
	Routes = append(Routes,
		"POST "+SecondOpinionPath+"/review",
		"GET "+SecondOpinionPath+"/status",
		"GET "+SecondOpinionPath+"/policy",
		"PUT "+SecondOpinionPath+"/policy",
	)
}

// SecondOpinionPlanTaskInput is the server-authoritative snapshot of one TaskPlan task.
type SecondOpinionPlanTaskInput struct {
	Title         string
	Prompt        string
	Context       string
	Machine       string
	Cwd           string
	Repo          string
	Launcher      string
	Model         string
	Effort        string
	Permission    string
	Readonly      bool
	Goal          string
	DoneWhen      string
	Supervisor    string
	WritePrefixes []string
	ChangedFiles  []string
	WorkspaceHint string
}

// SecondOpinionPlanInput is the server-authoritative TaskPlan plus direction/user goal context.
type SecondOpinionPlanInput struct {
	PlanID        PlanID
	DirectionID   SecondOpinionDirectionID
	DirectionName string
	DirectionGoal string
	UserGoal      string
	Tasks         []SecondOpinionPlanTaskInput
}

// SecondOpinionDecisionOptionInput is one option on a pending decision ask.
type SecondOpinionDecisionOptionInput struct {
	Label   string
	LeadsTo string
}

// SecondOpinionDecisionReviewInput is one supervision review entry attached to a todo.
type SecondOpinionDecisionReviewInput struct {
	Verdict string
	Note    string
	Reason  string
	At      time.Time
}

// SecondOpinionDecisionInput is the server-authoritative Todo + TodoAsk + Supervision.Reviews + Direction context.
type SecondOpinionDecisionInput struct {
	TodoID          wireids.TodoID
	Title           string
	Notes           string
	DirectionID     SecondOpinionDirectionID
	DirectionName   string
	DirectionGoal   string
	AskedAt         time.Time
	Question        string
	Headline        string
	Detail          string
	Verdict         string
	Summary         string
	Recommend       string
	WhyOwner        string
	CostOfWaiting   string
	Risk            string
	Stands          string
	Background      string
	FollowUpPreview string
	Options         []SecondOpinionDecisionOptionInput
	Reviews         []SecondOpinionDecisionReviewInput
}

// SecondOpinionSessionWorktree identifies the machine and working directory of an MCP caller session.
type SecondOpinionSessionWorktree struct {
	MachineID wireids.MachineID
	Cwd       string
}

// SecondOpinionID identifies one second-opinion review response.
type SecondOpinionID string

// SecondOpinionKind names what a second opinion reviews: strictly "plan" or "decision" (never "diff_summary").
type SecondOpinionKind string

const (
	SecondOpinionKindPlan     SecondOpinionKind = "plan"
	SecondOpinionKindDecision SecondOpinionKind = "decision"
)

// Valid reports whether k is one of the allowed review kinds.
func (k SecondOpinionKind) Valid() bool {
	return k == SecondOpinionKindPlan || k == SecondOpinionKindDecision
}

// SecondOpinionOutcome is the closed review outcome: strictly blocking_found or no_blocking_found.
// There is deliberately no approve or pass enum to prevent rubber-stamp approvals.
type SecondOpinionOutcome string

const (
	SecondOpinionBlockingFound   SecondOpinionOutcome = "blocking_found"
	SecondOpinionNoBlockingFound SecondOpinionOutcome = "no_blocking_found"
)

// Valid reports whether o is a valid closed review outcome.
func (o SecondOpinionOutcome) Valid() bool {
	return o == SecondOpinionBlockingFound || o == SecondOpinionNoBlockingFound
}

// FindingSeverity classifies a finding within a second opinion.
type FindingSeverity string

const (
	FindingSeverityBlocking FindingSeverity = "blocking"
	FindingSeverityConcern  FindingSeverity = "concern"
	FindingSeverityNote     FindingSeverity = "note"
)

// Valid reports whether s is a valid finding severity.
func (s FindingSeverity) Valid() bool {
	return s == FindingSeverityBlocking || s == FindingSeverityConcern || s == FindingSeverityNote
}

// SecondOpinionErrorCode classifies typed failures from a review.
type SecondOpinionErrorCode string

const (
	SecondOpinionErrNotConfigured          SecondOpinionErrorCode = "not_configured"
	SecondOpinionErrInvalidRequest         SecondOpinionErrorCode = "invalid_request"
	SecondOpinionErrTargetNotFound         SecondOpinionErrorCode = "target_not_found"
	SecondOpinionErrWorktreeRequired       SecondOpinionErrorCode = "worktree_required"
	SecondOpinionErrProviderRepoNotAllowed SecondOpinionErrorCode = "provider_repo_not_allowed"
	SecondOpinionErrContextFileDenied      SecondOpinionErrorCode = "context_file_denied"
	SecondOpinionErrQuotaExceeded          SecondOpinionErrorCode = "quota_exceeded"
	SecondOpinionErrReviewerUnavailable    SecondOpinionErrorCode = "reviewer_unavailable"
	// SecondOpinionErrReviewTruncated: the reviewer answered, but its reply reached the output limit before the review was complete.
	SecondOpinionErrReviewTruncated SecondOpinionErrorCode = "review_truncated"
	// SecondOpinionErrReviewIncomplete: the reviewer answered, but its reply was not a usable review (not the review JSON).
	SecondOpinionErrReviewIncomplete SecondOpinionErrorCode = "review_incomplete"
)

// SecondOpinionAction records how the owner acted after viewing a second opinion.
type SecondOpinionAction string

const (
	SecondOpinionActionApprovedAsIs SecondOpinionAction = "approved_as_is"
	SecondOpinionActionEdited       SecondOpinionAction = "edited"
	SecondOpinionActionRejected     SecondOpinionAction = "rejected"
)

// SecondOpinionDraftTask carries editable fields from an uncommitted plan draft in the UI
// so the server merges them onto the authoritative TaskPlan before hashing and reviewing.
type SecondOpinionDraftTask struct {
	Title      string `json:"title,omitempty"`
	Prompt     string `json:"prompt,omitempty"`
	Machine    string `json:"machine,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Launcher   string `json:"launcher,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	Permission string `json:"permission,omitempty"`
	Readonly   bool   `json:"readonly,omitempty"`
}

// SecondOpinionRequest asks for an independent second opinion on a task plan or pending decision.
type SecondOpinionRequest struct {
	Kind         SecondOpinionKind        `json:"kind"`
	PlanID       PlanID                   `json:"plan_id,omitempty"`
	TodoID       wireids.TodoID           `json:"todo_id,omitempty"`
	DraftTasks   []SecondOpinionDraftTask `json:"draft_tasks,omitempty"`
	Focus        string                   `json:"focus,omitempty"`
	ContextFiles []string                 `json:"context_files,omitempty"`
	ForceRefresh bool                     `json:"force_refresh,omitempty"`
	Lang         string                   `json:"lang,omitempty"`
}

// SecondOpinionFinding is one actionable finding returned by the independent reviewer (at most 5 per review).
type SecondOpinionFinding struct {
	Severity                FindingSeverity `json:"severity"`
	Title                   string          `json:"title"`
	Detail                  string          `json:"detail"`
	EvidenceRef             string          `json:"evidence_ref"`
	WhatWouldChangeDecision string          `json:"what_would_change_decision"`
}

// SecondOpinionFileReceipt records one git-tracked worktree file actually sent to the reviewer.
type SecondOpinionFileReceipt struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	BytesRead int    `json:"bytes_read"`
	Truncated bool   `json:"truncated,omitempty"`
}

// SecondOpinionQuota reports daily quota usage for one direction bucket.
type SecondOpinionQuota struct {
	DirectionID SecondOpinionDirectionID `json:"direction_id"`
	Used        int                      `json:"used"`
	Limit       int                      `json:"limit"`
	ResetsAt    time.Time                `json:"resets_at"`
}

// SecondOpinionResponse is the structured advisory review returned over HTTP and MCP.
type SecondOpinionResponse struct {
	OpinionID      SecondOpinionID            `json:"opinion_id"`
	Kind           SecondOpinionKind          `json:"kind"`
	PlanID         PlanID                     `json:"plan_id,omitempty"`
	TodoID         wireids.TodoID             `json:"todo_id,omitempty"`
	Outcome        SecondOpinionOutcome       `json:"outcome"`
	Summary        string                     `json:"summary"`
	Findings       []SecondOpinionFinding     `json:"findings"`
	UncoveredScope []string                   `json:"uncovered_scope"`
	ContentHash    string                     `json:"content_hash"`
	ReportMarkdown string                     `json:"report_markdown"`
	Provider       string                     `json:"provider"`
	Model          string                     `json:"model"`
	Cached         bool                       `json:"cached"`
	AdvisoryOnly   bool                       `json:"advisory_only"`
	ContextFiles   []SecondOpinionFileReceipt `json:"context_files,omitempty"`
	Quota          SecondOpinionQuota         `json:"quota"`
}

// SecondOpinionStatus reports whether review.plan is configured and the active policy summary.
type SecondOpinionStatus struct {
	Configured                 bool   `json:"configured"`
	Provider                   string `json:"provider,omitempty"`
	Model                      string `json:"model,omitempty"`
	DailyLimit                 int    `json:"daily_limit"`
	ProviderRepoAllowlistCount int    `json:"provider_repo_allowlist_count"`
}

// SecondOpinionPolicy holds per-direction daily quota and per-provider repo allowlist rules.
// An empty ProviderRepoAllowlist fails closed for all context_files requests.
type SecondOpinionPolicy struct {
	DailyLimit            int                 `json:"daily_limit"`
	ProviderRepoAllowlist map[string][]string `json:"provider_repo_allowlist"`
}

// SecondOpinionCaller identifies the HTTP or MCP caller of an advisory review.
type SecondOpinionCaller struct {
	MachineID wireids.MachineID
	SessionID wireids.SessionID
	FromHTTP  bool
}

// SecondOpinionError is a structured, typed failure with HTTP status and optional quota details.
type SecondOpinionError struct {
	Code       SecondOpinionErrorCode `json:"code"`
	Message    string                 `json:"error"`
	HTTPStatus int                    `json:"-"`
	Quota      *SecondOpinionQuota    `json:"quota,omitempty"`
}

func (e *SecondOpinionError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return string(e.Code) + ": " + e.Message
	}
	return string(e.Code)
}

type CardReview interface {
	Available(context.Context) bool
	Review(context.Context, SecondOpinionCaller, SecondOpinionRequest) (SecondOpinionResponse, error)
}
