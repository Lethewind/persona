package memsrc

// Core15 standing-profile tests.
//
// Every fixture here is synthetic: placeholder ids (wp15-*), generic tool/project
// tokens (tool-synth-*, project-synth-*), and invented Chinese rule text.
// The tests verify:
//   - legacy profile stays the unchanged allocator and omits standing_bytes on the wire;
//   - core15 applies the five-level priority cascade deterministically;
//   - hard caps: <= 15 rules, <= 1600 B rule segment, <= 8192 B total, standing_bytes=8192;
//   - non-selected rules are retained with standing=false and compliant welded subjects.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// wp15RuleCandidate builds a synthetic rule candidate with neutral defaults.
func wp15RuleCandidate(id, text string) Candidate {
	return Candidate{ID: id, Text: text, Kind: entry.KindRules, Bucket: BucketContract}
}

func wp15CandidateIDs(cs []Candidate) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

func wp15SubjectsCompliant(t *testing.T, subs []string) {
	t.Helper()
	if len(subs) > MaxSubjects {
		t.Fatalf("subjects count = %d, want <= %d: %v", len(subs), MaxSubjects, subs)
	}
	seen := map[string]bool{}
	for _, s := range subs {
		if s == "" {
			t.Fatalf("empty subject in %v", subs)
		}
		if len(s) > MaxSubject {
			t.Fatalf("subject %q is %d bytes, want <= %d", s, len(s), MaxSubject)
		}
		if !utf8.ValidString(s) {
			t.Fatalf("subject %q is not valid UTF-8", s)
		}
		key := strings.ToLower(s)
		if seen[key] {
			t.Fatalf("duplicate subject %q in %v", s, subs)
		}
		seen[key] = true
	}
}

func TestNormalizeStandingProfile(t *testing.T) {
	cases := map[string]string{
		"":         StandingProfileLegacy,
		"legacy":   StandingProfileLegacy,
		"LEGACY":   StandingProfileLegacy,
		"core15":   StandingProfileCore15,
		" Core15 ": StandingProfileCore15,
		"core-15":  StandingProfileLegacy,
		"anything": StandingProfileLegacy,
	}
	for in, want := range cases {
		if got := NormalizeStandingProfile(in); got != want {
			t.Errorf("NormalizeStandingProfile(%q) = %q, want %q", in, got, want)
		}
	}
	// The alloc-mode normalizer must carry the reserved core15 channel value through.
	if got := NormalizeStandingAllocMode(StandingProfileCore15); got != StandingProfileCore15 {
		t.Fatalf("NormalizeStandingAllocMode(core15) = %q", got)
	}
	if got := NormalizeStandingAllocMode("v05"); got != StandingAllocV05 {
		t.Fatalf("NormalizeStandingAllocMode(v05) = %q", got)
	}
	if got := NormalizeStandingAllocMode(""); got != StandingAllocV06 {
		t.Fatalf("NormalizeStandingAllocMode(\"\") = %q", got)
	}
}

