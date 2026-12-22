package curate

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthConfirmSeedEntry(id, slot, value, day, seedEffective string) *entry.Entry {
	return &entry.Entry{
		ID:          id,
		Facet:       entry.Persona,
		Grain:       entry.Class,
		Type:        "fact",
		Kind:        entry.KindState,
		Status:      entry.Stable,
		Origin:      entry.Seed,
		TrustLevel:  entry.SeedTrustUserConfirmed,
		MemoryClass: entry.ClassCoreProfile,
		Subject:     "self",
		Predicate:   slot,
		Target:      value,
		Text:        "Synthetic profile fact for " + slot + ": " + value,
		First:       day,
		Last:        day,
		Flags:       []string{"seed:synth-archive/" + id},
		Seed: &entry.SeedInfo{
			Source:    "synth-archive",
			ID:        id,
			Kind:      "fact",
			Confirmed: day,
			Effective: seedEffective,
		},
		Evidence: []entry.Evidence{{
			Source:    "seed",
			Ref:       "seed/synth-archive/" + id,
			Day:       day,
			Who:       entry.WhoSelf,
			Role:      "user",
			Authority: entry.AuthUserConfirmedSeed,
			Quote:     "Synthetic confirmed seed statement: " + value,
		}},
		Verdicts: []entry.Verdict{{Mark: "right", At: day + "T00:00:00Z", By: "user"}},
	}
}

