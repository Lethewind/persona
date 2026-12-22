package memsrc

// Generic hard-rule floor tests (0.7.5). Every fixture is synthetic and
// uses placeholder ids (hf-*), generic English rule wording and
// synthetic subject tokens. No actual rule text, name, host or path is used.
//
// These pin the structural fix for the high-density guardrail pool gap: a pool where
// 16 [界] anti-misread boundaries would fill the plain cascade's 15 seats while
// high-frequency violation-promoted extracted hard rules and [硬]-marked active
// rules were pushed out by budget_full. The quota floor must keep the active hard
// class in the nucleus without breaking the <=15 / <=1600 B / <=8192 B caps,
// cross-carrier dedup or the four self-card and atlas exit-gate checks.

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// hfGuard builds one short synthetic [界] boundary candidate (the dominant layer
// in the drill scenario).
func hfGuard(i int) Candidate {
	id := "hf-guard-" + fmt.Sprintf("%02d", i)
	return Candidate{
		ID:              id,
		Text:            GuardrailTag + "Synthetic boundary " + strconv.Itoa(i) + ": keep scope and stop at red lines.",
		Kind:            "rules",
		Bucket:          BucketGuardrail,
		Facet:           "interaction",
		GuardrailExempt: true,
		TraceKind:       TraceKindGuardrail,
	}
}

// hfHardLedger builds a ledger-shape hard rule: status=hard projection sets Hard
// and counters but the core15 assembly has not yet prepended [硬] to the text.
func hfHardLedger(id string, recent14, total int, anchored bool) Candidate {
	c := Candidate{
		ID:             id,
		Text:           "Synthetic hard " + id + ": do only the requested task.",
		Kind:           "rules",
		Bucket:         BucketContract,
		Facet:          "interaction",
		L1:             true,
		FromLedger:     true,
		Hard:           true,
		HardReason:     "violation_promoted",
		LedgerRef:      "lr-synth-" + id,
		RecentViol14d:  recent14,
		ViolationCount: total,
		TraceKind:      TraceKindLedgerRule,
	}
	if anchored {
		c.Subjects = []string{"tool-synth-gate", "project-synth-scope"}
		c.AnchorTerms = []string{"tool-synth-gate"}
	}
	return c
}

// hfHardTagged builds an active [硬]-marked rule carried by an overview/state
// projection (the marker is already in the rendered text; Hard flag may be false).
func hfHardTagged(id string, confirmed bool, recent14 int) Candidate {
	c := Candidate{
		ID:     id,
		Text:   HardTag + "Synthetic active hard " + id + ": re-check evidence first.",
		Kind:   "rules",
		Bucket: BucketContract,
		Facet:  "judgement",
		L1:     true,
	}
	if confirmed {
		c.SeedConfirmed = true
		c.Hard = true
		c.HardReason = "seed_hard"
	}
	c.RecentViol14d = recent14
	return c
}

// hfScenario builds a high-density guardrail pressure pool: 16 guardrails plus five protected
// active hard rules (three violation-promoted ledger hard rules, one of them
// object-anchored; two [硬]-marked active rules, one user-confirmed and one with
// recent violations), plus a cross-carrier duplicate of the top hard rule.
func hfScenario() []Candidate {
	cands := make([]Candidate, 0, 24)
	for i := 0; i < 16; i++ {
		cands = append(cands, hfGuard(i))
	}
	cands = append(cands,
		hfHardLedger("hf-hard-v1", 4, 5, false), // highest frequency, unanchored
		hfHardLedger("hf-hard-v2", 2, 3, true),  // lower frequency, anchored -> floor key defers it
		hfHardLedger("hf-hard-v3", 0, 3, false), // cumulative promotion only
		hfHardTagged("hf-tagged-1", false, 3),   // [硬] + recent violations
		hfHardTagged("hf-tagged-2", true, 0),    // [硬] + user-confirmed
	)
	// Cross-carrier duplicate of hf-hard-v1: same ledger ref and identical body
	// through a state carrier with a different id.
	dup := hfHardLedger("hf-hard-v1-carrier", 4, 5, false)
	dup.ID = "hf-state-v1"
	dup.LedgerRef = "lr-synth-hf-hard-v1"
	dup.FromLedger = false
	dup.L1 = false
	dup.TraceKind = TraceKindEntry
	cands = append(cands, dup)
	return cands
}

