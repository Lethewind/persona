package curate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

func TestRecoverClaimsFromEventsRebuildsAfterRollback(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	id := c.Observe(synthGardenObsEntry("check rain barrels after storms", "chats/garden-1", "2026-12-01", sc, true, nil), "r1")
	c.Observe(synthGardenObsEntry("check rain barrels after storms", "chats/garden-2", "2026-12-02", sc, false, nil), "r2")
	wantClaims := c.St.S.Entries[id].Claims.Clone()

	// Also place a pure legacy entry that never had Claims in events.jsonl;
	// recovery must leave it Claims=nil.
	c.St.S.Entries["e-pure-legacy"] = &entry.Entry{
		ID:      "e-pure-legacy",
		Facet:   entry.World,
		Grain:   entry.Action,
		Text:    "compost bin sits behind the greenhouse",
		Status:  entry.Candidate,
		Origin:  entry.Behavior,
		Count:   1,
		Updated: "2026-11-01T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/garden-0",
			Day:    "2026-11-01",
			N:      1,
			Who:    entry.WhoSelf,
			Role:   "user",
		}},
	}

	// Persist with Claims first so claims-written.marker is created via Store.Save.
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	if !store.HasClaimsWrittenMarker(c.St.Dir) {
		c.St.Unlock()
		t.Fatal("Store.Save with Claims must create claims-written.marker")
	}

	// Simulate rollback to an older binary stripping Claims on state.json rewrite.
	c.St.S.Entries[id].Claims = nil
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.St.Unlock()

	reopened, err := store.Open(c.St.Dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Lock()
	if !NeedsClaimsRollbackRecovery(reopened) {
		reopened.Unlock()
		t.Fatal("NeedsClaimsRollbackRecovery should be true when rollback stripped all Claims")
	}
	rep, err := RecoverClaimsFromEvents(reopened)
	stillNeeds := NeedsClaimsRollbackRecovery(reopened)
	reopened.Unlock()
	if err != nil {
		t.Fatalf("RecoverClaimsFromEvents: %v", err)
	}
	if stillNeeds {
		t.Fatal("NeedsClaimsRollbackRecovery should be false after rebuilding Claims")
	}
	if rep.Rebuilt != 1 || rep.Refrozen != 0 || rep.Refused != 0 {
		t.Fatalf("unexpected recovery report: %+v", rep)
	}
	assertClaimsByteEqual(t, "rebuilt after rollback", reopened.S.Entries[id].Claims, wantClaims)
	if reopened.S.Entries["e-pure-legacy"].Claims != nil {
		t.Fatal("pure legacy entry without claims events must stay Claims=nil")
	}
}

