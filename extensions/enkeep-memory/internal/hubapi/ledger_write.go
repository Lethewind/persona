package hubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
)

// RPC methods and hub scope for managed rulebook access.
//
// assistant.entries.write is declared in persona-extension.json (requires Hub SDK synced from
// nwverse/persona@77592e9cd2 or later). On older hubs without these RPCs, or before the owner
// grants the narrow scope, write/withdraw calls still degrade cleanly to ErrWaitingHub / ErrNoScope.
const (
	RulebooksListMethod  = "assistant.rulebooks.list"
	LedgerWriteMethod    = "assistant.entries.write"
	LedgerWithdrawMethod = "assistant.entries.withdraw"
	LedgerWriteScope     = "assistant.entries.write"
)

// ErrNarrowWriteScope rejects writes or withdrawals outside managed rulebook rule entries (E8 isolation).
var ErrNarrowWriteScope = errors.New("ledger write is restricted to managed rulebook rule entries")

// ErrConflict matches any *ConflictError with errors.Is (HTTP/RPC 409 conflict).
var ErrConflict = errors.New("ledger write conflict")

// ConflictError carries optimistic-lock or active-key conflict details returned by the hub (409 conflict).
type ConflictError struct {
	CurrentHeadID string
	ExistingID    string
	Message       string
}

func (e *ConflictError) Error() string {
	head := e.CurrentHeadID
	if head == "" {
		head = e.ExistingID
	}
	if head != "" {
		if e.Message != "" {
			return fmt.Sprintf("ledger conflict (current_head_id=%s): %s", head, e.Message)
		}
		return fmt.Sprintf("ledger conflict (current_head_id=%s)", head)
	}
	if e.Message != "" {
		return "ledger conflict: " + e.Message
	}
	return ErrConflict.Error()
}

// Unwrap lets callers match *ConflictError with errors.Is(err, ErrConflict).
func (e *ConflictError) Unwrap() error { return ErrConflict }

// RulebookAudience describes who receives a managed rulebook snapshot or view.
type RulebookAudience struct {
	Roles          []string `json:"roles,omitempty"`
	Project        string   `json:"project,omitempty"`
	InjectSnapshot bool     `json:"inject_snapshot,omitempty"`
}

// RulebookWriters describes which roles and UI flows may write to a managed rulebook.
type RulebookWriters struct {
	Roles []string `json:"roles,omitempty"`
	AppUI bool     `json:"app_ui,omitempty"`
}

// RulebookMaterialize describes optional read-only file materialization metadata (no local paths).
type RulebookMaterialize struct {
	Enabled    bool   `json:"enabled,omitempty"`
	MachineID  string `json:"machine_id,omitempty"`
	TargetSlug string `json:"target_slug,omitempty"`
}

// RulebookConfig is a generic managed rulebook definition returned by assistant.rulebooks.list.
type RulebookConfig struct {
	Slug             string              `json:"slug"`
	Title            string              `json:"title"`
	Description      string              `json:"description,omitempty"`
	Groups           []string            `json:"groups,omitempty"`
	MaxLines         int                 `json:"max_lines,omitempty"`
	MaxBytes         int                 `json:"max_bytes,omitempty"`
	SnapshotMaxBytes int                 `json:"snapshot_max_bytes,omitempty"`
	Scope            LedgerScopeOf       `json:"scope,omitempty"`
	Audience         RulebookAudience    `json:"audience,omitempty"`
	Writers          RulebookWriters     `json:"writers,omitempty"`
	HeaderNotice     string              `json:"header_notice,omitempty"`
	Materialize      RulebookMaterialize `json:"materialize,omitempty"`
}

// LedgerWriteRequest is the wire payload for assistant.entries.write.
// Only type=="rule" entries carrying a non-empty rule.rulebook are permitted.
type LedgerWriteRequest struct {
	Entry          LedgerEntry `json:"entry"`
	OwnerUIToken   string      `json:"owner_ui_token,omitempty"`
	CallerSession  string      `json:"caller_session,omitempty"`
	ReplaceIDs     []string    `json:"replace_ids,omitempty"`
	ExpectedHeadID string      `json:"expected_head_id,omitempty"`
	IdempotencyKey string      `json:"idempotency_key,omitempty"`
}

// LedgerWriteResult is the wire answer from assistant.entries.write.
type LedgerWriteResult struct {
	Entry        LedgerEntry `json:"entry"`
	ID           string      `json:"id,omitempty"`
	HeadID       string      `json:"head_id,omitempty"`
	ReplacedIDs  []string    `json:"replaced_ids,omitempty"`
	Deduplicated bool        `json:"deduplicated,omitempty"`
}

