package curate

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// ClaimsRecoveryReport summarizes a startup rollback recovery scan of the
// event log for entries whose Entry.Claims field was stripped by an older
// binary rewriting state.json.
type ClaimsRecoveryReport struct {
	Scanned          int `json:"scanned"`
	MissingClaims    int `json:"missing_claims"`
	EventsRead       int `json:"events_read"`
	Rebuilt          int `json:"rebuilt"`
	Refrozen         int `json:"refrozen"`
	Refused          int `json:"refused"`
	ArchiveTruncated int `json:"archive_truncated"`
}

type claimsRecoveryTrack struct {
	sawClaims       bool
	hasBaseline     bool
	baselineMissing bool
	hasEvBase       bool
	claims          *entry.Claims
	// ev keeps only the five digest fields (Source, Ref, Day, N, Seq) needed
	// by ClaimsSeenDigest and 60-line tail trimming, avoiding retaining quotes
	// or other payload fields in heap during recovery.
	ev []entry.Evidence
}

func compactEvidenceStubs(src []entry.Evidence) []entry.Evidence {
	if len(src) == 0 {
		return nil
	}
	out := make([]entry.Evidence, len(src))
	for i, row := range src {
		out[i] = entry.Evidence{
			Source: row.Source,
			Ref:    row.Ref,
			Day:    row.Day,
			N:      row.N,
			Seq:    row.Seq,
		}
	}
	return out
}

// NeedsClaimsRollbackRecovery reports whether st should scan the event log at
// startup for rollback-stripped Claims. It exits immediately with zero event
// I/O when state is empty, when any hot entry already carries Claims, or when
// the state directory lacks the claims-written marker (meaning this state has
// never persisted Claims yet).
func NeedsClaimsRollbackRecovery(st *store.Store) bool {
	if st == nil || st.S == nil || st.Dir == "" || len(st.S.Entries) == 0 {
		return false
	}
	for _, e := range st.S.Entries {
		if e != nil && e.Claims != nil {
			return false
		}
	}
	return store.HasClaimsWrittenMarker(st.Dir)
}

