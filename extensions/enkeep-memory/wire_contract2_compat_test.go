package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

func TestDecodeMemoryParamsForwardCompatAndValidation(t *testing.T) {
	// Unknown future fields AND syntactically valid unknown enum values from newer Hubs
	// must be accepted cleanly without failing the page.
	raw := json.RawMessage(`{
		"contribution": "memory",
		"limit": 50,
		"space": "greenhouse",
		"domain": "future_domain",
		"query": "irrigation",
		"projects": ["greenhouse", "", "  ", "orchard"],
		"layers": ["interaction_rule", "stance", "future_layer", ""],
		"future_cursor_version": 2,
		"future_client_hints": {"compact": true, "tags": ["v2"]}
	}`)
	var p memsrc.Params
	if err := decodeMemoryParams(raw, &p); err != nil {
		t.Fatalf("decodeMemoryParams rejected forward-compatible params: %v", err)
	}
	if p.Contribution != "memory" || p.Limit != 50 || p.Space != "greenhouse" || p.Domain != "future_domain" || p.Query != "irrigation" {
		t.Fatalf("unexpected decoded params: %+v", p)
	}
	if len(p.Projects) != 2 || len(p.Layers) != 3 {
		t.Fatalf("expected empty elements stripped from projects/layers, got projects=%v layers=%v", p.Projects, p.Layers)
	}

	// Whitespace-only projects/layers arrays must strip to nil and NOT trigger scene mode.
	var emptyArrays memsrc.Params
	if err := decodeMemoryParams(json.RawMessage(`{"contribution":"memory","limit":10,"projects":["","  "],"layers":["  "]}`), &emptyArrays); err != nil {
		t.Fatalf("empty-element arrays should decode cleanly: %v", err)
	}
	if emptyArrays.HasSceneParams() {
		t.Fatalf("empty-element projects/layers must not trigger HasSceneParams: %+v", emptyArrays)
	}

	// Type errors, oversize strings/arrays, and malformed enum identifiers must still be rejected.
	invalidCases := []struct {
		name string
		raw  string
	}{
		{name: "malformed_domain_chars", raw: `{"contribution":"memory","limit":10,"domain":"bad domain!"}`},
		{name: "malformed_layer_chars", raw: `{"contribution":"memory","limit":10,"layers":["fact","bad/layer!"]}`},
		{name: "oversize_space", raw: `{"contribution":"memory","limit":10,"space":"` + strings.Repeat("a", 129) + `"}`},
		{name: "bad_json_type", raw: `{"contribution":"memory","limit":"not-an-int"}`},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			var out memsrc.Params
			if err := decodeMemoryParams(json.RawMessage(tc.raw), &out); err == nil {
				t.Fatalf("expected validation error for %s, got nil (%+v)", tc.name, out)
			}
		})
	}
}

