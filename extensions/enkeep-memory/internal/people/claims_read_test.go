package people

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func synthPeopleClaims(t *testing.T, id string) *entry.Claims {
	t.Helper()
	c := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-ppl-"+id, "2026-12-01", false,
		[]entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatalf("NewClaimObs(%s): %v", id, err)
	}
	if _, err := c.Observe(obs); err != nil {
		t.Fatalf("Observe(%s): %v", id, err)
	}
	return c
}

func synthPeopleClaimsFixture(t *testing.T) (Input, []settle.ApplicabilityLogEvent) {
	t.Helper()
	makeFact := func(id, dim, text string) *entry.Entry {
		evs := []entry.Evidence{{
			Source: "S1", Ref: "chats/synth-ppl-" + id, Day: "2026-12-01", N: 1,
			Who: "person:p1", Quote: "synth-q-" + id,
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user",
		}}
		cl := synthPeopleClaims(t, id)
		cl.SetSeen(evs)
		return &entry.Entry{
			ID: id, Facet: entry.People, Grain: entry.Class, Person: "person:p1",
			Part: entry.PartFact, Type: dim, Text: text, Status: entry.Stable,
			Count: 3, First: "2026-12-01", Last: "2026-12-10",
			Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: evs, Claims: cl,
		}
	}

	cExclWhen := makeFact("c-excl-when", "shared_focus", "Organizes winter bulb exchange")
	cWhenClaims := entry.NewClaims()
	obsW1, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-compost"}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
		"", "", "chats/synth-ppl-when-1", "2026-12-01", false,
		[]entry.ClaimCoord{{S: "S1", Ws: "project-compost", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cWhenClaims.Observe(obsW1); err != nil {
		t.Fatal(err)
	}
	obsW2, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-garden"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-ppl-when-2", "2026-12-02", false,
		[]entry.ClaimCoord{{S: "S1", Ws: "project-garden", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cWhenClaims.Observe(obsW2); err != nil {
		t.Fatal(err)
	}
	cExclWhen.Evidence = []entry.Evidence{
		{Source: "S1", Ref: "chats/synth-ppl-when-1", Day: "2026-12-01", N: 1, Workspace: "project-compost", Who: "person:p1", Quote: "synth-q-when-1", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user"},
		{Source: "S1", Ref: "chats/synth-ppl-when-2", Day: "2026-12-02", N: 1, Workspace: "project-garden", Who: "person:p1", Quote: "synth-q-when-2", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user"},
	}
	cWhenClaims.SetSeen(cExclWhen.Evidence)
	cExclWhen.Claims = cWhenClaims

	entries := map[string]*entry.Entry{
		"c-keep":         makeFact("c-keep", "role", "Lead botanist for greenhouse trials"),
		"c-excl-all":     makeFact("c-excl-all", "responsibility", "Handles seasonal orchard inventory"),
		"c-excl-where":   makeFact("c-excl-where", "projects", "Coordinates compost bed rotation"),
		"c-excl-who":     makeFact("c-excl-who", "background", "Trained in alpine seed saving"),
		"c-excl-when":    cExclWhen,
		"c-reading-only": makeFact("c-reading-only", "interests", "Collects heirloom citrus cuttings"),
	}
	log := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
			Group: "c-excl-all", Dimension: settle.CorrectionDimensionPlace, All: true,
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-1", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:01:00Z", Type: settle.ApplicabilityNotHere,
			Group: "c-excl-where", Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-2", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:02:00Z", Type: settle.ApplicabilityNotHere,
			Group: "c-excl-who", Dimension: settle.CorrectionDimensionActor, Actor: settle.ActorWorker,
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-3", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:04:00Z", Type: settle.ApplicabilityNotHere,
			Group: "c-reading-only", Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByReading,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/r-1", Day: "2026-12-02"},
		}),
	}
	in := Input{
		Entries: entries,
		Contacts: map[string]*entry.Contact{
			"person:p1": {Person: "person:p1", Name: "Lin Botanist", Score: 12, First: "2026-12-01", Last: "2026-12-10", PortraitTier: entry.PortraitTierFocus},
		},
		Today: "2026-12-15",
	}
	return in, log
}

func TestPeopleCardsClaimsReadOffAndShadowByteIdenticalAndOnOmitsUserExclusions(t *testing.T) {
	inOff, log := synthPeopleClaimsFixture(t)
	lookup := func(id string) *entry.Entry { return inOff.Entries[id] }
	corrIdx := settle.NewApplicabilityCorrectionIndex(log)

	inShadow := inOff
	inShadow.ClaimsSource = &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadShadow,
		Lookup:            lookup,
		Corrections:       log,
		CorrectionIndex:   corrIdx,
		CorrectionsLoaded: true,
		GroupOf:           settle.DefaultCorrectionGroupID,
	}

	expOff := ExportPersonPortraitsWithIndex(NewCardIndex(inOff), 5, "en")
	expShadow := ExportPersonPortraitsWithIndex(NewCardIndex(inShadow), 5, "en")
	bOff, err := json.Marshal(expOff)
	if err != nil {
		t.Fatal(err)
	}
	bShadow, err := json.Marshal(expShadow)
	if err != nil {
		t.Fatal(err)
	}
	if string(bOff) != string(bShadow) {
		t.Fatalf("shadow person portraits must be byte-identical to off:\noff:    %s\nshadow: %s", bOff, bShadow)
	}
	if len(expOff) != 1 || len(expOff[0].Facts) != 6 {
		t.Fatalf("precondition: off/shadow must include all 6 facts, got %+v", expOff)
	}
	wantOffFacts := []string{
		"Collects heirloom citrus cuttings",
		"Coordinates compost bed rotation",
		"Handles seasonal orchard inventory",
		"Lead botanist for greenhouse trials",
		"Organizes winter bulb exchange",
		"Trained in alpine seed saving",
	}
	gotShadowFacts := slices.Clone(expShadow[0].Facts)
	slices.Sort(gotShadowFacts)
	if !reflect.DeepEqual(gotShadowFacts, wantOffFacts) {
		t.Fatalf("shadow facts = %v, want literal %v", gotShadowFacts, wantOffFacts)
	}

	// Under claims_read=on: person cards are context-unaware, so entries excluded
	// everywhere OR carrying any user-grade partial exclusion (where/who/when)
	// MUST be omitted and counted in ClaimsAudit, while c-keep and reading-grade-only
	// c-reading-only remain included.
	audit := &ClaimsFilterAudit{}
	inOn := inOff
	inOn.ClaimsSource = &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            lookup,
		Corrections:       log,
		CorrectionIndex:   corrIdx,
		CorrectionsLoaded: true,
		GroupOf:           settle.DefaultCorrectionGroupID,
		KnownProjects:     []string{"project-compost", "project-garden"},
	}
	inOn.ClaimsAudit = audit
	expOn := ExportPersonPortraitsWithIndex(NewCardIndex(inOn), 5, "en")
	if len(expOn) != 1 {
		t.Fatalf("expected 1 person portrait under on, got %d", len(expOn))
	}
	gotCardJSON, err := json.Marshal(expOn[0])
	if err != nil {
		t.Fatal(err)
	}
	gotCardText := string(gotCardJSON)

	// Excluded texts MUST NOT appear anywhere in the exported portrait card.
	for _, forbidden := range []string{
		"Handles seasonal orchard inventory",
		"Coordinates compost bed rotation",
		"Trained in alpine seed saving",
		"Organizes winter bulb exchange",
	} {
		if strings.Contains(gotCardText, forbidden) {
			t.Fatalf("claims_read=on person portrait surfaced excluded entry %q:\n%s", forbidden, gotCardText)
		}
	}
	// Allowed texts (unexcluded + reading-grade-only) MUST remain present.
	wantFacts := []string{
		"Lead botanist for greenhouse trials",
		"Collects heirloom citrus cuttings",
	}
	gotFacts := slices.Clone(expOn[0].Facts)
	slices.Sort(gotFacts)
	slices.Sort(wantFacts)
	if !reflect.DeepEqual(gotFacts, wantFacts) {
		t.Fatalf("on person portrait facts = %v, want %v", gotFacts, wantFacts)
	}

	// Audit records exact counts, reasons, and IDs with zero entry text.
	wantReasons := map[string]int{
		settle.FoldNoSendExcludedEverywhere: 1,
		settle.UserPartialExclusionWhere:    1,
		settle.UserPartialExclusionWho:      1,
		settle.UserPartialExclusionWhen:     1,
	}
	if audit.Total != 4 || !reflect.DeepEqual(audit.ByReason, wantReasons) {
		t.Fatalf("ClaimsFilterAudit = (total=%d byReason=%+v), want (4, %+v)", audit.Total, audit.ByReason, wantReasons)
	}
	gotIDs := slices.Clone(audit.ExcludedIDs)
	slices.Sort(gotIDs)
	wantIDs := []string{"c-excl-all", "c-excl-when", "c-excl-where", "c-excl-who"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("ClaimsFilterAudit.ExcludedIDs = %v, want %v", gotIDs, wantIDs)
	}
	auditJSON, _ := json.Marshal(audit)
	for _, forbidden := range []string{"orchard", "compost", "alpine", "dahlia", "bulb"} {
		if strings.Contains(string(auditJSON), forbidden) {
			t.Fatalf("ClaimsFilterAudit exposed raw text %q: %s", forbidden, auditJSON)
		}
	}
}

// TestPeopleCardSynthesizedSummaryAndAdviceRespectSourceTraceability verifies
// that under claims_read=on, cached PartPortraitSummary and PartAdvice entries
// are treated as synthesized text governed by the unified source-traceability rule:
//   - if Members (recorded sources) contains an excluded source, omit whole
//     summary/advice (do NOT fall back to BuildPortraitSummary for suppressed
//     portrait summary) and count/record its ID;
//   - if Members is empty and other matched card entries exist (the card's full
//     generation input set), check all of them and omit whole summary/advice if
//     any is excluded;
//   - explicitly user-authored summary/advice (e.User != nil) is NOT synthesized
//     and emits normally;
//   - under off and shadow, all outputs match exact hand-written literals byte-for-byte.
func TestPeopleCardSynthesizedSummaryAndAdviceRespectSourceTraceability(t *testing.T) {
	makeEntry := func(id, person, part, dim, text string) *entry.Entry {
		evs := []entry.Evidence{{
			Source: "S1", Ref: "chats/synth-ps-" + id, Day: "2026-12-01", N: 1,
			Who: person, Quote: "synth-q-" + id,
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user",
		}}
		cl := synthPeopleClaims(t, id)
		cl.SetSeen(evs)
		return &entry.Entry{
			ID: id, Facet: entry.People, Grain: entry.Class, Person: person,
			Part: part, Type: dim, Text: text, Status: entry.Stable,
			Count: 3, First: "2026-12-01", Last: "2026-12-10",
			Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: evs, Claims: cl,
		}
	}

	// Person 1: cached summary & advice carry explicit Members=[p1-keep, p1-excl].
	p1Keep := makeEntry("p1-keep", "person:p1", entry.PartFact, "role", "Manages glasshouse irrigation")
	p1Excl := makeEntry("p1-excl", "person:p1", entry.PartFact, "projects", "Runs compost bed audit")
	p1Sum := makeEntry("p1-sum", "person:p1", PartPortraitSummary, "", "Synthesized summary referencing compost bed audit")
	p1Sum.Members = []string{p1Keep.ID, p1Excl.ID}
	p1Adv := makeEntry("p1-adv", "person:p1", PartAdvice, "", "Coordinate compost bed audit before Friday")
	p1Adv.Members = []string{p1Keep.ID, p1Excl.ID}

	// Person 2: cached summary & advice have empty Members -> fall back to full
	// card input set [p2-keep1, p2-keep2, p2-excl] which contains excluded p2-excl.
	p2Keep1 := makeEntry("p2-keep1", "person:p2", entry.PartFact, "role", "Tracks orchard rainfall logs")
	p2Keep2 := makeEntry("p2-keep2", "person:p2", entry.PartFact, "projects", "Repairs cold frame hinges")
	p2Excl := makeEntry("p2-excl", "person:p2", entry.PartFact, "interests", "Maintains north compost log")
	p2Sum := makeEntry("p2-sum", "person:p2", PartPortraitSummary, "", "Untraced summary mixing excluded compost line")
	p2Adv := makeEntry("p2-adv", "person:p2", PartAdvice, "", "Untraced advice mixing excluded compost line")

	// Person 3: user-authored summary & advice (e.User != nil) coexist with an
	// excluded fact; user-authored lines are NOT synthesized and emit normally.
	p3Excl := makeEntry("p3-excl", "person:p3", entry.PartFact, "projects", "Handles south compost shifts")
	p3Sum := makeEntry("p3-sum", "person:p3", PartPortraitSummary, "", "Old generated summary")
	p3Sum.User = &entry.UserEdit{Text: "User written profile note for Synth Contact Gamma", At: "2026-12-05T00:00:00Z"}
	p3Adv := makeEntry("p3-adv", "person:p3", PartAdvice, "", "Old generated advice")
	p3Adv.User = &entry.UserEdit{Text: "User written reminder to keep replies brief", At: "2026-12-05T00:00:00Z"}

	entries := map[string]*entry.Entry{
		p1Keep.ID: p1Keep, p1Excl.ID: p1Excl, p1Sum.ID: p1Sum, p1Adv.ID: p1Adv,
		p2Keep1.ID: p2Keep1, p2Keep2.ID: p2Keep2, p2Excl.ID: p2Excl, p2Sum.ID: p2Sum, p2Adv.ID: p2Adv,
		p3Excl.ID: p3Excl, p3Sum.ID: p3Sum, p3Adv.ID: p3Adv,
	}
	contacts := map[string]*entry.Contact{
		"person:p1": {Person: "person:p1", Name: "Synth Contact Alpha", Score: 30, First: "2026-12-01", Last: "2026-12-10", PortraitTier: entry.PortraitTierFocus},
		"person:p2": {Person: "person:p2", Name: "Synth Contact Beta", Score: 20, First: "2026-12-01", Last: "2026-12-10", PortraitTier: entry.PortraitTierFocus},
		"person:p3": {Person: "person:p3", Name: "Synth Contact Gamma", Score: 10, First: "2026-12-01", Last: "2026-12-10", PortraitTier: entry.PortraitTierFocus},
	}
	log := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
			Group: p1Excl.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-ps1", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:01:00Z", Type: settle.ApplicabilityNotHere,
			Group: p2Excl.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-ps2", Day: "2026-12-02", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At: "2026-12-02T00:02:00Z", Type: settle.ApplicabilityNotHere,
			Group: p3Excl.ID, Dimension: settle.CorrectionDimensionPlace,
			Place: &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
			By:    settle.ApplicabilityByUser,
			Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/u-ps3", Day: "2026-12-02", N: 1},
		}),
	}
	corrIdx := settle.NewApplicabilityCorrectionIndex(log)
	lookup := func(id string) *entry.Entry { return entries[id] }

	inOff := Input{Entries: entries, Contacts: contacts, Today: "2026-12-15"}
	inShadow := inOff
	inShadow.ClaimsSource = &exitline.ClaimsSource{
		Mode: exitline.ClaimsReadShadow, Lookup: lookup, Corrections: log,
		CorrectionIndex: corrIdx, CorrectionsLoaded: true, GroupOf: settle.DefaultCorrectionGroupID,
	}

	expOff := ExportPersonPortraitsWithIndex(NewCardIndex(inOff), 5, "en")
	expShadow := ExportPersonPortraitsWithIndex(NewCardIndex(inShadow), 5, "en")
	bOff, _ := json.Marshal(expOff)
	bShadow, _ := json.Marshal(expShadow)
	if string(bOff) != string(bShadow) {
		t.Fatalf("shadow diverged from off:\nshadow: %s\noff:    %s", bShadow, bOff)
	}
	byPersonOff := map[string]entry.PersonPortraitExport{}
	for _, ex := range expOff {
		byPersonOff[ex.Person] = ex
	}
	if byPersonOff["person:p1"].PortraitSummary != "Synthesized summary referencing compost bed audit（仅供参考）。" ||
		byPersonOff["person:p1"].Advice != "Coordinate compost bed audit before Friday" {
		t.Fatalf("off/shadow p1 unexpected: summary=%q advice=%q", byPersonOff["person:p1"].PortraitSummary, byPersonOff["person:p1"].Advice)
	}
	if byPersonOff["person:p2"].PortraitSummary != "Untraced summary mixing excluded compost line（仅供参考）。" ||
		byPersonOff["person:p2"].Advice != "Untraced advice mixing excluded compost line" {
		t.Fatalf("off/shadow p2 unexpected: summary=%q advice=%q", byPersonOff["person:p2"].PortraitSummary, byPersonOff["person:p2"].Advice)
	}

	// Under claims_read=on: p1 & p2 summaries/advice MUST be omitted completely
	// (even with >=2 remaining facts); p3 user-authored summary/advice MUST emit.
	audit := &ClaimsFilterAudit{}
	inOn := inOff
	inOn.ClaimsSource = &exitline.ClaimsSource{
		Mode: exitline.ClaimsReadOn, Lookup: lookup, Corrections: log,
		CorrectionIndex: corrIdx, CorrectionsLoaded: true, GroupOf: settle.DefaultCorrectionGroupID,
		KnownProjects: []string{"project-compost"},
	}
	inOn.ClaimsAudit = audit
	expOn := ExportPersonPortraitsWithIndex(NewCardIndex(inOn), 5, "en")
	byPersonOn := map[string]entry.PersonPortraitExport{}
	for _, ex := range expOn {
		byPersonOn[ex.Person] = ex
	}
	if p1 := byPersonOn["person:p1"]; p1.PortraitSummary != "" || p1.Advice != "" {
		t.Fatalf("claims_read=on p1 synthesized summary/advice with excluded member surfaced: summary=%q advice=%q", p1.PortraitSummary, p1.Advice)
	}
	if p2 := byPersonOn["person:p2"]; p2.PortraitSummary != "" || p2.Advice != "" {
		t.Fatalf("claims_read=on p2 untraced summary/advice over card with excluded fact surfaced: summary=%q advice=%q", p2.PortraitSummary, p2.Advice)
	}
	if p3 := byPersonOn["person:p3"]; p3.PortraitSummary != "User written profile note for Synth Contact Gamma（仅供参考）。" || p3.Advice != "User written reminder to keep replies brief" {
		t.Fatalf("claims_read=on p3 user-authored summary/advice must emit normally, got summary=%q advice=%q", p3.PortraitSummary, p3.Advice)
	}
	if len(byPersonOn["person:p3"].Facts) != 0 {
		t.Fatalf("claims_read=on p3 excluded fact must still be omitted, got %v", byPersonOn["person:p3"].Facts)
	}
	gotIDs := slices.Clone(audit.ExcludedIDs)
	slices.Sort(gotIDs)
	wantIDs := []string{"p1-adv", "p1-excl", "p1-sum", "p2-adv", "p2-excl", "p2-sum", "p3-excl"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("ClaimsFilterAudit.ExcludedIDs = %v, want %v", gotIDs, wantIDs)
	}
}