// RecoverClaimsFromEvents inspects archived and active event logs when hot
// entries in st.S.Entries lack Claims. A fast first pass identifies only entry
// IDs whose events carry Entry.Claims or cl_* patches without decoding
// non-claims events; the second pass replays only those candidate IDs using
// compact 5-field evidence stubs and verifies each result with
// ReadableFor(e.Evidence). When the baseline was pruned by archive rotation or
// an older binary modified evidence rows (causing seen_mismatch), recovery
// falls back to entry.LegacyClaims (refrozen) or leaves Claims=nil (refused
// when legacy dates are outside the key domain).
//
// Recovery covers hot entries only; cold-tier archive segments rewritten by an
// older binary are not reconstructed here.
//
// Call with st.Lock() held. The caller persists st.Save() when Rebuilt > 0 or
// Refrozen > 0.
func RecoverClaimsFromEvents(st *store.Store) (ClaimsRecoveryReport, error) {
	var rep ClaimsRecoveryReport
	if st == nil || st.S == nil || st.Dir == "" || len(st.S.Entries) == 0 {
		return rep, nil
	}
	missing := map[string]bool{}
	for id, e := range st.S.Entries {
		rep.Scanned++
		if e != nil && e.Claims == nil {
			missing[id] = true
		}
	}
	rep.MissingClaims = len(missing)
	if len(missing) == 0 {
		return rep, nil
	}

	// Fast exit when neither active events.jsonl nor archived event segments exist.
	segs, err := st.EventArchiveSegments()
	if err != nil {
		return rep, err
	}
	_, statErr := os.Stat(filepath.Join(st.Dir, "events.jsonl"))
	if len(segs) == 0 && os.IsNotExist(statErr) {
		return rep, nil
	}

	// Pass 1: find only missing entry IDs that ever wrote Claims or cl_* patches,
	// avoiding JSON decoding and track heap retention for legacy-only entries.
	claimsNeedle := []byte(`"claims"`)
	clPatchNeedle := []byte(`"cl_`)
	candidates := map[string]bool{}
	err = st.StreamEvents(func(ev *entry.Event) error {
		rep.EventsRead++
		if ev == nil || ev.Kind == entry.EvExport {
			return nil
		}
		if ev.V < entry.EventVersionV2 {
			if len(ev.Data) == 0 || !bytes.Contains(ev.Data, claimsNeedle) {
				return nil
			}
			if ev.Entry != "" {
				if missing[ev.Entry] {
					candidates[ev.Entry] = true
				}
				return nil
			}
			var stub struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(ev.Data, &stub) == nil && missing[stub.ID] {
				candidates[stub.ID] = true
			}
			return nil
		}
		if len(ev.Patch) == 0 {
			return nil
		}
		if ev.Entry != "" && !missing[ev.Entry] {
			return nil
		}
		if !bytes.Contains(ev.Patch, clPatchNeedle) && !bytes.Contains(ev.Patch, claimsNeedle) {
			return nil
		}
		if ev.Entry != "" {
			candidates[ev.Entry] = true
			return nil
		}
		var stub struct {
			Entry *struct {
				ID string `json:"id"`
			} `json:"entry"`
		}
		if json.Unmarshal(ev.Patch, &stub) == nil && stub.Entry != nil && missing[stub.Entry.ID] {
			candidates[stub.Entry.ID] = true
		}
		return nil
	})
	if err != nil {
		return rep, err
	}
	if len(candidates) == 0 {
		return rep, nil
	}

	// Pass 2: replay only candidate entries with compact 5-field evidence stubs.
	tracks := make(map[string]*claimsRecoveryTrack, len(candidates))
	trackOf := func(id string) *claimsRecoveryTrack {
		tr := tracks[id]
		if tr == nil {
			tr = &claimsRecoveryTrack{}
			tracks[id] = tr
		}
		return tr
	}

	err = st.StreamEvents(func(ev *entry.Event) error {
		if ev == nil || ev.Kind == entry.EvExport {
			return nil
		}
		if ev.V < entry.EventVersionV2 {
			if len(ev.Data) == 0 || (ev.Entry != "" && !candidates[ev.Entry]) {
				return nil
			}
			var e entry.Entry
			if json.Unmarshal(ev.Data, &e) != nil || e.ID == "" || !candidates[e.ID] {
				return nil
			}
			tr := trackOf(e.ID)
			tr.ev = compactEvidenceStubs(e.Evidence)
			tr.hasEvBase = true
			if e.Claims != nil {
				tr.sawClaims = true
				tr.hasBaseline = true
				tr.baselineMissing = false
				tr.claims = e.Claims.Clone()
			}
			return nil
		}

		if len(ev.Patch) == 0 {
			return nil
		}
		if ev.Entry != "" && !candidates[ev.Entry] {
			return nil
		}
		var p entry.EventPatch
		if json.Unmarshal(ev.Patch, &p) != nil {
			return nil
		}
		if p.Entry != nil {
			if p.Entry.ID == "" || !candidates[p.Entry.ID] {
				return nil
			}
			tr := trackOf(p.Entry.ID)
			tr.ev = compactEvidenceStubs(p.Entry.Evidence)
			tr.hasEvBase = true
			if p.Entry.Claims != nil {
				tr.sawClaims = true
				tr.hasBaseline = true
				tr.baselineMissing = false
				tr.claims = p.Entry.Claims.Clone()
			}
			return nil
		}
		if !candidates[ev.Entry] {
			return nil
		}
		tr := trackOf(ev.Entry)
		if p.EvClear {
			tr.ev = nil
			tr.hasEvBase = true
		} else if len(p.EvSet) > 0 {
			tr.ev = compactEvidenceStubs(p.EvSet)
			tr.hasEvBase = true
		} else if len(p.EvAdd) > 0 {
			tr.ev = trimEvidence(append(tr.ev, compactEvidenceStubs(p.EvAdd)...))
		}
		if p.ClSet != nil {
			tr.sawClaims = true
			tr.hasBaseline = true
			tr.baselineMissing = false
			tr.claims = p.ClSet.Clone()
		}
		if len(p.ClForget) > 0 {
			tr.sawClaims = true
			if tr.claims != nil && tr.claims.V >= 1 && tr.claims.V <= entry.ClaimsVersion {
				for _, fg := range p.ClForget {
					switch {
					case fg.Era != "":
						_, _ = tr.claims.ForgetEra(fg.Era)
					case fg.R != "" && fg.Day != "":
						_, _ = tr.claims.ForgetDay(fg.R, fg.Day)
					case fg.R != "":
						_, _ = tr.claims.ForgetUnit(fg.R)
					}
				}
			} else if !tr.hasBaseline {
				tr.baselineMissing = true
			}
		}
		if len(p.ClObs) > 0 {
			tr.sawClaims = true
			if tr.hasBaseline && tr.claims != nil && tr.claims.V >= 1 && tr.claims.V <= entry.ClaimsVersion {
				for _, obs := range p.ClObs {
					_ = tr.claims.Apply(obs)
				}
			} else if !tr.hasBaseline {
				tr.baselineMissing = true
			}
		}
		if tr.claims != nil && tr.claims.V >= 1 && tr.claims.V <= entry.ClaimsVersion {
			if len(p.ClForget) > 0 || len(p.ClObs) > 0 || (p.ClSet != nil && tr.hasEvBase) {
				tr.claims.SetSeen(tr.ev)
			}
		}
		return nil
	})
	if err != nil {
		return rep, err
	}

	for _, id := range sortedKeys(tracks) {
		tr := tracks[id]
		if !tr.sawClaims {
			continue
		}
		e := st.S.Entries[id]
		if e == nil || e.Claims != nil {
			continue
		}
		if tr.hasBaseline && !tr.baselineMissing && tr.claims != nil {
			if ok, _ := tr.claims.ReadableFor(e.Evidence); ok {
				e = st.MutateEntry(id)
				e.Claims = tr.claims
				store.InternEntry(e)
				rep.Rebuilt++
				continue
			}
		} else {
			rep.ArchiveTruncated++
		}
		// Fallback: re-freeze legacy group from current entry-level fields.
		lc, lerr := entry.LegacyClaims(e, entry.ClaimBirthChannel(e))
		if lerr != nil {
			rep.Refused++
			continue
		}
		e = st.MutateEntry(id)
		e.Claims = lc
		store.InternEntry(e)
		rep.Refrozen++
	}
	return rep, nil
}