func TestAppMemoryRPCForwardCompatUnknownFieldsAndRetiredSourceWiring(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries["e-gh-1"] = &entry.Entry{
		ID:      "e-gh-1",
		Facet:   entry.World,
		Grain:   entry.Action,
		Type:    "decision",
		Text:    "Schedule greenhouse misting at sunrise.",
		Status:  entry.Stable,
		Domain:  entry.Work,
		Last:    "2026-12-10",
		Updated: "2026-12-10",
		Object:  "greenhouse",
		Scopes:  []entry.Scope{{Kind: entry.ScopeProject, Name: "greenhouse"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/greenhouse-room", Day: "2026-12-10", N: 5,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Mist the greenhouse at sunrise.",
		}},
	}
	st.S.Entries["e-retired-standing"] = &entry.Entry{
		ID:      "e-retired-standing",
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Type:    "boundary",
		Text:    "Follow docs/legacy-greenhouse.md for valve sealing.",
		Status:  entry.Stable,
		Pinned:  true,
		Origin:  entry.SelfReport,
		Last:    "2026-12-10",
		Updated: "2026-12-10",
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/greenhouse-room", Day: "2026-12-10", N: 6,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Follow docs/legacy-greenhouse.md.",
		}},
	}
	st.S.Entries["e-valid-readme"] = &entry.Entry{
		ID:      "e-valid-readme",
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Type:    "boundary",
		Text:    "Check README.md before releasing updates.",
		Status:  entry.Stable,
		Pinned:  true,
		Origin:  entry.SelfReport,
		Last:    "2026-12-10",
		Updated: "2026-12-10",
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/greenhouse-room", Day: "2026-12-10", N: 7,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Check README.md first.",
		}},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	// Register an explicitly retired doc in stateDir/retired_sources.json to prove
	// production service path wires ActiveSources into nucleus4k compilation.
	if err := os.WriteFile(filepath.Join(dir, retiredSourcesFile), []byte(`["docs/legacy-greenhouse.md"]`), 0o600); err != nil {
		t.Fatal(err)
	}

	a := newApp()
	a.c = &curate.Curator{St: st, Cfg: curate.Defaults(), Live: &curate.Live{}}
	a.c.Publish()

	// Older Hub request without new fields works unchanged.
	resAny, err := a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":10}`))
	if err != nil {
		t.Fatalf("legacy RPC failed: %v", err)
	}
	legacyRes := resAny.(memsrc.Result)
	if len(legacyRes.Entries) == 0 {
		t.Fatalf("expected entries in legacy response")
	}
	// Legacy response without scene params must omit Contract 2 additive fields.
	if legacyRes.Entries[0].Layer != "" || legacyRes.Entries[0].Topic != "" || legacyRes.Entries[0].SpeakerVerified != nil {
		t.Fatalf("legacy response leaked Contract 2 fields: %+v", legacyRes.Entries[0])
	}

	// Newer Hub request with scene params + unknown future field succeeds and emits topic/layer/domain.
	resAny2, err := a.memory(context.Background(), "entries", json.RawMessage(`{
		"contribution": "memory",
		"limit": 10,
		"domain": "work",
		"layers": ["fact"],
		"projects": ["greenhouse"],
		"unknown_future_flag": "v2"
	}`))
	if err != nil {
		t.Fatalf("forward-compat RPC failed: %v", err)
	}
	c2Res := resAny2.(memsrc.Result)
	if len(c2Res.Entries) != 1 {
		t.Fatalf("expected 1 filtered entry, got %d (%+v)", len(c2Res.Entries), c2Res.Entries)
	}
	got := c2Res.Entries[0]
	if got.Layer != memsrc.WireLayerFact || got.Domain != memsrc.WireDomainWork || got.Topic != "greenhouse" {
		t.Fatalf("unexpected Contract 2 metadata: %+v", got)
	}
	if got.SpeakerVerified != nil {
		t.Fatalf("expected SpeakerVerified=nil by default, got %v", *got.SpeakerVerified)
	}

	// Unknown but syntactically valid future domain returns 0 entries cleanly (never errors).
	resFuture, err := a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":10,"domain":"future_domain"}`))
	if err != nil {
		t.Fatalf("unknown valid domain must not fail whole page: %v", err)
	}
	if len(resFuture.(memsrc.Result).Entries) != 0 {
		t.Fatalf("expected 0 entries for unknown future domain, got %+v", resFuture)
	}

	// Malformed domain returns ext.Error with code="invalid".
	_, err = a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":10,"domain":"bad domain!"}`))
	var extErr *ext.Error
	if err == nil || !errorAsExt(err, &extErr) || extErr.Code != "invalid" {
		t.Fatalf("expected invalid ext.Error, got %v", err)
	}

	// Switch standing_profile to nucleus4k: retired_sources.json excludes e-retired-standing
	// from standing while keeping unregistered README.md (e-valid-readme) in standing.
	a.c.Cfg.StandingProfile = memsrc.StandingProfileNucleus4K
	resNucAny, err := a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":50}`))
	if err != nil {
		t.Fatalf("nucleus4k RPC failed: %v", err)
	}
	nucRes := resNucAny.(memsrc.Result)
	standingByID := map[string]bool{}
	for _, e := range nucRes.Entries {
		if e.Standing {
			standingByID[e.ID] = true
		}
	}
	if standingByID["e-retired-standing"] {
		t.Fatalf("explicitly retired source entry must be excluded from nucleus4k standing via production wiring")
	}
	if !standingByID["e-valid-readme"] {
		t.Fatalf("unregistered README.md entry must remain in nucleus4k standing; standing=%v", standingByID)
	}
}

func errorAsExt(err error, dst **ext.Error) bool {
	if e, ok := err.(*ext.Error); ok {
		*dst = e
		return true
	}
	return false
}

