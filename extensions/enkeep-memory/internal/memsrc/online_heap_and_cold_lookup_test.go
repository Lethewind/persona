package memsrc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestBuildWireAndUnifiedRecallStateParityAndInterning(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)
	const asOf = "2026-12-14"

	makeProjectEntry := func(id, project, text string, pinned bool) *entry.Entry {
		ev := []entry.Evidence{{
			Source: "S1", Ref: "chats/" + id, Day: "2026-12-01",
			Workspace: project, Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}}
		c := entry.NewClaims()
		var sc []entry.ClaimScope
		ss := entry.ClaimDefaulted
		if project != "" {
			sc = []entry.ClaimScope{{K: entry.ScopeProject, N: project}}
			ss = entry.ClaimStated
		}
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: sc, Ss: ss, D: project != ""},
			"", "", "chats/"+id, "2026-12-01", false,
			[]entry.ClaimCoord{{S: "S1", Ws: project, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatal(err)
		}
		c.SetSeen(ev)
		return &entry.Entry{
			ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Stable, Origin: entry.Behavior,
			Text: text, First: "2026-12-01", Last: asOf, Count: 2, Pinned: pinned,
			Evidence: ev, Claims: c,
		}
	}

	st := &store.State{
		Entries: map[string]*entry.Entry{},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "proj-alpha", Name: "project-alpha"},
				{ID: "proj-beta", Name: "project-beta"},
			},
		},
	}
	eStand := makeProjectEntry("synth-stand-01", "", "Synthetic standing rule one", true)
	eAlpha1 := makeProjectEntry("synth-alpha-01", "project-alpha", "Synthetic alpha rule one", false)
	eAlpha2 := makeProjectEntry("synth-alpha-02", "project-alpha", "Synthetic alpha rule two", false)
	eBeta1 := makeProjectEntry("synth-beta-01", "project-beta", "Synthetic beta rule one", false)
	eUnstated1 := makeProjectEntry("synth-unstated-01", "", "Synthetic unstated rule one", false)
	eUnstated2 := makeProjectEntry("synth-unstated-02", "", "Synthetic unstated rule two", false)
	eExcl := makeProjectEntry("synth-excl-01", "project-alpha", "Synthetic excluded rule", false)

	for _, e := range []*entry.Entry{eStand, eAlpha1, eAlpha2, eBeta1, eUnstated1, eUnstated2, eExcl} {
		st.Entries[e.ID] = e
	}

	corrLog := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-05T00:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     eExcl.ID,
			Dimension: settle.CorrectionDimensionPlace,
			All:       true,
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-excl", Day: "2026-12-05", N: 1},
		}),
	}
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)
	known := []string{"project-alpha", "project-beta"}
	knownSet := settle.BindKnownProjectSet(known)

	src := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(st),
		Corrections:       corrLog,
		CorrectionIndex:   corrIdx,
		CorrectionsLoaded: true,
		KnownProjects:     known,
		KnownProjectSet:   knownSet,
	}
	placeIdx := BuildWirePlaceIndex(st.Exits.Projects, nil, nil, nil)
	wireOpts := WireFoldOptions{
		Now:           asOf,
		HubReincluded: true,
		Base:          WireReadingBase{KnownProjects: known, KnownProjectSet: knownSet},
		Source:        src,
		UnifiedLine:   true,
		PlaceIndex:    placeIdx,
	}
	recallUOpts := recallUnifiedLineOptions(asOf, nil)
	recallUOpts.SuppressUnstatedTail = true

	standing := []item{{e: eStand, standing: true, rank: 900, last: asOf}}
	promotedIDs := map[string]bool{eStand.ID: true}
	baseItems := []compactItem{
		{e: eStand, flags: compactActive},
		{e: eAlpha1, flags: compactActive},
		{e: eAlpha2, flags: compactActive},
		{e: eBeta1, flags: compactActive},
		{e: eUnstated1, flags: compactActive},
		{e: eUnstated2, flags: compactActive},
		{e: eExcl, flags: compactActive},
	}

	// Reference 2-pass build.
	wantWire := buildWirePoolState(st, standing, baseItems, len(baseItems), promotedIDs, wireOpts)
	wantMeta := buildUnifiedRecallMeta(baseItems, promotedIDs, wantWire, recallUOpts, src, true)

	// Single-pass fused build (hot-ready recall slots stay pending until visited).
	gotWire, gotMeta := buildWireAndUnifiedRecallState(st, standing, baseItems, len(baseItems), promotedIDs, &wireOpts, true, recallUOpts, src, true)
	if !gotWire.hasLazy() {
		t.Fatal("expected hot-ready recall slots to stay lazy on fused build")
	}

	if !reflect.DeepEqual(gotMeta.materializeMap(), wantMeta.materializeMap()) {
		t.Fatalf("unifiedMeta mismatch:\ngot:  %+v\nwant: %+v", gotMeta.materializeMap(), wantMeta.materializeMap())
	}
	gotWire.materializeAll(nil)
	if gotAudit := gotWire.cloneAudit(); !reflect.DeepEqual(gotAudit, wantWire.audit) {
		t.Fatalf("wire audit mismatch:\ngot:  %+v\nwant: %+v", gotAudit, wantWire.audit)
	}
	if !gotWire.isNoSend(eExcl.ID) {
		t.Fatalf("expected %s to be marked noSend", eExcl.ID)
	}

	// Verify emitted Entry JSON is 100% byte-identical for every item.
	for _, ci := range baseItems {
		if promotedIDs[ci.id()] {
			continue
		}
		wantEnt, wantOK := entryOfCompactUnifiedFromMeta(st, ci, wantMeta)
		gotEnt, gotOK := entryOfCompactUnifiedFromMeta(st, ci, gotMeta)
		if wantOK != gotOK {
			t.Fatalf("id %s unified ok mismatch: got=%v want=%v", ci.id(), gotOK, wantOK)
		}
		if !wantOK {
			continue
		}
		wantEnt, wantKeep := applyWirePoolState(wantEnt, wantWire, true)
		gotEnt, gotKeep := applyWirePoolState(gotEnt, gotWire, true)
		if wantKeep != gotKeep {
			t.Fatalf("id %s wire keep mismatch: got=%v want=%v", ci.id(), gotKeep, wantKeep)
		}
		if !wantKeep {
			continue
		}
		wb, _ := json.Marshal(wantEnt)
		gb, _ := json.Marshal(gotEnt)
		if !bytes.Equal(wb, gb) {
			t.Fatalf("id %s JSON mismatch:\ngot:  %s\nwant: %s", ci.id(), gb, wb)
		}
	}

	// Verify constant/value interning in wirePoolState.
	waU1, okU1 := gotWire.lookupAttached(eUnstated1.ID)
	waU2, okU2 := gotWire.lookupAttached(eUnstated2.ID)
	if !okU1 || !okU2 || waU1.where == nil || waU1.where != waU2.where {
		t.Fatalf("expected identical unstated Where pointers to be interned: %v/%v %p vs %p", okU1, okU2, waU1.where, waU2.where)
	}
	if waU1.where.Mode == settle.WireModeUnstated && len(waU1.where.Places) == 0 && waU1.where != wireWhereUnstated {
		t.Fatalf("expected pure unstated Where to intern to singleton: got %p vs %p", waU1.where, wireWhereUnstated)
	}
	if waU1.who != wireWhoUnstated || waU2.who != wireWhoUnstated {
		t.Fatalf("expected unstated Who to intern to singleton")
	}
	if waU1.when != wireWhenUnstated || waU2.when != wireWhenUnstated {
		t.Fatalf("expected unstated When to intern to singleton")
	}
	if intern := newWirePoolInterner(); intern.internWhere(&settle.WireWhere{Mode: settle.WireModeUnstated}) != wireWhereUnstated {
		t.Fatal("wirePoolInterner did not intern pure unstated WireWhere to package singleton")
	}
	waA1, okA1 := gotWire.lookupAttached(eAlpha1.ID)
	waA2, okA2 := gotWire.lookupAttached(eAlpha2.ID)
	if !okA1 || !okA2 || waA1.where == nil || waA1.where != waA2.where {
		t.Fatalf("expected identical project-alpha WireWhere pointers to be interned: %v/%v %p vs %p", okA1, okA2, waA1.where, waA2.where)
	}
	// Mutating an entry returned by applyWirePoolState must never mutate the interned singleton.
	applied, keep := applyWirePoolState(Entry{ID: eAlpha1.ID, Text: "x", Status: "active"}, gotWire, true)
	if !keep || applied.Where == nil || applied.Where == waA1.where {
		t.Fatalf("applyWirePoolState must return an isolated clone, not the interned pointer")
	}
}

