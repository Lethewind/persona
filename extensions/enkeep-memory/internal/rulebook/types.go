// Package rulebook implements the stateless managed-rulebook curation, deterministic Markdown rendering,
// budget enforcement, and short-lived in-memory caching layer over the Hub assistant_entries ledger.
//
// Architectural invariants:
//   - Zero local SSOT files: all durable rulebook state lives in Hub assistant_entries.
//   - Deterministic curation first: secret interception, exact/key/bigram dedup, optional small-model adjudication
//     with safe offline degradation, and hard section/global line & byte budget gating without silent truncation.
package rulebook

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
)

// Defaults aligned with the managed rulebook specification.
const (
	DefaultMaxLines         = 150
	DefaultMaxBytes         = 16384
	DefaultSnapshotMaxBytes = 12288
	DefaultPriority         = 50
	HardPriorityThreshold   = 90
	DefaultGroup            = "general"

	JaccardAutoSupersede = 0.72
	JaccardLLMCandidate  = 0.28
	MaxLLMCandidates     = 15
	MaxLLMInputBytes     = 3072
	DefaultLLMTimeoutSec = 10
)

// Upsert outcome actions.
const (
	ActionCreated        = "created"
	ActionSuperseded     = "superseded"
	ActionConsolidated   = "consolidated"
	ActionNoop           = "noop"
	ActionConflict       = "conflict"
	ActionBudgetExceeded = "budget_exceeded"
	ActionDryRun         = "dry_run"
)

// Sentinel errors returned by rulebook operations.
var (
	ErrSecretDetected    = errors.New("credential or secret detected in rule content")
	ErrRulebookNotFound  = errors.New("rulebook not found")
	ErrInvalidInput      = errors.New("invalid rulebook input")
	ErrBudgetExceeded    = errors.New("rulebook budget exceeded")
	ErrAmbiguousConflict = errors.New("ambiguous rule conflict requires explicit supersedes or replace_ids")
	ErrTargetNotFound    = errors.New("target rule entry not found")
	ErrClientUnavailable = errors.New("hub rulebook client not connected")
)

// Config is a generic managed rulebook configuration supplied by the Hub (assistant.rulebooks.list).
type Config = hubapi.RulebookConfig

// Budget describes hard line and byte caps globally and optionally per section/group.
type Budget struct {
	MaxLines        int            `json:"max_lines"`
	MaxBytes        int            `json:"max_bytes"`
	SectionMaxLines map[string]int `json:"section_max_lines,omitempty"`
	SectionMaxBytes map[string]int `json:"section_max_bytes,omitempty"`
}

// EffectiveBudget resolves defaults for a rulebook's hard limits.
func EffectiveBudget(cfg Config, secLines, secBytes map[string]int) Budget {
	b := Budget{
		MaxLines:        cfg.MaxLines,
		MaxBytes:        cfg.MaxBytes,
		SectionMaxLines: secLines,
		SectionMaxBytes: secBytes,
	}
	if b.MaxLines <= 0 {
		b.MaxLines = DefaultMaxLines
	}
	if b.MaxBytes <= 0 {
		b.MaxBytes = DefaultMaxBytes
	}
	return b
}

// BudgetExceededError wraps ErrBudgetExceeded with the structured BudgetReport (exact deficits and suggestions).
type BudgetExceededError struct {
	Report BudgetReport
}

func (e *BudgetExceededError) Error() string {
	var parts []string
	if e.Report.LineExcess > 0 {
		parts = append(parts, fmt.Sprintf("total lines %d/%d (+%d)", e.Report.Lines, e.Report.MaxLines, e.Report.LineExcess))
	}
	if e.Report.ByteExcess > 0 {
		parts = append(parts, fmt.Sprintf("total bytes %d/%d (+%d)", e.Report.Bytes, e.Report.MaxBytes, e.Report.ByteExcess))
	}
	if e.Report.SectionLineExcess > 0 {
		parts = append(parts, fmt.Sprintf("section %q lines %d/%d (+%d)", e.Report.Section, e.Report.SectionLines, e.Report.SectionMaxLines, e.Report.SectionLineExcess))
	}
	if e.Report.SectionByteExcess > 0 {
		parts = append(parts, fmt.Sprintf("section %q bytes %d/%d (+%d)", e.Report.Section, e.Report.SectionBytes, e.Report.SectionMaxBytes, e.Report.SectionByteExcess))
	}
	if len(parts) == 0 {
		return ErrBudgetExceeded.Error()
	}
	return fmt.Sprintf("rulebook budget exceeded: %s", strings.Join(parts, ", "))
}

