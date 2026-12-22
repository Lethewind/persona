package ovmigrate

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures below are synthetic, neutral English examples with zero personal data.

const (
	textPrinciple = "Always verify source checksums before reporting"
	textContract  = "Do not skip the checksum step before reporting results"
	textGrant     = "Merge directly without asking when the checks pass"
	textProfile   = "Works weekend shifts at a neighborhood bakery"
	textCovered   = "Never paste raw logs into a summary"
)

func ev(day, src, ref, quote string) entry.Evidence {
	e := entry.Evidence{Source: src, Ref: ref, Day: day, Role: "user", Quote: quote}
	if src == entry.SrcAgent {
		e.SessionClass = entry.SessionDirectHuman
	}
	return e
}

// threeScenes is three direct user lines in three ISO weeks and three scene types.
func threeScenes(tag string) []entry.Evidence {
	return []entry.Evidence{
		ev("2026-11-03", entry.SrcAssistant, "chats/persona-"+tag+"1", tag+" line one"),
		ev("2026-11-12", entry.SrcAsk, "asks/card-"+tag+"2", tag+" line two"),
		ev("2026-11-25", entry.SrcAgent, "agents/sess-"+tag+"3", tag+" line three"),
		ev("2026-11-27", entry.SrcAssistant, "chats/persona-"+tag+"4", tag+" line four"),
	}
}

func fixture() (*store.State, *overview.State, *ledger.State) {
	st := &store.State{Entries: map[string]*entry.Entry{}, ActiveDays: []string{"2026-11-30"}}
	add := func(id string, facet entry.Facet, typ, text string, evs []entry.Evidence) {
		st.Entries[id] = &entry.Entry{ID: id, Facet: facet, Grain: entry.Class, Type: typ, Text: text,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, Evidence: evs}
	}
	add("i-pr", entry.Judgement, "", textPrinciple, threeScenes("p"))
	add("i-ct", entry.Interaction, "correction", textContract, threeScenes("c"))
	add("i-gr", entry.Interaction, "", textGrant, threeScenes("g"))
	add("i-pf", entry.Persona, "", textProfile, threeScenes("f"))
	add("i-cv", entry.Interaction, "", textCovered, threeScenes("v"))

	ov := &overview.State{Version: 1, Patterns: map[string]*overview.Pattern{}}
	pat := func(id, kind, facet, text, ev string, created string) {
		ov.Patterns[id] = &overview.Pattern{ID: id, Kind: kind, Facet: facet, Lifecycle: overview.Core, Text: text,
			EvidenceIDs: []string{ev}, Created: created, LastEvidence: "2026-11-27", ScenesCount: 3, SourcesCount: 4,
			UniqueQuotes: 4, ActiveWeeks: []string{"2026-W45", "2026-W46", "2026-W48"}}
	}
	pat("ov:aaaaaaaaaa", overview.KindPrinciple, string(entry.Judgement), textPrinciple, "i-pr", "2026-11-20")
	pat("ov:bbbbbbbbbb", overview.KindContract, string(entry.Interaction), textContract, "i-ct", "2026-11-21")
	pat("ov:cccccccccc", overview.KindContract, string(entry.Interaction), textGrant, "i-gr", "2026-11-22")
	pat("ov:dddddddddd", overview.KindProfileCore, string(entry.Persona), textProfile, "i-pf", "2026-11-23")
	pat("ov:eeeeeeeeee", overview.KindContract, string(entry.Interaction), textCovered, "i-cv", "2026-11-24")
	ov.Patterns["ov:bbbbbbbbbb"].ViolationCount = 4

	ls := ledger.NewState()
	ls.Rules["lr-covered"] = &ledger.LedgerRule{ID: "lr-covered", Kind: ledger.KindRule, Scope: "global",
		Origin: ledger.OriginExtracted, Status: ledger.StatusActive, Text: textCovered,
		PermissionPolarity: ledger.PermissionRestrictOrVerify, EvidenceIDs: []string{"i-cv"}}
	return st, ov, ls
}

func outcomeOf(t *testing.T, res *Result, patternID string) Outcome {
	t.Helper()
	for _, o := range res.Outcomes {
		if o.PatternID == patternID {
			return o
		}
	}
	t.Fatalf("no outcome for %s", patternID)
	return Outcome{}
}