func TestRecoverClaimsFromEventsFallsBackWhenArchiveTruncatedOrEvidenceChanged(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()

	// Entry 1: archive pruned before baseline -> only an incremental cl_obs event remains.
	eTrunc := &entry.Entry{
		ID:      "e-trunc",
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Text:    "label seed packets by year",
		Scopes:  []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}},
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Count:   2,
		Updated: "2026-12-02T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source:       entry.SrcChat,
			Ref:          "chats/garden-2",
			Day:          "2026-12-02",
			N:            1,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Space:        "greenhouse",
		}},
	}
	obsTrunc, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/garden-2", "2026-12-02", false, syntheticGardenCoord("greenhouse"),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Entry 2: full baseline exists in events, but older binary appended a new evidence row
	// while rolled back, causing seen_mismatch -> must fall back to LegacyClaims.
	evBase := []entry.Evidence{{
		Source:       entry.SrcChat,
		Ref:          "chats/library-1",
		Day:          "2026-12-01",
		N:            1,
		Who:          entry.WhoSelf,
		Role:         "user",
		SessionClass: entry.SessionDirectHuman,
		Space:        "library",
	}}
	clBase := entry.NewClaims()
	obsBase, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "ReadingRoom"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/library-1", "2026-12-01", false, syntheticGardenCoord("library"),
	)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = clBase.Observe(obsBase)
	clBase.SetSeen(evBase)
	eMismatchBase := &entry.Entry{
		ID:       "e-mismatch",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Text:     "shelve reference atlases flat",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ReadingRoom"}},
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Count:    1,
		Updated:  "2026-12-01T08:00:00Z",
		Evidence: evBase,
		Claims:   clBase,
	}
	eMismatchCur := eMismatchBase.Clone()
	eMismatchCur.Claims = nil
	eMismatchCur.Count = 2
	eMismatchCur.Evidence = append(eMismatchCur.Evidence, entry.Evidence{
		Source: entry.SrcChat,
		Ref:    "chats/library-2",
		Day:    "2026-12-03",
		N:      2,
		Who:    entry.WhoSelf,
		Role:   "user",
	})

	// Entry 3: truncated baseline AND out-of-domain legacy date -> Refused, Claims stays nil.
	eRefused := &entry.Entry{
		ID:      "e-refused",
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Text:    "clean pantry shelves before winter",
		Scopes:  []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}},
		ValidTo: "next-winter",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Count:   1,
		Updated: "2026-12-01T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/kitchen-1",
			Day:    "2026-12-01",
			N:      1,
			Who:    entry.WhoSelf,
			Role:   "user",
		}},
	}

	st.S.Entries[eTrunc.ID] = eTrunc
	st.S.Entries[eMismatchCur.ID] = eMismatchCur
	st.S.Entries[eRefused.ID] = eRefused

	if err := st.AppendEvents(
		entry.Event{
			V:     entry.EventVersionV2,
			At:    "2026-12-02T08:00:00Z",
			Kind:  entry.EvObserve,
			Entry: eTrunc.ID,
			Patch: entry.MarshalPatch(&entry.EventPatch{EvAdd: eTrunc.Evidence, ClObs: []entry.ClaimObs{obsTrunc}}),
		},
		entry.Event{
			V:     entry.EventVersionV2,
			At:    "2026-12-01T08:00:00Z",
			Kind:  entry.EvCreate,
			Entry: eMismatchBase.ID,
			Patch: entry.MarshalPatch(&entry.EventPatch{Entry: eMismatchBase}),
		},
		entry.Event{
			V:     entry.EventVersionV2,
			At:    "2026-12-01T08:00:00Z",
			Kind:  entry.EvObserve,
			Entry: eRefused.ID,
			Patch: entry.MarshalPatch(&entry.EventPatch{ClObs: []entry.ClaimObs{obsTrunc}}),
		},
	); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := store.TouchClaimsWrittenMarker(dir); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Lock()
	if !NeedsClaimsRollbackRecovery(reopened) {
		reopened.Unlock()
		t.Fatal("NeedsClaimsRollbackRecovery should be true when rollback stripped all Claims")
	}
	rep, err := RecoverClaimsFromEvents(reopened)
	stillNeeds := NeedsClaimsRollbackRecovery(reopened)
	reopened.Unlock()
	if err != nil {
		t.Fatalf("RecoverClaimsFromEvents: %v", err)
	}
	if stillNeeds {
		t.Fatal("NeedsClaimsRollbackRecovery should be false after rebuilding Claims")
	}
	if rep.Rebuilt != 0 || rep.Refrozen != 2 || rep.Refused != 1 || rep.ArchiveTruncated != 2 {
		t.Fatalf("unexpected fallback recovery report: %+v", rep)
	}
	if got := reopened.S.Entries[eTrunc.ID]; got.Claims == nil || got.Claims.G[0].K.Ss != entry.ClaimLegacy {
		t.Fatalf("eTrunc should be refrozen as legacy: %+v", got.Claims)
	}
	if ok, why := reopened.S.Entries[eTrunc.ID].Claims.ReadableFor(reopened.S.Entries[eTrunc.ID].Evidence); !ok {
		t.Fatalf("refrozen eTrunc not readable: %s", why)
	}
	if got := reopened.S.Entries[eMismatchCur.ID]; got.Claims == nil || got.Claims.G[0].K.Ss != entry.ClaimLegacy {
		t.Fatalf("eMismatch should be refrozen as legacy: %+v", got.Claims)
	}
	if ok, why := reopened.S.Entries[eMismatchCur.ID].Claims.ReadableFor(reopened.S.Entries[eMismatchCur.ID].Evidence); !ok {
		t.Fatalf("refrozen eMismatch not readable: %s", why)
	}
	if reopened.S.Entries[eRefused.ID].Claims != nil {
		t.Fatalf("eRefused with out-of-domain legacy date must stay Claims=nil, got %+v", reopened.S.Entries[eRefused.ID].Claims)
	}
}

func TestClaimsRollbackRecoveryZeroIOWithoutMarker(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	leg := &entry.Entry{
		ID:      "e-preupgrade-legacy",
		Facet:   entry.World,
		Grain:   entry.Action,
		Text:    "keep watering cans beside the rain barrel",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Count:   1,
		Updated: "2026-11-01T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/garden-0",
			Day:    "2026-11-01",
			N:      1,
			Who:    entry.WhoSelf,
			Role:   "user",
		}},
	}
	st.S.Entries[leg.ID] = leg
	if err := st.AppendEvents(entry.Event{
		V:     entry.EventVersionV2,
		At:    leg.Updated,
		Kind:  entry.EvCreate,
		Entry: leg.ID,
		Patch: entry.MarshalPatch(&entry.EventPatch{Entry: leg}),
	}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	// Saving pure legacy state MUST NOT create claims-written.marker.
	if store.HasClaimsWrittenMarker(dir) {
		t.Fatal("pure legacy Store.Save must not create claims-written.marker")
	}

	// Corrupt events.jsonl with unreadable bytes so any accidental read would fail loudly,
	// and also place a dummy archive segment under events-archive/.
	archDir := filepath.Join(dir, "events-archive")
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archDir, "events-2026-11-001.jsonl.gz"), []byte("not-gzip"), 0o600); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Lock()
	defer reopened.Unlock()
	if NeedsClaimsRollbackRecovery(reopened) {
		t.Fatal("NeedsClaimsRollbackRecovery must be false without claims-written.marker (zero event-log I/O)")
	}
}

