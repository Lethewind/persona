package memsrc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func stripEntriesIndexForE2E(t *testing.T, dir string) {
	t.Helper()
	manPath := filepath.Join(dir, store.ColdDirName, store.ColdManifestName)
	raw, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatalf("read cold manifest: %v", err)
	}
	var man store.ColdManifest
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatalf("decode cold manifest: %v", err)
	}
	kept := make([]store.ColdSegment, 0, len(man.Segments))
	for _, seg := range man.Segments {
		if seg.Kind == "entries_index" {
			_ = os.Remove(filepath.Join(dir, store.ColdDirName, seg.File))
			continue
		}
		kept = append(kept, seg)
	}
	man.Segments = kept
	nb, err := json.MarshalIndent(&man, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manPath, append(nb, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestOnlineProfileSummaryAndColdContainerZeroFullScanParity verifies end-to-end
// that after backfilling ColdClaims + sparse cold entries_index, an online
// memory.entries build with cold profile-summary points, cold person entries,
// and backfilled cold-member containers triggers ColdScanHook == 0 and produces
// output 100% DeepEqual to an all-hot state across both claims_read=on and shadow.
func TestOnlineProfileSummaryAndColdContainerZeroFullScanParity(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)
	t.Setenv("ENKEEP_COLD_TIER", "on")

	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	makeClaimedEntry := func(id, text, proj, day string, facet entry.Facet, status entry.Status, person string) *entry.Entry {
		ev := []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/" + id,
			Day:          day,
			N:            1,
			Workspace:    proj,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
		}}
		cl := entry.NewClaims()
		var sc []entry.ClaimScope
		ss := entry.ClaimDefaulted
		if proj != "" {
			sc = []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}
			ss = entry.ClaimStated
		}
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: sc, Ss: ss, D: proj != ""},
			"", "", "chats/"+id, day, false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: proj, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Observe(obs); err != nil {
			t.Fatal(err)
		}
		cl.SetSeen(ev)
		return &entry.Entry{
			ID:       id,
			Facet:    facet,
			Kind:     entry.KindRule,
			Grain:    entry.Action,
			Status:   status,
			Origin:   entry.Behavior,
			Person:   person,
			Text:     text,
			First:    day,
			Last:     day,
			Count:    2,
			Evidence: ev,
			Claims:   cl,
		}
	}

	dir := t.TempDir()
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stFile.Lock()
	stFile.S.ActiveDays = []string{oldDay, asOf}
	stFile.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "project-maple", Name: "project-maple"},
			{ID: "project-cedar", Name: "project-cedar"},
		},
	}
	stFile.S.Contacts = map[string]*entry.Contact{
		"person:morgan": {Person: "person:morgan", Name: "Morgan", First: oldDay, Last: asOf},
	}

	// Cold profile-summary source points (dormant so they migrate to cold).
	profilePts := make([]profile.Point, 0, 12)
	for i := 0; i < 12; i++ {
		pid := fmt.Sprintf("synth-cold-prof-%02d", i)
		e := makeClaimedEntry(pid, fmt.Sprintf("Synthetic archived preference %02d", i), "", oldDay, entry.Workflow, entry.Dormant, "")
		stFile.S.Entries[pid] = e
		profilePts = append(profilePts, profile.Point{ID: pid, Text: fmt.Sprintf("Synthetic summary point %02d", i)})
	}
	// One hot profile-summary point.
	hotProf := makeClaimedEntry("synth-hot-prof-00", "Synthetic active preference", "", asOf, entry.Workflow, entry.Stable, "")
	stFile.S.Entries[hotProf.ID] = hotProf
	profilePts = append(profilePts, profile.Point{ID: hotProf.ID, Text: "Synthetic hot summary point"})

	// Cold person entry + cold member under a hot container.
	coldPerson := makeClaimedEntry("synth-cold-person-01", "Morgan prefers morning reviews", "", oldDay, entry.People, entry.Dormant, "person:morgan")
	stFile.S.Entries[coldPerson.ID] = coldPerson

	coldMember := makeClaimedEntry("synth-cold-member-01", "Verify build checksums before release", "project-maple", oldDay, entry.Workflow, entry.Dormant, "")
	stFile.S.Entries[coldMember.ID] = coldMember

	hotContainer := &entry.Entry{
		ID:      "synth-hot-container-01",
		Facet:   entry.Workflow,
		Kind:    entry.KindRule,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Always verify release artifacts before publishing",
		Members: []string{coldMember.ID},
		First:   oldDay,
		Last:    asOf,
		Count:   3,
	}
	stFile.S.Entries[hotContainer.ID] = hotContainer

	for i := 0; i < 10; i++ {
		hid := fmt.Sprintf("synth-hot-rule-%02d", i)
		stFile.S.Entries[hid] = makeClaimedEntry(hid, fmt.Sprintf("Synthetic active operational rule %02d", i), "project-cedar", asOf, entry.Workflow, entry.Stable, "")
	}

	if err := stFile.Save(); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	if err := stFile.Retier(asOf); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	// Strip ColdClaimsVersion and entries_index to simulate a legacy snapshot before backfill.
	stFile.MutateEntry(hotContainer.ID).InvalidateColdClaimsSummary()
	if _, err := stFile.SaveHotStateOnly(); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	stFile.Unlock()
	_ = stFile.Close()
	stripEntriesIndexForE2E(t, dir)

	// Run backfill-cold-claims apply, then verify idempotent 0-change rerun.
	sBF, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	sBF.Lock()
	rep1, err := sBF.BackfillColdClaims(store.BackfillColdClaimsOptions{})
	sBF.Unlock()
	if err != nil {
		t.Fatalf("BackfillColdClaims apply: %v", err)
	}
	if !rep1.ColdEntriesIndexBuilt || rep1.ContainersUpdated != 1 || !rep1.StateWritten {
		t.Fatalf("unexpected first backfill report: %+v", rep1)
	}
	sBF.Lock()
	rep2, err := sBF.BackfillColdClaims(store.BackfillColdClaimsOptions{})
	sBF.Unlock()
	if err != nil {
		t.Fatalf("BackfillColdClaims rerun: %v", err)
	}
	if rep2.ColdEntriesIndexBuilt || rep2.ContainersUpdated != 0 || rep2.StateWritten {
		t.Fatalf("expected idempotent 0-change backfill rerun, got %+v", rep2)
	}
	_ = sBF.Close()

	// Reopen tiered state (unloaded cold) and load all-hot reference state via store.Load.
	tiered, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tiered.Close() })
	allHot, err := store.Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	sum := &profile.Summary{
		GeneratedAt: asOf + "T00:00:00Z",
		Overview:    "Synthetic overview summary.",
		Sections: []profile.Section{
			{Facet: entry.Workflow, Group: "smooth", Points: profilePts},
		},
	}

	known := settle.KnownProjectsFromKB(tiered.S.Exits.Projects)
	knownSet := settle.BindKnownProjectSet(known)
	placeIdx := BuildWirePlaceIndex(tiered.S.Exits.Projects, nil, nil, nil)

	for _, mode := range []string{exitline.ClaimsReadOn, exitline.ClaimsReadShadow} {
		t.Run("mode_"+mode, func(t *testing.T) {
			ClearPagePoolCache()
			var scans atomic.Int64
			tiered.S.ColdScanHook = func() { scans.Add(1) }

			runAllPages := func(st *store.State) ([]Entry, Counts) {
				ClearPagePoolCache()
				src := &exitline.ClaimsSource{
					Mode:              mode,
					Lookup:            store.EntryLookup(st),
					HotLookup:         store.HotEntryLookup(st),
					LookupUncached:    true,
					CorrectionsLoaded: true,
					GroupOf:           settle.DefaultCorrectionGroupID,
					KnownProjects:     known,
					KnownProjectSet:   knownSet,
				}
				params := Params{
					Limit:             10,
					ResidentBytes:     ApplicabilityMaxResidentBytes,
					AsOfDay:           asOf,
					StandingProfile:   StandingProfileApplicability,
					UnifiedLine:       true,
					ClaimsSource:      src,
					WireApplicability: true,
					WireHubReincluded: true,
					WirePlaceIndex:    placeIdx,
					WireBase:          WireReadingBase{KnownProjects: known, KnownProjectSet: knownSet},
					WireSource:        src,
				}
				var all []Entry
				var firstCounts Counts
				for page := 0; page < 10; page++ {
					res, counts, err := HubPageWith(st, sum, nil, params)
					if err != nil {
						t.Fatalf("HubPageWith page %d: %v", page, err)
					}
					if page == 0 {
						firstCounts = counts
					}
					all = append(all, res.Entries...)
					if !res.HasMore || res.After == "" {
						break
					}
					params.After = res.After
				}
				return all, firstCounts
			}

			gotEntries, gotCounts := runAllPages(tiered.S)
			if scans.Load() != 0 {
				t.Fatalf("mode=%s online tiered HubPageWith triggered %d ColdScanHook calls, want 0", mode, scans.Load())
			}

			wantEntries, wantCounts := runAllPages(allHot)
			if !reflect.DeepEqual(gotEntries, wantEntries) {
				gb, _ := json.Marshal(gotEntries)
				wb, _ := json.Marshal(wantEntries)
				t.Fatalf("mode=%s tiered vs all-hot entries diverged:\ngot:  %s\nwant: %s", mode, gb, wb)
			}
			if gotCounts.Entries != wantCounts.Entries || gotCounts.Standing != wantCounts.Standing {
				t.Fatalf("mode=%s counts mismatch: got=%+v want=%+v", mode, gotCounts, wantCounts)
			}
		})
	}
}