func TestBuildWireAndUnifiedRecallStateShadowAndOffParityWithNonEmptyWireBase(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)
	const asOf = "2026-12-14"

	for _, mode := range []string{exitline.ClaimsReadShadow, exitline.ClaimsReadOff} {
		t.Run(mode, func(t *testing.T) {
			st := &store.State{
				Entries: map[string]*entry.Entry{},
				Exits: &entry.Exits{
					Projects: []entry.KBProject{
						{ID: "proj-alpha", Name: "project-alpha"},
					},
				},
			}
			// Object-scoped entry whose Scope name matches KnownProjects only when
			// KnownProjects is supplied in ClaimsContext (which legacyReadingFromEntries
			// takes from base, not src, under claims_read=shadow/off).
			eObjProj := &entry.Entry{
				ID:     "synth-shadow-obj-proj",
				Facet:  entry.Workflow,
				Kind:   entry.KindRule,
				Grain:  entry.Action,
				Status: entry.Stable,
				Origin: entry.Behavior,
				Text:   "Synthetic object scope rule matching known project",
				Scopes: []entry.Scope{{Kind: entry.ScopeObject, Name: "project-alpha"}},
				First:  "2026-12-01",
				Last:   asOf,
				Count:  2,
				Evidence: []entry.Evidence{{
					Source:       entry.SrcAssistant,
					Ref:          "chats/synth-shadow-1",
					Day:          "2026-12-01",
					Workspace:    "project-alpha",
					Who:          entry.WhoSelf,
					Role:         "user",
					SessionClass: entry.SessionDirectHuman,
					Authority:    entry.AuthDirectSelfStatement,
				}},
			}
			st.Entries[eObjProj.ID] = eObjProj

			known := []string{"project-alpha"}
			knownSet := settle.BindKnownProjectSet(known)
			mains := []string{"main-space"}
			mainSet := settle.BindMainSpaceNameSet(mains)
			todoClosed := map[string]string{"todo-closed-1": "2026-12-05"}

			src := &exitline.ClaimsSource{
				Mode:             mode,
				Lookup:           store.EntryLookup(st),
				KnownProjects:    known,
				KnownProjectSet:  knownSet,
				MainSpaceNames:   mains,
				MainSpaceNameSet: mainSet,
				TodoClosed:       todoClosed,
			}
			placeIdx := BuildWirePlaceIndex(st.Exits.Projects, nil, nil, nil)
			wireOpts := WireFoldOptions{
				Now:           asOf,
				HubReincluded: true,
				Base: WireReadingBase{
					KnownProjects:    known,
					KnownProjectSet:  knownSet,
					MainSpaceNames:   mains,
					MainSpaceNameSet: mainSet,
					TodoClosed:       todoClosed,
				},
				Source:      src,
				UnifiedLine: true,
				PlaceIndex:  placeIdx,
			}
			recallUOpts := recallUnifiedLineOptions(asOf, nil)
			recallUOpts.SuppressUnstatedTail = true
			baseItems := []compactItem{{e: eObjProj, flags: compactActive}}

			wantWire := buildWirePoolState(st, nil, baseItems, len(baseItems), nil, wireOpts)
			wantMeta := buildUnifiedRecallMeta(baseItems, nil, wantWire, recallUOpts, src, true)

			gotWire, gotMeta := buildWireAndUnifiedRecallState(st, nil, baseItems, len(baseItems), nil, &wireOpts, true, recallUOpts, src, true)

			if !reflect.DeepEqual(gotMeta.materializeMap(), wantMeta.materializeMap()) {
				t.Fatalf("unifiedMeta mismatch under %s:\ngot:  %+v\nwant: %+v", mode, gotMeta.materializeMap(), wantMeta.materializeMap())
			}
			gotWire.materializeAll(nil)
			if gotAudit := gotWire.cloneAudit(); !reflect.DeepEqual(gotAudit, wantWire.audit) {
				t.Fatalf("wire audit mismatch under %s:\ngot:  %+v\nwant: %+v", mode, gotAudit, wantWire.audit)
			}
			wantEnt, wantOK := entryOfCompactUnifiedFromMeta(st, baseItems[0], wantMeta)
			gotEnt, gotOK := entryOfCompactUnifiedFromMeta(st, baseItems[0], gotMeta)
			if wantOK != gotOK {
				t.Fatalf("unified ok mismatch under %s: got=%v want=%v", mode, gotOK, wantOK)
			}
			wantEnt, wantKeep := applyWirePoolState(wantEnt, wantWire, true)
			gotEnt, gotKeep := applyWirePoolState(gotEnt, gotWire, true)
			if wantKeep != gotKeep {
				t.Fatalf("wire keep mismatch under %s: got=%v want=%v", mode, gotKeep, wantKeep)
			}
			wb, _ := json.Marshal(wantEnt)
			gb, _ := json.Marshal(gotEnt)
			if !bytes.Equal(wb, gb) {
				t.Fatalf("JSON mismatch under %s:\ngot:  %s\nwant: %s", mode, gb, wb)
			}
		})
	}
}

