package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Domain errors returned by the store, proposer, and executor.
var (
	ErrNotFound          = errors.New("proposal not found")
	ErrBadID             = errors.New("invalid proposal id")
	ErrBadDecisionID     = errors.New("decision_id is required")
	ErrHighRiskRejected  = errors.New("high risk proposals are not allowed in quickpick")
	ErrCategoryCooldown  = errors.New("category is currently in cooldown")
	ErrDuplicateProposal = errors.New("duplicate active proposal")
	ErrDeckFull          = errors.New("quickpick deck is full with higher-priority proposals")
	ErrExpired           = errors.New("proposal has expired")
	ErrInvalidTransition = errors.New("invalid proposal state transition")
	ErrAlreadyExecuting  = errors.New("the undo window has closed")
	ErrValidation        = errors.New("invalid proposal payload")
)

// ProposalID is a named identifier minted by Store (e.g. "qp_000001").
type ProposalID string

func ParseProposalID(raw string) (ProposalID, error) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "qp_") || len(s) < 4 || len(s) > 64 {
		return "", ErrBadID
	}
	for _, r := range s[3:] {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return "", ErrBadID
		}
	}
	return ProposalID(s), nil
}

func (id ProposalID) String() string { return string(id) }

// DecisionID is a client-supplied idempotency key for a decision.
type DecisionID string

func ParseDecisionID(raw string) (DecisionID, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 128 {
		return "", ErrBadDecisionID
	}
	return DecisionID(s), nil
}

func (id DecisionID) String() string { return string(id) }

// ProposalStatus is a closed set of lifecycle states.
type ProposalStatus string

const (
	StatusPending  ProposalStatus = "pending"
	StatusUndoWait ProposalStatus = "undo_wait"
	StatusQueued   ProposalStatus = "queued"
	StatusRunning  ProposalStatus = "running"
	StatusDone     ProposalStatus = "done"
	StatusFailed   ProposalStatus = "failed"
	StatusDeferred ProposalStatus = "deferred"
	StatusRejected ProposalStatus = "rejected"
	StatusExpired  ProposalStatus = "expired"
)

func ParseProposalStatus(raw string) (ProposalStatus, error) {
	switch ProposalStatus(raw) {
	case StatusPending, StatusUndoWait, StatusQueued, StatusRunning,
		StatusDone, StatusFailed, StatusDeferred, StatusRejected, StatusExpired:
		return ProposalStatus(raw), nil
	default:
		return "", fmt.Errorf("%w: unknown status %q", ErrValidation, raw)
	}
}

func (s *ProposalStatus) UnmarshalJSON(b []byte) error {
	var raw string
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	v, err := ParseProposalStatus(raw)
	if err != nil {
		return err
	}
	*s = v
	return nil
}

// Decision is a closed set of the three quick-pick user actions.
type Decision string

const (
	DecisionApprove Decision = "approve"
	DecisionReject  Decision = "reject"
	DecisionDefer   Decision = "defer"
)

func ParseDecision(raw string) (Decision, error) {
	switch Decision(raw) {
	case DecisionApprove, DecisionReject, DecisionDefer:
		return Decision(raw), nil
	default:
		return "", fmt.Errorf("%w: unknown decision %q", ErrValidation, raw)
	}
}

func (d *Decision) UnmarshalJSON(b []byte) error {
	var raw string
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	v, err := ParseDecision(raw)
	if err != nil {
		return err
	}
	*d = v
	return nil
}

// RiskLevel is a closed set of proposal risk tiers.
// High risk is explicitly parsed so it can be rejected with ErrHighRiskRejected.
type RiskLevel string

const (
	RiskMinimal RiskLevel = "minimal"
	RiskLow     RiskLevel = "low"
	RiskMedium  RiskLevel = "medium"
	RiskHigh    RiskLevel = "high"
)

func ParseRiskLevel(raw string) (RiskLevel, error) {
	switch RiskLevel(raw) {
	case RiskMinimal, RiskLow, RiskMedium, RiskHigh:
		return RiskLevel(raw), nil
	default:
		return "", fmt.Errorf("%w: unknown risk_level %q", ErrValidation, raw)
	}
}

func (r *RiskLevel) UnmarshalJSON(b []byte) error {
	var raw string
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	v, err := ParseRiskLevel(raw)
	if err != nil {
		return err
	}
	*r = v
	return nil
}

// Category is a closed set of proposal domains.
type Category string

const (
	CategoryCodeGuard   Category = "code_guard"
	CategoryCalendar    Category = "calendar"
	CategoryInboxReply  Category = "inbox_reply"
	CategoryAgentResume Category = "agent_resume"
	CategoryCleanup     Category = "cleanup"
	CategoryFocus       Category = "focus"
	CategoryOpportunity Category = "opportunity"
)

var AllCategories = []Category{
	CategoryCodeGuard,
	CategoryCalendar,
	CategoryInboxReply,
	CategoryAgentResume,
	CategoryCleanup,
	CategoryFocus,
	CategoryOpportunity,
}

