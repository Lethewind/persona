package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRunHistoryPurgeScrubsMixedClaimsEventsAndPeriodicSidecars(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	histOnly := &entry.Entry{
		ID:      "e-hist-only",
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Text:    "history only garden note",
		Status:  entry.Candidate,
		Origin:  entry.Behavior,
		Count:   1,
		Updated: "2026-08-01T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/old-garden",
			Day:    "2026-08-01",
			N:      1,
			Who:    entry.WhoSelf,
			Role:   "user",
			Era:    entry.EraHistory,
		}},
	}
	mixedEv := []entry.Evidence{
		{
			Source:       entry.SrcChat,
			Ref:          "chats/old-garden",
			Day:          "2026-08-01",
			N:            1,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Space:        "greenhouse",
			Era:          entry.EraHistory,
		},
		{
			Source:       entry.SrcChat,
			Ref:          "chats/garden-club",
			Day:          "2026-12-01",
			N:            2,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Space:        "greenhouse",
		},
	}
	mixedClaims := entry.NewClaims()
	k := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}}, Ss: entry.ClaimStated, D: true}
	oH, err := entry.NewClaimObs(k, "", "", "chats/old-garden", "2026-08-01", true, []entry.ClaimCoord{
		{S: entry.SrcChat, Sp: "greenhouse", Cls: string(entry.SessionDirectHuman), Era: entry.EraHistory},
	})
	if err != nil {
		t.Fatal(err)
	}
	oL, err := entry.NewClaimObs(k, "", "", "chats/garden-club", "2026-12-01", false, []entry.ClaimCoord{
		{S: entry.SrcChat, Sp: "greenhouse", Cls: string(entry.SessionDirectHuman)},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = mixedClaims.Observe(oH)
	_, _ = mixedClaims.Observe(oL)
	mixedClaims.SetSeen(mixedEv)

	mixed := &entry.Entry{
		ID:       "e-mixed-garden",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Text:     "mist ferns in the greenhouse",
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Count:    3,
		Updated:  "2026-12-01T08:00:00Z",
		Evidence: mixedEv,
		Claims:   mixedClaims,
	}

	st.Lock()
	st.S.Entries[histOnly.ID] = histOnly
	st.S.Entries[mixed.ID] = mixed
	if err := st.AppendEvents(entry.Event{
		V:     entry.EventVersionV2,
		At:    mixed.Updated,
		Kind:  entry.EvCreate,
		Entry: mixed.ID,
		Patch: entry.MarshalPatch(&entry.EventPatch{Entry: mixed}),
	}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	// Seed periodic-evidence.jsonl and periodic-suggestions.jsonl with history-era citations and purged targets.
	evRecs := []curate.PeriodicEvidenceRecord{
		{
			ID: "pe-1", TargetID: histOnly.ID, TargetKind: "entry", SourceTier: "periodic", Pass: "curate_weekly",
			Period: "2026-W49", Day: "2026-12-06", Summary: "hist target",
			Provenance: []curate.PeriodicCitation{{EntryID: histOnly.ID, Ref: "chats/old-garden", Day: "2026-08-01", Era: entry.EraHistory}},
		},
		{
			ID: "pe-2", TargetID: mixed.ID, TargetKind: "entry", SourceTier: "periodic", Pass: "curate_weekly",
			Period: "2026-W49", Day: "2026-12-06", Summary: "mixed provenance", ProvenanceTotal: 2,
			Provenance: []curate.PeriodicCitation{
				{EntryID: mixed.ID, Ref: "chats/old-garden", Day: "2026-08-01", Era: entry.EraHistory},
				{EntryID: mixed.ID, Ref: "chats/garden-club", Day: "2026-12-01"},
			},
		},
	}
	var evLines []string
	for _, r := range evRecs {
		b, _ := json.Marshal(r)
		evLines = append(evLines, string(b))
	}
	if err := os.WriteFile(filepath.Join(dir, curate.PeriodicEvidenceFile), []byte(strings.Join(evLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sugRec := curate.PeriodicSuggestionRecord{
		ID: "ps-1", TargetID: mixed.ID, TargetKind: "entry", SourceTier: "periodic", Pass: "curate_weekly",
		Period: "2026-W49", Day: "2026-12-06", Action: "review",
		RelatedIDs: []string{histOnly.ID, "e-other"},
		Provenance: []curate.PeriodicCitation{
			{EntryID: histOnly.ID, Ref: "chats/old-garden", Day: "2026-08-01", Era: entry.EraHistory},
			{EntryID: mixed.ID, Ref: "chats/garden-club", Day: "2026-12-01"},
		},
	}
	sugRaw, _ := json.Marshal(sugRec)
	if err := os.WriteFile(filepath.Join(dir, curate.PeriodicSuggestionsFile), append(sugRaw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := runHistoryPurge(dir, false)
	if err != nil {
		t.Fatalf("runHistoryPurge: %v", err)
	}
	if rep.Report.PurgedEntries != 1 || rep.Report.TrimmedMixedClaims != 1 {
		t.Fatalf("unexpected purge report: %+v", rep.Report)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.S.Entries[histOnly.ID] != nil {
		t.Fatal("all-history entry was not deleted")
	}
	gotMixed := reopened.S.Entries[mixed.ID]
	if gotMixed == nil || len(gotMixed.Evidence) != 1 || gotMixed.Count != 3 {
		t.Fatalf("unexpected mixed entry after purge: %+v", gotMixed)
	}
	if ok, why := gotMixed.Claims.ReadableFor(gotMixed.Evidence); !ok {
		t.Fatalf("mixed Claims not readable after purge: %s", why)
	}

	// Event replay must reproduce post-purge mixed.Claims byte-for-byte.
	evs, err := reopened.Events()
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := curate.ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	wantC, _ := json.Marshal(gotMixed.Claims)
	gotC, _ := json.Marshal(replayed[mixed.ID].Claims)
	if string(gotC) != string(wantC) {
		t.Fatalf("replayed mixed Claims mismatch:\ngot =%s\nwant=%s", gotC, wantC)
	}

	// Verify periodic-evidence.jsonl dropped pe-1 and stripped era=history citation from pe-2.
	peRaw, err := os.ReadFile(filepath.Join(dir, curate.PeriodicEvidenceFile))
	if err != nil {
		t.Fatal(err)
	}
	peText := string(peRaw)
	if strings.Contains(peText, "pe-1") || strings.Contains(peText, "old-garden") {
		t.Fatalf("periodic-evidence.jsonl still contains purged/history data: %s", peText)
	}
	if !strings.Contains(peText, "pe-2") || !strings.Contains(peText, "chats/garden-club") {
		t.Fatalf("periodic-evidence.jsonl lost live citation: %s", peText)
	}

	// Verify periodic-suggestions.jsonl stripped purged related ID and history citation.
	psRaw, err := os.ReadFile(filepath.Join(dir, curate.PeriodicSuggestionsFile))
	if err != nil {
		t.Fatal(err)
	}
	psText := string(psRaw)
	if strings.Contains(psText, histOnly.ID) || strings.Contains(psText, "old-garden") {
		t.Fatalf("periodic-suggestions.jsonl still contains purged/history data: %s", psText)
	}
	if !strings.Contains(psText, "chats/garden-club") {
		t.Fatalf("periodic-suggestions.jsonl lost live citation: %s", psText)
	}
}

func TestRunHistoryPurgeFreezesUnfrozenMixedEntryAndEmitsClSetPatch(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	unfrozenMixed := &entry.Entry{
		ID:      "e-about-mixed-cli",
		Facet:   entry.Persona,
		Grain:   entry.Action,
		Text:    "keep kitchen aprons hung beside the pantry door",
		Origin:  entry.SelfReport,
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
		Status:  entry.Stable,
		Count:   1,
		Updated: "2026-11-01T08:00:00Z",
		Evidence: []entry.Evidence{
			{
				Source: entry.SrcAbout,
				Ref:    "about/me",
				Day:    "2026-11-01",
				N:      1,
				Who:    entry.WhoSelf,
				Role:   "user",
			},
			{
				Source: entry.SrcChat,
				Ref:    "chats/synth-hist-cli",
				Day:    "2015-06-01",
				N:      2,
				Who:    entry.WhoSelf,
				Role:   "user",
				Era:    entry.EraHistory,
			},
		},
	}

	st.Lock()
	st.S.Entries[unfrozenMixed.ID] = unfrozenMixed
	if err := st.AppendEvents(entry.Event{
		V:     entry.EventVersionV2,
		At:    unfrozenMixed.Updated,
		Kind:  entry.EvCreate,
		Entry: unfrozenMixed.ID,
		Patch: entry.MarshalPatch(&entry.EventPatch{Entry: unfrozenMixed}),
	}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	rep, err := runHistoryPurge(dir, false)
	if err != nil {
		t.Fatalf("runHistoryPurge: %v", err)
	}
	if len(rep.Report.FrozenMixedIDs) != 1 || rep.Report.FrozenMixedIDs[0] != unfrozenMixed.ID {
		t.Fatalf("expected FrozenMixedIDs=[%s], got %v", unfrozenMixed.ID, rep.Report.FrozenMixedIDs)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.S.Entries[unfrozenMixed.ID]
	if got == nil || got.Claims == nil || len(got.Claims.G) != 1 {
		t.Fatalf("expected frozen legacy Claims after purge, got %+v", got)
	}
	if !got.Claims.G[0].Dg || got.Claims.G[0].K.B != "" || got.Claims.G[0].K.Ss != entry.ClaimLegacy {
		t.Fatalf("unexpected frozen group: %+v", got.Claims.G[0])
	}

	// Verify the appended event patch used ClSet (not ClForget) and replays byte-for-byte.
	evs, err := reopened.Events()
	if err != nil {
		t.Fatal(err)
	}
	lastEv := evs[len(evs)-1]
	var patch entry.EventPatch
	if err := json.Unmarshal(lastEv.Patch, &patch); err != nil {
		t.Fatalf("unmarshal purge patch: %v", err)
	}
	if patch.ClSet == nil || len(patch.ClForget) != 0 {
		t.Fatalf("frozen mixed purge patch must emit ClSet (not ClForget), got clSet=%v clForget=%v", patch.ClSet != nil, patch.ClForget)
	}
	replayed, err := curate.ReplayEntries(evs)
	if err != nil {
		t.Fatalf("ReplayEntries: %v", err)
	}
	wantC, _ := json.Marshal(got.Claims)
	gotC, _ := json.Marshal(replayed[unfrozenMixed.ID].Claims)
	if string(gotC) != string(wantC) {
		t.Fatalf("replayed Claims mismatch:\ngot =%s\nwant=%s", gotC, wantC)
	}
	if ok, why := replayed[unfrozenMixed.ID].Claims.ReadableFor(replayed[unfrozenMixed.ID].Evidence); !ok {
		t.Fatalf("replayed Claims not readable: %s", why)
	}
}

func TestRunHistoryPurgeRefusesPendingLiveDelta(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.Entries["e-keep"] = &entry.Entry{
		ID:      "e-keep",
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Text:    "keep seed labels waterproof",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Count:   1,
		Updated: "2026-12-06T09:00:00Z",
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	beforeState, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:  store.LiveDeltaFastObserve,
		At:    "2026-12-07T09:00:00Z",
		Day:   "2026-12-07",
		RunID: "fast-pending",
		Entry: &entry.Entry{
			ID:     "e-pending-fast",
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Text:   "pending fast observation",
			Status: entry.Candidate,
			Origin: entry.Behavior,
		},
	}); err != nil {
		t.Fatalf("LiveDelta Append: %v", err)
	}

	for _, dry := range []bool{false, true} {
		if _, err := runHistoryPurge(dir, dry); err == nil || !strings.Contains(err.Error(), "live-delta.jsonl") {
			t.Fatalf("runHistoryPurge(dry=%v) error = %v, want refusal mentioning live-delta.jsonl", dry, err)
		}
	}

	afterState, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterState) != string(beforeState) {
		t.Fatal("refused history-purge must not modify state.json")
	}
}

func TestRunHistoryPurgeRefusesInProgressClaimsRereadAndBackups(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(s *store.State)
		wantMatch string
	}{
		{
			name: "non_empty_claims_reread",
			setup: func(s *store.State) {
				s.ClaimsReread = map[string][]string{
					"daily:2026-12-06:daily/21:rules/5": {"chats/garden-live@2026-12-06"},
				}
			},
			wantMatch: "claims_reread",
		},
		{
			name: "non_empty_claims_reread_backups",
			setup: func(s *store.State) {
				s.ClaimsRereadBackups = map[string]map[string]map[string]*entry.Claims{
					"daily:2026-12-06:daily/21:rules/5": {
						"chats/garden-live@2026-12-06": {
							"e-keep": entry.NewClaims(),
						},
					},
				}
			},
			wantMatch: "claims_reread_backups",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			st.Lock()
			st.S.Entries["e-keep"] = &entry.Entry{
				ID:      "e-keep",
				Facet:   entry.Interaction,
				Grain:   entry.Action,
				Text:    "keep seed labels waterproof",
				Status:  entry.Stable,
				Origin:  entry.Behavior,
				Count:   1,
				Updated: "2026-12-06T09:00:00Z",
			}
			tc.setup(st.S)
			if err := st.Save(); err != nil {
				st.Unlock()
				t.Fatal(err)
			}
			st.Unlock()

			beforeState, err := os.ReadFile(filepath.Join(dir, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			for _, dry := range []bool{false, true} {
				if _, err := runHistoryPurge(dir, dry); err == nil || !strings.Contains(err.Error(), tc.wantMatch) {
					t.Fatalf("runHistoryPurge(dry=%v) error = %v, want refusal mentioning %s", dry, err, tc.wantMatch)
				}
			}
			afterState, err := os.ReadFile(filepath.Join(dir, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			if string(afterState) != string(beforeState) {
				t.Fatal("refused history-purge must not modify state.json")
			}
		})
	}
}
