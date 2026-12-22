package curate

import (
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestColdLookupBatch_NoPerMissFullScan(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")
	t.Setenv(ApplicabilityMergeEnv, "")
	t.Setenv("ENKEEP_COLD_TIER", "on")

	const today = "2026-12-15"
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-01", today}

	// Create 10 cold dormant action members with persisted claims and evidence.
	coldMemberIDs := make([]string, 10)
	for i := 0; i < len(coldMemberIDs); i++ {
		id := fmt.Sprintf("synth-cold-mem-%02d", i)
		coldMemberIDs[i] = id
		unit := fmt.Sprintf("chats/synth-cold-mem-%02d", i)
		ev := []entry.Evidence{{
			Source: entry.SrcChat, Ref: unit, Day: "2026-08-05",
			Workspace: "project-build", Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman,
		}}
		c := entry.NewClaims()
		obs, oerr := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-build"}}, Ss: entry.ClaimStated, D: true},
			"", "", unit, "2026-08-05", false,
			[]entry.ClaimCoord{{S: "S1", Ws: "project-build", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		)
		if oerr != nil {
			st.Unlock()
			t.Fatal(oerr)
		}
		if _, oerr := c.Observe(obs); oerr != nil {
			st.Unlock()
			t.Fatal(oerr)
		}
		c.SetSeen(ev)
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Dormant, Origin: entry.Behavior,
			Text:  fmt.Sprintf("Synthetic cold member action %02d", i),
			First: "2026-08-01", Last: "2026-08-05", Count: 1,
			Evidence: ev, Claims: c,
		}
	}

	// Create 200 hot class containers, each referencing a cold member AND a missing member ID.
	const containerCount = 200
	for i := 0; i < containerCount; i++ {
		cid := fmt.Sprintf("synth-hot-cls-%03d", i)
		st.S.Entries[cid] = &entry.Entry{
			ID: cid, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
			Status: entry.Stable, Origin: entry.Behavior,
			Text:  fmt.Sprintf("Synthetic hot container %03d", i),
			First: "2026-12-01", Last: today, Count: 3,
			Members: []string{coldMemberIDs[i%len(coldMemberIDs)], fmt.Sprintf("synth-missing-mem-%03d", i)},
		}
	}

	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("save before retier: %v", err)
	}
	if err := st.Retier(today); err != nil {
		st.Unlock()
		t.Fatalf("retier: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("close after retier: %v", err)
	}

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen cold store: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	if !st2.S.HasColdStore() {
		t.Fatal("expected unloaded cold tier after reopen")
	}
	for _, mid := range coldMemberIDs {
		if st2.S.Entries[mid] != nil {
			t.Fatalf("expected member %s to be in cold tier, still hot", mid)
		}
	}

	var scans atomic.Int64
	st2.S.ColdScanHook = func() { scans.Add(1) }

	// Pass 1: AuditClaimsState over all 200 hot containers referencing cold + missing members.
	sum := AuditClaimsState(st2.S, nil, ClaimsAuditOptions{Now: today})
	if sum.TotalLiveEntries < containerCount {
		t.Fatalf("AuditClaimsState TotalLiveEntries = %d, want >= %d", sum.TotalLiveEntries, containerCount)
	}
	if got := scans.Load(); got > 1 {
		t.Fatalf("AuditClaimsState ColdScanHook = %d, want <= 1", got)
	}

	// Pass 2: streaming_daily shadow settlement over the same 200 containers + cold tier.
	cfg := Defaults()
	cfg.ClaimsRead = ClaimsReadShadow
	cfg.ApplicabilityMerge = ApplicabilityMergeOff
	c := &Curator{St: st2, Cfg: cfg}
	run := &store.Run{ID: "run-batch-shadow", Counts: map[string]int{}}
	func() {
		st2.Lock()
		defer st2.Unlock()
		c.settleSubsetStreaming(today, run, nil)
	}()

	if got := scans.Load(); got > 2 {
		t.Fatalf("combined AuditClaimsState + streaming_daily ColdScanHook = %d, want <= 2", got)
	}
}

func TestAuditClaimsState_BackfillsCarrierAliasesFromClaimsSource(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")
	t.Setenv(ApplicabilityMergeEnv, "")

	const today = "2026-12-15"
	ev := []entry.Evidence{{
		Source: entry.SrcChat, Ref: "chats/synth-alias-1", Day: "2026-12-01",
		Workspace: "project-build", Who: entry.WhoSelf, Role: "user",
		SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}
	c := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-alias-1", "2026-12-01", false,
		[]entry.ClaimCoord{{S: "S1", Ws: "project-build", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Observe(obs); err != nil {
		t.Fatal(err)
	}
	c.SetSeen(ev)

	live := &entry.Entry{
		ID: "synth-alias-live", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior,
		Text: "Synthetic rule inheriting correction via alias", Evidence: ev, Claims: c,
	}
	st := &store.State{
		Entries: map[string]*entry.Entry{live.ID: live},
	}

	exclEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-02T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "synth-alias-old",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-staging"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-alias-u", Day: "2026-12-02", N: 1},
	})
	corrLog := []settle.ApplicabilityLogEvent{exclEv}
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)
	aliases := map[string][]settle.CorrectionAlias{
		live.ID: {{From: "synth-alias-old", Kind: settle.CorrectionAliasMerged}},
	}

	want := AuditClaimsState(st, corrLog, ClaimsAuditOptions{
		Now:                     today,
		CarrierAliases:          aliases,
		CarrierAliasFingerprint: "fp-synth-alias",
	})

	src := BuildClaimsSource(st, ClaimsReadOn, corrLog, corrIdx, true, nil, nil)
	src.AttachCarrierAliases(aliases, "fp-synth-alias")
	src.ReadCache = exitline.NewClaimsReadCache(0)
	got := AuditClaimsState(st, corrLog, ClaimsAuditOptions{
		Now:          today,
		ClaimsSource: src,
	})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("AuditClaimsState with external ClaimsSource aliases diverged:\ngot:  %+v\nwant: %+v", got, want)
	}
	if got.UserPartialExclusionCount != 1 {
		t.Fatalf("expected alias exclusion to register UserPartialExclusionCount=1, got %d", got.UserPartialExclusionCount)
	}
}