func (e *BudgetExceededError) Unwrap() error { return ErrBudgetExceeded }

// ConflictDetectedError wraps ErrAmbiguousConflict with candidate active entries needing caller disambiguation.
type ConflictDetectedError struct {
	Conflicts []ConflictCandidate
}

func (e *ConflictDetectedError) Error() string {
	ids := make([]string, 0, len(e.Conflicts))
	for _, c := range e.Conflicts {
		ids = append(ids, c.EntryID)
	}
	return fmt.Sprintf("%s (candidates: %s)", ErrAmbiguousConflict.Error(), strings.Join(ids, ", "))
}

func (e *ConflictDetectedError) Unwrap() error { return ErrAmbiguousConflict }

// EntryView is a structured presentation of a Hub ledger rule entry.
type EntryView struct {
	ID             string     `json:"id"`
	Rulebook       string     `json:"rulebook"`
	Key            string     `json:"key"`
	Group          string     `json:"group"`
	Text           string     `json:"text"`
	CompactText    string     `json:"compact_text,omitempty"`
	EffectiveText  string     `json:"effective_text"`
	Priority       int        `json:"priority"`
	Status         string     `json:"status"`
	By             string     `json:"by,omitempty"`
	Trust          string     `json:"trust,omitempty"`
	At             time.Time  `json:"at"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	ReviewBy       string     `json:"review_by,omitempty"`
	UntilCondition string     `json:"until_condition,omitempty"`
	Supersedes     string     `json:"supersedes,omitempty"`
	SupersededBy   string     `json:"superseded_by,omitempty"`
	SupersedeNote  string     `json:"supersede_note,omitempty"`
	ProvenanceNote string     `json:"provenance_note,omitempty"`
	Quote          string     `json:"quote,omitempty"`
	ExtID          string     `json:"ext_id,omitempty"`
	Version        int        `json:"version"`
	ReviewDue      bool       `json:"review_due,omitempty"`
	ExpiringSoon   bool       `json:"expiring_soon,omitempty"`
	RenderedLines  int        `json:"rendered_lines"`
	RenderedBytes  int        `json:"rendered_bytes"`
}

// UpsertRequest is the unified write input for MCP tools, CLI import, and future UI actions.
type UpsertRequest struct {
	Rulebook        string         `json:"rulebook"`
	Key             string         `json:"key,omitempty"`
	Group           string         `json:"group,omitempty"`
	Text            string         `json:"text"`
	CompactText     string         `json:"compact_text,omitempty"`
	Priority        int            `json:"priority,omitempty"`
	Quote           string         `json:"quote,omitempty"`
	ProvenanceNote  string         `json:"provenance_note,omitempty"`
	ExpiresAt       string         `json:"expires_at,omitempty"`
	ReviewBy        string         `json:"review_by,omitempty"`
	UntilCondition  string         `json:"until_condition,omitempty"`
	Supersedes      string         `json:"supersedes,omitempty"`
	ReplaceIDs      []string       `json:"replace_ids,omitempty"`
	SupersedeNote   string         `json:"supersede_note,omitempty"`
	ExtID           string         `json:"ext_id,omitempty"`
	DryRun          bool           `json:"dry_run,omitempty"`
	SkipLLM         bool           `json:"skip_llm,omitempty"`
	OwnerUIToken    string         `json:"owner_ui_token,omitempty"`
	CallerSession   string         `json:"caller_session,omitempty"`
	IdempotencyKey  string         `json:"idempotency_key,omitempty"`
	SectionMaxLines map[string]int `json:"-"`
	SectionMaxBytes map[string]int `json:"-"`
}

// ConflictCandidate describes an active rule entry that conflicts with or resembles an incoming rule.
type ConflictCandidate struct {
	EntryID    string  `json:"entry_id"`
	Key        string  `json:"key"`
	Group      string  `json:"group"`
	Text       string  `json:"text"`
	Similarity float64 `json:"similarity"`
	Reason     string  `json:"reason,omitempty"`
}

// BudgetSuggestion recommends a specific active rule to retire or merge when budget is exceeded.
type BudgetSuggestion struct {
	EntryID  string `json:"entry_id"`
	Key      string `json:"key"`
	Group    string `json:"group"`
	Priority int    `json:"priority"`
	Lines    int    `json:"lines"`
	Bytes    int    `json:"bytes"`
	Action   string `json:"action"` // "retire" | "merge"
	Reason   string `json:"reason"`
}

// BudgetReport holds total and target-section budget counts, exact deficits, and remediation hints.
type BudgetReport struct {
	ActiveEntries     int                `json:"active_entries"`
	Lines             int                `json:"lines"`
	MaxLines          int                `json:"max_lines"`
	LineExcess        int                `json:"line_excess,omitempty"`
	Bytes             int                `json:"bytes"`
	MaxBytes          int                `json:"max_bytes"`
	ByteExcess        int                `json:"byte_excess,omitempty"`
	Section           string             `json:"section,omitempty"`
	SectionLines      int                `json:"section_lines,omitempty"`
	SectionMaxLines   int                `json:"section_max_lines,omitempty"`
	SectionLineExcess int                `json:"section_line_excess,omitempty"`
	SectionBytes      int                `json:"section_bytes,omitempty"`
	SectionMaxBytes   int                `json:"section_max_bytes,omitempty"`
	SectionByteExcess int                `json:"section_byte_excess,omitempty"`
	WithinBudget      bool               `json:"within_budget"`
	Suggestions       []BudgetSuggestion `json:"suggestions,omitempty"`
}

// UpsertResult reports the exact decision, write outcome, and budget status of an Upsert call.
type UpsertResult struct {
	Action           string              `json:"action"`
	Rulebook         string              `json:"rulebook"`
	Entry            *EntryView          `json:"entry,omitempty"`
	Supersedes       string              `json:"supersedes,omitempty"`
	ReplacedIDs      []string            `json:"replaced_ids,omitempty"`
	MatchedTier      string              `json:"matched_tier,omitempty"`
	LLMUsed          bool                `json:"llm_used,omitempty"`
	LLMDegraded      bool                `json:"llm_degraded,omitempty"`
	LLMDegradeReason string              `json:"llm_degrade_reason,omitempty"`
	Conflicts        []ConflictCandidate `json:"conflicts,omitempty"`
	Budget           BudgetReport        `json:"budget"`
	RetriedConflict  bool                `json:"retried_conflict,omitempty"`
	Message          string              `json:"message"`
}

// RetireRequest retires or marks wrong one or more active rule entries in a rulebook.
type RetireRequest struct {
	Rulebook       string   `json:"rulebook"`
	IDs            []string `json:"ids,omitempty"`
	Keys           []string `json:"keys,omitempty"`
	Reason         string   `json:"reason"`
	MarkWrong      bool     `json:"mark_wrong,omitempty"`
	DryRun         bool     `json:"dry_run,omitempty"`
	OwnerUIToken   string   `json:"owner_ui_token,omitempty"`
	CallerSession  string   `json:"caller_session,omitempty"`
	IdempotencyKey string   `json:"idempotency_key,omitempty"`
}

// RetireResult reports what Retire archived or marked wrong.
type RetireResult struct {
	Rulebook        string      `json:"rulebook"`
	Status          string      `json:"status"`
	Retired         []EntryView `json:"retired,omitempty"`
	NotFound        []string    `json:"not_found,omitempty"`
	AlreadyInactive []string    `json:"already_inactive,omitempty"`
	DryRun          bool        `json:"dry_run,omitempty"`
	Message         string      `json:"message"`
}

// ListOptions filters rule entries when listing a rulebook.
type ListOptions struct {
	Rulebook      string
	Status        string // active (default) | history | superseded | expired | wrong | all
	Group         string
	Query         string
	ReviewDueOnly bool
	ExpiringDays  int
	BypassCache   bool
}

// ListResult holds the filtered rulebook entries along with summary counts and budget status.
type ListResult struct {
	Rulebook          Config       `json:"rulebook"`
	Entries           []EntryView  `json:"entries"`
	ActiveCount       int          `json:"active_count"`
	HistoryCount      int          `json:"history_count"`
	ReviewDueCount    int          `json:"review_due_count"`
	ExpiringSoonCount int          `json:"expiring_soon_count"`
	Budget            BudgetReport `json:"budget"`
	Revision          int          `json:"revision"`
	RenderedSHA256    string       `json:"rendered_sha256"`
}

// RenderOptions controls deterministic Markdown rendering.
type RenderOptions struct {
	Revision       int
	Now            time.Time
	IncludeHistory bool
	UpdatedAt      time.Time // optional; omitted when zero for strict byte-deterministic output
}

// RenderResult holds rendered active/history Markdown, SHA-256 digests, and per-section/global counts.
type RenderResult struct {
	Rulebook        string         `json:"rulebook"`
	Title           string         `json:"title"`
	Revision        int            `json:"revision"`
	ActiveMarkdown  string         `json:"active_markdown"`
	HistoryMarkdown string         `json:"history_markdown,omitempty"`
	ActiveSHA256    string         `json:"active_sha256"`
	HistorySHA256   string         `json:"history_sha256,omitempty"`
	ActiveCount     int            `json:"active_count"`
	HistoryCount    int            `json:"history_count"`
	Lines           int            `json:"lines"`
	MaxLines        int            `json:"max_lines"`
	Bytes           int            `json:"bytes"`
	MaxBytes        int            `json:"max_bytes"`
	SectionLines    map[string]int `json:"section_lines,omitempty"`
	SectionBytes    map[string]int `json:"section_bytes,omitempty"`
	WithinBudget    bool           `json:"within_budget"`
	Summary         string         `json:"summary"`
}

// ImportSpec is the generic JSON schema accepted by rulebook-import.
type ImportSpec struct {
	Rulebook string       `json:"rulebook,omitempty"`
	Config   *Config      `json:"config,omitempty"`
	Items    []ImportItem `json:"items"`
}

// ImportItem is one rule entry inside an ImportSpec batch.
type ImportItem struct {
	Key            string `json:"key,omitempty"`
	Group          string `json:"group,omitempty"`
	Text           string `json:"text"`
	CompactText    string `json:"compact_text,omitempty"`
	Priority       int    `json:"priority,omitempty"`
	Quote          string `json:"quote,omitempty"`
	ProvenanceNote string `json:"provenance_note,omitempty"`
	ExpiresAt      string `json:"expires_at,omitempty"`
	ReviewBy       string `json:"review_by,omitempty"`
	UntilCondition string `json:"until_condition,omitempty"`
	ExtID          string `json:"ext_id,omitempty"`
	SupersedeNote  string `json:"supersede_note,omitempty"`
}

// ImportOptions controls batch rulebook import execution.
type ImportOptions struct {
	Rulebook        string
	DryRun          bool
	SkipLLM         bool
	OwnerUIToken    string
	CallerSession   string
	SectionMaxLines map[string]int
	SectionMaxBytes map[string]int
}

// ImportItemResult records the outcome of a single imported rule.
type ImportItemResult struct {
	Index      int    `json:"index"`
	Key        string `json:"key"`
	Group      string `json:"group"`
	Action     string `json:"action"`
	EntryID    string `json:"entry_id,omitempty"`
	Supersedes string `json:"supersedes,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ImportReport summarizes a batch rulebook import (both -dry and -apply).
type ImportReport struct {
	Rulebook   string             `json:"rulebook"`
	DryRun     bool               `json:"dry_run"`
	Total      int                `json:"total"`
	Created    int                `json:"created"`
	Superseded int                `json:"superseded"`
	Skipped    int                `json:"skipped"`
	Failed     int                `json:"failed"`
	Items      []ImportItemResult `json:"items"`
	Budget     BudgetReport       `json:"budget"`
	Render     RenderResult       `json:"render"`
}

var (
	slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]{0,79}$`)
	keyPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,79}$`)
)

