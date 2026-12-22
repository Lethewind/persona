package history

import (
	"slices"
	"sort"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// One-click history pilot rollback:
// PurgeHistoryEra deterministically removes the entries (and their evidence
// rows) the history executor pilot wrote under era=history. It NEVER touches the archived
// raw model answers in history/raw/YYYY-MM.jsonl.gz, the extract-done markers
// or the queue log: those preserve the ability to re-settle the pilot months
// with changed rules at zero model cost (the done marker replays the archive).
//
// The purge criterion is the precise pilot shape: an entry whose every
// evidence row carries entry.EraHistory (EntryAllHistoryEvidence). A live
// entry that merely has one history-stamped row (mixed eras) is kept and
// counted as KeptMixed, so the rollback can never delete the daily lane's
// current entries.

// PurgeReport is the deterministic outcome of one purge.
type PurgeReport struct {
	ScannedEntries       int      `json:"scanned_entries"`
	PurgedEntries        int      `json:"purged_entries"`
	PurgedEvidence       int      `json:"purged_evidence"`
	KeptMixed            int      `json:"kept_mixed_era"`
	TrimmedMixedEvidence int      `json:"trimmed_mixed_evidence,omitempty"`
	TrimmedMixedClaims   int      `json:"trimmed_mixed_claims,omitempty"`
	PurgedIDs            []string `json:"purged_ids"`
	TrimmedMixedIDs      []string `json:"trimmed_mixed_ids,omitempty"`
	FrozenMixedIDs       []string `json:"frozen_mixed_ids,omitempty"`

	// Preserved artifacts (not deleted by design).
	PreservedRawMonths []string `json:"preserved_raw_months,omitempty"`
	PreservedDoneKeys  int      `json:"preserved_done_keys,omitempty"`
}

// hasAnyHistoryEvidence reports whether e carries at least one era=history row.
func hasAnyHistoryEvidence(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	for _, ev := range e.Evidence {
		if ev.Era == entry.EraHistory {
			return true
		}
	}
	return false
}

func hasAnyHistoryClaims(e *entry.Entry) bool {
	if e == nil || e.Claims == nil {
		return false
	}
	for _, g := range e.Claims.G {
		for _, p := range g.P {
			if p.Era == entry.EraHistory {
				return true
			}
		}
	}
	return false
}

// entryAllHistoryEvidence is the history-package-local form of the pilot
// shape predicate (the curate package exports its own copy for the threshold
// path; the history package stays dependency-free of curate).
func entryAllHistoryEvidence(e *entry.Entry) bool {
	if e == nil || len(e.Evidence) == 0 {
		return false
	}
	for _, ev := range e.Evidence {
		if ev.Era != entry.EraHistory {
			return false
		}
	}
	return true
}

// PurgeHistoryEraEntries is the pure purge core: it deletes all-history entries
// from the given map in place, strips era=history rows and claims coordinates
// from mixed-era entries (updating Claims.Seen without decreasing Entry.Count),
// and returns the report. It performs no I/O; the caller owns durable
// persistence (the production adapter routes deletions through the store/event
// path). The map is mutated; the report's ID lists are sorted for deterministic
// output.
func PurgeHistoryEraEntries(entries map[string]*entry.Entry) PurgeReport {
	rep := PurgeReport{PurgedIDs: []string{}}
	for id, e := range entries {
		rep.ScannedEntries++
		if e == nil {
			continue
		}
		if entryAllHistoryEvidence(e) {
			rep.PurgedEntries++
			rep.PurgedEvidence += len(e.Evidence)
			rep.PurgedIDs = append(rep.PurgedIDs, id)
			continue
		}
		if hasAnyHistoryEvidence(e) || hasAnyHistoryClaims(e) {
			rep.KeptMixed++
			frozeLegacy := false
			if e.Claims == nil {
				// Freeze pre-claims mixed entries BEFORE stripping history rows
				// so a birth-channel host that absorbed a history-era behavior
				// row cannot later freeze with only birth rows left and widen.
				if lc, err := entry.LegacyClaims(e, entry.ClaimBirthChannel(e)); err == nil {
					e.Claims = lc
					frozeLegacy = true
					rep.FrozenMixedIDs = append(rep.FrozenMixedIDs, id)
				}
			}
			beforeEv := len(e.Evidence)
			e.Evidence = slices.DeleteFunc(e.Evidence, func(ev entry.Evidence) bool {
				return ev.Era == entry.EraHistory
			})
			evRemoved := beforeEv - len(e.Evidence)
			rep.TrimmedMixedEvidence += evRemoved
			claimsChanged := frozeLegacy
			if e.Claims != nil && e.Claims.V >= 1 && e.Claims.V <= entry.ClaimsVersion {
				if changed, err := e.Claims.ForgetEra(entry.EraHistory); err == nil && changed {
					claimsChanged = true
					rep.TrimmedMixedClaims++
				} else if frozeLegacy {
					rep.TrimmedMixedClaims++
				}
				if evRemoved > 0 || claimsChanged {
					e.Claims.SetSeen(e.Evidence)
				}
			}
			if evRemoved > 0 || claimsChanged {
				rep.TrimmedMixedIDs = append(rep.TrimmedMixedIDs, id)
			}
		}
	}
	sort.Strings(rep.PurgedIDs)
	sort.Strings(rep.TrimmedMixedIDs)
	sort.Strings(rep.FrozenMixedIDs)
	for _, id := range rep.PurgedIDs {
		delete(entries, id)
	}
	return rep
}

// EraEntryStore is the minimal durable state surface the purge needs. The
// production wiring adapts *store.Store (its Entries map plus Save/event
// path); tests and the in-package reference use MapEntryStore.
type EraEntryStore interface {
	// Entries returns the live entry map (the purge mutates it).
	Entries() map[string]*entry.Entry
	// Persist durably writes the post-purge state.
	Persist() error
}

// MapEntryStore is an in-memory EraEntryStore reference implementation and
// test double. Persist is a no-op unless PersistFn is set.
type MapEntryStore struct {
	EntriesMap map[string]*entry.Entry
	PersistFn  func() error
	Persists   int
}

// NewMapEntryStore builds a store from the given entries (a nil map is
// initialized empty).
func NewMapEntryStore(entries ...*entry.Entry) *MapEntryStore {
	m := make(map[string]*entry.Entry, len(entries))
	for _, e := range entries {
		if e != nil {
			m[e.ID] = e
		}
	}
	return &MapEntryStore{EntriesMap: m}
}

// Entries implements EraEntryStore.
func (m *MapEntryStore) Entries() map[string]*entry.Entry {
	if m.EntriesMap == nil {
		m.EntriesMap = map[string]*entry.Entry{}
	}
	return m.EntriesMap
}

// Persist implements EraEntryStore.
func (m *MapEntryStore) Persist() error {
	m.Persists++
	if m.PersistFn != nil {
		return m.PersistFn()
	}
	return nil
}

// PurgeHistoryEra runs the one-click rollback against an EraEntryStore and,
// when hs is non-nil, records the preserved raw-archive months and done-marker
// count in the report. It is safe to call repeatedly: a second purge removes
// nothing and reports zero.
func PurgeHistoryEra(store EraEntryStore, hs *Store) (*PurgeReport, error) {
	if store == nil {
		return nil, ErrPurgeStoreMissing
	}
	rep := PurgeHistoryEraEntries(store.Entries())
	if hook, ok := store.(interface{ BeforePersist(PurgeReport) }); ok {
		hook.BeforePersist(rep)
	}
	if err := store.Persist(); err != nil {
		return &rep, err
	}
	if hs != nil {
		if arch, err := hs.RawArchive(); err == nil {
			if months, merr := arch.Months(); merr == nil {
				rep.PreservedRawMonths = months
			}
		}
		if n, err := hs.ExtractDone().Count(); err == nil {
			rep.PreservedDoneKeys = n
		}
	}
	return &rep, nil
}

// ErrPurgeStoreMissing is returned when no entry store is supplied.
var ErrPurgeStoreMissing = purgeError("history: purge requires an EraEntryStore")

type purgeError string

func (e purgeError) Error() string { return string(e) }
