package history

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// Zero-model replay: because every
// raw contract answer is packed in the monthly archive and every projection is
// deterministic, changing a settlement rule (the pure settler, the core slot
// table input, aliases or corrections) and re-settling a pilot month costs
// ZERO model calls. ReplayArchiveMonth streams the archived RawEntries,
// re-projects each answer and re-runs the shared settler with the supplied
// policy. It never calls ContractCaller and never writes state; callers may
// feed the resulting projections to a sink or inspect the decisions.

// ErrStoreMissing is returned by replay/purge entry points without a Store.
var ErrStoreMissing = errors.New("history: store is required")

// ReplayOptions controls one month replay.
type ReplayOptions struct {
	// AsOf is the deterministic settlement day (YYYY-MM-DD or RFC3339).
	AsOf string
	// NowRFC stamps projected entries' Updated field; defaults to a fixed
	// deterministic value when empty so replay output is stable.
	NowRFC string
	// Corrections is the correction/tombstone log for settlement.
	Corrections []settle.CorrectionEvent
	// Aliases is the deterministic value-normalization alias map.
	Aliases map[string]string
	// Population is the existing entry population (live + committed) settled
	// alongside each archived unit's records; nil settles each unit alone.
	Population SlotPopulationProvider
}

// ReplayMonthReport aggregates a month replay.
type ReplayMonthReport struct {
	Month          string            `json:"month"`
	RawEntries     int               `json:"raw_entries"`
	Projections    int               `json:"projections"`
	Entries        int               `json:"entries"`
	SlotResults    int               `json:"slot_results"`
	CurrentValues  int               `json:"current_values"`
	Historical     int               `json:"historical_values"`
	Dropped        int               `json:"dropped"`
	ModelCalls     int               `json:"model_calls"` // always 0
	ProjectionsOut []*UnitProjection `json:"-"`
}

// ReplayArchiveMonth re-settles every archived answer of one YYYY-MM month.
// A missing month is not an error and yields an empty report.
func ReplayArchiveMonth(ctx context.Context, hs *Store, month string, opts ReplayOptions) (*ReplayMonthReport, error) {
	if hs == nil {
		return nil, ErrStoreMissing
	}
	if opts.AsOf == "" {
		opts.AsOf = "1970-01-01"
	}
	nowRFC := opts.NowRFC
	if nowRFC == "" {
		nowRFC = opts.AsOf + "T00:00:00Z"
	}
	rep := &ReplayMonthReport{Month: month, ModelCalls: 0, ProjectionsOut: []*UnitProjection{}}

	arch, err := hs.RawArchive()
	if err != nil {
		return nil, err
	}
	var population []*entry.Entry
	if opts.Population != nil {
		pop, perr := opts.Population.SlotPopulation(ctx)
		if perr != nil {
			return nil, perr
		}
		population = pop
	}

	// Index extraction-done markers by archive key so replay reconstructs the
	// ORIGINAL queue identity (real Fingerprint), keeping projected Entry IDs
	// byte-identical to the original RunExecute pass. Append order means the
	// last marker for an archive key wins.
	doneByArchiveKey := map[string]ExtractDoneRecord{}
	_ = hs.ExtractDoneLog().Stream(func(line []byte) error {
		var rec ExtractDoneRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil
		}
		if rec.ArchiveKey != "" {
			doneByArchiveKey[rec.ArchiveKey] = rec
		}
		return nil
	})

	// Collect monthly raw entries and deduplicate by unit Key (last-wins),
	// preserving deterministic first-appearance order. When a unit was retried
	// after an early truncated/malformed answer, keeping the last valid record
	// for that key prevents an obsolete bad line from aborting the month replay.
	type keyGroup struct {
		records []RawEntry
	}
	groups := make([]keyGroup, 0)
	idxByKey := map[string]int{}
	err = arch.StreamMonth(month, func(e RawEntry) error {
		rep.RawEntries++
		if e.Key != "" {
			if idx, ok := idxByKey[e.Key]; ok {
				groups[idx].records = append(groups[idx].records, e)
				return nil
			}
			idxByKey[e.Key] = len(groups)
		}
		groups = append(groups, keyGroup{records: []RawEntry{e}})
		return nil
	})
	if err != nil {
		return rep, err
	}

	popIdx := indexPopulationBySlot(population)
	projectRaw := func(e RawEntry) (*UnitProjection, error) {
		item := QueueItem{Chat: e.Chat, Day: e.Day, Fingerprint: "replay-" + e.Key}
		promptVersion := e.Prompt
		if rec, ok := doneByArchiveKey[e.Key]; ok && rec.Fingerprint != "" {
			item.Chat = rec.Chat
			item.Day = rec.Day
			item.Fingerprint = rec.Fingerprint
			if promptVersion == "" {
				promptVersion = rec.Prompt
			}
		}
		return ProjectUnitWithPrompt(item, e.Text, nowRFC, promptVersion)
	}

	asOf := asOfDay(opts.AsOf)
	for _, g := range groups {
		chosen, err := selectLastValidRawEntry(g.records)
		if err != nil {
			return rep, err
		}
		p, perr := projectRaw(chosen)
		if perr != nil {
			return rep, perr
		}
		settleUnitProjectionWithIndex(p, popIdx, opts.Corrections, asOf, opts.Aliases)
		rep.Projections++
		rep.Entries += len(p.Entries)
		rep.SlotResults += len(p.SlotResults)
		for _, sr := range p.SlotResults {
			rep.CurrentValues += len(sr.Decision.Current)
			rep.Historical += len(sr.Decision.Historical)
			rep.Dropped += len(sr.Decision.Dropped)
		}
		rep.ProjectionsOut = append(rep.ProjectionsOut, p)
	}
	return rep, nil
}

// selectLastValidRawEntry scans archived records for a single key in reverse
// append order and returns the last record whose answer text parses cleanly
// under the history extraction contract. When every record is malformed, it
// returns the last record's parse error. Both ReplayArchiveMonth (CLI) and
// loadArchivedAnswer (daemon pilot replay) share this helper so they always
// choose the exact same record for a retried unit key.
func selectLastValidRawEntry(records []RawEntry) (RawEntry, error) {
	var lastErr error
	for i := len(records) - 1; i >= 0; i-- {
		if _, _, err := parseContractObservations(records[i].Text); err == nil {
			return records[i], nil
		} else if lastErr == nil {
			lastErr = err
		}
	}
	if lastErr != nil {
		return RawEntry{}, lastErr
	}
	return RawEntry{}, errors.New("history: no archived records")
}

// ReplaySettlementAt re-projects and re-settles one archived answer text with
// no model call and no existing population (unit-local settlement). It is the
// smallest zero-model replay primitive used by rule-change tests.
func ReplaySettlementAt(item QueueItem, rawAnswer, asOf string, corrections []settle.CorrectionEvent, aliases map[string]string) (*UnitProjection, error) {
	nowRFC := asOf + "T00:00:00Z"
	p, err := ProjectUnit(item, rawAnswer, nowRFC)
	if err != nil {
		return nil, err
	}
	SettleUnitProjection(p, nil, corrections, asOfDay(asOf), aliases)
	return p, nil
}