func TestPoolSFGroupDoCtxCancellationAndBackgroundCompletion(t *testing.T) {
	var sf poolSFGroup[string, int]
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	var runs atomic.Int32

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := sf.DoCtx(ctx, "build-key", func() int {
			runs.Add(1)
			close(started)
			<-release
			close(finished)
			return 42
		})
		errCh <- err
	}()

	<-started
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("DoCtx after cancel returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DoCtx blocked after caller ctx cancellation")
	}

	// A second caller joining while background build is still running receives the completed value once unblocked.
	secondEntering := make(chan struct{})
	valCh := make(chan int, 1)
	go func() {
		close(secondEntering)
		v, err := sf.DoCtx(context.Background(), "build-key", func() int {
			runs.Add(1)
			return 99
		})
		if err != nil {
			t.Errorf("second caller DoCtx error: %v", err)
			return
		}
		valCh <- v
	}()

	<-secondEntering
	time.Sleep(50 * time.Millisecond)
	close(release)
	<-finished

	select {
	case v := <-valCh:
		if v != 42 {
			t.Fatalf("second caller got %d, want 42 from coalesced background build", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second caller timed out waiting for coalesced build")
	}
	if runs.Load() != 1 {
		t.Fatalf("singleflight fn executed %d times, want 1", runs.Load())
	}
}

func TestHubPageWithContextCancelDetachesBackgroundLease(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)
	const asOf = "2026-12-14"
	dir := t.TempDir()
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stFile.Lock()
	stFile.S.ActiveDays = []string{"2026-08-01", asOf}
	for i := 0; i < 6; i++ {
		cid := fmt.Sprintf("synth-ctx-cold-%02d", i)
		stFile.S.Entries[cid] = &entry.Entry{
			ID: cid, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Dormant, Origin: entry.Behavior,
			Text: fmt.Sprintf("Synthetic cold member %02d", i), First: "2026-08-01", Last: "2026-08-05", Count: 1,
		}
		hid := fmt.Sprintf("synth-ctx-hot-%02d", i)
		stFile.S.Entries[hid] = &entry.Entry{
			ID: hid, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
			Status: entry.Stable, Origin: entry.Behavior,
			Text: fmt.Sprintf("Synthetic hot container %02d", i), Members: []string{cid},
			First: asOf, Last: asOf, Count: 2,
		}
	}
	if err := stFile.Save(); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	if err := stFile.Retier(asOf); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	stFile.Unlock()
	if err := stFile.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	// Simulate an unmigrated legacy snapshot (ColdClaimsVersion == 0) so the pool
	// build enters the cold-segment lookup path and exercises lease detachment.
	for _, e := range reopened.S.Entries {
		if e != nil {
			e.InvalidateColdClaimsSummary()
		}
	}

	// Simulate an outer caller holding a pass-scoped lease that releases as soon
	// as HubPageWithContext returns on ctx cancellation; the background build
	// must hold its own paired lease until completion and then release to 0.
	buildStarted := make(chan struct{})
	releaseBuild := make(chan struct{})
	var onceStart sync.Once
	reopened.S.ColdLookupHook = func(string) {
		onceStart.Do(func() {
			close(buildStarted)
			<-releaseBuild
		})
	}

	outerLC, releaseOuter := store.AcquireScopedEntryLookupCache(reopened.S)
	outerSrc := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            outerLC.Func(),
		LookupUncached:    false,
		LookupScoped:      true,
		CorrectionsLoaded: true,
		ReadCache:         exitline.NewContainerClaimsReadCache(64),
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		defer releaseOuter()
		_, _, callErr := HubPageWithContext(ctx, reopened.S, nil, nil, Params{
			Limit:             50,
			AsOfDay:           asOf,
			StandingProfile:   StandingProfileApplicability,
			UnifiedLine:       true,
			ClaimsSource:      outerSrc,
			WireApplicability: true,
			WireSource:        outerSrc,
		})
		errCh <- callErr
	}()

	<-buildStarted
	cancel()

	select {
	case callErr := <-errCh:
		if !errors.Is(callErr, context.Canceled) {
			close(releaseBuild)
			t.Fatalf("HubPageWithContext after cancel returned %v, want context.Canceled", callErr)
		}
	case <-time.After(2 * time.Second):
		close(releaseBuild)
		t.Fatal("HubPageWithContext did not exit promptly on ctx cancellation")
	}

	// Background build must still hold its own independent lease (refcount == 1).
	if refs := store.ScopedEntryLookupLeaseRefs(reopened.S); refs != 1 {
		close(releaseBuild)
		t.Fatalf("expected background build to retain 1 independent lease while running, got %d", refs)
	}

	close(releaseBuild)

	// Wait until background build completes and releases its lease to 0.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if store.ScopedEntryLookupLeaseRefs(reopened.S) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if refs := store.ScopedEntryLookupLeaseRefs(reopened.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after background completion = %d, want 0", refs)
	}

	// Subsequent call hits the warmed pool with zero errors and non-empty entries.
	res, _, err := HubPageWithContext(context.Background(), reopened.S, nil, nil, Params{
		Limit:             50,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      &exitline.ClaimsSource{Mode: exitline.ClaimsReadOn, CorrectionsLoaded: true},
		WireApplicability: true,
	})
	if err != nil {
		t.Fatalf("follow-up HubPageWithContext failed: %v", err)
	}
	if len(res.Entries) == 0 {
		t.Fatal("expected non-empty entries from warmed pool")
	}
}