func TestMigrate_RoutesEveryPatternToItsHome(t *testing.T) {
	st, ov, ls := fixture()
	before := string(mustMarshal(t, ls))
	res := Migrate(Input{St: st, Overview: ov, Ledger: ls, Portrait: &portrait.Portrait{}}, Options{Today: "2026-11-30"})
	if string(mustMarshal(t, ls)) != before {
		t.Fatal("Migrate must never change its input ledger")
	}

	pr := outcomeOf(t, res, "ov:aaaaaaaaaa")
	r := res.Ledger.Rules[pr.TargetID]
	if pr.Class != overview.ExitClassPrinciple || pr.Target != TargetLedgerRule || r == nil || r.Kind != ledger.KindPrinciple {
		t.Fatalf("principle outcome %+v rule %+v", pr, r)
	}
	if r.Origin != ledger.OriginOverviewSynth || r.Status != ledger.StatusActive ||
		r.PromotionBasis == nil || r.PromotionBasis.Method != ledger.PromotionMethodOverviewSynth {
		t.Fatalf("principle rule must be a synth rule promoted through the automatic standing promotion gate: %+v", r)
	}
	if pr.ValidFrom != "2026-11-20" || r.FirstSeen != "2026-11-20" {
		t.Fatalf("valid_from %q first_seen %q: the first version starts on the pattern's created day", pr.ValidFrom, r.FirstSeen)
	}

	ct := outcomeOf(t, res, "ov:bbbbbbbbbb")
	cr := res.Ledger.Rules[ct.TargetID]
	if ct.Route != RouteBoth || cr == nil || cr.Status != ledger.StatusActive || cr.HardReason != "" {
		t.Fatalf("contract with automatic standing promotion and the violation route must stay active without auto-marking hard: %+v %+v", ct, cr)
	}

	gr := outcomeOf(t, res, "ov:cccccccccc")
	if !gr.GrantOrRelax || gr.Status != string(ledger.StatusProposed) {
		t.Fatalf("grant_or_relax must never be promoted: %+v", gr)
	}

	pf := outcomeOf(t, res, "ov:dddddddddd")
	if pf.Target != TargetPortraitClaim || pf.ValidFrom != "2026-11-23" {
		t.Fatalf("profile outcome %+v", pf)
	}
	found := false
	for _, sec := range res.Portrait.Sections {
		for _, c := range sec.Claims {
			if c.ID == pf.TargetID && c.SourceKind == portrait.SourceOverviewSynth {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("profile pattern must become an overview_synth portrait claim")
	}

	cv := outcomeOf(t, res, "ov:eeeeeeeeee")
	if cv.Target != TargetCovered || cv.TargetID != "lr-covered" {
		t.Fatalf("a pattern an existing rule already says is covered by it: %+v", cv)
	}

	s := res.Stats
	if s.BackdatedVersions != 0 || s.AuditViolations != 0 || s.AbstractBoundAfter != 0 || s.Versions != len(res.Versions) {
		t.Fatalf("stats %+v", s)
	}
	for _, v := range res.Versions {
		if v.Origin != ledger.OriginOverviewSynth || v.CreatedByRun != RunLabel {
			t.Fatalf("version %+v", v)
		}
	}

	// Deterministic and idempotent: the same input gives the same products; migrating the result adds nothing.
	again := Migrate(Input{St: st, Overview: ov, Ledger: ls, Portrait: &portrait.Portrait{}}, Options{Today: "2026-11-30"})
	if string(mustMarshal(t, again.Ledger)) != string(mustMarshal(t, res.Ledger)) {
		t.Fatal("Migrate must be deterministic")
	}
	second := Migrate(Input{St: st, Overview: ov, Ledger: res.Ledger, Portrait: res.Portrait}, Options{Today: "2026-11-30"})
	if second.Stats.RulesNew != 0 || second.Stats.ClaimsNew != 0 {
		t.Fatalf("a second migration must add nothing: %+v", second.Stats)
	}
}

func TestShadowCompile_SingleSourceHasNoOverviewLines(t *testing.T) {
	st, ov, ls := fixture()
	pt := &portrait.Portrait{}
	res := Migrate(Input{St: st, Overview: ov, Ledger: ls, Portrait: pt}, Options{Today: "2026-11-30"})
	pol := ledger.DefaultPolicy()
	oldIn := CompileInput{St: st, Overview: ov, Ledger: ls, Portrait: pt, Policy: pol, Room: 16384}
	newIn := oldIn
	newIn.Ledger, newIn.Portrait, newIn.SingleSource = res.Ledger, res.Portrait, true
	oldC, oldT := Compile(oldIn)
	newC, newT := Compile(newIn)
	for _, c := range newC {
		if strings.HasPrefix(c.ID, "ov:") {
			t.Fatalf("overview line %s stands directly in the single-source set", c.ID)
		}
	}
	ch := Evaluate(st, ls, res, pol, "", oldC, oldT, newC, newT)
	if !ch.Zero() {
		t.Fatalf("invariants must all be 0: %+v", ch)
	}
	d := Diff(oldC, newC, newT, res)
	if d.OvDirectNew != 0 {
		t.Fatalf("diff ov_direct_new = %d", d.OvDirectNew)
	}
	for _, l := range d.Lines {
		if strings.Contains(l.ID, " ") || l.Anon == "" {
			t.Fatalf("diff lines carry opaque IDs only: %+v", l)
		}
	}
}

func TestCalibrate_LineageLabelsAndDefaults(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["i-a"] = &entry.Entry{ID: "i-a", Grain: entry.Action, Text: "check sums",
		Evidence: []entry.Evidence{ev("2026-11-03", entry.SrcAssistant, "chats/persona-1", "sums")}}
	st.Entries["i-c1"] = &entry.Entry{ID: "i-c1", Grain: entry.Class, Text: textPrinciple, Members: []string{"i-a"}}
	st.Entries["i-c2"] = &entry.Entry{ID: "i-c2", Grain: entry.Class, Text: "Prefer short hedge trims"}
	st.Entries["i-ab"] = &entry.Entry{ID: "i-ab", Grain: entry.Abstract, Members: []string{"i-c1", "i-c2"}}
	ls := ledger.NewState()
	ls.Rules["lr-x"] = &ledger.LedgerRule{ID: "lr-x", Kind: ledger.KindRule, Scope: "global", Status: ledger.StatusActive,
		Text: textPrinciple, EvidenceIDs: []string{"i-ab", "i-a"}}
	rep := Calibrate(ls, st)
	if rep.Rules != 1 || rep.Pairs != 2 || rep.Positives != 1 || rep.Labeling != LabelingLineage {
		t.Fatalf("calibration %+v", rep)
	}
	if !rep.Separable || rep.Default.F1 != 1 || rep.Insufficient {
		t.Fatalf("a separable table must score F1 1 at the defaults: %+v", rep)
	}
	if len(ls.Rules["lr-x"].BoundClasses) != 0 {
		t.Fatal("calibration is read-only")
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A pattern resting on the evidence of a standing-qualified rule is carried by that rule (Case A by lineage): a synth
// rule beside it could only cover it away from the standing set.
func TestMigrate_LineageCoveredByQualifiedRule(t *testing.T) {
	st, ov, ls := fixture()
	ls.Rules["lr-lineage"] = &ledger.LedgerRule{ID: "lr-lineage", Kind: ledger.KindRule, Scope: "global",
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-11-01", Status: ledger.StatusActive,
		Text: "Keep a record of every verification run", PermissionPolarity: ledger.PermissionRestrictOrVerify,
		EvidenceIDs: []string{"i-ct"}}
	res := Migrate(Input{St: st, Overview: ov, Ledger: ls, Portrait: &portrait.Portrait{}}, Options{Today: "2026-11-30"})
	o := outcomeOf(t, res, "ov:bbbbbbbbbb")
	if o.Target != TargetCovered || o.TargetID != "lr-lineage" || o.CoveredBy != "lineage" {
		t.Fatalf("outcome %+v, want covered by lr-lineage through lineage", o)
	}
	for _, r := range res.Ledger.Rules {
		if r.Origin == ledger.OriginOverviewSynth && slices.Contains(r.EvidenceIDs, "i-ct") {
			t.Fatalf("a synth rule duplicates the qualified rule's lineage: %s", r.ID)
		}
	}
}

// A pattern that ends up as a duplicate (or covered) creates no rule, so it reserves none of its classes: a later rule
// may still bind a class while fewer than MaxRulesPerClass committed rules use it.
func TestMigrate_ClassUseCountsCommittedRulesOnly(t *testing.T) {
	const w = "Weigh reversible options before irreversible ones"
	st := &store.State{Entries: map[string]*entry.Entry{
		"i-cls-c": {ID: "i-cls-c", Facet: entry.Judgement, Grain: entry.Class, Text: w,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, Evidence: threeScenes("w")},
		"i-abs-a": {ID: "i-abs-a", Facet: entry.Judgement, Grain: entry.Abstract, Text: "Decision habits",
			Members: []string{"i-cls-c"}},
	}, ActiveDays: []string{"2026-11-30"}}
	ov := &overview.State{Version: 1, Patterns: map[string]*overview.Pattern{}}
	for id, text := range map[string]string{"ov:1111111111": w, "ov:2222222222": w, "ov:3333333333": w + " first"} {
		ov.Patterns[id] = &overview.Pattern{ID: id, Kind: overview.KindPrinciple, Facet: string(entry.Judgement),
			Lifecycle: overview.Core, Text: text, EvidenceIDs: []string{"i-abs-a"}, Created: "2026-11-20",
			ScenesCount: 3, SourcesCount: 4}
	}
	res := Migrate(Input{St: st, Overview: ov, Ledger: ledger.NewState(), Portrait: &portrait.Portrait{}},
		Options{Today: "2026-11-30"})
	if o := outcomeOf(t, res, "ov:2222222222"); o.CoveredBy != "synth_duplicate" {
		t.Fatalf("second pattern outcome %+v, want a synth duplicate", o)
	}
	binding := 0
	for _, r := range res.Ledger.Rules {
		if slices.Contains(r.BoundClasses, "i-cls-c") {
			binding++
		}
	}
	if binding != 2 {
		t.Fatalf("%d rules bind the class, want 2 (the duplicate must not use up a slot)", binding)
	}
	for _, rv := range res.Review {
		if strings.HasPrefix(rv.Reason, "class_over_referenced") {
			t.Fatalf("spurious review item %+v", rv)
		}
	}
}

func TestMigrate_ViolationRouteNeverAutoMarksHard(t *testing.T) {
	const ruleText = "Do not skip weighing flour sacks before opening a new bin"
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"i-flour-corr": {
				ID:     "i-flour-corr",
				Facet:  entry.Interaction,
				Grain:  entry.Class,
				Type:   "correction",
				Text:   ruleText,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{
					ev("2026-11-03", entry.SrcAssistant, "chats/mill-1", "weigh flour sacks first"),
					ev("2026-11-12", entry.SrcAsk, "asks/mill-2", "always weigh the flour sack"),
					ev("2026-11-25", entry.SrcAgent, "agents/mill-3", "forgot to weigh the flour sack"),
					ev("2026-11-27", entry.SrcAssistant, "chats/mill-4", "weigh flour before opening bin"),
				},
			},
		},
		ActiveDays: []string{"2026-11-30"},
	}
	ov := &overview.State{
		Version: 1,
		Patterns: map[string]*overview.Pattern{
			"ov:nohard0001": {
				ID:             "ov:nohard0001",
				Kind:           overview.KindContract,
				Facet:          string(entry.Interaction),
				Lifecycle:      overview.Core,
				Text:           ruleText,
				EvidenceIDs:    []string{"i-flour-corr"},
				Created:        "2026-11-20",
				LastEvidence:   "2026-11-27",
				ScenesCount:    3,
				SourcesCount:   4,
				UniqueQuotes:   4,
				ViolationCount: 4,
				ActiveWeeks:    []string{"2026-W45", "2026-W46", "2026-W48"},
			},
		},
	}

	res := Migrate(Input{St: st, Overview: ov, Ledger: ledger.NewState(), Portrait: &portrait.Portrait{}}, Options{Today: "2026-11-30"})
	o := outcomeOf(t, res, "ov:nohard0001")
	r := res.Ledger.Rules[o.TargetID]
	if !o.SchemeA || !o.ViolationRoute || o.Route != RouteBoth || r == nil {
		t.Fatalf("expected SchemeA + ViolationRoute contract migration, got outcome=%+v rule=%+v", o, r)
	}
	if r.Status != ledger.StatusActive || r.HardReason != "" {
		t.Fatalf("ovmigrate must not auto-mark violation-route rule hard: status=%q reason=%q", r.Status, r.HardReason)
	}
}