func hfIDSet(cs []Candidate) map[string]bool {
	m := map[string]bool{}
	for _, c := range cs {
		m[c.ID] = true
	}
	return m
}

// TestSelectCore15HardFloorSurvivesGuardrailMonopoly verifies that the hard-rule
// floor preserves protected hard rules even when guardrails exceed 15 seats.
func TestSelectCore15HardFloorSurvivesGuardrailMonopoly(t *testing.T) {
	cands := hfScenario()

	// The plain cascade cut (sort + cross-carrier dedup + first 15, exactly the
	// pre-floor behaviour) is dominated by the 16 guardrails and excludes every
	// protected hard rule.
	pool := make([]Candidate, len(cands))
	copy(pool, cands)
	sort.SliceStable(pool, func(i, j int) bool { return core15Less(pool[i], pool[j]) })
	pool = core15DedupCarriers(pool)
	plainTop := pool
	if len(plainTop) > Core15MaxRules {
		plainTop = plainTop[:Core15MaxRules]
	}
	protectedIDs := []string{"hf-hard-v1", "hf-hard-v2", "hf-hard-v3", "hf-tagged-1", "hf-tagged-2"}
	plainSet := hfIDSet(plainTop)
	for _, id := range protectedIDs {
		if plainSet[id] {
			t.Fatalf("precondition: protected hard %s should be outside the plain cascade top-15", id)
		}
	}
	guardInPlain := 0
	for _, c := range plainTop {
		if core15IsGuardrail(c) {
			guardInPlain++
		}
	}
	if guardInPlain != Core15MaxRules {
		t.Fatalf("precondition: plain top-15 guardrails = %d, want 15", guardInPlain)
	}

	got := SelectCore15(cands)
	ids := hfIDSet(got)
	if len(got) > Core15MaxRules {
		t.Fatalf("chosen count %d > %d", len(got), Core15MaxRules)
	}
	for _, id := range protectedIDs {
		if !ids[id] {
			t.Errorf("protected active hard rule %s was squeezed out by [界] boundaries: roster=%v", id, wp15CandidateIDs(got))
		}
	}
	// The floor swaps exactly five guardrail tails out: ten guardrails remain.
	guards := 0
	hardMarked := 0
	for _, c := range got {
		if core15IsGuardrail(c) {
			guards++
		}
		if core15IsHardMarked(c) {
			hardMarked++
		}
		if !utf8.ValidString(c.Text) {
			t.Errorf("chosen text %q is not valid UTF-8", c.ID)
		}
	}
	if guards != Core15MaxRules-len(protectedIDs) {
		t.Errorf("guardrails in roster = %d, want %d (15 - 5 floor seats); roster=%v",
			guards, Core15MaxRules-len(protectedIDs), wp15CandidateIDs(got))
	}
	if hardMarked < len(protectedIDs) {
		t.Errorf("hard-marked lines = %d, want at least %d", hardMarked, len(protectedIDs))
	}
	if b := Core15RuleBytes(got); b > Core15RuleBudgetBytes {
		t.Errorf("rule segment bytes = %d > %d", b, Core15RuleBudgetBytes)
	}
	if b := Core15TotalBytes(got); b > Core15TotalBudgetBytes {
		t.Errorf("total bytes = %d > %d", b, Core15TotalBudgetBytes)
	}
	// Every chosen hard-layer line carries the deterministic [硬] marker after the
	// selector's tag alignment (ledger-shape candidates were assembled untagged).
	for _, c := range got {
		if core15ProtectedHard(c) && !strings.HasPrefix(strings.TrimSpace(c.Text), HardTag) {
			t.Errorf("protected hard %s missing [硬] marker in output: %q", c.ID, c.Text)
		}
	}

	// Cross-carrier dedup still holds on the floor scenario: the v1 state carrier
	// duplicate must not occupy a second seat, and output body keys are unique.
	bodySeen := map[string]bool{}
	refSeen := map[string]bool{}
	for _, c := range got {
		bk := core15DedupBodyKey(c.Text)
		if bk != "" {
			if bodySeen[bk] {
				t.Errorf("cross-carrier duplicate body survived: %s (%q)", c.ID, c.Text)
			}
			bodySeen[bk] = true
		}
		rk := strings.ToLower(strings.TrimSpace(c.LedgerRef))
		if rk != "" {
			if refSeen[rk] {
				t.Errorf("duplicate LedgerRef survived: %s", rk)
			}
			refSeen[rk] = true
		}
	}
	if ids["hf-hard-v1"] && ids["hf-state-v1"] {
		t.Error("both carriers of the same hard rule were selected")
	}

	// Determinism under shuffled input.
	shuffled := make([]Candidate, len(cands))
	copy(shuffled, cands)
	for i, j := 0, len(shuffled)-1; i < j; i, j = i+1, j-1 {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	}
	again := SelectCore15(shuffled)
	if strings.Join(wp15CandidateIDs(got), ",") != strings.Join(wp15CandidateIDs(again), ",") {
		t.Fatalf("non-deterministic floor selection:\nfirst  %v\nsecond %v", wp15CandidateIDs(got), wp15CandidateIDs(again))
	}
}

