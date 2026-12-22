package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/redact"
)

// SecretScanReport summarizes an audit or redaction-tombstone pass over stored quotes and entries.
// It contains strictly anonymous counts and never includes raw quote or credential text.
type SecretScanReport struct {
	SidecarQuotesScanned int            `json:"sidecar_quotes_scanned"`
	InlineQuotesScanned  int            `json:"inline_quotes_scanned"`
	QuotesMatched        int            `json:"quotes_matched"`
	NewTombstones        int            `json:"new_tombstones"`
	AlreadyTombstoned    int            `json:"already_tombstoned"`
	TotalTombstoned      int            `json:"total_tombstoned"`
	EntryPayloadHits     int            `json:"entry_payload_hits"`
	ByReason             map[string]int `json:"by_reason"`
	Applied              bool           `json:"applied"`
	RedactionFile        string         `json:"redaction_file,omitempty"`
}

// RedactExistingSecrets scans existing quotes-v3.jsonl and inline evidence quotes for credentials using
// redact.SecretReason and records append-only redaction tombstones in quote-redactions.jsonl without ever
// modifying quotes-v3.jsonl or state.json in place.
// When dryRun is true, no files are written and NewTombstones reports how many tombstones would be added.
func (s *Store) RedactExistingSecrets(now time.Time, dryRun bool) (SecretScanReport, error) {
	rep := SecretScanReport{
		ByReason: map[string]int{},
		Applied:  !dryRun,
	}
	if s == nil {
		return rep, nil
	}
	if now.IsZero() {
		if s.Now != nil {
			now = s.Now()
		} else {
			now = time.Now()
		}
	}
	// Only redaction tombstones are appended (quotes resolve through them); no entry or evidence row changes, so
	// neither state.json nor the split layout's evidence sidecar needs rewriting here.
	stamp := now.UTC().Format(time.RFC3339)
	qs := s.ensureQuoteSidecar()
	existingRedacted := map[string]bool{}
	if qs != nil {
		rep.RedactionFile = qs.RedactionPath()
		existingRedacted = qs.RedactedRefs()
	}

	matchedRefs := map[string]string{} // quote_ref -> reason

	// 1. Stream quotes-v3.jsonl read-only.
	if qs != nil && qs.Path() != "" {
		f, err := os.Open(qs.Path())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return rep, err
		}
		if err == nil {
			br := bufio.NewReaderSize(f, 64*1024)
			for {
				line, rerr := readRawLine(br)
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					var rec QuoteRecord
					if json.Unmarshal(trimmed, &rec) == nil && rec.K != "" {
						rep.SidecarQuotesScanned++
						if reason := redact.SecretReason(rec.Q); reason != "" {
							if _, seen := matchedRefs[rec.K]; !seen {
								matchedRefs[rec.K] = reason
							}
						}
					}
				}
				if errors.Is(rerr, io.EOF) {
					break
				}
				if rerr != nil {
					_ = f.Close()
					return rep, rerr
				}
			}
			_ = f.Close()
		}
	}

	// 2. Scan inline quotes and entry payload fields in memory (read-only; never mutates state.json).
	if s.S != nil {
		ids := make([]string, 0, len(s.S.Entries))
		for id := range s.S.Entries {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			e := s.S.Entries[id]
			if e == nil {
				continue
			}
			view := s.S.HydrateEntryView(e)
			for _, field := range []string{view.Text, view.Situation, view.Choice, view.Rejected, view.Why, view.Exception, view.Pitfall, view.Fix, view.Object} {
				if field != "" && redact.Secret(field) {
					rep.EntryPayloadHits++
					break
				}
			}
			for _, ev := range s.S.EntryEvidence(e) {
				if ev.Quote == "" {
					continue
				}
				rep.InlineQuotesScanned++
				if reason := redact.SecretReason(ev.Quote); reason != "" {
					ref := ev.QuoteRef
					if ref == "" {
						ref = entry.QuoteRefFor(ev.Quote)
					}
					if ref != "" {
						if _, seen := matchedRefs[ref]; !seen {
							matchedRefs[ref] = reason
						}
					}
				}
			}
		}
	}

	var toAppend []QuoteRedactionTombstone
	for ref, reason := range matchedRefs {
		rep.QuotesMatched++
		rep.ByReason[reason]++
		if existingRedacted[ref] {
			rep.AlreadyTombstoned++
			continue
		}
		toAppend = append(toAppend, QuoteRedactionTombstone{
			QuoteRef: ref,
			Reason:   "secret_" + reason,
			Redacted: true,
			At:       stamp,
		})
	}
	if !dryRun && qs != nil && len(toAppend) > 0 {
		added, err := qs.AppendRedactions(toAppend)
		if err != nil {
			return rep, err
		}
		rep.NewTombstones = added
	} else {
		rep.NewTombstones = len(toAppend)
	}
	if qs != nil && !dryRun {
		rep.TotalTombstoned = len(qs.RedactedRefs())
	} else {
		rep.TotalTombstoned = len(existingRedacted) + rep.NewTombstones
	}
	return rep, nil
}