// TestRunSettleV2ClaimsReadSeedCorrectionDoesNotFlipBack reproduces the
// claims_read=on reverse-flip defect where two confirm seeds on the same
// single-value core slot both have e.Vt==nil and e.Claims==nil, and the newer
// user-correction seed carries an earlier Seed.Effective date that
// ReadStateEntryClaimsWithSource derives into claimsVt. Both claims_read=shadow
// and claims_read=on must select the newer user-correction seed and close the
// older seed.
func TestRunSettleV2ClaimsReadSeedCorrectionDoesNotFlipBack(t *testing.T) {
	const (
		slot  = "career.employer"
		asOf  = "2026-12-14"
		oldV  = "Northwind Orchard"
		corrV = "Sunridge Nursery"
	)

	cases := []struct {
		name            string
		oldEffective    string
		corrEffective   string
		oldValue        string
		corrValue       string
		wantMismatchIDs []string
		wantOnClosedAt  string
	}{
		{
			name:            "correction seed with historical effective vs old seed without effective",
			oldEffective:    "",
			corrEffective:   "2024-06",
			oldValue:        oldV,
			corrValue:       corrV,
			wantMismatchIDs: []string{"synth-seed-corr"},
			wantOnClosedAt:  "2024-06",
		},
		{
			name:            "correction seed with earlier historical effective vs old seed with confirmation-day effective",
			oldEffective:    "2026-11-03",
			corrEffective:   "2025-01-01",
			oldValue:        oldV,
			corrValue:       corrV,
			wantMismatchIDs: []string{"synth-seed-corr", "synth-seed-old"},
			wantOnClosedAt:  "2025-01-01",
		},
		{
			name:            "same historical effective date with lexicographically smaller correction value",
			oldEffective:    "2024-06",
			corrEffective:   "2024-06",
			oldValue:        "Zeta Orchard",
			corrValue:       "Alpha Nursery",
			wantMismatchIDs: []string{"synth-seed-corr", "synth-seed-old"},
			wantOnClosedAt:  "2024-06",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runMode := func(claimsMode string) *SettleV2Report {
				t.Helper()
				c, _ := newCurator(t, nil, "review")
				c.Cfg.SettleV2 = SettleV2Shadow
				c.Cfg.ClaimsRead = claimsMode

				oldSeed := synthConfirmSeedEntry("synth-seed-old", slot, tc.oldValue, "2026-11-03", tc.oldEffective)
				corrSeed := synthConfirmSeedEntry("synth-seed-corr", slot, tc.corrValue, "2026-12-05", tc.corrEffective)
				if oldSeed.Vt != nil || oldSeed.Claims != nil || corrSeed.Vt != nil || corrSeed.Claims != nil {
					t.Fatal("precondition failed: both seeds must have nil Vt and nil Claims")
				}
				c.St.PutNewEntry(oldSeed)
				c.St.PutNewEntry(corrSeed)

				rep, err := c.RunSettleV2(asOf, wp14Run())
				if err != nil || rep == nil {
					t.Fatalf("RunSettleV2(%s) failed: rep=%+v err=%v", claimsMode, rep, err)
				}
				return rep
			}

			repShadow := runMode(ClaimsReadShadow)
			repOn := runMode(ClaimsReadOn)

			for label, rep := range map[string]*SettleV2Report{"shadow": repShadow, "on": repOn} {
				if len(rep.Slots) != 1 {
					t.Fatalf("%s: slots = %d, want 1", label, len(rep.Slots))
				}
				sr := rep.Slots[0]
				if len(sr.NewCurrent) != 1 || sr.NewCurrent[0].RecordID != "synth-seed-corr" || sr.NewCurrent[0].Value != tc.corrValue {
					t.Fatalf("%s: NewCurrent = %+v, want synth-seed-corr (%q)", label, sr.NewCurrent, tc.corrValue)
				}
				if len(sr.Closed) != 1 || sr.Closed[0].ID != "synth-seed-old" {
					t.Fatalf("%s: Closed = %+v, want only synth-seed-old", label, sr.Closed)
				}
				if len(sr.Disputed) != 0 || len(sr.Dropped) != 0 {
					t.Fatalf("%s: unexpected disputed=%+v dropped=%+v", label, sr.Disputed, sr.Dropped)
				}
				if !reflect.DeepEqual(rep.ClaimsVtMismatchIDs, tc.wantMismatchIDs) {
					t.Fatalf("%s: ClaimsVtMismatchIDs = %v, want %v", label, rep.ClaimsVtMismatchIDs, tc.wantMismatchIDs)
				}
			}
			if repShadow.Slots[0].Closed[0].ValidTo != "2026-12-05" {
				t.Fatalf("shadow Closed ValidTo = %q, want 2026-12-05", repShadow.Slots[0].Closed[0].ValidTo)
			}
			if repOn.Slots[0].Closed[0].ValidTo != tc.wantOnClosedAt {
				t.Fatalf("on Closed ValidTo = %q, want %q", repOn.Slots[0].Closed[0].ValidTo, tc.wantOnClosedAt)
			}
		})
	}

	t.Run("settle_v2=on with claims_read=on retires old seed and keeps correction stable across days", func(t *testing.T) {
		c, _ := newCurator(t, nil, "review")
		c.Cfg.SettleV2 = SettleV2On
		c.Cfg.ClaimsRead = ClaimsReadOn

		oldSeed := synthConfirmSeedEntry("synth-seed-old", slot, oldV, "2026-11-03", "")
		corrSeed := synthConfirmSeedEntry("synth-seed-corr", slot, corrV, "2026-12-05", "2024-06")
		c.St.PutNewEntry(oldSeed)
		c.St.PutNewEntry(corrSeed)

		rep1, err := c.RunSettleV2(asOf, wp14Run())
		if err != nil || rep1 == nil {
			t.Fatalf("day1 RunSettleV2 failed: rep=%+v err=%v", rep1, err)
		}
		gotOld := c.St.S.Entries[oldSeed.ID]
		gotCorr := c.St.S.Entries[corrSeed.ID]
		if gotOld.Status != entry.Retired || gotOld.ValidTo != "2024-06" {
			t.Fatalf("old seed not retired: status=%s validTo=%q", gotOld.Status, gotOld.ValidTo)
		}
		if gotCorr.Status != entry.Stable || gotCorr.ValidTo != "" || !gotCorr.Live() {
			t.Fatalf("correction seed must stay stable and live: status=%s validTo=%q live=%v", gotCorr.Status, gotCorr.ValidTo, gotCorr.Live())
		}

		// Day 2 replay must be idempotent with zero additional closures.
		rep2, err := c.RunSettleV2("2026-12-15", wp14Run())
		if err != nil || rep2 == nil {
			t.Fatalf("day2 RunSettleV2 failed: rep=%+v err=%v", rep2, err)
		}
		if rep2.Totals.AppliedClosed != 0 || len(rep2.Slots) != 1 || len(rep2.Slots[0].NewCurrent) != 1 || rep2.Slots[0].NewCurrent[0].RecordID != corrSeed.ID {
			t.Fatalf("day2 replay diverged: rep=%+v", rep2)
		}
	})
}

