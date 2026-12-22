package memsrc

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func buildMemsrcClaims(t *testing.T, e *entry.Entry, groups ...struct {
	key  entry.ClaimKey
	unit string
	day  string
	rows []entry.ClaimCoord
}) *entry.Claims {
	t.Helper()
	c := entry.NewClaims()
	for _, g := range groups {
		obs, err := entry.NewClaimObs(g.key, "", "", g.unit, g.day, false, g.rows)
		if err != nil {
			t.Fatalf("NewClaimObs(%s): %v", e.ID, err)
		}
		if err := c.Apply(obs); err != nil {
			t.Fatalf("Apply(%s): %v", e.ID, err)
		}
	}
	c.Seen = entry.ClaimsSeenDigest(e.Evidence)
	return c
}

func synthMemsrcClaimsFixture(t *testing.T) *store.State {
	t.Helper()
	mainRow := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}

	// Entry 1: e.Vt is nil (legacy thinks still active), but persisted Claims
	// ended on 2026-12-10 -> expired on 2026-12-15 when claims_read="on".
	expiredClaims := &entry.Entry{
		ID: "synth-m-exp", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Use dry sand for winter bulb storage", Choice: "Use dry sand for winter bulb storage",
		Count: 2, First: "2026-12-01", Last: "2026-12-05",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-m-exp", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Use dry sand for winter bulb storage",
		}},
	}
	expiredClaims.Claims = buildMemsrcClaims(t, expiredClaims, struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
		unit: "chats/synth-m-exp", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow},
	})

	// Entry 2: active global rule (candidate for user exclusion in corrections test).
	activeGlobal := &entry.Entry{
		ID: "synth-m-act", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Rinse ceramic pots before repotting seedlings", Choice: "Rinse ceramic pots before repotting seedlings",
		Count: 3, First: "2026-12-01", Last: "2026-12-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-m-act", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Rinse ceramic pots before repotting seedlings",
		}},
	}
	activeGlobal.Claims = buildMemsrcClaims(t, activeGlobal, struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-m-act", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow},
	})

	return &store.State{
		Entries: map[string]*entry.Entry{
			expiredClaims.ID: expiredClaims,
			activeGlobal.ID:  activeGlobal,
		},
	}
}

func TestMemsrcClaimsReadOffAndShadowByteIdentical(t *testing.T) {
	ClearPagePoolCache()
	st := synthMemsrcClaimsFixture(t)
	asOf := "2026-12-15"

	for _, unified := range []bool{false, true} {
		offRes, offCounts, err := HubPageWith(st, nil, nil, Params{
			Contribution: "memory", Limit: 50, ResidentBytes: 4096, AsOfDay: asOf,
			UnifiedLine:  unified,
			ClaimsSource: &exitline.ClaimsSource{Mode: exitline.ClaimsReadOff},
		})
		if err != nil {
			t.Fatalf("off unified=%v: %v", unified, err)
		}
		shadowRes, shadowCounts, err := HubPageWith(st, nil, nil, Params{
			Contribution: "memory", Limit: 50, ResidentBytes: 4096, AsOfDay: asOf,
			UnifiedLine:  unified,
			ClaimsSource: &exitline.ClaimsSource{Mode: exitline.ClaimsReadShadow},
		})
		if err != nil {
			t.Fatalf("shadow unified=%v: %v", unified, err)
		}
		offJSON, _ := json.Marshal(offRes)
		shadowJSON, _ := json.Marshal(shadowRes)
		if string(offJSON) != string(shadowJSON) || offCounts != shadowCounts {
			t.Fatalf("unified=%v: claims_read=shadow must be byte-identical to off:\noff:    %s\nshadow: %s", unified, offJSON, shadowJSON)
		}
		// Under off/shadow, expiredClaims stays visible because legacy e.Vt is nil.
		foundExp := false
		for _, ent := range offRes.Entries {
			if ent.ID == "synth-m-exp" {
				foundExp = true
			}
		}
		if !foundExp {
			t.Fatalf("unified=%v: expected synth-m-exp visible under off/shadow legacy read", unified)
		}
	}
}