func TestPeopleCardDeferredSummaryHotRefIDMissingOrDeadUntraceable(t *testing.T) {
	makeFact := func(id, person, text string, status entry.Status) *entry.Entry {
		evs := []entry.Evidence{{
			Source: "S1", Ref: "chats/synth-hr-" + id, Day: "2026-12-01", N: 1,
			Who: person, Quote: "synth-q-" + id,
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Role: "user",
		}}
		cl := synthPeopleClaims(t, id)
		cl.SetSeen(evs)
		return &entry.Entry{
			ID: id, Facet: entry.People, Grain: entry.Class, Person: person,
			Part: entry.PartFact, Type: "role", Text: text, Status: status,
			Count: 2, First: "2026-12-01", Last: "2026-12-10",
			Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: evs, Claims: cl,
		}
	}

	// Missing HotRefID target -> summary must be suppressed as untraceable.
	sumMissing := &entry.Entry{
		ID: "hr-sum-missing", Facet: entry.People, Grain: entry.Abstract,
		Person: "person:hr1", Part: PartPortraitSummary, Type: "portrait_summary",
		Text: "Summary backed solely by a missing hot ref", Members: []string{"hr-target-missing"},
		Status: entry.Stable, First: "2026-12-01", Last: "2026-12-10", Count: 1,
		MemberSummary: &entry.MemberSummary{
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims: []entry.ColdClaimMember{
				{ID: "hr-target-missing", HotRefID: "hr-target-missing"},
			},
		},
	}

	// Dead HotRefID target -> summary must be suppressed as untraceable.
	deadTarget := makeFact("hr-target-dead", "person:hr2", "Retired greenhouse note", entry.Retired)
	sumDead := &entry.Entry{
		ID: "hr-sum-dead", Facet: entry.People, Grain: entry.Abstract,
		Person: "person:hr2", Part: PartPortraitSummary, Type: "portrait_summary",
		Text: "Summary backed solely by a retired hot ref", Members: []string{"hr-ref-dead"},
		Status: entry.Stable, First: "2026-12-01", Last: "2026-12-10", Count: 1,
		MemberSummary: &entry.MemberSummary{
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims: []entry.ColdClaimMember{
				{ID: "hr-ref-dead", HotRefID: deadTarget.ID},
			},
		},
	}

	// Live HotRefID target -> summary must emit normally.
	liveTarget := makeFact("hr-target-live", "person:hr3", "Maintains conservatory watering schedule", entry.Stable)
	sumLive := &entry.Entry{
		ID: "hr-sum-live", Facet: entry.People, Grain: entry.Abstract,
		Person: "person:hr3", Part: PartPortraitSummary, Type: "portrait_summary",
		Text: "Summary backed by a live hot ref", Members: []string{"hr-ref-live"},
		Status: entry.Stable, First: "2026-12-01", Last: "2026-12-10", Count: 1,
		MemberSummary: &entry.MemberSummary{
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims: []entry.ColdClaimMember{
				{ID: "hr-ref-live", HotRefID: liveTarget.ID},
			},
		},
	}

	entries := map[string]*entry.Entry{
		sumMissing.ID: sumMissing,
		deadTarget.ID: deadTarget,
		sumDead.ID:    sumDead,
		liveTarget.ID: liveTarget,
		sumLive.ID:    sumLive,
	}
	contacts := map[string]*entry.Contact{
		"person:hr1": {Person: "person:hr1", Name: "Synth Contact One", Score: 30, First: "2026-12-01", Last: "2026-12-10", PortraitTier: entry.PortraitTierFocus},
		"person:hr2": {Person: "person:hr2", Name: "Synth Contact Two", Score: 20, First: "2026-12-01", Last: "2026-12-10", PortraitTier: entry.PortraitTierFocus},
		"person:hr3": {Person: "person:hr3", Name: "Synth Contact Three", Score: 10, First: "2026-12-01", Last: "2026-12-10", PortraitTier: entry.PortraitTierFocus},
	}
	audit := &ClaimsFilterAudit{}
	in := Input{
		Entries:  entries,
		Contacts: contacts,
		Today:    "2026-12-15",
		ClaimsSource: &exitline.ClaimsSource{
			Mode:              exitline.ClaimsReadOn,
			Lookup:            func(id string) *entry.Entry { return entries[id] },
			HotLookup:         func(id string) *entry.Entry { return entries[id] },
			CorrectionsLoaded: true,
			GroupOf:           settle.DefaultCorrectionGroupID,
		},
		ClaimsAudit: audit,
	}

	// Directly verify checkDeferredSynthesisSources does not increment resolved
	// for a missing or dead HotRefID target, and allows a live HotRefID target.
	claimsSrc := peopleClaimsSource(in, nil)
	if ok, reason := checkDeferredSynthesisSources(in, claimsSrc, sumMissing, nil, nil, nil); ok || reason != exitline.SynthesisReasonUntraceable {
		t.Fatalf("checkDeferredSynthesisSources(missing HotRefID) = (%v, %q), want (false, %q)", ok, reason, exitline.SynthesisReasonUntraceable)
	}
	if ok, reason := checkDeferredSynthesisSources(in, claimsSrc, sumDead, nil, nil, nil); ok || reason != exitline.SynthesisReasonUntraceable {
		t.Fatalf("checkDeferredSynthesisSources(dead HotRefID) = (%v, %q), want (false, %q)", ok, reason, exitline.SynthesisReasonUntraceable)
	}
	if ok, reason := checkDeferredSynthesisSources(in, claimsSrc, sumLive, nil, nil, nil); !ok || reason != "" {
		t.Fatalf("checkDeferredSynthesisSources(live HotRefID) = (%v, %q), want (true, \"\")", ok, reason)
	}

	exp := ExportPersonPortraitsWithIndex(NewCardIndex(in), 5, "en")
	byPerson := map[string]entry.PersonPortraitExport{}
	for _, ex := range exp {
		byPerson[ex.Person] = ex
	}
	if got := byPerson["person:hr1"].PortraitSummary; got != "" {
		t.Fatalf("missing HotRefID summary must be omitted as untraceable, got %q", got)
	}
	if got := byPerson["person:hr2"].PortraitSummary; got != "" {
		t.Fatalf("dead HotRefID summary must be omitted, got %q", got)
	}
	if got := byPerson["person:hr3"].PortraitSummary; got == "" {
		t.Fatalf("live HotRefID summary must emit, got empty")
	}
	if audit.ByReason[exitline.SynthesisReasonUntraceable] != 1 || audit.Total != 2 {
		t.Fatalf("expected 2 total suppressions including 1 untraceable, got total=%d ByReason=%+v", audit.Total, audit.ByReason)
	}
}