func TestMemsrcEntryEqualCoversContract2Fields(t *testing.T) {
	tr := true
	fa := false
	base := memsrc.Entry{
		ID:              "e-1",
		Text:            "Keep greenhouse vents closed during hail.",
		Facet:           "workflow",
		Status:          "active",
		Standing:        true,
		Rank:            980,
		Subjects:        []string{"greenhouse"},
		Layer:           memsrc.WireLayerInteractionRule,
		Domain:          memsrc.WireDomainGeneral,
		Topic:           "greenhouse",
		SourceRef:       "chats/c1@2026-12-10#n1",
		UpdatedAt:       "2026-12-10",
		SpeakerVerified: &tr,
		Where:           &settle.WireWhere{Mode: settle.WireModeAny},
	}
	if !memsrcEntryEqual(base, base) {
		t.Fatal("identical entries must compare equal")
	}

	// Nil vs empty Places slice in Where serialize to identical JSON and must compare equal.
	emptySliceWhere := base
	emptySliceWhere.Where = &settle.WireWhere{Mode: settle.WireModeAny, Places: []settle.WirePlace{}}
	if !memsrcEntryEqual(base, emptySliceWhere) {
		t.Fatal("Where with nil vs empty Places slice must compare equal by JSON")
	}

	diffTopic := base
	diffTopic.Topic = "library"
	if memsrcEntryEqual(base, diffTopic) {
		t.Fatal("entries with different Topic must not compare equal")
	}

	diffSpeakerNil := base
	diffSpeakerNil.SpeakerVerified = nil
	if memsrcEntryEqual(base, diffSpeakerNil) {
		t.Fatal("entries with *true vs nil SpeakerVerified must not compare equal")
	}

	diffSpeakerFalse := base
	diffSpeakerFalse.SpeakerVerified = &fa
	if memsrcEntryEqual(base, diffSpeakerFalse) {
		t.Fatal("entries with *true vs *false SpeakerVerified must not compare equal")
	}

	diffLayer := base
	diffLayer.Layer = memsrc.WireLayerFact
	if memsrcEntryEqual(base, diffLayer) {
		t.Fatal("entries with different Layer must not compare equal")
	}
}

func TestExitGateVerifyNoLossFromBaseline(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.ActiveDays = []string{"2026-12-10"}
	st.S.Entries["e-hard-1"] = &entry.Entry{
		ID:     "e-hard-1",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "boundary",
		Text:   "Confirm before publishing public notes.",
		Status: entry.Stable,
		Pinned: true,
		Origin: entry.SelfReport,
		Last:   "2026-12-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/main-1", Day: "2026-12-10", N: 1,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Always confirm before publishing.",
		}},
	}
	st.S.Entries["e-tool-1"] = &entry.Entry{
		ID:     "e-tool-1",
		Facet:  entry.Tools,
		Grain:  entry.Action,
		Type:   "procedure",
		Text:   "Run greenhouse humidity sensor check before watering.",
		Status: entry.Stable,
		Domain: entry.Work,
		Object: "greenhouse-sensor",
		Last:   "2026-12-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "greenhouse"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/gh-1", Day: "2026-12-10", N: 2,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Check humidity sensor first.",
		}},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	baselinePath := filepath.Join(t.TempDir(), "baseline.json")
	baselineBytes, _ := json.Marshal(map[string]any{
		"standing_ids": []string{"e-hard-1", "e-tool-1"},
	})
	if err := os.WriteFile(baselinePath, baselineBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := verifyZeroLossFromBaseline(baselinePath, dir, "off", "en", "2026-12-10")
	if err != nil {
		t.Fatalf("verifyZeroLossFromBaseline: %v", err)
	}
	if !rep.Pass || rep.CoverageRate != 1.0 || len(rep.LostIDs) != 0 || len(rep.LowRankMigratedIDs) != 0 {
		t.Fatalf("expected 100%% zero-loss pass, got %+v", rep)
	}
	if rep.Nucleus4KStandingBytes > memsrc.Nucleus4KContentBudgetBytes {
		t.Fatalf("standing bytes %d exceeded 3800 B content cap", rep.Nucleus4KStandingBytes)
	}
}

