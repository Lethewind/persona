package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// DefaultColdStreamBatchSize bounds how many cold entries are decoded and held per streaming batch during
// Daily consolidation and read-only scans.
const DefaultColdStreamBatchSize = 512

func (s *Store) markColdDirtyLocked(id string) {
	if s == nil || id == "" || s.cold == nil || s.coldLoaded {
		return
	}
	if s.coldDirty == nil {
		s.coldDirty = map[string]bool{}
	}
	s.coldDirty[id] = true
}

// HasColdStore reports whether s is backed by an unloaded on-disk cold tier (hot-only memory layout).
func (s *State) HasColdStore() bool {
	return s != nil && s.coldStore != nil
}

// ColdStore returns the attached cold-tier store when s is in hot-only tiered mode (nil otherwise).
func (s *State) ColdStore() ColdStore {
	if s == nil {
		return nil
	}
	return s.coldStore
}

// streamEntriesOnly streams the cold entries segment without opening or decoding the evidence segment.
func (c *segColdStore) streamEntriesOnly(fn func(e *entry.Entry) error) error {
	if c == nil || c.man == nil {
		return nil
	}
	return c.streamSegment(coldKindEntries, false, func(line []byte) error {
		e := &entry.Entry{}
		if err := json.Unmarshal(line, e); err != nil {
			return err
		}
		return fn(e)
	})
}

// extractJSONID fast-extracts the leading `"id":"..."` field from a cold JSONL line without allocating or
// decoding the full JSON object. Returns ("", false) if the line does not start with a plain unescaped id.
func extractJSONID(line []byte) (string, bool) {
	const prefix = `{"id":"`
	if !bytes.HasPrefix(line, []byte(prefix)) {
		return "", false
	}
	rest := line[len(prefix):]
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '\\':
			return "", false
		case '"':
			return string(rest[:i]), true
		}
	}
	return "", false
}