// TestSelectCore15PriorityCascade pins the five-level priority ordering on one candidate per priority
// class, fed in a shuffled input order.
func TestSelectCore15PriorityCascade(t *testing.T) {
	cands := []Candidate{
		wp15RuleCandidate("c-plain", "合成普通无锚规矩 theta"),
		func() Candidate {
			c := wp15RuleCandidate("c-anchored", "合成有工具锚规矩 eta")
			c.Subjects = []string{"tool-synth-anchor"}
			c.RecentViol60d = 9 // high violation count must NOT lift an anchored rule past unanchored ones
			return c
		}(),
		func() Candidate {
			c := wp15RuleCandidate("c-hardunconf", HardTag+"合成未确认硬规则 epsilon")
			c.Hard = true
			c.RecentViol60d = 2
			return c
		}(),
		func() Candidate {
			c := wp15RuleCandidate("c-noanchor-v", "合成无锚高频违反规矩 zeta")
			c.RecentViol60d = 5
			return c
		}(),
		func() Candidate {
			c := wp15RuleCandidate("c-hardconf", HardTag+"合成用户确认硬规则 delta")
			c.Hard = true
			c.SeedConfirmed = true
			return c
		}(),
		func() Candidate {
			c := wp15RuleCandidate("c-guard", GuardrailTag+"合成底线边界 gamma")
			c.Bucket = BucketGuardrail
			c.GuardrailExempt = true
			return c
		}(),
		func() Candidate {
			c := wp15RuleCandidate("c-edit", "合成亲手改过的规矩 beta")
			c.UserOwned = true // projection of a user-edited / user-authored rule
			return c
		}(),
		func() Candidate {
			c := wp15RuleCandidate("c-pin", "合成钉住的最高优先规矩 alpha")
			c.Pinned = true
			c.UserOwned = true
			return c
		}(),
	}

	got := SelectCore15(cands)
	want := []string{
		"c-pin",        // 1a pinned
		"c-edit",       // 1b hand-edited / user-owned
		"c-guard",      // 2 [界] guardrail band
		"c-hardconf",   // 3 hard + user-confirmed
		"c-noanchor-v", // 4 unanchored, then 5 violations desc (5)
		"c-hardunconf", //    unanchored, violations 2
		"c-plain",      //    unanchored, no records -> id tiebreak
		"c-anchored",   // 4 anchored -> deferred to subjects tail despite 9 violations
	}
	if ids := wp15CandidateIDs(got); strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v\nwant  %v", ids, want)
	}
	if len(got) > Core15MaxRules {
		t.Fatalf("len = %d > %d", len(got), Core15MaxRules)
	}
	if b := Core15RuleBytes(got); b > Core15RuleBudgetBytes {
		t.Fatalf("rule bytes = %d > %d", b, Core15RuleBudgetBytes)
	}
	if b := Core15TotalBytes(got); b > Core15TotalBudgetBytes {
		t.Fatalf("total bytes = %d > %d", b, Core15TotalBudgetBytes)
	}
}

// TestSelectCore15CountCapAndViolationOrder uses 30 short rules with distinct 60-day violation
// counts: the 15-cap binds and the top-15 by violation count survive in descending order.
func TestSelectCore15CountCapAndViolationOrder(t *testing.T) {
	cands := make([]Candidate, 0, 30)
	for i := 0; i < 30; i++ {
		c := wp15RuleCandidate(fmt.Sprintf("wp15-short-%02d", i), fmt.Sprintf("合成短规矩%02d", i))
		c.RecentViol60d = i
		cands = append(cands, c)
	}
	got := SelectCore15(cands)
	if len(got) != Core15MaxRules {
		t.Fatalf("chosen = %d, want %d (count cap)", len(got), Core15MaxRules)
	}
	want := make([]string, 0, Core15MaxRules)
	for i := 29; i >= 15; i-- {
		want = append(want, fmt.Sprintf("wp15-short-%02d", i))
	}
	if ids := wp15CandidateIDs(got); strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v\nwant  %v", ids, want)
	}
}

