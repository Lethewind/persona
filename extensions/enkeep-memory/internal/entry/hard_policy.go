package entry

import (
	"encoding/json"
	"strings"
	"time"
)

// IsConfirmedHardLedger is the shared predicate for explicit user or confirmed-seed
// authority on a hard ledger rule. The confirmation branches deliberately use exact,
// untrimmed, case-sensitive values so callers do not silently widen the existing
// definition of confirmation. The status gate itself is also exact.
//
// This mirrors the ledger's user/seed confirmation rule and adds only the hard-status
// requirement. In particular, a hypothesis seed is never confirmed here, even when it
// carries a wording edit or another confirmation-like field.
func IsConfirmedHardLedger(status, origin, confirmedBy, hardReason string, userEdited bool) bool {
	if status != LedgerStatusHard {
		return false
	}
	if origin == "seed_hypothesis" {
		return false
	}
	if userEdited || origin == "user_authored" || origin == "seed_confirmed" {
		return true
	}
	if confirmedBy == "user" || confirmedBy == "seed" {
		return true
	}
	return hardReason == "user_confirmed" || hardReason == "seed_hard"
}

// IsAutoHardLedger reports whether a rule is hard without explicit user or confirmed-seed
// authority. Non-hard statuses are never automatic hard rules.
func IsAutoHardLedger(status, origin, confirmedBy, hardReason string, userEdited bool) bool {
	if status != LedgerStatusHard {
		return false
	}
	return !IsConfirmedHardLedger(status, origin, confirmedBy, hardReason, userEdited)
}

// IsConfirmedHard reports whether the projected item is a hard rule with explicit
// user or confirmed-seed authority. ConfirmedBy is declared for a follow-up projection
// change; when it is empty, Origin, HardReason, and UserEdited still participate.
func (r ResidentLedgerItem) IsConfirmedHard() bool {
	return IsConfirmedHardLedger(r.Status, r.Origin, r.ConfirmedBy, r.HardReason, r.UserEdited)
}

// IsAutoHard reports whether the projected item is a hard rule without explicit
// user or confirmed-seed authority.
func (r ResidentLedgerItem) IsAutoHard() bool {
	return IsAutoHardLedger(r.Status, r.Origin, r.ConfirmedBy, r.HardReason, r.UserEdited)
}

// TombstoneBlocksConfirmedHard applies the consumer-side tombstone rule: a confirmed-hard
// rule is blocked only by an explicit rule-page retirement targeting that same rule ID.
func TombstoneBlocksConfirmedHard(ts LineageTombstone, ruleID string) bool {
	rid := strings.TrimSpace(ruleID)
	if rid == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(ts.MarkedBy), "ledger_retire") &&
		strings.TrimSpace(ts.LedgerRef) == rid
}

// HardAuditEvent is a strictly text-free audit payload. Do not add wording, quote,
// summary, title, preview, or other free-form content fields. Layer, Op, From, To,
// and Reason carry enum/code values only; ID and CoveredBy carry identifiers only.
type HardAuditEvent struct {
	TS         string `json:"ts"`
	Layer      string `json:"layer"`
	ID         string `json:"id"`
	Op         string `json:"op"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	HardBefore bool   `json:"hard_before"`
	HardAfter  bool   `json:"hard_after"`
	Reason     string `json:"reason,omitempty"`
	CoveredBy  string `json:"covered_by,omitempty"`
}

// HardAuditLogPrefix prefixes every formatted hard-policy audit line.
const HardAuditLogPrefix = "enkeep-memory: audit: "

// FormatHardAuditLog renders one deterministic JSON audit line with the shared prefix.
// A missing timestamp is filled with the current UTC time.
func FormatHardAuditLog(ev HardAuditEvent) string {
	if strings.TrimSpace(ev.TS) == "" {
		ev.TS = time.Now().UTC().Format(time.RFC3339)
	}
	b, _ := json.Marshal(ev)
	return HardAuditLogPrefix + string(b)
}