// TestEntryToSettleRecordWithClaimsSourcePreservesStartedEntryVtF verifies that
// claims_read=on preserves an already-started entry-level Vt.F (evaluated
// against the entry's own earliest evidence day), never overwrites a finer
// claims-derived Vt.T precision with a coarser e.Vt.P, never resurrects a
// reopened future Vt.F on later or empty today values, never leaks a container
// entry's own Vt.F, and never overrides a NoSend exclusion.
func TestEntryToSettleRecordWithClaimsSourcePreservesStartedEntryVtF(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}

	started := &entry.Entry{
		ID: "synth-vt-started", Facet: entry.Persona, Grain: entry.Action,
		Kind: entry.KindState, Status: entry.Stable, Origin: entry.SelfReport,
		Subject: "self", Predicate: "career.employer", Target: "Sunridge Nursery",
		Text:  "Synthetic employer fact since 2024-06",
		First: "2026-12-05", Last: "2026-12-05",
		Vt: &entry.ValidTime{F: "2024-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-vt-started", Day: "2026-12-05",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}},
	}
	st.Entries[started.ID] = started

	reopenedFuture := synthClaimsEntry(t, "synth-vt-reopened-future", "Synthetic reopened future start.", []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-rf1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
		{Source: "S1", Ref: "chats/synth-rf2", Day: "2026-12-12", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
	}, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{F: "2027-06-01"}},
			unit: "chats/synth-rf1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
		{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-rf2", day: "2026-12-12",
			rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
	})
	reopenedFuture.Kind = entry.KindState
	reopenedFuture.Subject = "self"
	reopenedFuture.Predicate = "career.employer"
	reopenedFuture.Target = "Cedar Mill"
	reopenedFuture.Vt = &entry.ValidTime{F: "2027-06-01", P: entry.VTPrecDay, B: entry.VTBasisStated}
	st.Entries[reopenedFuture.ID] = reopenedFuture

	makeCoarseStartDayEnd := func(id, startF, startP string) *entry.Entry {
		e := synthClaimsEntry(t, id, "Synthetic coarse start with day-precision claims end.", []entry.Evidence{
			{Source: "S1", Ref: "chats/" + id + "-a", Day: "2026-01-15", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
			{Source: "S1", Ref: "chats/" + id + "-b", Day: "2026-01-20", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement},
		}, []struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			{
				key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true},
				unit: "chats/" + id + "-a", day: "2026-01-15",
				rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
			},
			{
				key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
				unit: "chats/" + id + "-b", day: "2026-01-20",
				rows: []entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
			},
		})
		e.Kind = entry.KindState
		e.Subject = "self"
		e.Predicate = "career.employer"
		e.Target = "Harbor Loom"
		e.Vt = &entry.ValidTime{F: startF, P: startP, B: entry.VTBasisStated}
		st.Entries[e.ID] = e
		return e
	}
	yearStartDayEnd := makeCoarseStartDayEnd("synth-vt-year-f-day-t", "2024", entry.VTPrecYear)
	monthStartDayEnd := makeCoarseStartDayEnd("synth-vt-month-f-day-t", "2024-06", entry.VTPrecMonth)

	leafMember := &entry.Entry{
		ID: "synth-vt-member-leaf", Facet: entry.Persona, Grain: entry.Action,
		Kind: entry.KindState, Status: entry.Stable, Origin: entry.SelfReport,
		Subject: "self", Predicate: "career.employer", Target: "Meadow Works",
		Text:  "Synthetic member leaf without Vt",
		First: "2026-12-05", Last: "2026-12-05",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-vt-member-leaf", Day: "2026-12-05",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}},
	}
	containerEntry := &entry.Entry{
		ID: "synth-vt-container", Facet: entry.Persona, Grain: entry.Class,
		Members: []string{leafMember.ID},
		Kind:    entry.KindState, Status: entry.Stable, Origin: entry.SelfReport,
		Subject: "self", Predicate: "career.employer", Target: "Meadow Works",
		Text:  "Synthetic container with stale entry-level Vt.F",
		First: "2026-12-05", Last: "2026-12-05",
		Vt: &entry.ValidTime{F: "2024-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-vt-container", Day: "2026-12-05",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}},
	}
	st.Entries[leafMember.ID] = leafMember
	st.Entries[containerEntry.ID] = containerEntry

	noSendEntry := &entry.Entry{
		ID: "synth-vt-nosend", Facet: entry.Persona, Grain: entry.Action,
		Kind: entry.KindState, Status: entry.Stable, Origin: entry.SelfReport,
		Subject: "self", Predicate: "career.employer", Target: "Pinewood Press",
		Text:   "Synthetic globally excluded employer entry",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:  "2026-12-01", Last: "2026-12-01",
		Vt: &entry.ValidTime{F: "2024-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-vt-nosend", Day: "2026-12-01",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}},
	}
	st.Entries[noSendEntry.ID] = noSendEntry

	src := BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, nil, nil)

	t.Run("already-started entry Vt.F preserved at current and historical AsOf", func(t *testing.T) {
		resStarted, ok := ResolveEntrySlot(started)
		if !ok {
			t.Fatal("ResolveEntrySlot failed on started")
		}
		recNow, _ := EntryToSettleRecordWithClaimsSource(started, resStarted, "2026-12-14", ClaimsReadOn, src)
		if recNow.Vt == nil || recNow.Vt.F != "2024-06" || recNow.Vt.P != entry.VTPrecMonth || recNow.Vt.B != entry.VTBasisStated {
			t.Fatalf("already-started entry Vt.F must be preserved under claims_read=on, got %+v", recNow.Vt)
		}
		recHist, _ := EntryToSettleRecordWithClaimsSource(started, resStarted, "2023-01-01", ClaimsReadOn, src)
		if recHist.Vt == nil || recHist.Vt.F != "2024-06" {
			t.Fatalf("historical AsOf must still preserve started Vt.F=2024-06, got %+v", recHist.Vt)
		}
		if settle.Valid(recHist.Vt, settle.TimePoint("2023-01-01")) {
			t.Fatalf("historical AsOf 2023-01-01 must not treat Vt.F=2024-06 as active: vt=%+v", recHist.Vt)
		}
	})

	t.Run("coarse entry Vt.P never overrides finer claims-derived Vt.T precision", func(t *testing.T) {
		cases := []struct {
			name     string
			e        *entry.Entry
			wantF    string
			checkDay string
		}{
			{"year start + day end at 2026-02-01", yearStartDayEnd, "2024", "2026-02-01"},
			{"year start + day end at 2026-12-05", yearStartDayEnd, "2024", "2026-12-05"},
			{"month start + day end at 2026-12-05", monthStartDayEnd, "2024-06", "2026-12-05"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, ok := ResolveEntrySlot(tc.e)
				if !ok {
					t.Fatal("ResolveEntrySlot failed")
				}
				rec, _ := EntryToSettleRecordWithClaimsSource(tc.e, res, tc.checkDay, ClaimsReadOn, src)
				if rec.Vt == nil || rec.Vt.F != tc.wantF || rec.Vt.T != "2026-12-10" || rec.Vt.P != "" {
					t.Fatalf("unexpected Vt = %+v, want F=%s T=2026-12-10 P=\"\"", rec.Vt, tc.wantF)
				}
				if !settle.Valid(rec.Vt, settle.TimePoint(tc.checkDay)) {
					t.Fatalf("record must remain Valid at %s, got vt=%+v", tc.checkDay, rec.Vt)
				}
				if settle.Valid(rec.Vt, settle.TimePoint("2026-12-10")) {
					t.Fatalf("record must expire at exclusive end 2026-12-10, got vt=%+v", rec.Vt)
				}
				if settle.Valid(rec.Vt, settle.TimePoint("2023-12-31")) {
					t.Fatalf("record must not be valid before start %s, got vt=%+v", tc.wantF, rec.Vt)
				}
			})
		}
	})

	t.Run("reopened future Vt.F never resurrects at later or empty today and never overrides newer value", func(t *testing.T) {
		resFuture, ok := ResolveEntrySlot(reopenedFuture)
		if !ok {
			t.Fatal("ResolveEntrySlot failed on reopenedFuture")
		}
		for _, day := range []string{"2026-12-14", "2027-06-02", ""} {
			recFuture, _ := EntryToSettleRecordWithClaimsSource(reopenedFuture, resFuture, day, ClaimsReadOn, src)
			if recFuture.Vt != nil {
				t.Fatalf("today=%q: reopened future Vt.F must not resurrect, got %+v", day, recFuture.Vt)
			}
			if day != "" && !settle.Valid(recFuture.Vt, settle.TimePoint(day)) {
				t.Fatalf("today=%q: reopened future record must remain valid", day)
			}
		}
		recFutureLater, _ := EntryToSettleRecordWithClaimsSource(reopenedFuture, resFuture, "2027-06-02", ClaimsReadOn, src)
		newerRec := settle.Record{
			ID: "synth-vt-newer-2027-01", Slot: resFuture.Slot, Value: "Alder Studio", Kind: entry.KindState,
			Evs: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/synth-rf-newer", Day: "2027-01-15",
				Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
				Authority: entry.AuthDirectSelfStatement, Chg: true,
			}},
		}
		dec := settle.Settle(settle.Input{
			Slot:    resFuture.Slot,
			Spec:    resFuture.Spec,
			Records: []settle.Record{recFutureLater, newerRec},
			AsOf:    "2027-06-02",
		})
		if len(dec.Current) != 1 || dec.Current[0].RecordID != newerRec.ID {
			t.Fatalf("reopened future entry must not time-warp ahead of 2027-01 value: current=%+v closed=%+v", dec.Current, dec.Closed)
		}
	})

	t.Run("member container never leaks its own stale entry-level Vt.F", func(t *testing.T) {
		if !settle.EntryIsMemberContainer(containerEntry) {
			t.Fatal("precondition failed: containerEntry must satisfy EntryIsMemberContainer")
		}
		resCls, ok := ResolveEntrySlot(containerEntry)
		if !ok {
			t.Fatal("ResolveEntrySlot failed on containerEntry")
		}
		recCls, _ := EntryToSettleRecordWithClaimsSource(containerEntry, resCls, "2026-12-14", ClaimsReadOn, src)
		if recCls.Vt != nil {
			t.Fatalf("container entry must not leak its own Vt.F, got %+v", recCls.Vt)
		}
	})

	t.Run("NoSend excluded-everywhere entry never restores e.Vt.F", func(t *testing.T) {
		corrEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
			Group: noSendEntry.ID, Dimension: settle.CorrectionDimensionPlace, All: true,
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-vt-nosend", Day: "2026-12-02", N: 1},
		})
		corrLog := []settle.ApplicabilityLogEvent{corrEv}
		corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)
		srcNoSend := BuildClaimsSource(st, ClaimsReadOn, corrLog, corrIdx, true, nil, nil)

		resNoSend, ok := ResolveEntrySlot(noSendEntry)
		if !ok {
			t.Fatal("ResolveEntrySlot failed on noSendEntry")
		}
		recNoSend, _ := EntryToSettleRecordWithClaimsSource(noSendEntry, resNoSend, "2026-12-14", ClaimsReadOn, srcNoSend)
		if recNoSend.Vt == nil || recNoSend.Vt.F != "" || recNoSend.Vt.T != "2026-12-14" {
			t.Fatalf("NoSend entry must keep only exclusive end T=2026-12-14 without Vt.F, got %+v", recNoSend.Vt)
		}
		if settle.Valid(recNoSend.Vt, settle.TimePoint("2026-12-14")) {
			t.Fatalf("NoSend entry must not be valid at today: %+v", recNoSend.Vt)
		}
	})
}