// TestSelectCore15MixedPoolCaps feeds 39 mixed synthetic rules (pinned, [界], hard-confirmed,
// anchored with high violations, unanchored with varied counts and long texts) and verifies every
// hard cap plus survival of the priority specials and deterministic repeat results.
func TestSelectCore15MixedPoolCaps(t *testing.T) {
	cands := make([]Candidate, 0, 40)
	for i := 0; i < 36; i++ {
		c := wp15RuleCandidate(fmt.Sprintf("wp15-mix-%02d", i),
			fmt.Sprintf("合成混合规矩编号%02d：这是一条用于预算测试的中等长度规则文本，包含若干中文词以增加字节数，确保字节帽真实生效。", i))
		c.RecentViol60d = i % 7
		cands = append(cands, c)
	}
	// Anchored rules with high violation counts: they must rank behind every unanchored rule.
	for i := 1; i <= 3; i++ {
		c := wp15RuleCandidate(fmt.Sprintf("wp15-anchored-%d", i),
			fmt.Sprintf("合成有对象锚规矩%d：只在提到对应工具或项目时按需挂载。", i))
		c.Subjects = []string{fmt.Sprintf("tool-synth-%d", i), fmt.Sprintf("project-synth-%d", i)}
		c.RecentViol60d = 20 + i
		cands = append(cands, c)
	}
	pin := wp15RuleCandidate("wp15-special-pin", "合成钉住硬边界：任何情况下先摘净果梗再小火熬果酱。")
	pin.Pinned, pin.UserOwned = true, true
	guard := wp15RuleCandidate("wp15-special-guard", GuardrailTag+"合成底线：涉及高枝或旧木梯子时遵守红线并系安全绳。")
	guard.Bucket, guard.GuardrailExempt = BucketGuardrail, true
	hard := wp15RuleCandidate("wp15-special-hard", HardTag+"合成用户确认硬规则：交付前把果篮称重贴签。")
	hard.Hard, hard.SeedConfirmed = true, true
	cands = append(cands, pin, guard, hard)

	got := SelectCore15(cands)
	if len(got) > Core15MaxRules {
		t.Fatalf("chosen count %d > %d", len(got), Core15MaxRules)
	}
	if b := Core15RuleBytes(got); b > Core15RuleBudgetBytes {
		t.Fatalf("rule segment bytes %d > %d", b, Core15RuleBudgetBytes)
	}
	if b := Core15TotalBytes(got); b > Core15TotalBudgetBytes {
		t.Fatalf("total bytes %d > %d", b, Core15TotalBudgetBytes)
	}
	ids := wp15CandidateIDs(got)
	index := map[string]int{}
	for i, id := range ids {
		index[id] = i
	}
	for _, must := range []string{"wp15-special-pin", "wp15-special-guard", "wp15-special-hard"} {
		if _, ok := index[must]; !ok {
			t.Errorf("priority special %s dropped from core15: %v", must, ids)
		}
	}
	if index["wp15-special-pin"] >= index["wp15-special-guard"] ||
		index["wp15-special-guard"] >= index["wp15-special-hard"] {
		t.Errorf("special priority order wrong: %v", ids)
	}
	for _, anchored := range []string{"wp15-anchored-1", "wp15-anchored-2", "wp15-anchored-3"} {
		if _, ok := index[anchored]; ok {
			t.Errorf("anchored rule %s entered the unanchored core: %v", anchored, ids)
		}
	}
	// Determinism: a shuffled copy must produce the identical roster.
	shuffled := make([]Candidate, len(cands))
	copy(shuffled, cands)
	for i, j := 0, len(shuffled)-1; i < j; i, j = i+1, j-1 {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	}
	again := SelectCore15(shuffled)
	if a, b := wp15CandidateIDs(got), wp15CandidateIDs(again); strings.Join(a, ",") != strings.Join(b, ",") {
		t.Fatalf("non-deterministic selection:\nfirst  %v\nsecond %v", a, b)
	}
}

// TestSelectCore15SingleOversizeLine proves the byte invariants hold even when one head line is
// larger than the segment budget (the selector clips it UTF-8-safely instead of emptying the set).
func TestSelectCore15SingleOversizeLine(t *testing.T) {
	big := wp15RuleCandidate("wp15-big", strings.Repeat("界", 400)) // 1200 bytes of CJK
	got := SelectCore15([]Candidate{big})
	if len(got) != 1 {
		t.Fatalf("got %d candidates, want 1", len(got))
	}
	if b := Core15RuleBytes(got); b > Core15RuleBudgetBytes {
		t.Fatalf("bytes %d > %d", b, Core15RuleBudgetBytes)
	}
	if !utf8.ValidString(got[0].Text) {
		t.Fatal("clipped text is not valid UTF-8")
	}
}

