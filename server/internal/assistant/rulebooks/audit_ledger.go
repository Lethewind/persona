package rulebooks

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	auditKey    = "assistant.rulebook_audits"
	retention   = 35 * 24 * time.Hour
	maxSamples  = 35 * 24 * 4
	maxFindings = 5
)

type auditStore interface {
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

type auditTarget struct {
	Machine   string `json:"machine,omitempty"`
	Session   string `json:"session,omitempty"`
	Direction string `json:"direction,omitempty"`
}

type finding struct {
	RuleID  assistantwire.LedgerEntryID `json:"rule_id,omitempty"`
	Summary string                      `json:"summary,omitempty"`
}

type sample struct {
	Target   auditTarget `json:"target,omitempty"`
	Message  string      `json:"message,omitempty"`
	At       int64       `json:"at,omitempty"`
	Verdict  string      `json:"verdict,omitempty"`
	Findings []finding   `json:"findings,omitempty"`
	Reminded int64       `json:"reminded,omitempty"`
}

type violationCount struct {
	Target auditTarget                 `json:"target,omitempty"`
	RuleID assistantwire.LedgerEntryID `json:"rule_id,omitempty"`
	Count  int                         `json:"count,omitempty"`
}

// Keep the cursor, deduplication keys, counts and reminder receipts in one atomic setting.
// Replies never enter storage. A compliant sample also consumes its message key.
type auditLedger struct {
	Revision int64            `json:"revision,omitempty"`
	Last     int64            `json:"last,omitempty"`
	Cursor   string           `json:"cursor,omitempty"`
	Samples  []sample         `json:"samples,omitempty"`
	Counts   []violationCount `json:"counts,omitempty"`
}

func (l *auditLedger) trim(now time.Time) {
	cutoff := now.Add(-retention).Unix()
	l.Samples = slices.DeleteFunc(l.Samples, func(s sample) bool { return s.At <= cutoff })
	if len(l.Samples) > maxSamples {
		l.Samples = l.Samples[len(l.Samples)-maxSamples:]
	}
	// Rebuild in insertion order so eviction cannot leave stale totals or unbounded keys.
	l.Counts = nil
	index := make(map[auditTarget]map[assistantwire.LedgerEntryID]int)
	for _, s := range l.Samples {
		if index[s.Target] == nil {
			index[s.Target] = map[assistantwire.LedgerEntryID]int{}
		}
		for _, f := range s.Findings {
			i, ok := index[s.Target][f.RuleID]
			if !ok {
				i = len(l.Counts)
				index[s.Target][f.RuleID] = i
				l.Counts = append(l.Counts, violationCount{Target: s.Target, RuleID: f.RuleID})
			}
			l.Counts[i].Count++
		}
	}
}

func (l *auditLedger) seen(message string) bool {
	return slices.ContainsFunc(l.Samples, func(s sample) bool { return s.Message == message })
}

// edit runs only pure ledger transitions inside UpdateSetting. Publish the immutable
// snapshot after commit. Concurrent readers still claim receipts against durable state.
func (a *advisor) edit(ctx context.Context, store auditStore, now time.Time, change func(*auditLedger) bool) error {
	var state auditLedger
	_, err := store.UpdateSetting(ctx, auditKey, func(raw json.RawMessage) (json.RawMessage, error) {
		state = auditLedger{}
		if len(raw) != 0 {
			if err := json.Unmarshal(raw, &state); err != nil {
				return nil, err
			}
		}
		if !change(&state) {
			return nil, nil
		}
		state.trim(now)
		state.Revision++
		return json.Marshal(state)
	})
	if err == nil {
		a.publish(&state)
	}
	return err
}

// A cold read can finish after a concurrent audit or reminder claim.
func (a *advisor) publish(state *auditLedger) *auditLedger {
	for {
		prev := a.snapshot.Load()
		if prev != nil && prev.Revision >= state.Revision {
			return prev
		}
		if a.snapshot.CompareAndSwap(prev, state) {
			return state
		}
	}
}

// AuditHistory is a read-only projection shared by self-check and the weekly command.
type AuditHistory struct{ samples []sample }

// ReadAudits leaves reports unchanged if there is no history. It never starts an audit.
func ReadAudits(ctx context.Context, store interface {
	Setting(context.Context, string, any) (bool, error)
}, now time.Time) (AuditHistory, error) {
	var l auditLedger
	if _, err := store.Setting(ctx, auditKey, &l); err != nil {
		return AuditHistory{}, err
	}
	l.trim(now)
	return AuditHistory{l.Samples}, nil
}

// Summary uses audit time and half-open calendar windows. Equal counts sort by rule ID.
func (h AuditHistory) Summary(since, until time.Time) *assistantwire.RuleAuditSummary {
	var out assistantwire.RuleAuditSummary
	byRule := map[assistantwire.LedgerEntryID]assistantwire.RuleAuditExample{}
	for _, s := range h.samples {
		at := time.Unix(s.At, 0)
		if at.Before(since) || !at.Before(until) {
			continue
		}
		out.Sampled++
		switch s.Verdict {
		case "compliant":
			out.Compliant++
		case "uncertain":
			out.Uncertain++
		}
		for _, f := range s.Findings {
			out.Violations++
			byRule[f.RuleID] = assistantwire.RuleAuditExample{RuleID: f.RuleID, Count: byRule[f.RuleID].Count + 1, Summary: f.Summary}
		}
	}
	if out.Sampled == 0 {
		return nil
	}
	var ranked []assistantwire.RuleAuditExample
	for _, r := range byRule {
		ranked = append(ranked, r)
	}
	slices.SortFunc(ranked, func(a, b assistantwire.RuleAuditExample) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.RuleID, b.RuleID))
	})
	for _, r := range ranked[:min(len(ranked), selfcheck.TopLimit)] {
		if r.Count > 1 {
			out.TopRepeated = append(out.TopRepeated, r)
		}
		if len(out.Examples) < selfcheck.RecMaxPerBucket {
			out.Examples = append(out.Examples, r)
		}
	}
	return &out
}

// AuditSummary adds only a structured readout. It never makes the daily card actionable.
func (c *Component) AuditSummary(ctx context.Context, since, until time.Time) *assistantwire.RuleAuditSummary {
	if c.advisor == nil || !c.host.StoreInstalled() {
		return nil
	}
	h, err := ReadAudits(ctx, c.host.Store(), until)
	if err != nil {
		return nil
	}
	return h.Summary(since, until)
}