func TestClaimsRollbackRecoveryWithMarkerSkipsLegacyEntriesAndRebuildsFromPreClaimsCreate(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()

	// 1. Create 15 legacy-only entries that never write Claims.
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("e-legacy-only-%02d", i)
		le := &entry.Entry{
			ID:      id,
			Facet:   entry.World,
			Grain:   entry.Action,
			Text:    fmt.Sprintf("legacy garden note %02d", i),
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Count:   1,
			Updated: "2026-11-01T08:00:00Z",
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    fmt.Sprintf("chats/garden-leg-%02d", i),
				Day:    "2026-11-01",
				N:      1,
				Who:    entry.WhoSelf,
				Role:   "user",
			}},
		}
		c.St.S.Entries[id] = le
		c.commitFullAt(entry.EvCreate, le, "", "legacy", "r0", le.Updated)
	}

	// 2. Entry created BEFORE claims (EvCreate with Claims==nil), then frozen via ClSet on r1,
	//    then incrementally updated via ClObs on r2.
	text := "line raised garden beds with burlap before frost"
	targetID := EntryID(entry.Interaction, entry.Action, text, "")
	preClaims := &entry.Entry{
		ID:            targetID,
		Facet:         entry.Interaction,
		Grain:         entry.Action,
		Text:          text,
		Domain:        entry.Life,
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}},
		First:         "2026-11-01",
		Last:          "2026-11-01",
		Count:         1,
		Status:        entry.Stable,
		Origin:        entry.Behavior,
		OriginVersion: "daily/20@rules/5",
		Updated:       "2026-11-01T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source:       entry.SrcChat,
			Ref:          "chats/garden-pre",
			Day:          "2026-11-01",
			N:            1,
			Who:          entry.WhoSelf,
			Role:         "user",
			SessionClass: entry.SessionDirectHuman,
			Space:        "greenhouse",
		}},
	}
	c.St.S.Entries[targetID] = preClaims
	c.commitFullAt(entry.EvCreate, preClaims, "", "pre-claims create", "r0", preClaims.Updated)

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	c.Observe(synthGardenObsEntry(text, "chats/garden-freeze", "2026-12-01", sc, false, nil), "r1")
	c.Observe(synthGardenObsEntry(text, "chats/garden-inc", "2026-12-02", sc, true, nil), "r2")
	wantClaims := c.St.S.Entries[targetID].Claims.Clone()

	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	// Simulate rollback stripping Claims while leaving claims-written.marker intact.
	c.St.S.Entries[targetID].Claims = nil
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.St.Unlock()

	reopened, err := store.Open(c.St.Dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Lock()
	if !NeedsClaimsRollbackRecovery(reopened) {
		reopened.Unlock()
		t.Fatal("NeedsClaimsRollbackRecovery must be true when marker exists and Claims stripped")
	}
	rep, err := RecoverClaimsFromEvents(reopened)
	reopened.Unlock()
	if err != nil {
		t.Fatalf("RecoverClaimsFromEvents: %v", err)
	}
	if rep.Rebuilt != 1 || rep.Refrozen != 0 || rep.Refused != 0 {
		t.Fatalf("unexpected recovery report: %+v", rep)
	}
	assertClaimsByteEqual(t, "rebuilt pre-claims create -> ClSet -> ClObs", reopened.S.Entries[targetID].Claims, wantClaims)
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("e-legacy-only-%02d", i)
		if reopened.S.Entries[id].Claims != nil {
			t.Fatalf("legacy-only entry %s should stay Claims=nil", id)
		}
	}
}