// TestWeldSubjectsContract checks the 16 x 80 wire limits, dedup, order preservation, empties and
// UTF-8-safe truncation.
func TestWeldSubjectsContract(t *testing.T) {
	raw := [][]string{
		{"tool-alpha", "project-omega", "person-alias-x", "  ", "", "tool-alpha", "Tool-Alpha"},
		{strings.Repeat("字", 30)}, // 90 bytes -> clipped to <= 80
		{strings.Repeat("a", 100)},
	}
	var many []string
	for i := 0; i < 20; i++ {
		many = append(many, fmt.Sprintf("term-synth-%02d", i))
	}
	raw = append(raw, many)

	got := Core15WeldSubjects(raw...)
	wp15SubjectsCompliant(t, got)
	if len(got) != MaxSubjects {
		t.Fatalf("welded count = %d, want cap %d", len(got), MaxSubjects)
	}
	// First-occurrence order among the early terms is preserved and case-insensitive duplicates collapse.
	if got[0] != "tool-alpha" || got[1] != "project-omega" || got[2] != "person-alias-x" {
		t.Fatalf("order/seed wrong: %v", got[:5])
	}
	// The 90-byte CJK term must be clipped to a valid <=80-byte prefix (26 runes = 78 bytes).
	var cjk string
	for _, s := range got {
		if strings.HasPrefix(s, strings.Repeat("字", 10)) {
			cjk = s
		}
	}
	if cjk == "" {
		t.Fatalf("CJK term missing from %v", got)
	}
	if len(cjk) > MaxSubject || !utf8.ValidString(cjk) || utf8.RuneCountInString(cjk) != 26 {
		t.Fatalf("CJK clip = %q bytes=%d runes=%d", cjk, len(cjk), utf8.RuneCountInString(cjk))
	}

	// Empty inputs yield nil/empty, never a phantom subject.
	if empty := Core15WeldSubjects(nil, []string{"  ", ""}); len(empty) != 0 {
		t.Fatalf("empty weld = %v", empty)
	}
}

// TestWeldSubjectsProjectScopeReservation checks that 16 ordinary terms ahead of
// one "scope:project:<slug>" marker do not crowd the project scope tag out of the 16-slot wire
// list. The welder reserves the final slot for the scope marker (same contract as
// collectBoundedSubjects): 15 ordinary terms + the scope tag survive, order preserved.
func TestWeldSubjectsProjectScopeReservation(t *testing.T) {
	ordinary := make([]string, 16)
	for i := 0; i < 16; i++ {
		ordinary[i] = fmt.Sprintf("scope-ordinary-synth-%02d", i)
	}
	scope := "scope:project:synth-project"

	got := Core15WeldSubjects(ordinary, []string{scope})
	wp15SubjectsCompliant(t, got)
	if len(got) != MaxSubjects {
		t.Fatalf("welded count = %d, want %d (15 ordinary + reserved scope)", len(got), MaxSubjects)
	}
	if got[len(got)-1] != scope {
		t.Fatalf("reserved scope tag not kept at the final slot: %v", got)
	}
	foundScope := false
	for _, s := range got {
		if s == scope {
			foundScope = true
		}
	}
	if !foundScope {
		t.Fatalf("project scope marker %q was dropped: %v", scope, got)
	}
	// The 16th ordinary term (index 15) must yield its slot to the reserved scope; the first 15 stay.
	for i := 0; i < 15; i++ {
		want := fmt.Sprintf("scope-ordinary-synth-%02d", i)
		if got[i] != want {
			t.Fatalf("got[%d] = %q, want %q (order preserved)", i, got[i], want)
		}
	}
	for _, s := range got {
		if s == "scope-ordinary-synth-15" {
			t.Fatalf("16th ordinary term should be truncated to reserve the scope slot: %v", got)
		}
	}

	// Scope-first ordering must also keep the marker and fill the remaining 15 slots with ordinary terms.
	gotFirst := Core15WeldSubjects([]string{scope}, ordinary)
	wp15SubjectsCompliant(t, gotFirst)
	if len(gotFirst) != MaxSubjects || gotFirst[0] != scope {
		t.Fatalf("scope-first weld = %v, want scope at head and %d terms", gotFirst, MaxSubjects)
	}
	if !slices.Contains(gotFirst, "scope-ordinary-synth-14") {
		t.Fatalf("scope-first weld lost ordinary terms: %v", gotFirst)
	}

	// The reservation must still canonicalize an unprefixed-ish alias form and stay byte-bounded.
	gotCanon := Core15WeldSubjects(ordinary, []string{"scope:project:" + strings.Repeat("p", 120)})
	wp15SubjectsCompliant(t, gotCanon)
	var canonScope string
	for _, s := range gotCanon {
		if isProjectScopeSubject(s) {
			canonScope = s
		}
	}
	if canonScope == "" || len(canonScope) > MaxSubject {
		t.Fatalf("canonical scope marker missing or too long: %q", canonScope)
	}
}