func TestTemplateOnlyFastParityWithTemplateOnlyWith(t *testing.T) {
	dir := t.TempDir()
	qPath := filepath.Join(dir, store.QuotesSidecarFile)
	qs := store.NewQuoteSidecar(qPath)
	t.Cleanup(func() { _ = qs.Close() })

	tplQuote := "Always include rollback checklist in deployment handoff"
	nonTplQuote := "Unique one-time engineering note about staging port"
	redactedQuote := "Always include redacted template dispatch instruction line"
	tplRef := entry.QuoteRefFor(tplQuote)
	nonTplRef := entry.QuoteRefFor(nonTplQuote)
	redactedRef := entry.QuoteRefFor(redactedQuote)

	if _, err := qs.AppendBatch(map[string]string{
		tplRef:      tplQuote,
		nonTplRef:   nonTplQuote,
		redactedRef: redactedQuote,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := qs.AppendRedactions([]store.QuoteRedactionTombstone{{
		QuoteRef: redactedRef,
		Redacted: true,
		Reason:   "test_redaction",
	}}); err != nil {
		t.Fatal(err)
	}

	st := &store.State{}
	st.AttachQuoteSidecar(qPath)

	tpl := map[string]bool{
		entry.TemplateKey(tplQuote):      true,
		entry.TemplateKey(redactedQuote): true,
	}

	cases := []struct {
		name string
		e    *entry.Entry
	}{
		{
			name: "non_agent_source_short_circuits",
			e: &entry.Entry{Evidence: []entry.Evidence{{
				Source: entry.SrcChat, Who: entry.WhoSelf, QuoteRef: tplRef,
			}}},
		},
		{
			name: "empty_quote_and_ref",
			e: &entry.Entry{Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Who: entry.WhoSelf,
			}}},
		},
		{
			name: "inline_template_match",
			e: &entry.Entry{Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Who: entry.WhoSelf, Quote: tplQuote,
			}}},
		},
		{
			name: "inline_non_template",
			e: &entry.Entry{Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Who: entry.WhoSelf, Quote: nonTplQuote,
			}}},
		},
		{
			name: "externalized_template_match",
			e: &entry.Entry{Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Who: entry.WhoSelf, QuoteRef: tplRef,
			}}},
		},
		{
			name: "externalized_non_template",
			e: &entry.Entry{Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Who: entry.WhoSelf, QuoteRef: nonTplRef,
			}}},
		},
		{
			name: "externalized_redacted_template",
			e: &entry.Entry{Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Who: entry.WhoSelf, QuoteRef: redactedRef,
			}}},
		},
		{
			name: "inline_redacted_template_matches_TemplateOnlyWith",
			e: &entry.Entry{Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Who: entry.WhoSelf, Quote: redactedQuote,
			}}},
		},
		{
			name: "mixed_agent_and_chat_evidence",
			e: &entry.Entry{Evidence: []entry.Evidence{
				{Source: entry.SrcAgent, Who: entry.WhoSelf, QuoteRef: tplRef},
				{Source: entry.SrcChat, Who: entry.WhoSelf, QuoteRef: tplRef},
			}},
		},
		{
			name: "reported_only_ignored",
			e: &entry.Entry{Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Who: entry.WhoSelf, Reported: true, QuoteRef: tplRef,
			}}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := entry.TemplateOnlyWith(tc.e, tpl, st.QuoteOf)
			got := templateOnlyFast(st, tc.e, tpl)
			if got != want {
				t.Fatalf("templateOnlyFast = %v, want %v", got, want)
			}
		})
	}
}