func TestMemsrcClaimsReadOnFiltersAndIsolatesCache(t *testing.T) {
	ClearPagePoolCache()
	st := synthMemsrcClaimsFixture(t)
	asOf := "2026-12-15"

	// 1. Warm cache with claims_read="off".
	resOff1, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory", Limit: 50, ResidentBytes: 4096, AsOfDay: asOf,
		ClaimsSource: &exitline.ClaimsSource{Mode: exitline.ClaimsReadOff},
	})
	if err != nil {
		t.Fatalf("off1: %v", err)
	}
	hasID := func(res Result, id string) bool {
		for _, e := range res.Entries {
			if e.ID == id {
				return true
			}
		}
		return false
	}
	if !hasID(resOff1, "synth-m-exp") || !hasID(resOff1, "synth-m-act") {
		t.Fatalf("off1 must include both entries: %+v", resOff1.Entries)
	}

	// 2. Flip to claims_read="on" on the SAME *store.State without clearing
	// caches: synth-m-exp must be dropped via persisted Claims expiry while
	// synth-m-act remains.
	resOn1, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory", Limit: 50, ResidentBytes: 4096, AsOfDay: asOf,
		ClaimsSource: &exitline.ClaimsSource{Mode: exitline.ClaimsReadOn, CorrectionsLoaded: true},
	})
	if err != nil {
		t.Fatalf("on1: %v", err)
	}
	if hasID(resOn1, "synth-m-exp") {
		t.Fatalf("on1 must omit expired persisted-claims entry synth-m-exp (cache must not bleed from off)")
	}
	if !hasID(resOn1, "synth-m-act") {
		t.Fatalf("on1 must still carry active entry synth-m-act")
	}

	// 3. Add a user-grade global exclusion for synth-m-act on the SAME state
	// without clearing caches: cache key includes correction hash, so
	// synth-m-act must now be omitted immediately.
	exclEv := settle.ApplicabilityLogEvent{
		V:         settle.ApplicabilityLogVersion,
		ID:        "ev-excl-act",
		At:        "2026-12-13T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Dimension: settle.CorrectionDimensionPlace,
		All:       true,
		Group:     "synth-m-act",
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-corr", Day: "2026-12-13"},
	}
	onWithCorr := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Corrections:       []settle.ApplicabilityLogEvent{exclEv},
		CorrectionsLoaded: true,
		GroupOf:           func(id string) string { return id },
	}
	resOn2, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory", Limit: 50, ResidentBytes: 4096, AsOfDay: asOf,
		ClaimsSource: onWithCorr,
	})
	if err != nil {
		t.Fatalf("on2: %v", err)
	}
	if hasID(resOn2, "synth-m-act") {
		t.Fatalf("on2 must omit synth-m-act excluded everywhere by user correction (cache must not bleed across correction changes)")
	}

	// 4. Flip back to "off" on the SAME state: both entries return immediately.
	resOff2, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory", Limit: 50, ResidentBytes: 4096, AsOfDay: asOf,
		ClaimsSource: &exitline.ClaimsSource{Mode: exitline.ClaimsReadOff},
	})
	if err != nil {
		t.Fatalf("off2: %v", err)
	}
	if !hasID(resOff2, "synth-m-exp") || !hasID(resOff2, "synth-m-act") {
		t.Fatalf("off2 must restore both entries with zero cache bleed from on")
	}

	// 5. Trace records exact exclude reasons under claims_read="on".
	_, traces := CompileResidentWithOptions(st, nil, 4096, CompileOptions{
		AsOfDay:      asOf,
		ClaimsSource: onWithCorr,
	})
	reasonByID := map[string]string{}
	for _, tr := range traces {
		reasonByID[tr.ID] = tr.ExcludeReason
	}
	if reasonByID["synth-m-exp"] != entry.ExitReasonApplicabilityExpired {
		t.Fatalf("trace reason for synth-m-exp = %q, want %q", reasonByID["synth-m-exp"], entry.ExitReasonApplicabilityExpired)
	}
	if reasonByID["synth-m-act"] != entry.ExitReasonApplicabilityNoSend {
		t.Fatalf("trace reason for synth-m-act = %q, want %q", reasonByID["synth-m-act"], entry.ExitReasonApplicabilityNoSend)
	}
}

func TestMemsrcCorrectionsVersionAndKnownProjectsIsolateCache(t *testing.T) {
	k1 := claimsSourceCacheKey(&exitline.ClaimsSource{
		Mode:               exitline.ClaimsReadOn,
		CorrectionsLoaded:  true,
		CorrectionsVersion: "v1:0:0:0:cbf29ce484222325",
		KnownProjects:      []string{"project-herb"},
	})
	k2 := claimsSourceCacheKey(&exitline.ClaimsSource{
		Mode:               exitline.ClaimsReadOn,
		CorrectionsLoaded:  true,
		CorrectionsVersion: "v1:120:99:1:deadbeef",
		KnownProjects:      []string{"project-herb"},
	})
	k3 := claimsSourceCacheKey(&exitline.ClaimsSource{
		Mode:               exitline.ClaimsReadOn,
		CorrectionsLoaded:  true,
		CorrectionsVersion: "v1:0:0:0:cbf29ce484222325",
		KnownProjects:      []string{"project-herb", "project-pantry"},
	})
	if k1 == "" || k1 == k2 {
		t.Fatalf("CorrectionsVersion change must alter cache key: k1=%q k2=%q", k1, k2)
	}
	if k1 == k3 {
		t.Fatalf("KnownProjects change must alter cache key: k1=%q k3=%q", k1, k3)
	}
}