func TestVerifyZeroLossGateNegativeCasesMustFail(t *testing.T) {
	// Case 1: Empty / unrecognized / zero-standing baseline JSON must return an error, never pass.
	emptyPayloads := []string{
		`{}`,
		`{"entries":[]}`,
		`{"standing":["e-1"]}`,
		`[{"id":"e-1","standing":false,"status":"active"}]`,
		`{"entries":[{"id":"e-1","standing":false,"status":"active"}]}`,
	}
	for i, payload := range emptyPayloads {
		if ids, err := parseBaselineStandingIDs([]byte(payload)); err == nil {
			t.Fatalf("case 1.%d (%s): expected error for empty/unrecognized baseline, got ids=%v", i, payload, ids)
		}
	}
	if rep := memsrc.VerifyZeroLossPool(nil, []memsrc.Entry{{ID: "e-1", Text: "ok", Status: "active", Standing: true}}, nil); rep.Pass {
		t.Fatalf("VerifyZeroLossPool with empty baseline must FAIL, got %+v", rep)
	}

	// Case 2: Missing 1 baseline ID must FAIL.
	repLost := memsrc.VerifyZeroLossPool([]string{"e-1", "e-missing"}, []memsrc.Entry{
		{ID: "e-1", Text: "Confirm before publishing.", Status: "active", Standing: true, Domain: memsrc.WireDomainGeneral},
	}, nil)
	if repLost.Pass || len(repLost.LostIDs) != 1 || repLost.LostIDs[0] != "e-missing" {
		t.Fatalf("missing baseline ID must FAIL, got %+v", repLost)
	}

	// Case 3: Migrated active entry with rank < 760 must FAIL.
	repLowRank := memsrc.VerifyZeroLossPool([]string{"e-1", "e-migrated"}, []memsrc.Entry{
		{ID: "e-1", Text: "Confirm before publishing.", Status: "active", Standing: true, Domain: memsrc.WireDomainGeneral},
		{ID: "e-migrated", Text: "Check humidity sensor.", Status: "active", Standing: false, Rank: 650},
	}, nil)
	if repLowRank.Pass || len(repLowRank.LowRankMigratedIDs) != 1 || repLowRank.LowRankMigratedIDs[0] != "e-migrated" {
		t.Fatalf("migrated entry with rank < 760 must FAIL, got %+v", repLowRank)
	}

	// Case 4: Standing containing where.mode=="limited", domain=="life", facet=="tools",
	// or body bytes > 3800 must FAIL.
	repLimited := memsrc.VerifyZeroLossPool([]string{"e-lim"}, []memsrc.Entry{
		{
			ID:       "e-lim",
			Text:     "Only in greenhouse.",
			Status:   "active",
			Standing: true,
			Domain:   memsrc.WireDomainGeneral,
			Where:    &settle.WireWhere{Mode: settle.WireModeLimited, Places: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "greenhouse"}}},
		},
	}, nil)
	if repLimited.Pass || repLimited.StandingLimitedWhereCount != 1 {
		t.Fatalf("standing entry with where.mode=limited must FAIL, got %+v", repLimited)
	}

	repLife := memsrc.VerifyZeroLossPool([]string{"e-life"}, []memsrc.Entry{
		{ID: "e-life", Text: "Keep sourdough on top shelf.", Status: "active", Standing: true, Domain: memsrc.WireDomainLife},
	}, nil)
	if repLife.Pass || repLife.StandingLifeOrHealthCount != 1 {
		t.Fatalf("standing entry with domain=life must FAIL, got %+v", repLife)
	}

	repTools := memsrc.VerifyZeroLossPool([]string{"e-tool"}, []memsrc.Entry{
		{ID: "e-tool", Text: "Run valve sensor tool.", Status: "active", Standing: true, Facet: string(entry.Tools), Domain: memsrc.WireDomainGeneral},
	}, nil)
	if repTools.Pass || repTools.StandingToolsFacetCount != 1 {
		t.Fatalf("standing entry with facet=tools must FAIL, got %+v", repTools)
	}

	repOver3800 := memsrc.VerifyZeroLossPool([]string{"e-big"}, []memsrc.Entry{
		{ID: "e-big", Text: strings.Repeat("a", memsrc.Nucleus4KContentBudgetBytes+10), Status: "active", Standing: true, Domain: memsrc.WireDomainGeneral},
	}, nil)
	if repOver3800.Pass {
		t.Fatalf("standing body exceeding 3800 B content budget (even if <=4096 B) must FAIL, got %+v", repOver3800)
	}
}