// TestSelectCore15HardFloorWinnerOrder verifies the dedicated floor ordering when
// more protected rules exist than the five reserved seats: violation frequency
// descending, then unanchored first, then stable ID.
func TestSelectCore15HardFloorWinnerOrder(t *testing.T) {
	cands := make([]Candidate, 0, 23)
	for i := 0; i < 16; i++ {
		cands = append(cands, hfGuard(i))
	}
	// Seven protected hard rules with controlled keys. The floor comparator is
	// lexicographic: violation frequency descending is the primary key, the
	// no-object-anchor flag breaks equal frequencies, then stable ID.
	cands = append(cands,
		hfHardLedger("hf-order-a", 0, 3, false), // frequency 3, unanchored, id a
		hfHardLedger("hf-order-b", 9, 9, false), // frequency 9 -> top
		hfHardLedger("hf-order-c", 5, 5, true),  // frequency 5, anchored (loses only the tie with d)
		hfHardTagged("hf-order-d", false, 5),    // frequency 5, unanchored -> before c
		hfHardTagged("hf-order-e", true, 0),     // confirmed -> protected, frequency 0
		hfHardLedger("hf-order-f", 4, 4, false), // frequency 4 unanchored
		hfHardLedger("hf-order-g", 3, 3, false), // frequency 3, unanchored, id g (loses ID tie to a)
	)
	got := SelectCore15(cands)
	ids := hfIDSet(got)
	// The five reserved seats go to the comparator's top five: b(9), d(5 unanch),
	// c(5 anchored), f(4), a(3, ID before g).
	for _, want := range []string{"hf-order-b", "hf-order-d", "hf-order-c", "hf-order-f", "hf-order-a"} {
		if !ids[want] {
			t.Errorf("floor winner %s missing from roster %v", want, wp15CandidateIDs(got))
		}
	}
	// The sixth/seventh protected rules (g loses the ID tie; e has the lowest
	// frequency) do not take a reserved seat; the quota cut fills exactly 15.
	for _, excluded := range []string{"hf-order-g", "hf-order-e"} {
		if ids[excluded] {
			t.Errorf("lower-priority floor candidate %s unexpectedly in roster %v", excluded, wp15CandidateIDs(got))
		}
	}
	if len(got) != Core15MaxRules {
		t.Errorf("roster count = %d, want %d", len(got), Core15MaxRules)
	}
	if b := Core15RuleBytes(got); b > Core15RuleBudgetBytes {
		t.Errorf("rule bytes %d > %d", b, Core15RuleBudgetBytes)
	}
}

// TestSelectCore15HardFloorKeepsPinnedFirst ensures a pinned candidate is never
// displaced by the quota swap and still leads the roster.
func TestSelectCore15HardFloorKeepsPinnedFirst(t *testing.T) {
	cands := hfScenario()
	pin := hfHardLedger("hf-pinned", 8, 8, false)
	pin.Pinned = true
	pin.UserOwned = true
	pin.Text = HardTag + "Synthetic pinned irreversible-action rule: always confirm first."
	cands = append(cands, pin)
	got := SelectCore15(cands)
	if len(got) == 0 || !got[0].Pinned {
		t.Fatalf("pinned line must remain first, roster=%v", wp15CandidateIDs(got))
	}
	if !hfIDSet(got)["hf-pinned"] {
		t.Error("pinned hard rule missing")
	}
}