// LedgerWithdrawRequest is the wire payload for assistant.entries.withdraw.
// Rulebook, TargetType, and TargetEntry are client-side narrow-scope guards (not sent on the wire).
type LedgerWithdrawRequest struct {
	ID             string       `json:"id"`
	Status         string       `json:"status"` // "superseded" | "wrong"
	Reason         string       `json:"reason"`
	OwnerUIToken   string       `json:"owner_ui_token,omitempty"`
	CallerSession  string       `json:"caller_session,omitempty"`
	ExpectedHeadID string       `json:"expected_head_id,omitempty"`
	IdempotencyKey string       `json:"idempotency_key,omitempty"`
	Rulebook       string       `json:"-"`
	TargetType     string       `json:"-"`
	TargetEntry    *LedgerEntry `json:"-"`
}

// LedgerWithdrawResult is the wire answer from assistant.entries.withdraw.
type LedgerWithdrawResult struct {
	Entry  LedgerEntry `json:"entry"`
	ID     string      `json:"id,omitempty"`
	HeadID string      `json:"head_id,omitempty"`
}

// RulebookClient is the Hub RPC surface for managed rulebook operations.
type RulebookClient interface {
	Rulebooks(ctx context.Context) ([]RulebookConfig, error)
	LedgerRaw(ctx context.Context, q LedgerQuery) ([]LedgerEntry, error)
	WriteEntry(ctx context.Context, req LedgerWriteRequest) (LedgerWriteResult, error)
	WithdrawEntry(ctx context.Context, req LedgerWithdrawRequest) (LedgerWithdrawResult, error)
}

// Rulebooks lists enabled managed rulebook configurations via assistant.rulebooks.list (scope: assistant.entries.read).
func (h *HTTP) Rulebooks(ctx context.Context) ([]RulebookConfig, error) {
	if h == nil || h.Call == nil {
		return nil, &WaitingHub{Change: "I6"}
	}
	var r struct {
		Rulebooks []RulebookConfig `json:"rulebooks"`
	}
	if err := h.Call(ctx, RulebooksListMethod, map[string]any{}, &r); err != nil {
		return nil, ledgerWriteErr(err, "I6", LedgerScope)
	}
	return r.Rulebooks, nil
}

// LedgerRaw pages assistant.entries.list up to ledgerMost, dropping only test probes while preserving
// active, superseded, expired, and wrong entries for rulebook views and history chains.
func (h *HTTP) LedgerRaw(ctx context.Context, q LedgerQuery) ([]LedgerEntry, error) {
	if h == nil || h.Call == nil {
		return nil, &WaitingHub{Change: "I1"}
	}
	var all []LedgerEntry
	after := ""
	for len(all) < ledgerMost {
		params := map[string]any{"limit": ledgerPage}
		if q.By != "" {
			params["by"] = q.By
		}
		if q.Status != "" {
			params["status"] = q.Status
		}
		if q.Tag != "" {
			params["tag"] = q.Tag
		}
		if q.Type != "" {
			params["type"] = q.Type
		}
		if after != "" {
			params["after"] = after
		}
		var r struct {
			Entries []LedgerEntry `json:"entries"`
			After   string        `json:"after"`
			HasMore bool          `json:"has_more"`
		}
		if err := h.Call(ctx, LedgerMethod, params, &r); err != nil {
			return nil, ledgerErr(err)
		}
		all = append(all, r.Entries...)
		if !r.HasMore || r.After == "" || len(r.Entries) == 0 {
			break
		}
		after = r.After
	}
	return ledgerMarkReplaced(all), nil
}

// ledgerMarkReplaced drops probes and marks superseded entries whose non-wrong successor is present,
// while preserving superseded, expired, and wrong entries intact.
func ledgerMarkReplaced(all []LedgerEntry) []LedgerEntry {
	out := make([]LedgerEntry, 0, len(all))
	replaced := map[string]bool{}
	for _, e := range all {
		if e.Probe() {
			continue
		}
		if e.Supersedes != "" && e.Status != "wrong" {
			replaced[e.Supersedes] = true
		}
		out = append(out, e)
	}
	for i := range out {
		if replaced[out[i].ID] {
			out[i].replaced = true
		}
	}
	return out
}

// WriteEntry writes a managed rulebook entry via assistant.entries.write (scope: assistant.entries.write).
// Enforces the narrow scope client-side: only type=="rule" with non-empty rule.rulebook is permitted.
func (h *HTTP) WriteEntry(ctx context.Context, req LedgerWriteRequest) (LedgerWriteResult, error) {
	if h == nil || h.Call == nil {
		return LedgerWriteResult{}, &WaitingHub{Change: "I6"}
	}
	prepared, err := prepareRuleWrite(req)
	if err != nil {
		return LedgerWriteResult{}, err
	}
	var res LedgerWriteResult
	if err := h.Call(ctx, LedgerWriteMethod, prepared, &res); err != nil {
		return LedgerWriteResult{}, ledgerWriteErr(err, "I6", LedgerWriteScope)
	}
	if res.ID == "" {
		res.ID = res.Entry.ID
	}
	if res.Entry.ID == "" {
		res.Entry.ID = res.ID
	}
	if res.HeadID == "" {
		res.HeadID = res.ID
	}
	return res, nil
}

