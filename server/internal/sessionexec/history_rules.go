// sessions.history and sessions.exists pure rules: the request parameter shape
// and source allow-list, the answer finalization (runtime/agent naming and
// title normalization) and the fresh-inventory existence predicate. The node
// owns the source scans, runtime calls and inventory cache; these functions
// hold the shared product invariants every history source and the probe
// inventory must agree on.
//
//persona:layer application
package sessionexec

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/transcript"
)

// History source names the node itself scans. The hub relays these unchanged.
const (
	HistorySourceTraex  = "traex"
	HistorySourceOmp    = "omp"
	HistorySourceCursor = "cursor"
)

// HistoryParams is sessions.history's raw request (sessions.history). The
// Assistant flag selects the assistant-conversation window behind
// assistant.conversations.
type historyParams struct {
	Since   string `json:"since"`
	Until   string `json:"until"`
	Cursor  string `json:"cursor"`
	Limit   int    `json:"limit"`
	Source  string `json:"source"`
	Runtime string `json:"runtime"`
	// Assistant selects the assistant-conversation history window.
	Assistant bool `json:"assistant"`
}

// HistoryParams is the cross-package alias of the request record.
type HistoryParams = historyParams

// ParseHistoryParams decodes the raw JSON request. A malformed body is a
// wire error; an empty body yields the zero params the query parser rejects.
func ParseHistoryParams(raw json.RawMessage) (HistoryParams, error) {
	var p HistoryParams
	if len(raw) > 0 && json.Unmarshal(raw, &p) != nil {
		return HistoryParams{}, errors.New("sessions.history: malformed params")
	}
	return p, nil
}

// ValidHistorySource reports whether source is one of the built-in or
// runtime-backed sources sessions.history accepts.
func ValidHistorySource(source string) bool {
	switch source {
	case "", historywire.SourceClaude, historywire.SourceCodex, historywire.SourceRuntime,
		HistorySourceTraex, HistorySourceOmp, HistorySourceCursor:
		return true
	}
	return false
}

// UnknownHistorySourceError builds the unknown-source wire error.
func UnknownHistorySourceError(source string) error {
	return errors.Join(historywire.ErrInvalid, errors.New("unknown source "+source))
}

// FinalizeHistoryAnswer applies the two answer-wide invariants after merging
// every source: every row names its runtime agent (falling back to the source),
// and titles carry the live list's bounded rendering. It mutates the answer in
// place and returns it for chaining.
func FinalizeHistoryAnswer(ans historywire.Answer) historywire.Answer {
	for i := range ans.Rows {
		r := &ans.Rows[i]
		if r.Session.Agent == "" {
			if r.Runtime != "" {
				r.Session.Agent = r.Runtime
			} else {
				r.Session.Agent = r.Source
			}
		}
		r.Session.Title = transcript.ListTitle(r.Session.Title)
	}
	return ans
}

// FinalizeAssistantHistoryAnswer applies only the title invariant to the
// assistant window (its rows already carry an explicit agent).
func FinalizeAssistantHistoryAnswer(ans historywire.Answer) historywire.Answer {
	for i := range ans.Rows {
		ans.Rows[i].Session.Title = transcript.ListTitle(ans.Rows[i].Session.Title)
	}
	return ans
}

// SessionProbeInventoryMaxAge bounds how long a completed node inventory can
// answer sessions.exists. The normal publisher refreshes it every second; a
// missing or stale inventory is uncertain, never proof of absence.
const SessionProbeInventoryMaxAge = 5 * time.Second

// FreshProbeInventory reports whether an inventory stamped at at is recent
// enough to answer existence.
func FreshProbeInventory(at, now time.Time) bool {
	return !at.IsZero() && now.Sub(at) <= SessionProbeInventoryMaxAge
}

// InventoryContains reports whether id names any row's primary id or alias,
// using the same alias contract as sessions.list.
func InventoryContains(list []proto.Session, id string) bool {
	for _, row := range list {
		if proto.SessionNamesID(row, id) {
			return true
		}
	}
	return false
}