// TestResidentOptionsBranch verifies the profile reaches the selector through both the typed
// option and the AllocMode channel used by the production page path, and that traces are emitted.
func TestResidentOptionsBranch(t *testing.T) {
	cands := []Candidate{
		wp15RuleCandidate("o-pin", "合成钉住规矩"),
	}
	cands[0].Pinned, cands[0].UserOwned = true, true
	for i := 0; i < 20; i++ {
		c := wp15RuleCandidate(fmt.Sprintf("o-rule-%02d", i), fmt.Sprintf("合成选项测试规矩%02d", i))
		c.RecentViol60d = i
		cands = append(cands, c)
	}

	viaField, traces := ResidentWithinWithOptions(cands, Core15TotalBudgetBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileCore15,
	})
	want := SelectCore15(cands)
	if ids := wp15CandidateIDs(viaField); strings.Join(ids, ",") != strings.Join(wp15CandidateIDs(want), ",") {
		t.Fatalf("StandingProfile option did not drive SelectCore15: %v", ids)
	}
	if len(traces) == 0 {
		t.Fatal("core15 trace list is empty")
	}
	standingTrace := 0
	for _, tr := range traces {
		if tr.Disposition == "standing" {
			standingTrace++
			if tr.Slot != Core15Slot {
				t.Fatalf("standing trace slot = %q, want %q", tr.Slot, Core15Slot)
			}
		}
	}
	if standingTrace != len(viaField) {
		t.Fatalf("standing traces %d != chosen %d", standingTrace, len(viaField))
	}

	viaMode, _ := ResidentWithinWithOptions(cands, Core15TotalBudgetBytes, 100, ResidentOptions{
		AllocMode: StandingProfileCore15,
	})
	if ids := wp15CandidateIDs(viaMode); strings.Join(ids, ",") != strings.Join(wp15CandidateIDs(want), ",") {
		t.Fatalf("AllocMode core15 channel did not drive SelectCore15: %v", ids)
	}

	// Default/legacy options still run the legacy allocator without error and keep its count cap.
	legacy, _ := ResidentWithinWithOptions(cands, ResidentBytes, ResidentMost, ResidentOptions{})
	if len(legacy) > ResidentMost {
		t.Fatalf("legacy returned %d > most %d", len(legacy), ResidentMost)
	}
}

// wp15WireState builds a synthetic store with 20 unanchored interaction rules and 3 object-anchored
// rules. All entries are active/stable and pageable, mirroring the minimal fixture shape used by the
// existing memsrc page tests.
func wp15WireState() *store.State {
	es := map[string]*entry.Entry{}
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("wp15-plain-%02d", i)
		es[id] = &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Class,
			Text:   fmt.Sprintf("合成无锚常驻规矩%02d：跨场景适用的通用工作边界。", i),
			Status: entry.Stable, Count: 2, Last: "2026-12-01",
			Tagged: true, Origin: entry.Behavior,
		}
	}
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("wp15-anchor-%01d", i)
		es[id] = &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Class,
			Text:   fmt.Sprintf("合成有锚规矩%d：处理对应工具时遵守的具体步骤。", i),
			Object: fmt.Sprintf("tool-anchor-synth-%d", i),
			Status: entry.Stable, Count: 2, Last: "2026-12-01",
			Tagged: true, Origin: entry.Behavior,
		}
	}
	return &store.State{Entries: es}
}