// WithdrawEntry retires or marks wrong an active managed rulebook rule via assistant.entries.withdraw.
// Enforces the narrow scope client-side: only managed rulebook rule entries (non-empty rulebook tag/field) are permitted.
func (h *HTTP) WithdrawEntry(ctx context.Context, req LedgerWithdrawRequest) (LedgerWithdrawResult, error) {
	if h == nil || h.Call == nil {
		return LedgerWithdrawResult{}, &WaitingHub{Change: "I6"}
	}
	prepared, err := prepareRuleWithdraw(req)
	if err != nil {
		return LedgerWithdrawResult{}, err
	}
	var res LedgerWithdrawResult
	if err := h.Call(ctx, LedgerWithdrawMethod, prepared, &res); err != nil {
		return LedgerWithdrawResult{}, ledgerWriteErr(err, "I6", LedgerWriteScope)
	}
	if res.ID == "" {
		res.ID = res.Entry.ID
	}
	if res.Entry.ID == "" {
		res.Entry.ID = res.ID
	}
	if res.HeadID == "" {
		res.HeadID = res.ID
	}
	return res, nil
}

func prepareRuleWrite(req LedgerWriteRequest) (LedgerWriteRequest, error) {
	e := req.Entry
	e.Type = strings.TrimSpace(e.Type)
	e.Text = strings.TrimSpace(e.Text)
	if e.Type != "rule" {
		return LedgerWriteRequest{}, fmt.Errorf("%w: entry type %q must be \"rule\"", ErrNarrowWriteScope, e.Type)
	}
	if e.Rule == nil || strings.TrimSpace(e.Rule.Rulebook) == "" {
		return LedgerWriteRequest{}, fmt.Errorf("%w: rule.rulebook is required", ErrNarrowWriteScope)
	}
	if e.Text == "" {
		return LedgerWriteRequest{}, errors.New("ledger write: entry text is required")
	}
	ruleCopy := *e.Rule
	ruleCopy.Rulebook = strings.TrimSpace(ruleCopy.Rulebook)
	ruleCopy.Key = strings.TrimSpace(ruleCopy.Key)
	ruleCopy.Group = strings.TrimSpace(ruleCopy.Group)
	e.Rule = &ruleCopy

	rbTag := RulebookTagPrefix + ruleCopy.Rulebook
	tags := slices.Clone(e.Tags)
	if !slices.Contains(tags, rbTag) {
		tags = append(tags, rbTag)
	}
	e.Tags = tags
	if e.RelayedVia == nil {
		e.RelayedVia = []string{}
	}
	if e.Category == nil {
		e.Category = []string{}
	}
	if e.Scope.Executor == "" {
		e.Scope.Executor = "assistant"
	}
	if e.Scope.Machine == nil {
		e.Scope.Machine = []string{}
	}
	if e.Scope.Project == nil {
		e.Scope.Project = []string{}
	}
	if e.Trust == "" {
		e.Trust = "agent"
	}
	if e.By == "" {
		e.By = "enkeep"
	}
	if e.Status == "" {
		e.Status = "active"
	}
	out := req
	out.Entry = e
	out.ExpectedHeadID = strings.TrimSpace(out.ExpectedHeadID)
	out.IdempotencyKey = strings.TrimSpace(out.IdempotencyKey)
	out.OwnerUIToken = strings.TrimSpace(out.OwnerUIToken)
	out.CallerSession = strings.TrimSpace(out.CallerSession)
	if len(req.ReplaceIDs) > 0 {
		out.ReplaceIDs = make([]string, 0, len(req.ReplaceIDs))
		for _, id := range req.ReplaceIDs {
			id = strings.TrimSpace(id)
			if id != "" && !slices.Contains(out.ReplaceIDs, id) {
				out.ReplaceIDs = append(out.ReplaceIDs, id)
			}
		}
	}
	return out, nil
}