func TestClaimsReplayAndRecoveryAfterForgetScrubsClSet(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()

	// Seed a legacy entry with EvCreate (Claims == nil) holding library-keep and orchard-drop.
	text := "rotate seed trays every three days"
	id := EntryID(entry.Interaction, entry.Action, text, "")
	pre := &entry.Entry{
		ID:            id,
		Facet:         entry.Interaction,
		Grain:         entry.Action,
		Text:          text,
		Domain:        entry.Life,
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}},
		First:         "2026-11-01",
		Last:          "2026-11-02",
		Count:         2,
		Status:        entry.Stable,
		Origin:        entry.Behavior,
		OriginVersion: "daily/20@rules/5",
		Updated:       "2026-11-02T08:00:00Z",
		Evidence: []entry.Evidence{
			{
				Source:       entry.SrcChat,
				Ref:          "chats/library-keep",
				Day:          "2026-11-01",
				N:            1,
				Who:          entry.WhoSelf,
				Role:         "user",
				SessionClass: entry.SessionDirectHuman,
				Space:        "library",
			},
			{
				Source:       entry.SrcChat,
				Ref:          "chats/orchard-drop",
				Day:          "2026-11-02",
				N:            2,
				Who:          entry.WhoSelf,
				Role:         "user",
				SessionClass: entry.SessionDirectHuman,
				Space:        "greenhouse",
			},
		},
	}
	c.St.S.Entries[id] = pre
	c.commitFullAt(entry.EvCreate, pre, "", "pre-claims create", "r0", pre.Updated)

	// Next observe freezes legacy + emits {EvAdd, ClSet} patch.
	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	c.Observe(synthGardenObsEntry(text, "chats/orchard-new", "2026-12-01", sc, false, nil), "r1")
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.St.Unlock()

	// Forget("orchard") rewrites the {EvAdd, ClSet} patch in events.jsonl, stripping orchard units
	// from ClSet while leaving ClSet.Seen stale inside the serialized patch.
	if _, err := c.Forget("orchard"); err != nil {
		t.Fatalf("Forget(orchard): %v", err)
	}

	allEvs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	// Truncate event log right after the rewritten {EvAdd, ClSet} patch (before the trailing full snapshot)
	// so both ReplayEntries and RecoverClaimsFromEvents exercise the scrubbed ClSet patch directly.
	clSetIdx := -1
	for i, ev := range allEvs {
		if ev.V >= entry.EventVersionV2 && len(ev.Patch) > 0 {
			var p entry.EventPatch
			if json.Unmarshal(ev.Patch, &p) == nil && p.ClSet != nil {
				clSetIdx = i
			}
		}
	}
	if clSetIdx < 0 {
		t.Fatal("expected rewritten ClSet patch in events.jsonl")
	}
	prefixEvs := allEvs[:clSetIdx+1]

	// 1. ReplayEntries must recompute Seen on ClSet so ReadableFor is true.
	replayed, err := ReplayEntries(prefixEvs)
	if err != nil {
		t.Fatalf("ReplayEntries: %v", err)
	}
	repEntry := replayed[id]
	if repEntry == nil || repEntry.Claims == nil {
		t.Fatalf("replayed entry missing Claims: %+v", repEntry)
	}
	if ok, why := repEntry.Claims.ReadableFor(repEntry.Evidence); !ok {
		t.Fatalf("replayed Claims after scrubbed ClSet not readable: %s", why)
	}
	if repEntry.Claims.HasUnit("chats/orchard-drop") || repEntry.Claims.HasUnit("chats/orchard-new") {
		t.Fatalf("replayed Claims still contains forgotten orchard unit: %v", repEntry.Claims.Units())
	}

	// 2. RecoverClaimsFromEvents on a rolled-back state with only prefixEvs must rebuild (not refreeze).
	recDir := t.TempDir()
	recSt, err := store.Open(recDir)
	if err != nil {
		t.Fatal(err)
	}
	recSt.Lock()
	stripped := repEntry.Clone()
	stripped.Claims = nil
	recSt.S.Entries[id] = stripped
	if err := recSt.AppendEvents(prefixEvs...); err != nil {
		recSt.Unlock()
		t.Fatal(err)
	}
	if err := recSt.Save(); err != nil {
		recSt.Unlock()
		t.Fatal(err)
	}
	if err := store.TouchClaimsWrittenMarker(recDir); err != nil {
		recSt.Unlock()
		t.Fatal(err)
	}
	recRep, err := RecoverClaimsFromEvents(recSt)
	recSt.Unlock()
	if err != nil {
		t.Fatalf("RecoverClaimsFromEvents on scrubbed ClSet: %v", err)
	}
	if recRep.Rebuilt != 1 || recRep.Refrozen != 0 {
		t.Fatalf("expected Rebuilt=1 Refrozen=0 on scrubbed ClSet, got %+v", recRep)
	}
	if ok, why := recSt.S.Entries[id].Claims.ReadableFor(recSt.S.Entries[id].Evidence); !ok {
		t.Fatalf("recovered Claims after scrubbed ClSet not readable: %s", why)
	}
}