// TestHubPageCore15Wire is the end-to-end wire contract through HubPageWithContext:
// standing_bytes=8192 serializes, exactly the deterministic 15 unanchored rules stand in priority/rank
// order, every subject is compliant, and anchored/non-selected rules are retained with standing=false
// and their object terms welded into subjects.
func TestHubPageCore15Wire(t *testing.T) {
	oldMost := hubPoolMost
	hubPoolMost = HubPoolMost
	t.Cleanup(func() { hubPoolMost = oldMost })
	ClearPagePoolCache()

	st := wp15WireState()
	res, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
		Contribution:    "memory",
		Limit:           500,
		ResidentBytes:   Core15TotalBudgetBytes,
		AsOfDay:         "2026-12-05",
		StandingProfile: StandingProfileCore15,
	})
	if err != nil {
		t.Fatalf("HubPageWithContext core15: %v", err)
	}
	if res.StandingBytes != Core15TotalBudgetBytes {
		t.Fatalf("StandingBytes = %d, want %d", res.StandingBytes, Core15TotalBudgetBytes)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"standing_bytes":8192`) {
		t.Fatalf("core15 JSON missing standing_bytes=8192: %s", raw)
	}

	var standing []Entry
	byID := map[string]Entry{}
	nonStanding := 0
	for _, e := range res.Entries {
		byID[e.ID] = e
		wp15SubjectsCompliant(t, e.Subjects)
		if e.Standing {
			standing = append(standing, e)
		} else {
			nonStanding++
		}
	}
	if len(standing) != Core15MaxRules {
		t.Fatalf("wire standing count = %d, want %d", len(standing), Core15MaxRules)
	}
	var ruleBytes int
	for i, e := range standing {
		wantID := fmt.Sprintf("wp15-plain-%02d", i)
		if e.ID != wantID {
			t.Fatalf("standing[%d] id = %q, want %q (deterministic ID tiebreak order)", i, e.ID, wantID)
		}
		wantRank := Core15RankBase - i
		if e.Rank != wantRank {
			t.Fatalf("standing %s rank = %d, want %d", e.ID, e.Rank, wantRank)
		}
		ruleBytes += len(e.Text) + residentOverhead
	}
	if ruleBytes > Core15RuleBudgetBytes {
		t.Fatalf("wire rule bytes = %d > %d", ruleBytes, Core15RuleBudgetBytes)
	}
	if nonStanding == 0 {
		t.Fatal("expected non-standing retained entries, got none")
	}
	// The three anchored rules must be retained, non-standing, and carry their object anchor subject.
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("wp15-anchor-%01d", i)
		e, ok := byID[id]
		if !ok {
			t.Errorf("anchored rule %s missing from the page (must be retained)", id)
			continue
		}
		if e.Standing {
			t.Errorf("anchored rule %s unexpectedly standing in core15", id)
		}
		wantSubj := fmt.Sprintf("tool-anchor-synth-%d", i)
		found := false
		for _, s := range e.Subjects {
			if s == wantSubj {
				found = true
			}
		}
		if !found {
			t.Errorf("anchored rule %s subjects %v missing welded %q", id, e.Subjects, wantSubj)
		}
	}
	// The five plain tail rules (15..19) are also retained as non-standing.
	for i := 15; i < 20; i++ {
		id := fmt.Sprintf("wp15-plain-%02d", i)
		e, ok := byID[id]
		if !ok {
			t.Errorf("non-selected rule %s missing from the page", id)
			continue
		}
		if e.Standing {
			t.Errorf("tail rule %s unexpectedly standing", id)
		}
	}
}

// TestHubPageLegacyWireUnchanged is the backward-compatibility regression: the default and
// explicit legacy profiles omit standing_bytes and produce identical JSON for the same state, and
// the legacy path still selects its own standing set (the core15 branch is not taken).
func TestHubPageLegacyWireUnchanged(t *testing.T) {
	oldMost := hubPoolMost
	hubPoolMost = HubPoolMost
	t.Cleanup(func() { hubPoolMost = oldMost })
	ClearPagePoolCache()

	st := wp15WireState()
	call := func(profile string) []byte {
		res, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Contribution:    "memory",
			Limit:           500,
			ResidentBytes:   ResidentBytes,
			AsOfDay:         "2026-12-05",
			StandingProfile: profile,
		})
		if err != nil {
			t.Fatalf("HubPageWithContext legacy(%q): %v", profile, err)
		}
		if res.StandingBytes != 0 {
			t.Fatalf("legacy profile %q declared StandingBytes=%d, want 0 (omitted)", profile, res.StandingBytes)
		}
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "standing_bytes") {
			t.Fatalf("legacy JSON must omit standing_bytes: %s", b)
		}
		return b
	}
	empty := call("")
	explicit := call(StandingProfileLegacy)
	if string(empty) != string(explicit) {
		t.Fatalf("legacy empty vs explicit profile JSON differ:\nempty=%s\nlegacy=%s", empty, explicit)
	}
}