// TestHardFloorScenarioPassesSelfCardExitGate compiles the floor-selected nucleus into
// the self-card surface and runs all four deterministic exit-gate checks; every check
// must pass.
func TestHardFloorScenarioPassesSelfCardExitGate(t *testing.T) {
	got := SelectCore15(hfScenario())
	surf := CompileSelfCardSurface(SurfaceCompileInput{
		AsOfDay:        "2026-12-06",
		Lang:           "en",
		SlotInputs:     nil,
		Atlas:          AtlasInput{Lang: "en"},
		CoreCandidates: got,
	})
	rep := RunExitGate(surf)
	if !rep.Pass {
		for _, c := range rep.Checks {
			if !c.Pass {
				t.Errorf("exit gate check %s failed: actual=%d limit=%d failures=%v", c.ID, c.Actual, c.Limit, c.Failures)
			}
		}
		t.Fatalf("self-card surface exit gate did not pass after hard-floor selection: %+v", rep)
	}
	wantChecks := map[string]bool{
		"resident_bytes":   false,
		"resident_rules":   false,
		"atlas_slot_leaks": false,
		"selfcard_labels":  false,
	}
	for _, c := range rep.Checks {
		if _, ok := wantChecks[c.ID]; ok {
			wantChecks[c.ID] = c.Pass
		}
	}
	for id, pass := range wantChecks {
		if !pass {
			t.Errorf("exit gate check %s not present/passing", id)
		}
	}
	if rep.ResidentRuleCount != len(got) || rep.ResidentRuleCount > Core15MaxRules {
		t.Errorf("gate rule count %d inconsistent with selector %d", rep.ResidentRuleCount, len(got))
	}
	if rep.ResidentBytes > GateResidentBytesLimit {
		t.Errorf("gate resident bytes %d > %d", rep.ResidentBytes, GateResidentBytesLimit)
	}
}

// hfCandidateByID returns the chosen candidate with id (ok=false when absent).
func hfCandidateByID(cs []Candidate, id string) (Candidate, bool) {
	for _, c := range cs {
		if c.ID == id {
			return c, true
		}
	}
	return Candidate{}, false
}

// TestSelectCore15HardGuardrailsDoNotSaturateFloorOrDoubleTag is a regression test
// for the assembly shape where a kind="guardrail", status="hard" ledger boundary
// is projected with Bucket=BucketGuardrail, GuardrailExempt=true, a "[界]" line,
// and Hard=true (SeedConfirmed=true). Such lines must count as the [界] layer
// only: they must not saturate the hard floor quota (which would disable the swap
// for actual [硬] rules) and tag alignment must never emit a "[硬] [界]" double tag.
func TestSelectCore15HardGuardrailsDoNotSaturateFloorOrDoubleTag(t *testing.T) {
	cands := make([]Candidate, 0, 20)
	for i := 0; i < 12; i++ {
		cands = append(cands, Candidate{
			ID:              fmt.Sprintf("hg-hard-guard-%02d", i),
			Text:            GuardrailTag + fmt.Sprintf("Synthetic hard guardrail boundary %02d: generic anti-misread wording.", i),
			Kind:            "rules",
			Bucket:          BucketGuardrail,
			Facet:           "persona",
			L1:              true,
			FromLedger:      true,
			GuardrailExempt: true,
			Hard:            true, // production trace.go sets Hard for status=hard regardless of kind
			SeedConfirmed:   true,
			HardReason:      "user_confirmed",
			LedgerRef:       fmt.Sprintf("lr-hg-guard-%02d", i),
			TraceKind:       TraceKindGuardrail,
		})
	}
	// Six genuine non-[界] hard rules, including high-frequency violation-promoted
	// extracted rules with no user confirmation.
	cands = append(cands,
		hfHardLedger("hg-real-ext-1", 4, 5, false),
		hfHardLedger("hg-real-ext-2", 2, 3, false),
		hfHardLedger("hg-real-ext-3", 0, 3, false),
		hfHardTagged("hg-real-conf-1", true, 0),
		hfHardTagged("hg-real-conf-2", true, 0),
		hfHardTagged("hg-real-tagged-1", false, 2),
	)

	// Predicate-level pin: a production-shape hard guardrail is NOT a protected
	// hard rule, while a violation-promoted extracted hard rule is.
	if core15ProtectedHard(cands[0]) {
		t.Fatal("a Hard=true [界] guardrail must not be classified as a protected hard rule")
	}
	if !core15ProtectedHard(hfHardLedger("hg-pred-ext", 1, 3, false)) {
		t.Fatal("a high-frequency extracted hard rule must be protected")
	}

	got := SelectCore15(cands)
	ids := hfIDSet(got)
	realHard := []string{
		"hg-real-ext-1", "hg-real-ext-2", "hg-real-ext-3",
		"hg-real-conf-1", "hg-real-conf-2", "hg-real-tagged-1",
	}
	selectedReal := 0
	for _, id := range realHard {
		if ids[id] {
			selectedReal++
		}
	}
	if selectedReal < Core15HardFloorSeats {
		t.Fatalf("only %d non-[界] hard rules selected, want >= %d; roster=%v",
			selectedReal, Core15HardFloorSeats, wp15CandidateIDs(got))
	}
	if len(got) > Core15MaxRules {
		t.Fatalf("roster count %d > %d", len(got), Core15MaxRules)
	}
	if b := Core15RuleBytes(got); b > Core15RuleBudgetBytes {
		t.Fatalf("rule bytes %d > %d", b, Core15RuleBudgetBytes)
	}
	// No double-tag pollution anywhere in the output.
	for _, c := range got {
		txt := strings.TrimSpace(c.Text)
		if strings.Contains(txt, HardTag) && strings.Contains(txt, GuardrailTag) {
			t.Errorf("double section tag on %s: %q", c.ID, txt)
		}
		if strings.HasPrefix(txt, HardTag) && strings.Contains(txt, GuardrailTag) {
			t.Errorf("[硬] prefix applied to a [界] line %s: %q", c.ID, txt)
		}
	}
	// Surviving hard guardrails keep only their [界] marker and were not re-tagged.
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("hg-hard-guard-%02d", i)
		if c, ok := hfCandidateByID(got, id); ok {
			txt := strings.TrimSpace(c.Text)
			if !strings.HasPrefix(txt, GuardrailTag) || strings.HasPrefix(txt, HardTag) {
				t.Errorf("hard guardrail %s retagged wrongly: %q", id, txt)
			}
		}
	}
}