func TestSelfCardFreezeLedgerClaimsModeAndCorrectionBreak(t *testing.T) {
	// 1. Pre-upgrade legacy ledger JSON has no claims fields; both "off" and
	// "shadow" MUST reuse it without re-freezing (and CommitWithClaims under
	// off/shadow MUST omit claims JSON keys so output stays byte-identical to main).
	const legacyLedgerJSON = `{"schema":"enkeep-resident-freeze/1","frozen_day":"2026-12-15","frozen_core_sig":"sig-1","frozen_correction_seq":2,"frozen_surface_hash":"h-1","published_at":"2026-12-15T08:00:00Z","publish_count":1,"last_reason":"initial"}`
	var ledger FreezeLedger
	if err := json.Unmarshal([]byte(legacyLedgerJSON), &ledger); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"", exitline.ClaimsReadOff, exitline.ClaimsReadShadow} {
		dec := ledger.EvaluateWithClaims("2026-12-15", "sig-1", 2, mode, "v1:99:1:1:abcd")
		if dec.Publish || dec.Reason != FreezeReasonFrozenSameDay {
			t.Fatalf("mode %q on pre-upgrade ledger = %+v, want Publish=false frozen_same_day", mode, dec)
		}
		var fresh FreezeLedger
		fresh.CommitWithClaims("2026-12-15", "sig-1", "h-1", "2026-12-15T08:00:00Z", 2, FreezeReasonInitial, mode, "v1:99:1:1:abcd")
		gotJSON, err := json.Marshal(fresh)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotJSON) != legacyLedgerJSON {
			t.Fatalf("mode %q ledger JSON diverged from main literal:\n got: %s\nwant: %s", mode, gotJSON, legacyLedgerJSON)
		}
	}

	// 2. Switching to "on" on the same day breaks freeze with FreezeReasonClaimsChange.
	decOn := ledger.EvaluateWithClaims("2026-12-15", "sig-1", 2, exitline.ClaimsReadOn, "v1:0:0:0:empty")
	if !decOn.Publish || decOn.Reason != FreezeReasonClaimsChange {
		t.Fatalf("off->on decision = %+v, want Publish=true %q", decOn, FreezeReasonClaimsChange)
	}
	ledger.CommitWithClaims("2026-12-15", "sig-1", "h-on-1", "2026-12-15T09:00:00Z", 2, decOn.Reason, exitline.ClaimsReadOn, "v1:0:0:0:empty")

	// Same day + same mode + same correction version -> frozen.
	decSame := ledger.EvaluateWithClaims("2026-12-15", "sig-1", 2, exitline.ClaimsReadOn, "v1:0:0:0:empty")
	if decSame.Publish || decSame.Reason != FreezeReasonFrozenSameDay {
		t.Fatalf("unchanged on decision = %+v, want Publish=false frozen_same_day", decSame)
	}

	// 3. Appending a user correction under "on" changes corrVersion -> breaks
	// same-day freeze with FreezeReasonClaimsCorrection.
	decCorr := ledger.EvaluateWithClaims("2026-12-15", "sig-1", 2, exitline.ClaimsReadOn, "v1:210:1234:1:cafe")
	if !decCorr.Publish || decCorr.Reason != FreezeReasonClaimsCorrection {
		t.Fatalf("correction append decision = %+v, want Publish=true %q", decCorr, FreezeReasonClaimsCorrection)
	}
	ledger.CommitWithClaims("2026-12-15", "sig-1", "h-on-2", "2026-12-15T10:00:00Z", 2, decCorr.Reason, exitline.ClaimsReadOn, "v1:210:1234:1:cafe")

	// 4. Switching back "on" -> "off" (or "shadow") same day breaks freeze with
	// FreezeReasonClaimsChange and clears claims fields on commit.
	for _, backMode := range []string{exitline.ClaimsReadOff, exitline.ClaimsReadShadow} {
		decBack := ledger.EvaluateWithClaims("2026-12-15", "sig-1", 2, backMode, "v1:210:1234:1:cafe")
		if !decBack.Publish || decBack.Reason != FreezeReasonClaimsChange {
			t.Fatalf("on->%s decision = %+v, want Publish=true %q", backMode, decBack, FreezeReasonClaimsChange)
		}
	}
	ledger.CommitWithClaims("2026-12-15", "sig-1", "h-1", "2026-12-15T11:00:00Z", 2, FreezeReasonClaimsChange, exitline.ClaimsReadOff, "")
	if ledger.FrozenClaimsMode != "" || ledger.FrozenClaimsCorrVersion != "" {
		t.Fatalf("off commit must clear frozen claims fields, got %+v", ledger)
	}
}