// ValidSlug reports whether s is a valid generic rulebook slug.
func ValidSlug(s string) bool {
	return slugPattern.MatchString(strings.TrimSpace(s))
}

// ValidKey reports whether s is a valid rulebook-scoped stable key.
func ValidKey(s string) bool {
	return keyPattern.MatchString(strings.TrimSpace(s))
}

// ParseExpiry parses either RFC 3339 or YYYY-MM-DD (interpreted as 23:59:59 in loc).
func ParseExpiry(raw string, loc *time.Location) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if loc == nil {
		loc = time.UTC
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return &t, nil
	}
	if d, err := time.ParseInLocation(time.DateOnly, raw, loc); err == nil {
		end := time.Date(d.Year(), d.Month(), d.Day(), 23, 59, 59, 0, loc)
		return &end, nil
	}
	return nil, fmt.Errorf("%w: expires_at %q must be RFC 3339 or YYYY-MM-DD", ErrInvalidInput, raw)
}

// ValidateReviewBy checks that review_by is empty or YYYY-MM-DD.
func ValidateReviewBy(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if _, err := time.Parse(time.DateOnly, raw); err != nil {
		return "", fmt.Errorf("%w: review_by %q must be YYYY-MM-DD", ErrInvalidInput, raw)
	}
	return raw, nil
}
