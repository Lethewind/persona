package entry

import (
	"slices"
	"sort"
	"strings"
)

// EffectiveMemoryClass returns the v0.6 refined MemoryClassV06 when populated, falling back
// to the 0.4/0.5 MemoryClass field for legacy entries.
func (e *Entry) EffectiveMemoryClass() MemoryClass {
	if e == nil {
		return ""
	}
	if e.MemoryClassV06 != "" {
		return e.MemoryClassV06
	}
	return e.MemoryClass
}

// DerivedAlias is a read-only alias derived from the entity graph.
// It is used solely for memory.entries Subjects matching and must never be written to
// Contact.Aliases or passed into card-merge expansion.
type DerivedAlias struct {
	Token    string `json:"token"`              // normalized display token
	From     string `json:"from,omitempty"`     // "graph_extract" | "graph_merge" | "graph_owner"
	Evidence string `json:"evidence,omitempty"` // source node ID or evidence reference
}

// LineageTombstone records a shared rejection tombstone keyed by rule and evidence lineage
// so rejected portrait claims and retired ledger rules never resurrect across rewording, seed imports, or merges.
type LineageTombstone struct {
	LedgerRef       string   `json:"ledger_ref,omitempty"`
	EvidenceIDs     []string `json:"evidence_ids,omitempty"`     // sorted, deduplicated backing L0 entry IDs
	TextFingerprint string   `json:"text_fingerprint,omitempty"` // optional normalized text fingerprint
	MarkedBy        string   `json:"marked_by,omitempty"`        // user | hub_mark_wrong | ledger_retire | portrait_reject
	MarkedAt        string   `json:"marked_at,omitempty"`        // YYYY-MM-DD or RFC 3339
	Reason          string   `json:"reason,omitempty"`
}

// NormalizeLineageIDs trims, deduplicates, and lexicographically sorts backing entry IDs.
func NormalizeLineageIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// NewLineageTombstone builds a canonical LineageTombstone with sorted, deduplicated EvidenceIDs.
func NewLineageTombstone(ledgerRef string, evidenceIDs []string, markedAt, reason string) LineageTombstone {
	return LineageTombstone{
		LedgerRef:   strings.TrimSpace(ledgerRef),
		EvidenceIDs: NormalizeLineageIDs(evidenceIDs),
		MarkedAt:    strings.TrimSpace(markedAt),
		Reason:      strings.TrimSpace(reason),
	}
}

// Canonical returns a copy of t with trimmed fields and sorted, deduplicated EvidenceIDs.
func (t LineageTombstone) Canonical() LineageTombstone {
	return LineageTombstone{
		LedgerRef:       strings.TrimSpace(t.LedgerRef),
		EvidenceIDs:     NormalizeLineageIDs(t.EvidenceIDs),
		TextFingerprint: strings.TrimSpace(t.TextFingerprint),
		MarkedBy:        strings.TrimSpace(t.MarkedBy),
		MarkedAt:        strings.TrimSpace(t.MarkedAt),
		Reason:          strings.TrimSpace(t.Reason),
	}
}

// Empty reports whether t carries no lineage identity (no LedgerRef, EvidenceIDs, or TextFingerprint).
func (t LineageTombstone) Empty() bool {
	return strings.TrimSpace(t.LedgerRef) == "" &&
		len(NormalizeLineageIDs(t.EvidenceIDs)) == 0 &&
		strings.TrimSpace(t.TextFingerprint) == ""
}

// MatchesLineage reports whether t matches either ledgerRef or any ID in evidenceIDs.
func (t LineageTombstone) MatchesLineage(ledgerRef string, evidenceIDs []string) bool {
	ref := strings.TrimSpace(t.LedgerRef)
	if ref != "" && strings.TrimSpace(ledgerRef) == ref {
		return true
	}
	if len(t.EvidenceIDs) == 0 || len(evidenceIDs) == 0 {
		return false
	}
	for _, id := range evidenceIDs {
		id = strings.TrimSpace(id)
		if id != "" && slices.Contains(t.EvidenceIDs, id) {
			return true
		}
	}
	return false
}
