package assistant

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// AutomaticCompact is the pending auto-compaction attribution for one
// conversation: the transcript boundary after AfterSeq binds the record to a
// compact event so later manual commands and historical pages stay truthful.
type AutomaticCompact = automaticCompact

type automaticCompact struct {
	AfterSeq int    `json:"after_seq"`
	History  string `json:"history"`
	Boundary string `json:"boundary,omitempty"`
}

// NewAutomaticCompact begins a pending attribution at the transcript end.
func NewAutomaticCompact(afterSeq int, history string) AutomaticCompact {
	return AutomaticCompact{AfterSeq: afterSeq, History: history}
}

// PendingAutomaticCompacts returns the records still waiting for a boundary.
func PendingAutomaticCompacts(records []AutomaticCompact) bool {
	return slices.ContainsFunc(records, func(r AutomaticCompact) bool { return r.Boundary == "" })
}

// DropPendingAutomaticCompacts removes the unresolved records after a failed
// or interrupted automatic compaction; a later manual boundary must never be
// claimed by it.
func DropPendingAutomaticCompacts(records []AutomaticCompact) []AutomaticCompact {
	return slices.DeleteFunc(slices.Clone(records), func(r AutomaticCompact) bool { return r.Boundary == "" })
}

// BindAutomaticCompactBoundary marks the record matching afterSeq and history
// with the boundary id when the transcript scan reaches one. It returns the
// updated records and whether anything changed.
func BindAutomaticCompactBoundary(records []AutomaticCompact, afterSeq int, history, boundary string) ([]AutomaticCompact, bool) {
	if boundary == "" {
		return records, false
	}
	next := slices.Clone(records)
	changed := false
	for i := range next {
		if next[i].Boundary == "" && next[i].History == history && next[i].AfterSeq == afterSeq {
			next[i].Boundary = boundary
			changed = true
		}
	}
	return next, changed
}

// CompactBoundaryAt reports whether an item is a compact boundary (typed
// metadata or the canonical system notice).
func CompactBoundaryAt(it proto.Item) bool {
	return it.Compact != nil || (it.Role == "system" && it.Kind == proto.KindNotice && it.Text == transcript.CompactedNotice)
}

// TagAutomaticCompactItems marks the items whose compact boundary is bound to
// an auto attribution with Trigger="auto". It clones items only when it
// changes them.
func TagAutomaticCompactItems(items []proto.Item, records []AutomaticCompact, history string) []proto.Item {
	var cloned bool
	for i, it := range items {
		if !CompactBoundaryAt(it) {
			continue
		}
		bound := slices.ContainsFunc(records, func(r AutomaticCompact) bool {
			return r.History == history && r.Boundary != "" && r.Boundary == it.ID
		})
		if !bound {
			continue
		}
		if !cloned {
			items = slices.Clone(items)
			cloned = true
		}
		compact := proto.Compact{}
		if it.Compact != nil {
			compact = *it.Compact
		}
		compact.Trigger = "auto"
		items[i].Compact = &compact
	}
	return items
}