func ParseCategory(raw string) (Category, error) {
	switch Category(raw) {
	case CategoryCodeGuard, CategoryCalendar, CategoryInboxReply,
		CategoryAgentResume, CategoryCleanup, CategoryFocus, CategoryOpportunity:
		return Category(raw), nil
	default:
		return "", fmt.Errorf("%w: unknown category %q", ErrValidation, raw)
	}
}

func (c *Category) UnmarshalJSON(b []byte) error {
	var raw string
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	v, err := ParseCategory(raw)
	if err != nil {
		return err
	}
	*c = v
	return nil
}

// ExecParam is a typed key/value pair for ExecSpec parameters (avoiding untyped maps).
type ExecParam struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// ExecSpec describes the proposed action. It confers no permission to run it.
type ExecSpec struct {
	Tool      string      `json:"tool"`
	Target    string      `json:"target,omitempty"`
	Params    []ExecParam `json:"params,omitempty"`
	SendID    string      `json:"send_id,omitempty"`
	ExpiresAt *time.Time  `json:"expires_at,omitempty"`
}

// TasteSnapshot stores the previous category taste values so Undo can roll back cleanly.
type TasteSnapshot struct {
	ConsecutiveSkips int        `json:"consecutive_skips"`
	CooldownUntil    *time.Time `json:"cooldown_until,omitempty"`
}

// Proposal is a single proactive quick-pick card.
type Proposal struct {
	ID            ProposalID     `json:"id"`
	DedupeKey     string         `json:"dedupe_key,omitempty"`
	Category      Category       `json:"category"`
	TriggerReason string         `json:"trigger_reason"`
	Title         string         `json:"title"`
	Subtitle      string         `json:"subtitle,omitempty"`
	Actions       []string       `json:"actions"`
	Evidence      string         `json:"evidence,omitempty"`
	RiskLevel     RiskLevel      `json:"risk_level"`
	Confidence    int            `json:"confidence"`
	SavedMins     int            `json:"saved_mins"`
	ExecSpec      ExecSpec       `json:"exec_spec"`
	Status        ProposalStatus `json:"status"`
	Decision      Decision       `json:"decision,omitempty"`
	DecisionID    DecisionID     `json:"decision_id,omitempty"`
	Note          string         `json:"note,omitempty"`
	ResultSummary string         `json:"result_summary,omitempty"`
	ErrorMessage  string         `json:"error_message,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	ExpiresAt     *time.Time     `json:"expires_at,omitempty"`
	UndoUntil     *time.Time     `json:"undo_until,omitempty"`
	PriorTaste    *TasteSnapshot `json:"prior_taste,omitempty"`
}

func (p Proposal) Clone() Proposal {
	cp := p
	if cp.Decision == "" {
		cp.DecisionID = ""
	}
	if p.Actions != nil {
		cp.Actions = append([]string(nil), p.Actions...)
	}
	if p.ExecSpec.Params != nil {
		cp.ExecSpec.Params = append([]ExecParam(nil), p.ExecSpec.Params...)
	}
	if p.ExecSpec.ExpiresAt != nil {
		t := *p.ExecSpec.ExpiresAt
		cp.ExecSpec.ExpiresAt = &t
	}
	if p.ExpiresAt != nil {
		t := *p.ExpiresAt
		cp.ExpiresAt = &t
	}
	if p.UndoUntil != nil {
		t := *p.UndoUntil
		cp.UndoUntil = &t
	}
	if p.PriorTaste != nil {
		s := *p.PriorTaste
		if s.CooldownUntil != nil {
			t := *s.CooldownUntil
			s.CooldownUntil = &t
		}
		cp.PriorTaste = &s
	}
	return cp
}

// ProposeInput is the validated input for adding a proactive proposal.
type ProposeInput struct {
	DedupeKey     string     `json:"dedupe_key,omitempty"`
	Category      Category   `json:"category"`
	TriggerReason string     `json:"trigger_reason"`
	Title         string     `json:"title"`
	Subtitle      string     `json:"subtitle,omitempty"`
	Actions       []string   `json:"actions"`
	Evidence      string     `json:"evidence,omitempty"`
	RiskLevel     RiskLevel  `json:"risk_level"`
	Confidence    int        `json:"confidence"`
	SavedMins     int        `json:"saved_mins"`
	ExecSpec      ExecSpec   `json:"exec_spec"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	Force         bool       `json:"force,omitempty"`
}