func TestMemsrcOmitUserPartialExclusionWhenWireUnavailableOrNoTriples(t *testing.T) {
	ClearPagePoolCache()
	mainRow := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}
	makeGlobal := func(id, text string) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-12-01", Last: "2026-12-12",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-01",
				SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildMemsrcClaims(t, e, struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			unit: "chats/" + id, day: "2026-12-01", rows: []entry.ClaimCoord{mainRow},
		})
		return e
	}

	eKeep := makeGlobal("synth-ca-keep", "Label ceramic seed markers with waterproof ink.")
	eWhere := makeGlobal("synth-ca-where", "Water bonsai trays only with rainwater.")
	eWhere2 := makeGlobal("synth-ca-where2", "Mist orchid roots early in the morning.")
	eWho := makeGlobal("synth-ca-who", "Store pruning shears in oiled linen wraps.")
	eWhen := &entry.Entry{
		ID: "synth-ca-when", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Cover tender citrus saplings overnight.", Choice: "Cover tender citrus saplings overnight.",
		Count: 3, First: "2026-12-01", Last: "2026-12-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chats/synth-ca-when-1", Day: "2026-12-01", Workspace: "project-compost", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user", Who: entry.WhoSelf, Quote: "Cover tender citrus saplings overnight."},
			{Source: entry.SrcAssistant, Ref: "chats/synth-ca-when-2", Day: "2026-12-02", Workspace: "project-garden", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user", Who: entry.WhoSelf, Quote: "Cover tender citrus saplings overnight."},
		},
	}
	eWhen.Claims = buildMemsrcClaims(t, eWhen,
		struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-compost"}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-ca-when-1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Ws: "project-compost", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
		struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-garden"}}, Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-ca-when-2", day: "2026-12-02",
			rows: []entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Ws: "project-garden", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		},
	)
	eReading := makeGlobal("synth-ca-reading", "Brush terracotta rims before wintering.")
	st := &store.State{
		Entries: map[string]*entry.Entry{
			eKeep.ID:    eKeep,
			eWhere.ID:   eWhere,
			eWhere2.ID:  eWhere2,
			eWho.ID:     eWho,
			eWhen.ID:    eWhen,
			eReading.ID: eReading,
		},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "project-compost", Name: "project-compost"},
				{ID: "project-garden", Name: "project-garden"},
				{ID: "project-shed", Name: "project-shed"},
			},
		},
	}

	log := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
			Group: eWhere.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-1", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:00:30Z", Type: settle.ApplicabilityNotHere,
			Group: eWhere2.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-shed"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-1b", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:01:00Z", Type: settle.ApplicabilityNotHere,
			Group: eWho.ID, Dimension: settle.CorrectionDimensionActor, Actor: settle.ActorWorker,
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-2", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:03:00Z", Type: settle.ApplicabilityNotHere,
			Group: eReading.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByReading,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/r-1", Day: "2026-12-02"},
		}),
	}
	srcOn := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(st),
		Corrections:       log,
		CorrectionIndex:   settle.NewApplicabilityCorrectionIndex(log),
		CorrectionsLoaded: true,
		GroupOf:           settle.DefaultCorrectionGroupID,
		KnownProjects:     []string{"project-compost", "project-garden", "project-shed"},
	}

	// Case 1: wire unavailable (WireApplicability=false) under claims_read=on.
	// User partial exclusions (where/who/when) MUST be omitted whole; unexcluded
	// and reading-grade-only entries MUST stay emitted.
	resNoWire, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:      "memory",
		Limit:             50,
		ResidentBytes:     4096,
		AsOfDay:           "2026-12-15",
		ClaimsSource:      srcOn,
		WireApplicability: false,
	})
	if err != nil {
		t.Fatalf("HubPageWith no wire: %v", err)
	}
	gotNoWire := map[string]bool{}
	for _, it := range resNoWire.Entries {
		gotNoWire[it.ID] = true
	}
	if !gotNoWire[eKeep.ID] || !gotNoWire[eReading.ID] {
		t.Fatalf("no-wire must keep unexcluded + reading-only entries, got %+v", gotNoWire)
	}
	for _, omitted := range []string{eWhere.ID, eWhere2.ID, eWho.ID, eWhen.ID} {
		if gotNoWire[omitted] {
			t.Fatalf("no-wire under claims_read=on surfaced user partial exclusion entry %s", omitted)
		}
	}

	// Offline audit helper reports exact per-reason counts + IDs with zero raw text.
	wuTotal, byReason, dropIDs := AuditWireUnavailableDrops(st, nil, "2026-12-15", srcOn)
	if wuTotal != 4 || byReason[settle.UserPartialExclusionWhere] != 2 || byReason[settle.UserPartialExclusionWho] != 1 || byReason[settle.UserPartialExclusionWhen] != 1 || len(dropIDs) != 4 {
		t.Fatalf("AuditWireUnavailableDrops = (%d, %+v, %v), want 4 (where=2, who=1, when=1)", wuTotal, byReason, dropIDs)
	}

	// Case 2: wire enabled, Hub capable, custom WireReader withholds triples
	// (PerEntryCorrections=false) specifically for eWhere. In production this
	// models any partial/reader-withheld item under claims_read=on whose wire
	// block cannot be attached (e.g. a synthetic or fallback item that bypasses
	// per-entry wire triples): eWhere MUST still be omitted whole and counted
	// in WireAudit, while eWhere2 emits with its Where triple.
	ClearPagePoolCache()
	resPartialTriples, countsPartial, err := HubPageWith(st, nil, nil, Params{
		Contribution:      "memory",
		Limit:             50,
		ResidentBytes:     4096,
		AsOfDay:           "2026-12-15",
		ClaimsSource:      srcOn,
		WireApplicability: true,
		WireSource:        srcOn,
		WireReaderKey:     "custom-no-triple-for-where",
		WireReader: func(src *exitline.ClaimsSource, id string, entries []*entry.Entry, base settle.ClaimsContext) exitline.ResolvedReading {
			rr := exitline.ReadingFromEntriesResolved(src, id, entries, base)
			if id == eWhere.ID {
				rr.PerEntryCorrections = false
				rr.Corrections = nil
			}
			return rr
		},
	})
	if err != nil {
		t.Fatalf("HubPageWith partial triples: %v", err)
	}
	gotPartial := map[string]Entry{}
	for _, it := range resPartialTriples.Entries {
		gotPartial[it.ID] = it
	}
	if _, surfaced := gotPartial[eWhere.ID]; surfaced {
		t.Fatalf("item without wire triples carrying user partial exclusion (%s) surfaced onto memory.entries", eWhere.ID)
	}
	if gotPartial[eWhere2.ID].Where == nil || len(gotPartial[eWhere2.ID].Where.Excluded) != 1 || gotPartial[eWhere2.ID].Where.Excluded[0].ID != "project-shed" {
		t.Fatalf("wire-active item eWhere2 must carry Where exclusion triple for project-shed, got %+v", gotPartial[eWhere2.ID].Where)
	}
	if countsPartial.WireAudit == nil || countsPartial.WireAudit.NoSendReasons[settle.UserPartialExclusionWhere] != 1 {
		t.Fatalf("WireAudit must record omitted %s=1, got %+v", settle.UserPartialExclusionWhere, countsPartial.WireAudit)
	}
	auditJSON, _ := json.Marshal(countsPartial.WireAudit)
	if strings.Contains(string(auditJSON), "bonsai") {
		t.Fatalf("WireAudit exposed raw text: %s", auditJSON)
	}
}