// TestSelectCore15ByteCapInvariantKeepsPinned is a regression test: ten
// ~220-byte protected hard rules (~2.2 KB) plus one short non-Hard Pinned line
// exceed the 1600 B rule segment. Tiered tail trimming must restore the hard byte
// invariant without deleting the user pin (and must never "clip" a short head
// line as a no-op and break the cap).
func TestSelectCore15ByteCapInvariantKeepsPinned(t *testing.T) {
	cands := make([]Candidate, 0, 11)
	for i := 0; i < 10; i++ {
		body := fmt.Sprintf("Synthetic byte-budget protected hard rule %02d: ", i) + strings.Repeat("x", 180)
		cands = append(cands, Candidate{
			ID:             fmt.Sprintf("hb-hard-%02d", i),
			Text:           body,
			Kind:           "rules",
			Bucket:         BucketContract,
			Facet:          "interaction",
			Hard:           true,
			HardReason:     "violation_promoted",
			LedgerRef:      fmt.Sprintf("lr-hb-%02d", i),
			RecentViol14d:  5,
			ViolationCount: 8,
			TraceKind:      TraceKindLedgerRule,
		})
	}
	cands = append(cands, Candidate{
		ID: "hb-pin", Text: "Synthetic pinned non-hard rule: always keep this line.",
		Kind: "rules", Bucket: BucketHot, Facet: "interaction", Pinned: true, UserOwned: true,
	})

	got := SelectCore15(cands)
	if len(got) == 0 {
		t.Fatal("empty roster")
	}
	if b := Core15RuleBytes(got); b > Core15RuleBudgetBytes {
		t.Fatalf("rule segment bytes %d > hard cap %d (invariant broken); roster=%v",
			b, Core15RuleBudgetBytes, wp15CandidateIDs(got))
	}
	if b := Core15TotalBytes(got); b > Core15TotalBudgetBytes {
		t.Fatalf("total bytes %d > outer cap %d", b, Core15TotalBudgetBytes)
	}
	ids := hfIDSet(got)
	if !ids["hb-pin"] {
		t.Fatalf("user Pinned line was dropped by byte trimming; roster=%v", wp15CandidateIDs(got))
	}
	if !got[0].Pinned {
		t.Errorf("pinned line should remain first, got %+v", got[0])
	}
	if len(got) > Core15MaxRules {
		t.Fatalf("count %d > %d", len(got), Core15MaxRules)
	}
	// The input really was over budget and trimming removed lines (otherwise the
	// test would not exercise the tiered path).
	if Core15RuleBytes(cands) <= Core15RuleBudgetBytes {
		t.Fatalf("precondition: fixture should exceed %d bytes, got %d",
			Core15RuleBudgetBytes, Core15RuleBytes(cands))
	}
}