func prepareRuleWithdraw(req LedgerWithdrawRequest) (LedgerWithdrawRequest, error) {
	id := strings.TrimSpace(req.ID)
	if id == "" {
		return LedgerWithdrawRequest{}, errors.New("ledger withdraw: entry id is required")
	}
	status := strings.TrimSpace(req.Status)
	if status != "superseded" && status != "wrong" {
		return LedgerWithdrawRequest{}, fmt.Errorf("ledger withdraw: status %q must be \"superseded\" or \"wrong\"", status)
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		return LedgerWithdrawRequest{}, errors.New("ledger withdraw: reason is required")
	}
	rb := strings.TrimSpace(req.Rulebook)
	if req.TargetEntry != nil {
		if strings.TrimSpace(req.TargetEntry.Type) != "rule" {
			return LedgerWithdrawRequest{}, fmt.Errorf("%w: withdraw target type %q must be \"rule\"", ErrNarrowWriteScope, req.TargetEntry.Type)
		}
		targetSlug := req.TargetEntry.RulebookSlug()
		if targetSlug == "" || (!req.TargetEntry.HasRulebookTag() && (req.TargetEntry.Rule == nil || strings.TrimSpace(req.TargetEntry.Rule.Rulebook) == "")) {
			return LedgerWithdrawRequest{}, fmt.Errorf("%w: withdraw target must carry a non-empty rulebook tag or rule.rulebook", ErrNarrowWriteScope)
		}
		if rb != "" && rb != targetSlug {
			return LedgerWithdrawRequest{}, fmt.Errorf("%w: withdraw target rulebook %q does not match %q", ErrNarrowWriteScope, targetSlug, rb)
		}
	} else {
		if rb == "" {
			return LedgerWithdrawRequest{}, fmt.Errorf("%w: rulebook is required to withdraw a rule entry", ErrNarrowWriteScope)
		}
		if tt := strings.TrimSpace(req.TargetType); tt != "" && tt != "rule" {
			return LedgerWithdrawRequest{}, fmt.Errorf("%w: withdraw target type %q must be \"rule\"", ErrNarrowWriteScope, tt)
		}
	}
	out := req
	out.ID = id
	out.Status = status
	out.Reason = reason
	out.ExpectedHeadID = strings.TrimSpace(out.ExpectedHeadID)
	out.IdempotencyKey = strings.TrimSpace(out.IdempotencyKey)
	out.OwnerUIToken = strings.TrimSpace(out.OwnerUIToken)
	out.CallerSession = strings.TrimSpace(out.CallerSession)
	return out, nil
}

// ledgerWriteErr maps hub RPC errors for rulebook list/write/withdraw into ErrWaitingHub, ErrNoScope (*LedgerDenied),
// or *ConflictError (409 conflict carrying current_head_id).
func ledgerWriteErr(err error, change, defaultScope string) error {
	if err == nil {
		return nil
	}
	var coded *ext.Error
	code, scope, msg := "", defaultScope, err.Error()
	hasScope := false
	var data json.RawMessage
	if errors.As(err, &coded) {
		code = strings.ToLower(strings.TrimSpace(coded.Code))
		msg = coded.Message
		data = coded.Data
		var d struct {
			Scope string `json:"scope"`
		}
		if len(data) > 0 && json.Unmarshal(data, &d) == nil && d.Scope != "" {
			scope = d.Scope
			hasScope = true
		}
	} else {
		lower := strings.ToLower(msg)
		for _, c := range []string{"unknown_method", "method_not_found", "unsupported", "permission_denied", "forbidden", "conflict", "409"} {
			if strings.Contains(lower, c) {
				code = c
				break
			}
		}
	}
	switch code {
	case "unknown_method", "method_not_found", "unsupported":
		return &WaitingHub{Change: change}
	case "permission_denied", "forbidden":
		// When the hub answers permission_denied with an explicit {scope} payload (or no detail),
		// classify it as a missing hub scope grant (ErrNoScope). When the hub returns permission_denied
		// without a scope payload and with a specific message (e.g. caller conversation role is not
		// in rulebook writers.roles or rulebook is not configured in assistant.rulebooks), preserve the
		// hub's error verbatim so callers do not misreport a missing extension grant.
		if coded != nil && !hasScope && strings.TrimSpace(msg) != "" {
			return err
		}
		return &LedgerDenied{Scope: scope}
	case "conflict", "409", "entry_superseded", "already_superseded":
		ce := &ConflictError{Message: msg}
		if len(data) > 0 {
			var d struct {
				CurrentHeadID string `json:"current_head_id"`
				HeadID        string `json:"head_id"`
				ExistingID    string `json:"existing_id"`
				SuccessorID   string `json:"successor_id"`
				EntryID       string `json:"entry_id"`
			}
			if json.Unmarshal(data, &d) == nil {
				ce.CurrentHeadID = firstNonEmpty(d.CurrentHeadID, d.HeadID, d.SuccessorID, d.ExistingID, d.EntryID)
				ce.ExistingID = firstNonEmpty(d.ExistingID, d.EntryID, d.SuccessorID)
			}
		}
		return ce
	}
	return err
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

var _ RulebookClient = (*HTTP)(nil)