func TestExactEntryJSONLenMatchesMarshalAndPageBudget(t *testing.T) {
	t.Cleanup(ClearPagePoolCache)

	samples := []Entry{
		{ID: "e1", Text: "plain ascii text", Status: "active"},
		{
			ID: "e2", Text: "quotes \"here\" \\ slash <tag> & > \t\r\n\b\f\x00 \u2028\u2029 \xff",
			Facet: "workflow", Status: "active", OriginSpace: "space-main",
			Categories: []string{"general", "work"}, Standing: true, Rank: 990,
			Subjects: []string{"scope:project:alpha", "build & deploy"},
			Where: &settle.WireWhere{
				Mode:       settle.WireModeLimited,
				Places:     []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "proj-1", Name: "Alpha <1>"}},
				Excluded:   []settle.WirePlace{{Kind: settle.WirePlaceTask, ID: "task-2"}},
				Reincluded: []settle.WirePlace{{Kind: settle.WirePlaceTask, ID: "task-3", Name: "Subtask"}},
			},
			Who: &settle.WireWho{Mode: settle.WireModeLimited, Executors: []string{"main", "worker"}},
			When: &settle.WireWhen{
				Mode:  settle.WireModeLimited,
				Start: "2026-01-01",
				End:   &settle.WireWhenEnd{Date: "2026-12-31", Event: "todo_closed", Ref: "todo-1", Label: "Ship & verify"},
			},
		},
		{
			ID: "e3", Text: "negative rank and empty end", Status: "dormant", Rank: -42,
			Where: &settle.WireWhere{Mode: settle.WireModeUnstated},
			Who:   &settle.WireWho{Mode: settle.WireModeAny},
			When:  &settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{}},
		},
		{
			ID: "e4", Text: "unicode text 🚀 ✓", Status: "active",
			When: &settle.WireWhen{Mode: settle.WireModeLimited, End: &settle.WireWhenEnd{Event: "todo_closed"}},
		},
	}

	for i, s := range samples {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("sample %d json.Marshal: %v", i, err)
		}
		got := exactEntryJSONLen(s)
		if got != len(b) {
			t.Fatalf("sample %d exactEntryJSONLen = %d, want len(json.Marshal)=%d\njson=%s", i, got, len(b), b)
		}
	}

	// Verify MaxBytes pagination boundary and cursor walk over large entries.
	st := &store.State{Entries: map[string]*entry.Entry{}}
	bigText := strings.Repeat("synthetic-payload-segment-<&>-", 120) // ~3600 B per entry
	const totalEntries = 300
	for i := 0; i < totalEntries; i++ {
		id := fmt.Sprintf("synth-page-%04d", i)
		st.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Stable, Origin: entry.Behavior,
			Text: fmt.Sprintf("%s #%04d", bigText, i), First: "2026-12-01", Last: "2026-12-14", Count: 2,
		}
	}

	seen := map[string]bool{}
	after := ""
	pages := 0
	for {
		res, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Limit:   MaxLimit,
			After:   after,
			AsOfDay: "2026-12-14",
		})
		if err != nil {
			t.Fatalf("page %d failed: %v", pages, err)
		}
		pages++
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("page %d marshal: %v", pages, err)
		}
		if len(raw) > MaxBytes+512 {
			t.Fatalf("page %d serialized size %d exceeded MaxBytes=%d budget", pages, len(raw), MaxBytes)
		}
		for _, e := range res.Entries {
			if seen[e.ID] {
				t.Fatalf("duplicate entry %q across pages", e.ID)
			}
			seen[e.ID] = true
		}
		if !res.HasMore {
			if res.After != "" {
				t.Fatalf("final page has non-empty After=%q", res.After)
			}
			break
		}
		if res.After == "" {
			t.Fatalf("page %d HasMore=true but After is empty", pages)
		}
		after = res.After
		if pages > 10 {
			t.Fatalf("pagination did not terminate after %d pages", pages)
		}
	}
	if pages < 2 {
		t.Fatalf("expected MaxBytes to split %d large entries across >= 2 pages, got %d page(s)", totalEntries, pages)
	}
	if len(seen) != totalEntries {
		t.Fatalf("paginated unique entries = %d, want %d", len(seen), totalEntries)
	}
}
