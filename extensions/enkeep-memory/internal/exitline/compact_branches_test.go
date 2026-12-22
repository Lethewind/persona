package exitline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestSynthesizedCarrierCompactsVerboseBranchesAndPreservesExclusions(t *testing.T) {
	groups := make([]settle.ClaimGroupReading, 0, 14)
	// One unlimited group so the line has a general branch alongside scoped branches.
	groups = append(groups, settle.ClaimGroupReading{
		App: settle.Applicability{
			Place: settle.PlaceApplicability{Value: settle.TriUnlimited},
			Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
			Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
		},
	})
	// One explicit user exclusion branch that must never be summarized away.
	groups = append(groups, settle.ClaimGroupReading{
		App: settle.Applicability{
			Place: settle.PlaceApplicability{
				Value:           settle.TriUnlimited,
				NotApplicableAt: []settle.Place{{System: settle.SystemPersona, Project: "project-salt-marsh"}},
			},
			Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
			Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
		},
	})
	// Twelve distinct positive-only project branches that would otherwise bloat one line.
	for i := 0; i < 12; i++ {
		groups = append(groups, settle.ClaimGroupReading{
			App: settle.Applicability{
				Place: settle.PlaceApplicability{
					Value:     settle.TriLimited,
					LimitedTo: []settle.Place{{System: settle.SystemPersona, Project: fmt.Sprintf("project-kiln-%02d", i)}},
				},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		})
	}
	reading := settle.ClaimsReading{ID: "lg-verbose-branches", Groups: groups}

	res := FormatLine(Item{
		ID:                   "lr-verbose-branches",
		Prefix:               "[Rule] ",
		Body:                 "Verify kiln glaze batch cards before assigning shelf numbers",
		IsSynthesizedCarrier: true,
		ProtectedCore:        false,
		Reading:              &reading,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if res.Dropped {
		t.Fatalf("unexpected drop: %+v", res)
	}
	if !strings.Contains(res.Text, "not in project-salt-marsh") {
		t.Fatalf("user exclusion was lost during branch compaction: %q", res.Text)
	}
	if !strings.Contains(res.Text, "+10 more conditions") {
		t.Fatalf("expected positive branch summary (+10 more conditions), got %q", res.Text)
	}
	if strings.Contains(res.Text, "project-kiln-11") {
		t.Fatalf("omitted trailing positive branch leaked into compacted line: %q", res.Text)
	}
	if len(res.Text) >= 320 {
		t.Fatalf("compacted unified line still bloated (%d B): %q", len(res.Text), res.Text)
	}
}

func TestRenderAppliesCompactsManyPositivePlacesAndCarrierSituations(t *testing.T) {
	places := make([]settle.Place, 0, 8)
	for i := 0; i < 8; i++ {
		places = append(places, settle.Place{System: settle.SystemPersona, Project: fmt.Sprintf("orchard-%02d", i)})
	}
	reading := settle.ClaimsReading{
		ID: "lg-many-places",
		Groups: []settle.ClaimGroupReading{{
			App: settle.Applicability{
				Place: settle.PlaceApplicability{
					Value:           settle.TriLimited,
					LimitedTo:       places,
					NotApplicableAt: []settle.Place{{System: settle.SystemPersona, Project: "restricted-barn"}},
				},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		}},
	}
	res := FormatLine(Item{
		ID:                   "lr-many-places",
		Prefix:               "[Rule] ",
		Body:                 "Inspect cedar drying racks before stacking trays",
		Situation:            "autumn harvest; winter storage; spring thaw; summer misting",
		IsSynthesizedCarrier: true,
		ProtectedCore:        false,
		Reading:              &reading,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if res.Dropped {
		t.Fatalf("unexpected drop: %+v", res)
	}
	for _, want := range []string{"(8 places total)", "not in restricted-barn", "(4 situations total)"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("compacted line missing %q: %q", want, res.Text)
		}
	}
	if strings.Contains(res.Text, "orchard-07") {
		t.Fatalf("omitted positive place leaked into compacted line: %q", res.Text)
	}
}

func TestProtectedCoreAndProhibitiveAndExceptionClausesNeverCompact(t *testing.T) {
	// 1. ProtectedCore guardrail with 8 limited places and 3-clause situation carrying
	// an explicit "unless" exception must keep every place and clause verbatim.
	places := make([]settle.Place, 0, 8)
	for i := 0; i < 8; i++ {
		places = append(places, settle.Place{System: settle.SystemPersona, Project: fmt.Sprintf("kiln-bay-%02d", i)})
	}
	reading := settle.ClaimsReading{
		ID: "lg-protected-full",
		Groups: []settle.ClaimGroupReading{{
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriLimited, LimitedTo: places},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		}},
	}
	const conjSit = "deploying to production; not during incident response; unless the owner explicitly waives review"
	protRes := FormatLine(Item{
		ID:                   "lg-protected-full",
		Prefix:               "[Guardrail] ",
		Body:                 "Check synthetic checksum manifests before releasing firmware",
		Situation:            conjSit,
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		Reading:              &reading,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if protRes.Dropped {
		t.Fatalf("protected guardrail dropped unexpectedly: %+v", protRes)
	}
	for i := 0; i < 8; i++ {
		wantPlace := fmt.Sprintf("kiln-bay-%02d", i)
		if !strings.Contains(protRes.Text, wantPlace) {
			t.Fatalf("protected guardrail truncated place %q: %q", wantPlace, protRes.Text)
		}
	}
	for _, wantClause := range []string{"deploying to production", "not during incident response", "unless the owner explicitly waives review"} {
		if !strings.Contains(protRes.Text, wantClause) {
			t.Fatalf("protected guardrail lost situation clause %q: %q", wantClause, protRes.Text)
		}
	}
	if strings.Contains(protRes.Text, "situations total") || strings.Contains(protRes.Text, "places total") {
		t.Fatalf("protected guardrail must never be summarized: %q", protRes.Text)
	}

	// 2. Non-protected rule with 3 conjunctive clauses containing "not" and "unless"
	// must keep all 3 clauses verbatim and never rewrite conjunction into "situations total".
	nonProtExcRes := FormatLine(Item{
		ID:                   "lr-nonprot-unless",
		Prefix:               "[Rule] ",
		Body:                 "Archive synthetic kiln logs before rotating storage drums",
		Situation:            conjSit,
		IsSynthesizedCarrier: true,
		ProtectedCore:        false,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if nonProtExcRes.Dropped {
		t.Fatalf("non-protected exception line dropped: %+v", nonProtExcRes)
	}
	for _, wantClause := range []string{"deploying to production", "not during incident response", "unless the owner explicitly waives review"} {
		if !strings.Contains(nonProtExcRes.Text, wantClause) {
			t.Fatalf("non-protected line lost exception/negation clause %q: %q", wantClause, nonProtExcRes.Text)
		}
	}
	if strings.Contains(nonProtExcRes.Text, "situations total") {
		t.Fatalf("conjunctive clause with unless/not was rewritten to situations total: %q", nonProtExcRes.Text)
	}

	// 3. Non-protected prohibitive rule with 8 limited places must retain all 8 places
	// so the prohibition scope is never silently narrowed.
	prohibRes := FormatLine(Item{
		ID:                   "lr-prohib-8places",
		Prefix:               "[Rule] ",
		Body:                 "Never trigger automated kiln purge during active firing cycles",
		IsSynthesizedCarrier: true,
		ProtectedCore:        false,
		Reading:              &reading,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if prohibRes.Dropped {
		t.Fatalf("prohibitive line dropped: %+v", prohibRes)
	}
	for i := 0; i < 8; i++ {
		wantPlace := fmt.Sprintf("kiln-bay-%02d", i)
		if !strings.Contains(prohibRes.Text, wantPlace) {
			t.Fatalf("prohibitive rule narrowed place scope (missing %q): %q", wantPlace, prohibRes.Text)
		}
	}
	if strings.Contains(prohibRes.Text, "places total") {
		t.Fatalf("prohibitive rule place list must not be truncated: %q", prohibRes.Text)
	}
}

func TestProtectedCarrierMemberSituationsBenignSoftCapAndCuePrecision(t *testing.T) {
	// 1. ProtectedCore synthesized carrier with empty own Situation and >=3 benign
	// member-group situations must keep all member situations visible without
	// silently collapsing them into "situations total".
	shortSits := []string{
		"autumn kiln inspection",
		"winter glaze prep",
		"spring batch audit",
		"summer rack calibration",
	}
	shortGroups := make([]settle.ClaimGroupReading, 0, len(shortSits))
	for _, s := range shortSits {
		shortGroups = append(shortGroups, settle.ClaimGroupReading{
			Group: entry.ClaimGroup{Sit: s},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriUnlimited},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		})
	}
	shortReading := settle.ClaimsReading{ID: "lg-prot-empty-sit", Groups: shortGroups}
	protEmptyRes := FormatLine(Item{
		ID:                   "lg-prot-empty-sit",
		Prefix:               "[Guardrail] ",
		Body:                 "Verify kiln glaze temperature log before firing",
		Situation:            "",
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		Reading:              &shortReading,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if protEmptyRes.Dropped {
		t.Fatalf("protected empty-situation carrier dropped unexpectedly: %+v", protEmptyRes)
	}
	for _, want := range shortSits {
		if !strings.Contains(protEmptyRes.Text, want) {
			t.Fatalf("protected empty-situation carrier lost member situation %q: %q", want, protEmptyRes.Text)
		}
	}
	if strings.Contains(protEmptyRes.Text, "situations total") || strings.Contains(protEmptyRes.Text, "\u79cd\u60c5\u5f62") {
		t.Fatalf("protected empty-situation carrier must not silently fold member situations: %q", protEmptyRes.Text)
	}

	// 2. Precise prohibition detection must not false-positive on ordinary words
	// ("code block", or CJK compounds containing single characters), while still
	// matching curly-apostrophe contractions and exact prohibition phrases.
	for _, benignBody := range []string{
		"Wrap every synthetic code block with a language tag",
		"Check \u7279\u522b kiln ledger totals before export",
		"Archive \u5206\u522b studio batches into labeled trays",
		"List \u7c7b\u522b and \u7ea7\u522b headers cleanly",
	} {
		if isProhibitiveRuleBody(benignBody) {
			t.Fatalf("benign body falsely classified as prohibitive: %q", benignBody)
		}
	}
	for _, prohibBody := range []string{
		"Don\u2019t purge kiln calibration logs automatically",
		"You can\u2019t skip checksum validation before shipping",
		"\u8bf7\u52ff\u8df3\u8fc7\u5907\u4efd\u6b65\u9aa4",
		"\u522b\u518d\u76f4\u63a5\u8986\u76d6\u539f\u59cb\u8bb0\u5f55",
	} {
		if !isProhibitiveRuleBody(prohibBody) {
			t.Fatalf("prohibitive body not detected: %q", prohibBody)
		}
	}

	// 3. Non-prohibitive protected line with >3 clauses exceeding the inline
	// byte cap plus a restrictive mustKeep clause keeps mustKeep verbatim and
	// bounds the enumerated list with a counted summary suffix.
	longGroups := make([]settle.ClaimGroupReading, 0, 11)
	for i := 0; i < 10; i++ {
		longGroups = append(longGroups, settle.ClaimGroupReading{
			Group: entry.ClaimGroup{
				Sit: fmt.Sprintf("synthetic ceramic kiln inspection stage %02d verifying clay moisture balance", i),
			},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriUnlimited},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		})
	}
	const mustKeepClause = "unless emergency kiln shutdown is active"
	longGroups = append(longGroups, settle.ClaimGroupReading{
		Group: entry.ClaimGroup{Sit: mustKeepClause},
		App: settle.Applicability{
			Place: settle.PlaceApplicability{Value: settle.TriUnlimited},
			Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
			Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
		},
	})
	longReading := settle.ClaimsReading{ID: "lg-prot-long-benign", Groups: longGroups}
	softCapRes := FormatLine(Item{
		ID:                   "lg-prot-long-benign",
		Prefix:               "[Guardrail] ",
		Body:                 "Verify kiln glaze temperature log before firing",
		Situation:            "",
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		Reading:              &longReading,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if softCapRes.Dropped {
		t.Fatalf("non-prohibitive protected soft-cap line dropped: %+v", softCapRes)
	}
	if !strings.Contains(softCapRes.Text, mustKeepClause) {
		t.Fatalf("protected soft-cap dropped mustKeep clause %q: %q", mustKeepClause, softCapRes.Text)
	}
	if !strings.Contains(softCapRes.Text, "(11 situations total; see recall)") {
		t.Fatalf("non-prohibitive protected over-cap list should emit counted summary suffix with recall pointer: %q", softCapRes.Text)
	}
	if strings.Contains(softCapRes.Text, "stage 09") {
		t.Fatalf("non-prohibitive protected over-cap list leaked trailing benign stage: %q", softCapRes.Text)
	}

	// 4. Prohibitive protected line with the same oversized situation list also
	// bounds enumerated situations with a counted summary while preserving mustKeep.
	prohibLongRes := FormatLine(Item{
		ID:                   "lg-prohib-long-never-fold",
		Prefix:               "[Guardrail] ",
		Body:                 "Never purge kiln calibration logs during active cycles",
		Situation:            "",
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		Reading:              &longReading,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if prohibLongRes.Dropped {
		t.Fatalf("prohibitive long line dropped: %+v", prohibLongRes)
	}
	if !strings.Contains(prohibLongRes.Text, mustKeepClause) {
		t.Fatalf("prohibitive bounded line dropped mustKeep clause %q: %q", mustKeepClause, prohibLongRes.Text)
	}
	if !strings.Contains(prohibLongRes.Text, "(11 situations total; see recall)") {
		t.Fatalf("prohibitive over-cap line should emit counted summary suffix with recall pointer: %q", prohibLongRes.Text)
	}
	if strings.Contains(prohibLongRes.Text, "stage 09") {
		t.Fatalf("prohibitive over-cap line leaked trailing benign stage: %q", prohibLongRes.Text)
	}

	// 5. Curly apostrophes, n't contractions, and newly added English/CJK negation
	// & exception cues are preserved verbatim during non-protected compaction.
	curlyClauses := []string{
		"Don\u2019t run during staging",
		"when owner can\u2019t review",
		"if cache isn't warm",
		"outside weekend hours",
		"other than scheduled drills",
		"ordinary morning prep",
		"ordinary midday check",
		"ordinary evening wrap",
	}
	curlyRes := FormatLine(Item{
		ID:                   "lr-curly-negation-cues",
		Prefix:               "[Rule] ",
		Body:                 "Archive synthetic kiln checklist before lockup",
		Situation:            strings.Join(curlyClauses, "; "),
		IsSynthesizedCarrier: true,
		ProtectedCore:        false,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if curlyRes.Dropped {
		t.Fatalf("curly-cue line dropped: %+v", curlyRes)
	}
	for _, must := range curlyClauses[:5] {
		if !strings.Contains(curlyRes.Text, must) {
			t.Fatalf("negation/exception clause %q was dropped: %q", must, curlyRes.Text)
		}
	}
	if strings.Contains(curlyRes.Text, "situations total") {
		t.Fatalf("conjunctive line with negation cues was rewritten to situations total: %q", curlyRes.Text)
	}

	cjkClauses := []string{
		"\u672a\u7ecf\u590d\u6838\u65f6",
		"\u5de5\u4f5c\u65e5\u4ee5\u5916",
		"routine morning check",
		"routine midday check",
		"routine evening check",
	}
	cjkRes := FormatLine(Item{
		ID:                   "lr-cjk-negation-cues",
		Prefix:               "[Rule] ",
		Body:                 "Archive synthetic kiln checklist before lockup",
		Situation:            strings.Join(cjkClauses, "; "),
		IsSynthesizedCarrier: true,
		ProtectedCore:        false,
	}, Options{Now: "2026-12-14", Lang: "en"})
	if cjkRes.Dropped {
		t.Fatalf("CJK-cue line dropped: %+v", cjkRes)
	}
	for _, must := range cjkClauses[:2] {
		if !strings.Contains(cjkRes.Text, must) {
			t.Fatalf("CJK restriction clause %q was dropped: %q", must, cjkRes.Text)
		}
	}
}