// Validate checks ProposeInput against spec constraints.
func (in *ProposeInput) Validate(now time.Time) error {
	if _, err := ParseCategory(string(in.Category)); err != nil {
		return err
	}
	if _, err := ParseRiskLevel(string(in.RiskLevel)); err != nil {
		return err
	}
	if in.RiskLevel == RiskHigh {
		return ErrHighRiskRejected
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || utf8.RuneCountInString(in.Title) > 64 {
		return fmt.Errorf("%w: title must be 1..64 characters", ErrValidation)
	}
	in.TriggerReason = strings.TrimSpace(in.TriggerReason)
	if in.TriggerReason == "" || utf8.RuneCountInString(in.TriggerReason) > 120 {
		return fmt.Errorf("%w: trigger_reason must be 1..120 characters", ErrValidation)
	}
	if len(in.Actions) < 1 || len(in.Actions) > 2 {
		return fmt.Errorf("%w: actions must contain 1 or 2 preview items", ErrValidation)
	}
	for i, a := range in.Actions {
		a = strings.TrimSpace(a)
		if a == "" {
			return fmt.Errorf("%w: actions[%d] is empty", ErrValidation, i)
		}
		in.Actions[i] = a
	}
	if in.Confidence < 0 || in.Confidence > 100 {
		return fmt.Errorf("%w: confidence must be 0..100", ErrValidation)
	}
	if in.SavedMins < 0 || in.SavedMins > 480 {
		return fmt.Errorf("%w: saved_mins must be 0..480", ErrValidation)
	}
	in.ExecSpec.Tool = strings.TrimSpace(in.ExecSpec.Tool)
	if in.ExecSpec.Tool == "" {
		return fmt.Errorf("%w: exec_spec.tool is required", ErrValidation)
	}
	if in.ExpiresAt == nil && in.ExecSpec.ExpiresAt != nil {
		t := *in.ExecSpec.ExpiresAt
		in.ExpiresAt = &t
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(now) {
		return ErrExpired
	}
	return nil
}

// TasteRecord tracks per-category user preference weights and cooldown state.
type TasteRecord struct {
	Category         Category   `json:"category"`
	Approved         int        `json:"approved"`
	Rejected         int        `json:"rejected"`
	Deferred         int        `json:"deferred"`
	ConsecutiveSkips int        `json:"consecutive_skips"`
	CooldownUntil    *time.Time `json:"cooldown_until,omitempty"`
	Weight           float64    `json:"weight"`
}

func (t TasteRecord) InCooldown(now time.Time) bool {
	return t.CooldownUntil != nil && now.Before(*t.CooldownUntil)
}

func (t *TasteRecord) RecomputeWeight() {
	total := t.Approved + t.Rejected + t.Deferred
	if total == 0 {
		t.Weight = 1.0
		return
	}
	// Laplace-smoothed approval preference in [0.2, 1.5].
	score := (float64(t.Approved) + 0.5*float64(t.Deferred) + 1.0) / (float64(total) + 2.0)
	t.Weight = 0.2 + score*1.3
}

// DeckStats summarizes session and historical outcomes.
type DeckStats struct {
	PendingCount  int `json:"pending_count"`
	ApprovedCount int `json:"approved_count"`
	DeferredCount int `json:"deferred_count"`
	RejectedCount int `json:"rejected_count"`
	SavedMins     int `json:"saved_mins"`
}

// AuditEntry is an append-only audit log record in data_dir/audit.jsonl.
type AuditEntry struct {
	Timestamp  time.Time      `json:"timestamp"`
	Event      string         `json:"event"`
	ProposalID ProposalID     `json:"proposal_id"`
	DecisionID DecisionID     `json:"decision_id,omitempty"`
	Decision   Decision       `json:"decision,omitempty"`
	Status     ProposalStatus `json:"status"`
	Tool       string         `json:"tool,omitempty"`
	SendID     string         `json:"send_id,omitempty"`
	Detail     string         `json:"detail,omitempty"`
}

// Config holds the extension's configuration with defaults applied.
type Config struct {
	UndoWindowSeconds     int  `json:"undo_window_seconds"`
	MaxPending            int  `json:"max_pending"`
	CooldownSkipThreshold int  `json:"cooldown_skip_threshold"`
	CooldownDays          int  `json:"cooldown_days"`
	DigestEnabled         bool `json:"digest_enabled"`
	DigestIntervalMinutes int  `json:"digest_interval_minutes"`
}

func DefaultConfig() Config {
	return Config{
		UndoWindowSeconds:     5,
		MaxPending:            12,
		CooldownSkipThreshold: 3,
		CooldownDays:          7,
		DigestEnabled:         true,
		DigestIntervalMinutes: 360,
	}
}

func (c Config) Normalized() Config {
	d := DefaultConfig()
	if c.UndoWindowSeconds < 0 {
		c.UndoWindowSeconds = d.UndoWindowSeconds
	}
	if c.UndoWindowSeconds > 30 {
		c.UndoWindowSeconds = 30
	}
	if c.MaxPending < 3 {
		c.MaxPending = d.MaxPending
	}
	if c.MaxPending > 50 {
		c.MaxPending = 50
	}
	if c.CooldownSkipThreshold < 1 {
		c.CooldownSkipThreshold = d.CooldownSkipThreshold
	}
	if c.CooldownDays < 1 {
		c.CooldownDays = d.CooldownDays
	}
	if c.DigestIntervalMinutes < 15 {
		c.DigestIntervalMinutes = d.DigestIntervalMinutes
	}
	return c
}