func TestConcurrentCursorsWriteAndMemoryPageNoRace(t *testing.T) {
	for _, profile := range []string{memsrc.StandingProfileLegacy, memsrc.StandingProfileNucleus4K} {
		t.Run(profile, func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			st.S.ActiveDays = []string{"2026-12-10"}
			st.S.Entries["e-active-1"] = &entry.Entry{
				ID:      "e-active-1",
				Kind:    entry.KindRules,
				Facet:   entry.Interaction,
				Grain:   entry.Action,
				Type:    "boundary",
				Text:    "Confirm greenhouse checklist before publishing updates.",
				Status:  entry.Stable,
				Pinned:  true,
				Origin:  entry.SelfReport,
				Last:    "2026-12-10",
				Updated: "2026-12-10",
				Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/greenhouse-room", Day: "2026-12-10", N: 1,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Confirm checklist first.",
				}},
			}
			st.S.Entries["e-retired-1"] = &entry.Entry{
				ID:      "e-retired-1",
				Kind:    entry.KindRules,
				Facet:   entry.Workflow,
				Grain:   entry.Action,
				Type:    "preference",
				Text:    "Cross-check docs/legacy-schedule.md before evening watering.",
				Status:  entry.Stable,
				Pinned:  true,
				Origin:  entry.SelfReport,
				Last:    "2026-12-10",
				Updated: "2026-12-10",
				Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/greenhouse-room", Day: "2026-12-10", N: 2,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Cross-check docs/legacy-schedule.md.",
				}},
			}
			if err := st.Save(); err != nil {
				t.Fatal(err)
			}
			retiredPath := filepath.Join(dir, retiredSourcesFile)
			if err := os.WriteFile(retiredPath, []byte(`["docs/legacy-schedule.md"]`), 0o600); err != nil {
				t.Fatal(err)
			}

			cfg := curate.Defaults()
			cfg.StandingProfile = profile
			a := newApp()
			a.c = &curate.Curator{St: st, Cfg: cfg, Live: &curate.Live{}}
			st.Lock()
			a.c.Publish()
			st.Unlock()

			// Removing retired_sources.json after Publish must not affect serving against
			// the already-published snapshot (proves zero per-request os.ReadFile).
			if err := os.Remove(retiredPath); err != nil {
				t.Fatal(err)
			}
			if profile == memsrc.StandingProfileNucleus4K {
				resAny, err := a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":50}`))
				if err != nil {
					t.Fatalf("memory RPC failed: %v", err)
				}
				for _, e := range resAny.(memsrc.Result).Entries {
					if e.ID == "e-retired-1" && e.Standing {
						t.Fatalf("expected published immutable RetiredSources snapshot to exclude e-retired-1 even after file removal")
					}
				}
			}

			var wg sync.WaitGroup
			stop := make(chan struct{})

			// Writer goroutine simulating daily pass mutating st.S.Cursors under st.Lock()
			// and periodically republishing snapshots.
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 200; i++ {
					st.Lock()
					if st.S.Cursors == nil {
						st.S.Cursors = map[string]string{}
					}
					key := fmt.Sprintf("%s/rec-synth-%03d", entry.SrcRecording, i)
					st.S.Cursors[key] = fmt.Sprintf("%snot_found:0:%d", curate.RecordingBodyStateCursorPrefix, 1734000000+i)
					if i%25 == 0 {
						a.c.Publish()
					}
					st.Unlock()
				}
				close(stop)
			}()

			// Concurrent serving readers hitting memoryPageCtx and exitTraces while Cursors is mutated.
			for r := 0; r < 4; r++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						select {
						case <-stop:
							return
						default:
						}
						if _, err := a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":20}`)); err != nil {
							t.Errorf("concurrent memory RPC failed: %v", err)
							return
						}
						if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
							_, _ = a.exitTraces(snap.State)
						}
					}
				}()
			}

			wg.Wait()
		})
	}

	// Verify activeSourcesCacheKey returns a bounded fixed-length digest regardless of map size.
	large := make(map[string]bool, 64)
	for i := 0; i < 64; i++ {
		large[fmt.Sprintf("recordings/very-long-synthetic-retired-recording-identifier-%03d", i)] = false
	}
	k1 := activeSourcesCacheKey(large)
	if len(k1) != 16 {
		t.Fatalf("expected fixed 16-char hex digest from activeSourcesCacheKey, got len=%d (%q)", len(k1), k1)
	}
	if k2 := activeSourcesCacheKey(large); k1 != k2 {
		t.Fatalf("expected deterministic activeSourcesCacheKey, got %q vs %q", k1, k2)
	}
}