// TestMemsrcProfileSummaryClaimsReadFiltersAllSynthesisAndOffShadowLiteral
// verifies that under claims_read=on (regardless of whether
// wire_applicability is off or on), profile:overview, profile:<facet>, and
// profile:cat:<cat> filter out points carrying user-grade partial exclusions,
// omit untraceable Recent bullets, and keep reading-grade-only points; under
// off and shadow, all profile items match exact hand-written literals byte-for-byte.
func TestMemsrcProfileSummaryClaimsReadFiltersAllSynthesisAndOffShadowLiteral(t *testing.T) {
	ClearPagePoolCache()
	mainRow := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}
	makeRule := func(id, text string, facet entry.Facet, cats []entry.Category, originSpace string) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: facet, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-12-01", Last: "2026-12-12",
			Scopes:      []entry.Scope{{Kind: entry.ScopeGlobal}},
			Categories:  cats,
			OriginSpace: originSpace,
			Tagged:      true,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-01",
				SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildMemsrcClaims(t, e, struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			unit: "chats/" + id, day: "2026-12-01", rows: []entry.ClaimCoord{mainRow},
		})
		return e
	}

	eKeep := makeRule("synth-prof-keep", "Keep brass trowels clean after potting", entry.Interaction, nil, "")
	eUserExcl := makeRule("synth-prof-uexcl", "Water cedar benches only at dawn", entry.Interaction, nil, "")
	eReadExcl := makeRule("synth-prof-rexcl", "Label zinc seed trays in pencil", entry.Interaction, nil, "")
	eSensExcl := makeRule("synth-prof-sexcl", "Synthetic sensitive placeholder alpha", entry.Persona, []entry.Category{{Name: entry.CatHealth, By: entry.ByUser}}, "health")

	st := &store.State{Entries: map[string]*entry.Entry{
		eKeep.ID:     eKeep,
		eUserExcl.ID: eUserExcl,
		eReadExcl.ID: eReadExcl,
		eSensExcl.ID: eSensExcl,
	}}
	sum := &profile.Summary{
		Version:     profile.CurrentVersion,
		Day:         "2026-12-15",
		Mode:        profile.ModeDeterministic,
		SourceCount: 4,
		Overview:    "和 AI 协作：Keep brass trowels clean after potting；Water cedar benches only at dawn。",
		Recent:      []string{"Untraceable compost recent highlight"},
		Sections: []profile.Section{{
			Facet:   entry.Interaction,
			Group:   "smooth",
			Summary: "Keep brass trowels clean after potting；Water cedar benches only at dawn；Label zinc seed trays in pencil。",
			Points: []profile.Point{
				{ID: eKeep.ID, Text: eKeep.Text, Last: "2026-12-12"},
				{ID: eUserExcl.ID, Text: eUserExcl.Text, Last: "2026-12-12"},
				{ID: eReadExcl.ID, Text: eReadExcl.Text, Last: "2026-12-12"},
			},
			SourceCount: 3,
		}},
		Sensitive: []profile.SensitiveSection{{
			Category:    entry.CatHealth,
			OriginSpace: "health",
			Summary:     "Synthetic sensitive placeholder alpha。",
			Points: []profile.Point{
				{ID: eSensExcl.ID, Text: eSensExcl.Text, Last: "2026-12-12"},
			},
			SourceCount: 1,
		}},
	}
	corrLog := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
			Group: eUserExcl.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-p1", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:01:00Z", Type: settle.ApplicabilityNotHere,
			Group: eSensExcl.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/u-p2", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:02:00Z", Type: settle.ApplicabilityNotHere,
			Group: eReadExcl.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByReading,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/r-p1", Day: "2026-12-02"},
		}),
	}
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)
	makeSrc := func(mode string) *exitline.ClaimsSource {
		return &exitline.ClaimsSource{
			Mode:              mode,
			Lookup:            store.EntryLookup(st),
			Corrections:       corrLog,
			CorrectionIndex:   corrIdx,
			CorrectionsLoaded: true,
			GroupOf:           settle.DefaultCorrectionGroupID,
			KnownProjects:     []string{"project-compost"},
		}
	}

	profileTextMap := func(res Result) map[string]string {
		out := map[string]string{}
		for _, ent := range res.Entries {
			if strings.HasPrefix(ent.ID, "profile:") {
				out[ent.ID] = ent.Text
			}
		}
		return out
	}

	// 1. Off and shadow MUST be byte-identical and match exact hand-written literals.
	resOff, _, err := HubPageWith(st, sum, nil, Params{
		Contribution: "memory", Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15",
		ClaimsSource: makeSrc(exitline.ClaimsReadOff),
	})
	if err != nil {
		t.Fatalf("off HubPageWith: %v", err)
	}
	resShadow, _, err := HubPageWith(st, sum, nil, Params{
		Contribution: "memory", Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15",
		ClaimsSource: makeSrc(exitline.ClaimsReadShadow),
	})
	if err != nil {
		t.Fatalf("shadow HubPageWith: %v", err)
	}
	bOff, _ := json.Marshal(resOff)
	bShadow, _ := json.Marshal(resShadow)
	if string(bOff) != string(bShadow) {
		t.Fatalf("shadow diverged from off:\nshadow: %s\noff:    %s", bShadow, bOff)
	}
	wantOffProfiles := map[string]string{
		"profile:overview":    "用户侧写汇总（我是怎样的人）：和 AI 协作：Keep brass trowels clean after potting；Water cedar benches only at dawn。 近况：Untraceable compost recent highlight",
		"profile:interaction": "用户侧写·和AI交互：Keep brass trowels clean after potting；Water cedar benches only at dawn；Label zinc seed trays in pencil。",
		"profile:cat:health":  "用户侧写（敏感分类 health）：Synthetic sensitive placeholder alpha。",
	}
	if got := profileTextMap(resOff); !reflect.DeepEqual(got, wantOffProfiles) {
		t.Fatalf("off profile items mismatch:\n got=%+v\nwant=%+v", got, wantOffProfiles)
	}

	// 2. Under claims_read=on, BOTH wire=false and wire=true MUST exclude
	// eUserExcl, eSensExcl, and untraceable Recent from synthesized profile items,
	// while keeping eKeep and reading-grade-only eReadExcl.
	wantOnProfiles := map[string]string{
		"profile:overview":    "用户侧写汇总（我是怎样的人）：Keep brass trowels clean after potting；Label zinc seed trays in pencil。",
		"profile:interaction": "用户侧写·和AI交互：Keep brass trowels clean after potting；Label zinc seed trays in pencil。",
	}
	for _, wireOn := range []bool{false, true} {
		ClearPagePoolCache()
		srcOn := makeSrc(exitline.ClaimsReadOn)
		resOn, _, err := HubPageWith(st, sum, nil, Params{
			Contribution:      "memory",
			Limit:             50,
			ResidentBytes:     4096,
			AsOfDay:           "2026-12-15",
			ClaimsSource:      srcOn,
			WireApplicability: wireOn,
			WireSource:        srcOn,
		})
		if err != nil {
			t.Fatalf("on(wire=%v) HubPageWith: %v", wireOn, err)
		}
		got := profileTextMap(resOn)
		if !reflect.DeepEqual(got, wantOnProfiles) {
			t.Fatalf("on(wire=%v) profile items mismatch:\n got=%+v\nwant=%+v", wireOn, got, wantOnProfiles)
		}
	}
}