// lookupBatch resolves all requested entry IDs from the cold segments in a single sequential scan (filtering
// by raw JSON id prefix before decoding so non-matching lines allocate nothing).
func (c *segColdStore) lookupBatch(ids map[string]bool, withEvidence bool) (map[string]*entry.Entry, error) {
	if c == nil || c.man == nil || len(ids) == 0 {
		return nil, nil
	}
	found := make(map[string]*entry.Entry, min(len(ids), 64))
	err := c.streamSegment(coldKindEntries, false, func(line []byte) error {
		if id, ok := extractJSONID(line); ok {
			if !ids[id] {
				return nil
			}
		}
		e := &entry.Entry{}
		if err := json.Unmarshal(line, e); err != nil {
			return err
		}
		if ids[e.ID] {
			found[e.ID] = e
			if len(found) == len(ids) {
				return ErrStopStream
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !withEvidence || len(found) == 0 {
		return found, nil
	}
	evMatched := 0
	err = c.streamSegment(coldKindEvidence, false, func(line []byte) error {
		if id, ok := extractJSONID(line); ok {
			if found[id] == nil {
				return nil
			}
		}
		var rec coldEvidenceRec
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		if e := found[rec.ID]; e != nil {
			e.Evidence = rec.Evidence
			evMatched++
			if evMatched == len(found) {
				return ErrStopStream
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

// StreamColdEntries streams every cold entry not shadowed by a hot entry in s.Entries, one entry at a time.
// When withEvidence is false, the evidence segment is never opened or decoded.
func (s *State) StreamColdEntries(withEvidence bool, fn func(e *entry.Entry) error) error {
	if s == nil || s.coldStore == nil {
		return nil
	}
	wrap := func(e *entry.Entry) error {
		if e == nil || e.ID == "" || s.Entries[e.ID] != nil {
			return nil // hot wins
		}
		return fn(e)
	}
	if !withEvidence {
		if cs, ok := s.coldStore.(*segColdStore); ok {
			return cs.streamEntriesOnly(wrap)
		}
	}
	return s.coldStore.StreamEntries(wrap)
}

// StreamColdEntryBatches streams cold entries (skipping hot-shadowed IDs) in bounded batches of batchSize
// entries, releasing each batch slice immediately after fn returns so GC reclaims transient objects promptly.
func (s *State) StreamColdEntryBatches(batchSize int, withEvidence bool, fn func(batch []*entry.Entry) error) error {
	if s == nil || s.coldStore == nil {
		return nil
	}
	if batchSize <= 0 {
		batchSize = DefaultColdStreamBatchSize
	}
	batch := make([]*entry.Entry, 0, batchSize)
	err := s.StreamColdEntries(withEvidence, func(e *entry.Entry) error {
		batch = append(batch, e)
		if len(batch) >= batchSize {
			if ferr := fn(batch); ferr != nil {
				return ferr
			}
			clear(batch)
			batch = batch[:0]
		}
		return nil
	})
	if err != nil {
		clear(batch)
		return err
	}
	if len(batch) > 0 {
		err = fn(batch)
		clear(batch)
	}
	return err
}

// LookupColdBatch resolves a bounded set of cold entry IDs (skipping IDs already hot in s.Entries) without
// mutating s.Entries or loading the rest of the cold tier.
func (s *State) LookupColdBatch(ids map[string]bool, withEvidence bool) (map[string]*entry.Entry, error) {
	if s == nil || s.coldStore == nil || len(ids) == 0 {
		return nil, nil
	}
	want := make(map[string]bool, len(ids))
	for id := range ids {
		if id != "" && s.Entries[id] == nil {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	if cs, ok := s.coldStore.(*segColdStore); ok {
		return cs.lookupBatch(want, withEvidence)
	}
	out := make(map[string]*entry.Entry, len(want))
	err := s.StreamColdEntries(withEvidence, func(e *entry.Entry) error {
		if want[e.ID] {
			out[e.ID] = e
			if len(out) == len(want) {
				return ErrStopStream
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrStopStream) {
		return nil, err
	}
	return out, nil
}

// LookupColdOnly reads a single entry (with evidence) from the unloaded cold tier without adding it to s.S.Entries.
// Call with the store's lock held.
func (s *Store) LookupColdOnly(id string) (*entry.Entry, bool, error) {
	if s == nil || s.cold == nil || s.coldLoaded || id == "" {
		return nil, false, nil
	}
	return s.cold.LookupEntry(id)
}

// LookupColdBatch reads a bounded set of cold entries without adding them to s.S.Entries.
// Call with the store's lock held.
func (s *Store) LookupColdBatch(ids map[string]bool, withEvidence bool) (map[string]*entry.Entry, error) {
	if s == nil || s.S == nil || s.cold == nil || s.coldLoaded || len(ids) == 0 {
		return nil, nil
	}
	return s.S.LookupColdBatch(ids, withEvidence)
}

// FaultInBatch moves only the specified cold entries (with evidence) into the hot s.S.Entries map in a single
// sequential scan without loading the rest of the cold tier. Call with the store's lock held.
func (s *Store) FaultInBatch(ids map[string]bool) (map[string]*entry.Entry, error) {
	if s == nil || s.S == nil || len(ids) == 0 {
		return nil, nil
	}
	missing := make(map[string]bool)
	for id := range ids {
		if id != "" && s.S.Entries[id] == nil {
			missing[id] = true
		}
	}
	if len(missing) > 0 && !s.coldLoaded && s.cold != nil {
		loaded, err := s.cold.lookupBatch(missing, true)
		if err != nil {
			return nil, err
		}
		for _, e := range loaded {
			InternEntry(e)
			s.PutNewEntry(e)
		}
	}
	out := make(map[string]*entry.Entry, len(ids))
	for id := range ids {
		if e := s.S.Entries[id]; e != nil {
			out[id] = e
		}
	}
	return out, nil
}

// FaultInClosure faults in rootIDs plus any cold Members (up to depth 3) and Counters of those roots,
// clearing stale MemberSummary projections on hot roots whose members/counters are now being recounted or mutated.
// Call with the store's lock held.
func (s *Store) FaultInClosure(rootIDs []string) error {
	if s == nil || s.S == nil || len(rootIDs) == 0 || s.coldLoaded || s.cold == nil {
		return nil
	}
	rootSet := make(map[string]bool, len(rootIDs))
	for _, id := range rootIDs {
		if id != "" {
			rootSet[id] = true
		}
	}
	if len(rootSet) == 0 {
		return nil
	}
	if _, err := s.FaultInBatch(rootSet); err != nil {
		return err
	}
	visited := make(map[string]bool, len(rootSet))
	frontier := make([]string, 0, len(rootSet))
	for id := range rootSet {
		visited[id] = true
		frontier = append(frontier, id)
	}
	for depth := 0; depth < 3 && len(frontier) > 0; depth++ {
		nextWant := map[string]bool{}
		var nextFrontier []string
		for _, id := range frontier {
			e := s.S.Entries[id]
			if e == nil {
				continue
			}
			for _, mid := range e.Members {
				if mid == "" || visited[mid] {
					continue
				}
				visited[mid] = true
				if s.S.Entries[mid] == nil {
					nextWant[mid] = true
				}
				nextFrontier = append(nextFrontier, mid)
			}
			if depth == 0 {
				for _, cid := range e.Counters {
					if cid == "" || visited[cid] {
						continue
					}
					visited[cid] = true
					if s.S.Entries[cid] == nil {
						nextWant[cid] = true
					}
				}
			}
		}
		if len(nextWant) > 0 {
			if _, err := s.FaultInBatch(nextWant); err != nil {
				return err
			}
		}
		frontier = nextFrontier
	}
	// Clear MemberSummary on roots now that all their members/counters are hot in memory.
	for id := range rootSet {
		if e := s.S.Entries[id]; e != nil && s.S.HasMemberSummary(e) {
			s.MutateEntry(id).MemberSummary = nil
		}
	}
	return nil
}

const (
	coldReasonRetired uint8 = 1
	coldReasonDormant uint8 = 2
	coldReasonCandOld uint8 = 3
	coldReasonCandLow uint8 = 4
)

func coldReasonCode(e *entry.Entry, cut string) uint8 {
	switch {
	case !e.Live():
		return coldReasonRetired
	case e.Status == entry.Dormant:
		return coldReasonDormant
	case e.Last != "" && e.Last < cut:
		return coldReasonCandOld
	default:
		return coldReasonCandLow
	}
}

func coldReasonLabel(code uint8) string {
	switch code {
	case coldReasonRetired:
		return "retired"
	case coldReasonDormant:
		return "dormant"
	case coldReasonCandOld:
		return "candidate_old"
	default:
		return "candidate_low_signal"
	}
}

// SelectColdStreaming applies the exact same cold-tier selection and upward reference closure rules as SelectCold,
// streaming the on-disk cold tier one entry at a time instead of loading all cold entries into memory.
// Produces a ColdSelection 100% identical to SelectCold over the full in-memory corpus.
func SelectColdStreaming(st *State, asOf string, keep map[string]bool) (ColdSelection, error) {
	if st == nil {
		return ColdSelection{ByReason: map[string]int{}, Kept: map[string]int{}, HotWhy: map[string]int{}}, nil
	}
	if !st.HasColdStore() {
		return SelectCold(st, asOf, keep), nil
	}
	sel := ColdSelection{ByReason: map[string]int{}, Kept: map[string]int{}, HotWhy: map[string]int{}}
	cut := addDaysStr(asOf, -ColdCandidateHotDays)

	hot := make(map[string]bool, len(st.Entries))
	var queue []string
	mark := func(id string) {
		if id == "" || hot[id] {
			return
		}
		hot[id] = true
		queue = append(queue, id)
	}

	// Pass 1: evaluate hot entries in memory.
	for id, e := range st.Entries {
		if e == nil {
			continue
		}
		if why := st.ColdHotReason(e, asOf); why != "" {
			mark(id)
			if !strings.HasPrefix(why, "status_") {
				sel.HotWhy[why]++
			}
		}
	}
	for id := range keep {
		if e := st.Entries[id]; e != nil && !hot[id] {
			sel.Kept["sidecar"]++
			mark(id)
		}
	}

	// Pass 2: stream cold entries (with evidence for Hard/SelfFact checks) keeping only compact metadata.
	coldCount := 0
	if m := st.coldStore.Manifest(); m != nil && m.Counts.Entries > 0 {
		coldCount = m.Counts.Entries
	}
	coldExists := make(map[string]bool, coldCount)
	coldReason := make(map[string]uint8, coldCount)
	coldRefs := map[string][3]string{}
	if err := st.StreamColdEntries(true, func(e *entry.Entry) error {
		id := e.ID
		coldExists[id] = true
		refs := [3]string{e.Parent, e.MergedInto, entry.CoveredBy(e)}
		if refs[0] != "" || refs[1] != "" || refs[2] != "" {
			coldRefs[id] = refs
		}
		if why := ColdHotReason(e, asOf); why != "" {
			mark(id)
			if !strings.HasPrefix(why, "status_") {
				sel.HotWhy[why]++
			}
		} else if keep[id] {
			sel.Kept["sidecar"]++
			mark(id)
		} else {
			coldReason[id] = coldReasonCode(e, cut)
		}
		return nil
	}); err != nil {
		return sel, err
	}

	// Pass 3: upward/merge/covered_by reference closure identical to SelectCold.
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		var refs [3]string
		if e := st.Entries[id]; e != nil {
			refs = [3]string{e.Parent, e.MergedInto, entry.CoveredBy(e)}
		} else if r, ok := coldRefs[id]; ok {
			refs = r
		}
		for _, r := range refs {
			if r != "" && !hot[r] && (st.Entries[r] != nil || coldExists[r]) {
				sel.Kept["referenced"]++
				mark(r)
			}
		}
	}

	// Pass 4: collect sorted cold IDs and reason counts across hot-moving-cold and staying-cold entries.
	for id, e := range st.Entries {
		if e == nil || hot[id] {
			continue
		}
		sel.Cold = append(sel.Cold, id)
		sel.ByReason[coldReasonLabel(coldReasonCode(e, cut))]++
	}
	for id, code := range coldReason {
		if hot[id] {
			continue
		}
		sel.Cold = append(sel.Cold, id)
		sel.ByReason[coldReasonLabel(code)]++
	}
	sort.Strings(sel.Cold)
	return sel, nil
}

// RetierStreaming re-tiers the store into a fresh v2 cold generation without loading the entire cold tier into RAM.
// When the store is single-file or already has the cold tier loaded in memory, it delegates to Retier.
// Call with the store's lock held.
func (s *Store) RetierStreaming(asOf string) error {
	if s == nil || s.S == nil {
		return nil
	}
	if s.cold == nil || s.coldLoaded {
		return s.Retier(asOf)
	}
	if s.coldRefs > 0 {
		return nil
	}
	return s.retierStreamingLocked(asOf)
}

func (s *Store) retierStreamingLocked(asOf string) error {
	if s == nil || s.S == nil || s.cold == nil || s.coldLoaded || s.fenced() {
		return nil
	}
	if s.Dir == "" || s.NoEvents {
		return nil
	}
	if ColdOff() {
		if err := s.loadColdLocked(); err != nil {
			return err
		}
		return s.dropColdTierLocked()
	}
	s.inFlightSaves.Add(1)
	defer s.inFlightSaves.Add(-1)
	s.retierCount.Add(1)
	if s.ColdRetierHook != nil {
		s.ColdRetierHook()
	}
	if strings.TrimSpace(asOf) == "" {
		asOf = s.referenceDay()
	}
	var keep map[string]bool
	if s.coldKeep != nil {
		keep = s.coldKeep(s.S)
	}
	sel, err := SelectColdStreaming(s.S, asOf, keep)
	if err != nil {
		return err
	}
	rep := &ColdRetierReport{AsOf: asOf, ByReason: sel.ByReason, Kept: sel.Kept, HotWhy: sel.HotWhy}

	coldSet := make(map[string]bool, len(sel.Cold))
	for _, id := range sel.Cold {
		coldSet[id] = true
	}

	// Identify entries transitioning cold->hot (must be faulted into hot s.S.Entries) and hot->cold.
	coldToHot := map[string]bool{}
	coldMemberTree := map[string][]string{} // sparse Members of cold non-action entries for dirty-parent checks
	coldMergedInto := map[string]string{}   // sparse MergedInto of cold non-live entries for merge-chain checks
	if err := s.S.StreamColdEntries(false, func(e *entry.Entry) error {
		if !coldSet[e.ID] {
			coldToHot[e.ID] = true
		} else {
			if len(e.Members) > 0 {
				coldMemberTree[e.ID] = slices.Clone(e.Members)
			}
			if !e.Live() {
				if m := strings.TrimSpace(e.MergedInto); m != "" {
					coldMergedInto[e.ID] = m
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if len(coldToHot) > 0 {
		if _, err := s.FaultInBatch(coldToHot); err != nil {
			return err
		}
	}

	hotToCold := make([]*entry.Entry, 0)
	hotToColdSet := map[string]bool{}
	for id, e := range s.S.Entries {
		if e != nil && coldSet[id] {
			// Hydrate all lazy fields (evidence, MemberSummary, serve-slimmed cold fields) before writing cold
			// segments so demoted entries retain their full payload and evidence history.
			s.HydrateEntryFullLocked(id)
			if s.hydrateErr != nil {
				return s.hydrateErr
			}
			e = s.S.Entries[id]
			if e == nil {
				continue
			}
			hotToCold = append(hotToCold, e)
			hotToColdSet[id] = true
			if len(e.Members) > 0 {
				coldMemberTree[id] = slices.Clone(e.Members)
			}
			if !e.Live() {
				if m := strings.TrimSpace(e.MergedInto); m != "" {
					coldMergedInto[id] = m
				}
			}
		}
	}
	if s.hydrateErr != nil {
		return s.hydrateErr
	}
	sort.Slice(hotToCold, func(i, j int) bool { return hotToCold[i].ID < hotToCold[j].ID })

	if err := os.MkdirAll(s.coldDir(), 0o700); err != nil {
		return err
	}
	oldCold := s.cold
	oldMan := oldCold.man
	gen := uint64(1)
	if oldMan != nil {
		gen = oldMan.Generation + 1
	}
	man := &ColdManifest{
		Version:    ColdFormatVersion,
		Generation: gen,
		Policy:     fmt.Sprintf("%s:candidate_hot_days=%d", ColdPolicyName, ColdCandidateHotDays),
		AsOf:       asOf,
		WrittenAt:  time.Now().UTC().Format(time.RFC3339),
		Counts:     ColdCounts{ByStatus: map[string]int{}},
	}

	// streamMergedCold yields all entries in coldSet in exact sorted ID order by 2-way merging hotToCold
	// with the previous cold generation (hot wins; entries moving cold->hot are skipped).
	streamMergedCold := func(withEvidence bool, fn func(e *entry.Entry) error) error {
		hi := 0
		flushHotBefore := func(limitID string) error {
			for hi < len(hotToCold) && (limitID == "" || hotToCold[hi].ID < limitID) {
				if err := fn(hotToCold[hi]); err != nil {
					return err
				}
				hi++
			}
			return nil
		}
		err := s.S.StreamColdEntries(withEvidence, func(e *entry.Entry) error {
			if !coldSet[e.ID] {
				return nil
			}
			if err := flushHotBefore(e.ID); err != nil {
				return err
			}
			return fn(e)
		})
		if err != nil {
			return err
		}
		return flushHotBefore("")
	}

	type segRange struct {
		off int64
		n   int
	}
	entryLoc := make(map[string]segRange, len(sel.Cold))
	evLoc := make(map[string]segRange, len(sel.Cold))
	personIDs := map[string]map[string]bool{}
	addPersonEntry := func(p, id string) {
		if p == "" || id == "" || !coldSet[id] {
			return
		}
		if personIDs[p] == nil {
			personIDs[p] = map[string]bool{}
		}
		personIDs[p][id] = true
	}

	var created []string
	cleanup := func() {
		for _, p := range created {
			_ = os.Remove(p)
		}
	}

	// 1. Entries segment (no evidence needed).
	entriesRecs := 0
	entSeg, entFresh, err := s.writeColdSegment(coldKindEntries, gen, len(sel.Cold), oldMan.segment(coldKindEntries), func(w io.Writer) error {
		var off int64
		return streamMergedCold(false, func(e *entry.Entry) error {
			cp := *e
			cp.MemberSummary = nil
			if len(cp.Evidence) > 0 {
				cp.Evidence = nil
			}
			n, werr := writeColdLineN(w, &cp)
			if werr != nil {
				return werr
			}
			entryLoc[e.ID] = segRange{off: off, n: n}
			off += int64(n)
			entriesRecs++
			man.Counts.Entries++
			man.Counts.ByStatus[string(e.Status)]++
			if e.Facet == entry.People && e.Person != "" {
				addPersonEntry(e.Person, e.ID)
				if e.Grain != entry.Action {
					for _, mid := range e.Members {
						addPersonEntry(e.Person, mid)
					}
				}
				for _, f := range e.Flags {
					if cid, ok := strings.CutPrefix(f, people.FlagConflict); ok {
						addPersonEntry(e.Person, cid)
					}
				}
			}
			if cm := e.Commitment; cm != nil {
				if cm.From == entry.WhoSelf && cm.To != "" {
					addPersonEntry(cm.To, e.ID)
				}
				if cm.To == entry.WhoSelf && cm.From != "" {
					addPersonEntry(cm.From, e.ID)
				}
			}
			return nil
		})
	})
	if err != nil {
		cleanup()
		return err
	}
	entSeg.Records = entriesRecs
	if entFresh {
		created = append(created, filepath.Join(s.coldDir(), entSeg.File))
		rep.Rewritten = append(rep.Rewritten, coldKindEntries)
	}
	man.Segments = append(man.Segments, entSeg)

	// 2. Evidence segment + Pageable count + coldTemplateRefs (single streaming pass with evidence).
	evRecs := 0
	tplSet := map[string]map[string]bool{}
	evSeg, evFresh, err := s.writeColdSegment(coldKindEvidence, gen, 0, oldMan.segment(coldKindEvidence), func(w io.Writer) error {
		var off int64
		return streamMergedCold(true, func(e *entry.Entry) error {
			man.Counts.Evidence += len(e.Evidence)
			if coldWithheld(s.S, e) {
				man.Counts.Pageable++
			}
			for k, refs := range entry.TemplateRefs(e, s.S.QuoteOf) {
				if tplSet[k] == nil {
					tplSet[k] = map[string]bool{}
				}
				for _, r := range refs {
					tplSet[k][r] = true
				}
			}
			if len(e.Evidence) == 0 {
				return nil
			}
			n, werr := writeColdLineN(w, coldEvidenceRec{ID: e.ID, Evidence: e.Evidence})
			if werr != nil {
				return werr
			}
			evLoc[e.ID] = segRange{off: off, n: n}
			off += int64(n)
			evRecs++
			return nil
		})
	})
	if err != nil {
		cleanup()
		return err
	}
	evSeg.Records = evRecs
	if evFresh {
		created = append(created, filepath.Join(s.coldDir(), evSeg.File))
		rep.Rewritten = append(rep.Rewritten, coldKindEvidence)
	}
	man.Segments = append(man.Segments, evSeg)

	// 3. Digest bodies segment (2-way merge of hot full digests and old cold digest bodies).
	hotDigestKeys := make([]string, 0)
	for k, d := range s.S.Digests {
		if d != nil && (len(d.Points) > 0 || len(d.Items) > 0) {
			hotDigestKeys = append(hotDigestKeys, k)
		}
	}
	sort.Strings(hotDigestKeys)
	digRecs := 0
	digSeg, digFresh, err := s.writeColdSegment(coldKindDigests, gen, 0, oldMan.segment(coldKindDigests), func(w io.Writer) error {
		hi := 0
		flushHotBefore := func(limitK string) error {
			for hi < len(hotDigestKeys) && (limitK == "" || hotDigestKeys[hi] < limitK) {
				k := hotDigestKeys[hi]
				d := s.S.Digests[k]
				if err := writeColdLine(w, coldDigestRec{K: k, Points: d.Points, Items: d.Items}); err != nil {
					return err
				}
				digRecs++
				hi++
			}
			return nil
		}
		if err := oldCold.StreamDigestBodies(func(k string, points []Point, items []string) error {
			d := s.S.Digests[k]
			if d == nil || d.Points != nil || d.Items != nil {
				return nil // forgotten or shadowed by hot copy
			}
			if len(points) == 0 && len(items) == 0 {
				return nil
			}
			if err := flushHotBefore(k); err != nil {
				return err
			}
			if err := writeColdLine(w, coldDigestRec{K: k, Points: points, Items: items}); err != nil {
				return err
			}
			digRecs++
			return nil
		}); err != nil {
			return err
		}
		return flushHotBefore("")
	})
	if err != nil {
		cleanup()
		return err
	}
	digSeg.Records = digRecs
	man.Counts.DigestBodies = digRecs
	if digFresh {
		created = append(created, filepath.Join(s.coldDir(), digSeg.File))
		rep.Rewritten = append(rep.Rewritten, coldKindDigests)
	}
	man.Segments = append(man.Segments, digSeg)

	// 4. Template refs segment.
	tplRefs := make(map[string][]string, len(tplSet))
	tplKeys := make([]string, 0, len(tplSet))
	for k, set := range tplSet {
		refs := make([]string, 0, len(set))
		for r := range set {
			refs = append(refs, r)
		}
		sort.Strings(refs)
		tplRefs[k] = refs
		tplKeys = append(tplKeys, k)
	}
	sort.Strings(tplKeys)
	man.Counts.TemplateKeys = len(tplKeys)
	tplSeg, tplFresh, err := s.writeColdSegment(coldKindTemplate, gen, len(tplKeys), oldMan.segment(coldKindTemplate), func(w io.Writer) error {
		for _, k := range tplKeys {
			if err := writeColdLine(w, coldTemplateRec{K: k, Refs: tplRefs[k]}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		cleanup()
		return err
	}
	if tplFresh {
		created = append(created, filepath.Join(s.coldDir(), tplSeg.File))
		rep.Rewritten = append(rep.Rewritten, coldKindTemplate)
	}
	man.Segments = append(man.Segments, tplSeg)

	// 5. Person index segment (v2 only new segment).
	personKeys := make([]string, 0, len(personIDs))
	for p := range personIDs {
		personKeys = append(personKeys, p)
	}
	sort.Strings(personKeys)
	man.Counts.PersonKeys = len(personKeys)
	piSeg, piFresh, err := s.writeColdSegment(coldKindPersonIndex, gen, len(personKeys), oldMan.segment(coldKindPersonIndex), func(w io.Writer) error {
		for _, p := range personKeys {
			ids := personIDs[p]
			locs := make([]coldPersonLoc, 0, len(ids))
			for id := range ids {
				er, ok := entryLoc[id]
				if !ok {
					continue
				}
				loc := coldPersonLoc{ID: id, EO: er.off, EL: er.n}
				if vr, ok := evLoc[id]; ok {
					loc.VO = vr.off
					loc.VL = vr.n
				}
				locs = append(locs, loc)
			}
			sort.Slice(locs, func(i, j int) bool { return locs[i].EO < locs[j].EO })
			rec := coldPersonRec{
				P:    p,
				N:    norm.Q(people.CanonicalName(p)),
				Locs: locs,
			}
			if err := writeColdLine(w, rec); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		cleanup()
		return err
	}
	if piFresh {
		created = append(created, filepath.Join(s.coldDir(), piSeg.File))
		rep.Rewritten = append(rep.Rewritten, coldKindPersonIndex)
	}
	man.Segments = append(man.Segments, piSeg)

	// 6. Entries sparse ID index segment for O(log B) cold point lookups without full-segment scans.
	idxRecs := make([]coldEntriesIndexRecord, 0, len(entryLoc))
	for id, er := range entryLoc {
		rec := coldEntriesIndexRecord{
			id:       id,
			entryOff: er.off,
			entryLen: er.n,
		}
		if vr, ok := evLoc[id]; ok {
			rec.evOff = vr.off
			rec.evLen = vr.n
		}
		idxRecs = append(idxRecs, rec)
	}
	sort.Slice(idxRecs, func(i, j int) bool { return idxRecs[i].id < idxRecs[j].id })
	idxSeg, idxFresh, err := s.writeColdSegment(coldKindEntriesIndex, gen, len(idxRecs), oldMan.segment(coldKindEntriesIndex), func(w io.Writer) error {
		return writeColdEntriesIndex(w, idxRecs)
	})
	if err != nil {
		cleanup()
		return err
	}
	if idxFresh {
		created = append(created, filepath.Join(s.coldDir(), idxSeg.File))
		rep.Rewritten = append(rep.Rewritten, coldKindEntriesIndex)
	}
	man.Segments = append(man.Segments, idxSeg)

	unchanged := oldMan != nil && oldMan.Version == ColdFormatVersion && len(rep.Rewritten) == 0
	if unchanged {
		man = oldMan
		rep.Unchanged = true
	} else {
		mb, err := json.MarshalIndent(man, "", "  ")
		if err != nil {
			cleanup()
			return err
		}
		if err := writeAtomic(filepath.Join(s.coldDir(), ColdManifestName), append(mb, '\n')); err != nil {
			cleanup()
			return err
		}
	}

	newCold := &segColdStore{dir: s.coldDir(), man: man}

	// Materialize MemberSummary on dirty hot parents (those created/mutated, whose members/counters moved
	// hot<->cold or changed, or whose MemberSummary presence disagrees with cold-member status) in bounded batches.
	hot := make(map[string]bool, len(s.S.Entries))
	for id, e := range s.S.Entries {
		if e != nil && !coldSet[id] {
			hot[id] = true
		}
	}
	changedIDs := map[string]bool{}
	for id := range s.coldDirty {
		changedIDs[id] = true
	}
	for id := range hotToColdSet {
		changedIDs[id] = true
	}
	for id := range coldToHot {
		changedIDs[id] = true
	}
	if err := s.materializeMemberSummariesStreamingLocked(hot, coldSet, coldMemberTree, coldMergedInto, changedIDs, newCold); err != nil {
		return err
	}

	// Drop hot->cold entries and strip newly-cold digest bodies from memory, then save compact state.json.
	for _, e := range hotToCold {
		delete(s.S.Entries, e.ID)
	}
	for _, k := range hotDigestKeys {
		d := s.S.Digests[k]
		s.S.Digests[k] = &Digest{Chat: d.Chat, Day: d.Day, Key: d.Key}
	}
	tpl := make(map[string][]string, len(tplRefs))
	for k, refs := range tplRefs {
		for i := range refs {
			refs[i] = internStr(refs[i])
		}
		tpl[k] = compactSlice(refs)
	}
	s.S.MinReaderVersion = CurrentReaderVersion
	s.cold = newCold
	s.S.coldStore = newCold
	s.S.coldTpl = tpl
	s.S.coldPageable = man.Counts.Pageable
	s.coldLoaded = false
	s.coldFlattened = false
	s.coldDirty = nil
	rep.Generation = man.Generation
	rep.HotEntries = len(s.S.Entries)
	rep.ColdEntries = man.Counts.Entries
	rep.DigestBodies = man.Counts.DigestBodies
	rep.TemplateKeys = man.Counts.TemplateKeys
	rep.PersonKeys = man.Counts.PersonKeys
	s.lastRetier = rep
	if err := s.Save(); err != nil {
		return err
	}
	if !unchanged && oldMan != nil {
		keepFiles := map[string]bool{}
		for _, seg := range man.Segments {
			keepFiles[seg.File] = true
		}
		for _, seg := range oldMan.Segments {
			if !keepFiles[seg.File] {
				_ = os.Remove(filepath.Join(s.coldDir(), seg.File))
			}
		}
	}
	return nil
}

// materializeMemberSummariesStreamingLocked refreshes MemberSummary on hot parent entries whose summary is
// missing, stale, or affected by dirty/tier-changed descendants, loading cold descendants from newCold in
// bounded parent batches (never materializing the whole cold tier).
func (s *Store) materializeMemberSummariesStreamingLocked(
	hot, coldSet map[string]bool,
	coldMemberTree map[string][]string,
	coldMergedInto map[string]string,
	changedIDs map[string]bool,
	newCold *segColdStore,
) error {
	st := s.S
	var allMerges []entry.PersonMerge
	allMergesLoaded := false
	getAllMerges := func() []entry.PersonMerge {
		if !allMergesLoaded {
			allMerges = mergePersonGroups(st.PersonMerges, graphPersonMerges(st))
			allMergesLoaded = true
		}
		return allMerges
	}

	// Helper: inspect a hot parent's Members (depth-3 for legacy summaries and up
	// to ColdClaimsMaxDepth-1 + merge chains for member containers) and Counters.
	inspectParent := func(root *entry.Entry) (hasCold bool, needsColdClaims bool, dirty bool, coldDeps []string) {
		if changedIDs[root.ID] {
			dirty = true
		}
		isContainer := settle.EntryIsMemberContainer(root)
		needsColdClaims = containerNeedsColdClaimsSummary(root, hot, st.Entries)
		depSeen := map[string]bool{}
		addDep := func(id string) {
			if id != "" && !depSeen[id] {
				depSeen[id] = true
				coldDeps = append(coldDeps, id)
			}
		}
		for _, cid := range root.Counters {
			if cid == "" {
				continue
			}
			if changedIDs[cid] {
				dirty = true
			}
			if coldSet[cid] {
				hasCold = true
				addDep(cid)
			}
		}
		if len(root.Members) == 0 {
			return hasCold, needsColdClaims, dirty, coldDeps
		}
		maxDepth := 3
		if isContainer && entry.ColdClaimsMaxDepth-1 > maxDepth {
			maxDepth = entry.ColdClaimsMaxDepth - 1
		}
		mergedTarget := func(id string) string {
			if e := st.Entries[id]; e != nil {
				if e.Live() {
					return ""
				}
				return strings.TrimSpace(e.MergedInto)
			}
			return coldMergedInto[id]
		}
		type qitem struct {
			id    string
			depth int
		}
		seen := map[string]bool{root.ID: true}
		q := []qitem{{id: root.ID, depth: 0}}
		traceMergeChain := func(startID string, nextDepth int) {
			nextID := mergedTarget(startID)
			if nextID == "" {
				return
			}
			mseen := map[string]bool{startID: true}
			for hops := 0; hops < coldClaimsMaxMergeHops && nextID != "" && !mseen[nextID]; hops++ {
				mseen[nextID] = true
				if changedIDs[nextID] {
					dirty = true
				}
				if coldSet[nextID] {
					hasCold = true
					addDep(nextID)
				} else if st.Entries[nextID] == nil {
					break
				}
				tgt := mergedTarget(nextID)
				if tgt == "" {
					// Reached terminal target of merge chain; if it has members, inspect them too.
					if !seen[nextID] && nextDepth < maxDepth {
						seen[nextID] = true
						q = append(q, qitem{id: nextID, depth: nextDepth})
					}
					break
				}
				nextID = tgt
			}
		}
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			if cur.depth >= maxDepth {
				continue
			}
			var mids []string
			if cur.id == root.ID {
				mids = root.Members
			} else if e := st.Entries[cur.id]; e != nil {
				mids = e.Members
			} else if cm, ok := coldMemberTree[cur.id]; ok {
				mids = cm
			}
			for _, rawMid := range mids {
				mid := strings.TrimSpace(rawMid)
				if mid == "" || seen[mid] {
					continue
				}
				seen[mid] = true
				if changedIDs[mid] {
					dirty = true
				}
				if coldSet[mid] {
					hasCold = true
					addDep(mid)
				} else if st.Entries[mid] == nil {
					continue
				}
				if isContainer {
					traceMergeChain(mid, cur.depth+1)
				}
				if cur.depth+1 < maxDepth {
					q = append(q, qitem{id: mid, depth: cur.depth + 1})
				}
			}
		}
		return hasCold, needsColdClaims, dirty, coldDeps
	}

	type dirtyParent struct {
		id       string
		coldDeps []string
	}
	var toRefresh []dirtyParent
	hotIDs := make([]string, 0, len(hot))
	for id := range hot {
		if e := st.Entries[id]; e != nil && (len(e.Members) > 0 || len(e.Counters) > 0) {
			hotIDs = append(hotIDs, id)
		}
	}
	sort.Strings(hotIDs)

	for _, id := range hotIDs {
		e := st.Entries[id]
		if e == nil {
			continue
		}
		hasCold, needsColdClaims, dirty, coldDeps := inspectParent(e)
		if !hasCold && !needsColdClaims {
			if st.HasMemberSummary(e) {
				s.MutateEntry(id).MemberSummary = nil
			}
			continue
		}
		coldClaimsStale := (needsColdClaims && !st.EntryColdClaimsReady(e)) ||
			(!needsColdClaims && st.EntryColdClaimsVersion(e) != 0)
		if dirty || !st.HasMemberSummary(e) || coldClaimsStale || (e.Facet == entry.People && e.Grain != entry.Action) {
			toRefresh = append(toRefresh, dirtyParent{id: id, coldDeps: coldDeps})
		}
	}
	if len(toRefresh) == 0 {
		return nil
	}

	const parentBatchSize = 256
	for start := 0; start < len(toRefresh); start += parentBatchSize {
		end := min(start+parentBatchSize, len(toRefresh))
		batch := toRefresh[start:end]
		needCold := map[string]bool{}
		for _, dp := range batch {
			for _, dep := range dp.coldDeps {
				if st.Entries[dep] == nil {
					needCold[dep] = true
				}
			}
		}
		var coldOverlay map[string]*entry.Entry
		if len(needCold) > 0 {
			var err error
			coldOverlay, err = newCold.lookupBatch(needCold, true)
			if err != nil {
				return err
			}
		}
		lookup := func(id string) *entry.Entry {
			if e := st.Entries[id]; e != nil {
				return e
			}
			if coldOverlay != nil {
				return coldOverlay[id]
			}
			return nil
		}
		for _, dp := range batch {
			e := st.Entries[dp.id]
			if e == nil {
				continue
			}
			ms := buildEntryMemberSummaryWith(st, hot, e, getAllMerges, lookup)
			if ms != nil && !ms.IsEmpty() {
				internMemberSummary(ms)
				s.MutateEntry(dp.id).MemberSummary = ms
			} else if st.HasMemberSummary(e) {
				s.MutateEntry(dp.id).MemberSummary = nil
			}
		}
	}
	return nil
}