// TestMemsrcGroupGradingAndWireDifferingDeadlinesEndToEnd verifies all six
// group-grading cases end-to-end through HubPageWith and AuditWireUnavailableDrops:
//  1. reading-grade actor exclusion only, wire unavailable -> emitted;
//  2. inferred group partial expiry, empty log, wire unavailable -> emitted;
//  3. direct groups with differing deadlines: wire unavailable -> omitted & counted;
//     SAME entry with wire available -> emitted with widest when + per-place deadlines
//     in condition clause (on both UnifiedLine=false and UnifiedLine=true);
//  4. legacy project-scoped entry, wire unavailable -> emitted;
//  5. pure seed limited to project, wire unavailable -> omitted & counted under
//     separate seed_limited_scope_where reason; global seed -> emitted;
//  6. direct group with place limit only, empty log, wire unavailable -> emitted.
func TestMemsrcGroupGradingAndWireDifferingDeadlinesEndToEnd(t *testing.T) {
	ClearPagePoolCache()
	mainRow := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}
	wsRow := func(ws string) entry.ClaimCoord {
		return entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: ws, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}
	}

	// 1. Reading-grade actor exclusion only.
	eWhoReading := &entry.Entry{
		ID: "synth-gg-who-r", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Keep gravel trays level on south bench", Choice: "Keep gravel trays level on south bench",
		Count: 3, First: "2026-12-01", Last: "2026-12-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-gg-who-r", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user", Who: entry.WhoSelf, Quote: "Keep gravel trays level on south bench",
		}},
	}
	eWhoReading.Claims = buildMemsrcClaims(t, eWhoReading, struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-gg-who-r", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow},
	})

	// 2. Inferred group partial expiry, empty log.
	eInfWhen := &entry.Entry{
		ID: "synth-gg-inf-when", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Mist fern fronds on humid afternoons", Choice: "Mist fern fronds on humid afternoons",
		Count: 3, First: "2026-12-01", Last: "2026-12-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chats/synth-gg-iw1", Day: "2026-12-01", Workspace: "project-compost", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Mist fern fronds on humid afternoons"},
			{Source: entry.SrcAssistant, Ref: "chats/synth-gg-iw2", Day: "2026-12-02", Workspace: "project-garden", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Mist fern fronds on humid afternoons"},
		},
	}
	eInfWhen.Claims = buildMemsrcClaims(t, eInfWhen,
		struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-compost"}}, Ss: entry.ClaimStated, D: false, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-gg-iw1", day: "2026-12-01", rows: []entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Ws: "project-compost", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
		struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-garden"}}, Ss: entry.ClaimStated, D: false},
			unit: "chats/synth-gg-iw2", day: "2026-12-02", rows: []entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Ws: "project-garden", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	)

	// 3. Direct groups with differing deadlines (project-compost until 2026-12-10,
	// project-garden until 2026-12-25). Evaluated on 2026-12-15.
	eDirectDiffWhen := &entry.Entry{
		ID: "synth-gg-dir-when", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Check frost cloth clips at dusk", Choice: "Check frost cloth clips at dusk",
		Count: 3, First: "2026-12-01", Last: "2026-12-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chats/synth-gg-dw1", Day: "2026-12-01", Workspace: "project-compost", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user", Who: entry.WhoSelf, Quote: "Check frost cloth clips at dusk"},
			{Source: entry.SrcAssistant, Ref: "chats/synth-gg-dw2", Day: "2026-12-02", Workspace: "project-garden", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user", Who: entry.WhoSelf, Quote: "Check frost cloth clips at dusk"},
		},
	}
	eDirectDiffWhen.Claims = buildMemsrcClaims(t, eDirectDiffWhen,
		struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-compost"}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-gg-dw1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-compost")},
		},
		struct {
			key  entry.ClaimKey
			unit string
			day  string
			rows []entry.ClaimCoord
		}{
			key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-garden"}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-25"}},
			unit: "chats/synth-gg-dw2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-garden")},
		},
	)

	// 4. Legacy project-scoped entry (Claims == nil).
	eLegacyProj := &entry.Entry{
		ID: "synth-gg-legacy-proj", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Rinse propagation trays with rainwater", Choice: "Rinse propagation trays with rainwater",
		Count: 3, First: "2026-12-01", Last: "2026-12-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-garden"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-gg-lp", Day: "2026-12-01", Workspace: "project-garden",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Rinse propagation trays with rainwater",
		}},
	}

	// 5a. Pure seed limited to a project on an external platform.
	eSeedProj := &entry.Entry{
		ID: "synth-gg-seed-proj", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Seed,
		TrustLevel: entry.SeedTrustUserConfirmed,
		Text:       "Use copper tags for legacy archive beds", Choice: "Use copper tags for legacy archive beds",
		Count: 1, First: "2026-11-10", Last: "2026-11-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-archive"}},
		Seed:   &entry.SeedInfo{Source: "legacy-platform", ID: "s-proj-1", Kind: "rule", Confirmed: "2026-11-10"},
		Evidence: []entry.Evidence{{
			Source: "seed", Ref: "seed/legacy-platform/s-proj-1", Day: "2026-11-10",
			Authority: entry.AuthUserConfirmedSeed, Role: "user", Who: entry.WhoSelf, Quote: "Use copper tags for legacy archive beds",
		}},
	}
	eSeedProj.Claims = buildMemsrcClaims(t, eSeedProj, struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-archive"}}, Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
		unit: "seed/legacy-platform/s-proj-1", day: "2026-11-10", rows: []entry.ClaimCoord{{S: "seed", RK: "seed/legacy-platform"}},
	})

	// 5b. Pure global persona confirmed seed.
	eSeedGlobal := &entry.Entry{
		ID: "synth-gg-seed-glob", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Seed,
		TrustLevel: entry.SeedTrustUserConfirmed,
		Text:       "Date every seed envelope before shelving", Choice: "Date every seed envelope before shelving",
		Count: 1, First: "2026-11-10", Last: "2026-11-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Seed:   &entry.SeedInfo{Source: "persona", ID: "s-glob-1", Kind: "rule", Confirmed: "2026-11-10"},
		Evidence: []entry.Evidence{{
			Source: "seed", Ref: "seed/persona/s-glob-1", Day: "2026-11-10",
			Authority: entry.AuthUserConfirmedSeed, Role: "user", Who: entry.WhoSelf, Quote: "Date every seed envelope before shelving",
		}},
	}
	eSeedGlobal.Claims = buildMemsrcClaims(t, eSeedGlobal, struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
		unit: "seed/persona/s-glob-1", day: "2026-11-10", rows: []entry.ClaimCoord{{S: "seed", RK: "seed/persona"}},
	})

	// 6. Direct group with place limit ONLY (no log exclusions).
	eDirectPlaceOnly := &entry.Entry{
		ID: "synth-gg-dir-place", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Keep garden hose coiled beside east tap", Choice: "Keep garden hose coiled beside east tap",
		Count: 3, First: "2026-12-01", Last: "2026-12-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-garden"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-gg-dp", Day: "2026-12-01", Workspace: "project-garden",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user", Who: entry.WhoSelf, Quote: "Keep garden hose coiled beside east tap",
		}},
	}
	eDirectPlaceOnly.Claims = buildMemsrcClaims(t, eDirectPlaceOnly, struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-garden"}}, Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-gg-dp", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-garden")},
	})

	st := &store.State{Entries: map[string]*entry.Entry{
		eWhoReading.ID:      eWhoReading,
		eInfWhen.ID:         eInfWhen,
		eDirectDiffWhen.ID:  eDirectDiffWhen,
		eLegacyProj.ID:      eLegacyProj,
		eSeedProj.ID:        eSeedProj,
		eSeedGlobal.ID:      eSeedGlobal,
		eDirectPlaceOnly.ID: eDirectPlaceOnly,
	}}
	log := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
			Group: eWhoReading.ID, Dimension: settle.CorrectionDimensionActor, Actor: settle.ActorWorker,
			By:    settle.ApplicabilityByReading,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/r-who", Day: "2026-12-02"},
		}),
	}
	srcOn := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(st),
		Corrections:       log,
		CorrectionIndex:   settle.NewApplicabilityCorrectionIndex(log),
		CorrectionsLoaded: true,
		GroupOf:           settle.DefaultCorrectionGroupID,
		KnownProjects:     []string{"project-compost", "project-garden", "project-archive"},
	}

	// Wire UNAVAILABLE (WireApplicability=false):
	// Emitted: eWhoReading, eInfWhen, eLegacyProj, eSeedGlobal, eDirectPlaceOnly.
	// Omitted: eDirectDiffWhen (user_partial_exclusion_when) and eSeedProj (seed_limited_scope_where).
	resOffWire, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory", Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15",
		ClaimsSource: srcOn, WireApplicability: false,
	})
	if err != nil {
		t.Fatalf("HubPageWith wire=false: %v", err)
	}
	gotNoWire := map[string]bool{}
	for _, ent := range resOffWire.Entries {
		gotNoWire[ent.ID] = true
	}
	for _, wantPresent := range []string{eWhoReading.ID, eInfWhen.ID, eLegacyProj.ID, eSeedGlobal.ID, eDirectPlaceOnly.ID} {
		if !gotNoWire[wantPresent] {
			t.Fatalf("wire=false omitted entry %s that MUST emit normally (got=%+v)", wantPresent, gotNoWire)
		}
	}
	for _, wantOmitted := range []string{eDirectDiffWhen.ID, eSeedProj.ID} {
		if gotNoWire[wantOmitted] {
			t.Fatalf("wire=false surfaced entry %s that MUST be omitted (got=%+v)", wantOmitted, gotNoWire)
		}
	}
	wuTotal, wuByReason, wuIDs := AuditWireUnavailableDrops(st, nil, "2026-12-15", srcOn)
	wantReasons := map[string]int{
		settle.UserPartialExclusionWhen: 1,
		"seed_limited_scope_where":      1,
	}
	wantDropIDs := []string{eDirectDiffWhen.ID, eSeedProj.ID}
	if wuTotal != 2 || !reflect.DeepEqual(wuByReason, wantReasons) || !reflect.DeepEqual(wuIDs, wantDropIDs) {
		t.Fatalf("AuditWireUnavailableDrops = (%d, %+v, %v), want (2, %+v, %v)", wuTotal, wuByReason, wuIDs, wantReasons, wantDropIDs)
	}

	// Wire AVAILABLE (WireApplicability=true): SAME eDirectDiffWhen entry MUST
	// emit on BOTH UnifiedLine=false and UnifiedLine=true with widest wire window
	// (end inclusive 2026-12-24) AND per-place deadline in condition clause!
	for _, unified := range []bool{false, true} {
		ClearPagePoolCache()
		resOnWire, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:      "memory",
			Limit:             50,
			ResidentBytes:     4096,
			AsOfDay:           "2026-12-15",
			UnifiedLine:       unified,
			ClaimsSource:      srcOn,
			WireApplicability: true,
			WireSource:        srcOn,
		})
		if err != nil {
			t.Fatalf("HubPageWith wire=true unified=%v: %v", unified, err)
		}
		var gotDiff Entry
		found := false
		for _, ent := range resOnWire.Entries {
			if ent.ID == eDirectDiffWhen.ID {
				gotDiff = ent
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("wire=true unified=%v: differing-deadlines direct entry %s must emit with widest window and per-place deadlines, not NoSend", unified, eDirectDiffWhen.ID)
		}
		gotWhenJSON, _ := json.Marshal(gotDiff.When)
		const wantWidestWhenJSON = `{"mode":"limited","end":{"date":"2026-12-24"}}`
		if string(gotWhenJSON) != wantWidestWhenJSON {
			t.Fatalf("wire=true unified=%v: widest When = %s, want %s", unified, gotWhenJSON, wantWidestWhenJSON)
		}
		if !strings.Contains(gotDiff.Text, "project-compost") || !strings.Contains(gotDiff.Text, "2026-12-10") {
			t.Fatalf("wire=true unified=%v: condition clause must name per-place deadline (project-compost / 2026-12-10), got text=%q", unified, gotDiff.Text)
		}
	}
}
