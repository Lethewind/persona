package ledger

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures below are synthetic, neutral English examples with zero personal data.

const v07RuleText = "Always verify cider gravity readings before bottling"

func v07Ev(day, src, ref, quote string) entry.Evidence {
	ev := entry.Evidence{Source: src, Ref: ref, Day: day, Role: "user", Quote: quote}
	if src == entry.SrcAgent {
		ev.SessionClass = entry.SessionDirectHuman
	}
	return ev
}

// v07Fixture: an abstract node over two classes. Class A (worded like the rule) has two member actions; class B is
// about something else. The abstract carries a line of its own that must never be inherited.
func v07Fixture() *store.State {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	add := func(e *entry.Entry) {
		if e.Facet == "" {
			e.Facet = entry.Interaction
		}
		e.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
		st.Entries[e.ID] = e
	}
	add(&entry.Entry{ID: "i-act-1", Grain: entry.Action, Type: "correction", Text: "Verify the hydrometer log before the bottling",
		Evidence: []entry.Evidence{
			v07Ev("2026-11-02", entry.SrcAssistant, "chats/persona-1", "check the gravity first"),
			v07Ev("2026-11-02", entry.SrcAssistant, "chats/persona-1", "check the gravity first, again"), // same (day, ref)
			v07Ev("2026-11-10", entry.SrcAsk, "asks/card-1", "verify gravity before you bottle"),
			{Source: entry.SrcAgent, Ref: "agents/job-1", Day: "2026-11-20", Role: "user", Authority: entry.AuthAutomatedDispatch,
				SessionClass: entry.SessionDispatchedTask, Quote: "dispatched instruction"},
		}})
	add(&entry.Entry{ID: "i-act-2", Grain: entry.Action, Type: "correction", Text: "Verify sugar before calling done",
		Evidence: []entry.Evidence{v07Ev("2026-11-17", entry.SrcAgent, "agents/sess-1", "gravity first please")}})
	add(&entry.Entry{ID: "i-cls-a", Grain: entry.Class, Type: "correction", Text: v07RuleText,
		Members:  []string{"i-act-1", "i-act-2"},
		Evidence: []entry.Evidence{v07Ev("2026-11-02", entry.SrcAssistant, "chats/persona-1", "check the gravity first")}})
	add(&entry.Entry{ID: "i-cls-b", Grain: entry.Class, Text: "Prefer small herb bundles with three stems",
		Evidence: []entry.Evidence{v07Ev("2026-11-03", entry.SrcChat, "chat/room-1", "smaller bundles")}})
	add(&entry.Entry{ID: "i-abs", Grain: entry.Abstract, Text: "Verification habits", Members: []string{"i-cls-a", "i-cls-b"},
		Evidence: []entry.Evidence{v07Ev("2026-11-24", entry.SrcAssistant, "chats/persona-9", "abstract-only line")}})
	return st
}

func v07Rule(id string, bound, evidence []string) *LedgerRule {
	return &LedgerRule{ID: id, Kind: KindRule, Scope: "global", Origin: OriginOverviewSynth, Status: StatusProposed,
		Text: v07RuleText, PermissionPolarity: PermissionRestrictOrVerify, BoundClasses: bound, EvidenceIDs: evidence}
}

func TestCollectRuleProvenanceV07_SameSourceDedupAndExclusions(t *testing.T) {
	st := v07Fixture()
	p := CollectRuleProvenanceV07(v07Rule("lr-a", []string{"i-cls-a"}, nil), st)
	if want := []string{"2026-11-02", "2026-11-10", "2026-11-17"}; !slices.Equal(p.Days, want) {
		t.Fatalf("days = %v, want %v (dedup by (day, ref), automated_dispatch excluded)", p.Days, want)
	}
	if len(p.UserWeeks) != 3 || p.Quotes != 3 || len(p.Events) != 3 {
		t.Fatalf("weeks %v quotes %d events %d: every count must come from the same 3 events", p.UserWeeks, p.Quotes, len(p.Events))
	}
	if want := []string{entry.SceneAssistantChat, entry.SceneDecisionCard, entry.SceneHumanSession}; !slices.Equal(p.SceneTypes, want) {
		t.Fatalf("scene types = %v, want %v", p.SceneTypes, want)
	}
	if n := AuditProvenanceV07(p); n != 0 {
		t.Fatalf("audit violations = %d, want 0", n)
	}
	broken := p
	broken.Quotes++
	broken.Days = append(slices.Clone(broken.Days), "2026-11-30")
	if AuditProvenanceV07(broken) == 0 {
		t.Fatal("audit must flag a day without an event and a quote count that is not the event count")
	}
}

func TestCollectRuleProvenanceV07_AbstractNeverInherited(t *testing.T) {
	st := v07Fixture()
	p := CollectRuleProvenanceV07(v07Rule("lr-abs", nil, []string{"i-abs"}), st)
	if p.Quotes != 0 || len(p.Days) != 0 || !slices.Equal(p.AbstractRefs, []string{"i-abs"}) {
		t.Fatalf("abstract root must contribute nothing and be reported: %+v", p)
	}
	s := NewState()
	r := v07Rule("lr-abs", nil, []string{"i-abs"})
	s.Rules[r.ID] = r
	if ok, _, why := s.MeetsSchemeA(r, st, "2026-11-30"); ok || why != "no_non_s6_user_quote" {
		t.Fatalf("a synth rule resting on an abstract only must fail the automatic standing promotion gate, got ok=%t why=%q", ok, why)
	}
}

func TestMeetsSchemeAV07_PassesOnBoundClassAndKeepsStrictMethod(t *testing.T) {
	st := v07Fixture()
	s := NewState()
	r := v07Rule("lr-a", []string{"i-cls-a"}, nil)
	s.Rules[r.ID] = r
	ok, basis, why := s.MeetsSchemeA(r, st, "2026-11-30")
	if !ok {
		t.Fatalf("3 weeks / 3 scenes / 3 lines must pass, blocked by %q", why)
	}
	if basis.ISOWeeks != 3 || len(basis.SceneTypes) != 3 || basis.Method != PromotionMethod1107Strict {
		t.Fatalf("basis = %+v", basis)
	}
	// Without the state the stored basis decides.
	r.PromotionBasis = basis
	if ok, _, why := s.MeetsSchemeAV07(r, nil, "2026-11-30"); !ok {
		t.Fatalf("stored basis must decide without state, blocked by %q", why)
	}
	// Unknown permission polarity still blocks (safety gates come first).
	r.PermissionPolarity = ""
	r.Text = "Use the shared calendar"
	if ok, _, _ := s.MeetsSchemeA(r, st, "2026-11-30"); ok {
		t.Fatal("unknown polarity must block auto standing")
	}
}

func TestBindClasses_PerClassScoreCapAndOverReference(t *testing.T) {
	st := v07Fixture()
	b := BindClasses(st, v07RuleText, []string{"i-abs"}, DefaultClassThresholds(), nil)
	if !slices.Equal(b.Bound, []string{"i-cls-a"}) {
		t.Fatalf("bound = %v, want only the class worded like the rule", b.Bound)
	}
	// Over-referenced class: already serving MaxRulesPerClass rules.
	b = BindClasses(st, v07RuleText, []string{"i-abs"}, DefaultClassThresholds(), map[string]int{"i-cls-a": MaxRulesPerClass})
	if len(b.Bound) != 0 || !slices.Contains(b.Review, "class_over_referenced:i-cls-a") || !slices.Contains(b.Review, "no_class_passed") {
		t.Fatalf("over-referenced class must go to review: %+v", b)
	}
	// Cap: six passing classes, at most four bound.
	abs := &entry.Entry{ID: "i-abs-wide", Grain: entry.Abstract}
	for i := range 6 {
		id := "i-cls-w" + string(rune('0'+i))
		st.Entries[id] = &entry.Entry{ID: id, Grain: entry.Class, Text: v07RuleText}
		abs.Members = append(abs.Members, id)
	}
	st.Entries[abs.ID] = abs
	b = BindClasses(st, v07RuleText, []string{abs.ID}, DefaultClassThresholds(), nil)
	if len(b.Bound) != MaxBoundClasses || len(b.Overflow) != 2 {
		t.Fatalf("bound %v overflow %v, want %d and 2", b.Bound, b.Overflow, MaxBoundClasses)
	}
	if th := DefaultClassThresholds(); !th.Boundary(th.Jaccard+0.01, 0) || th.Boundary(0.9, 0.9) {
		t.Fatal("boundary must flag scores within the margin only")
	}
}

func TestRebindAbstractRules_DropsAbstractAndBindsClasses(t *testing.T) {
	st := v07Fixture()
	s := NewState()
	r := &LedgerRule{ID: "lr-old", Kind: KindRule, Scope: "global", Origin: OriginExtracted, Status: StatusActive,
		Text: v07RuleText, EvidenceIDs: []string{"i-abs", "i-act-2"}}
	s.Rules[r.ID] = r
	res := s.RebindAbstractRules(st, DefaultClassThresholds())
	if len(res) != 1 || res[0].RuleID != "lr-old" {
		t.Fatalf("rebind results = %+v", res)
	}
	if !slices.Equal(r.EvidenceIDs, []string{"i-act-2"}) || !slices.Equal(r.BoundClasses, []string{"i-cls-a"}) {
		t.Fatalf("evidence %v bound %v", r.EvidenceIDs, r.BoundClasses)
	}
	if len(AbstractBoundIDs(r, st)) != 0 || !UsesV07Provenance(r) {
		t.Fatal("a re-bound rule rests on no abstract and is judged on same-source provenance")
	}
	if again := s.RebindAbstractRules(st, DefaultClassThresholds()); len(again) != 0 {
		t.Fatalf("second rebind must be a no-op, got %+v", again)
	}
	if use := s.ClassUse(); use["i-cls-a"] != 1 {
		t.Fatalf("class use = %v", use)
	}
}

func TestViolationRouteV07_DedupByQuoteAndWindow(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["i-corr"] = &entry.Entry{ID: "i-corr", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
		Text: "Do not skip the gravity step", Evidence: []entry.Evidence{
			v07Ev("2026-08-01", entry.SrcAssistant, "chats/persona-1", "you skipped the gravity"), // outside 60 days
			v07Ev("2026-11-03", entry.SrcAssistant, "chats/persona-2", "you skipped the gravity"),
			v07Ev("2026-11-03", entry.SrcAsk, "asks/card-2", "you skipped the gravity"), // same day, same words
			v07Ev("2026-11-12", entry.SrcAssistant, "chats/persona-3", "gravity missing again"),
			v07Ev("2026-11-25", entry.SrcAssistant, "chats/persona-4", "still no gravity"),
		}}
	events, days, pass := ViolationRouteV07(st, []string{"i-corr"}, "2026-11-30")
	if len(events) != 4 || days != 3 || !pass {
		t.Fatalf("events %d days %d pass %t, want 4 / 3 / true", len(events), days, pass)
	}
	if _, days, pass := ViolationRouteV07(st, []string{"i-corr"}, "2026-11-20"); days != 2 || pass {
		t.Fatalf("as of an earlier day later lines never count: days %d pass %t", days, pass)
	}
}

func TestEntityVersions_AppendIdempotentTornTailAndAsOf(t *testing.T) {
	dir := t.TempDir()
	st := v07Fixture()
	r := v07Rule("lr-a", []string{"i-cls-a"}, nil)
	v1 := VersionOfRule(r, st, "2026-11-10", "test")
	if v1.ValidFrom != "2026-11-10" || v1.ProvSnapshot.ISOWeeks != 3 || !strings.HasPrefix(v1.VersionID, "ev-") {
		t.Fatalf("v1 = %+v", v1)
	}
	if n, err := AppendVersions(dir, []EntityVersion{v1, v1}); err != nil || n != 1 {
		t.Fatalf("append = %d, %v", n, err)
	}
	if n, err := AppendVersions(dir, []EntityVersion{v1}); err != nil || n != 0 {
		t.Fatalf("second append = %d, %v (must be a no-op)", n, err)
	}
	// A crashed append left a torn line: loading skips it and the next append cuts it.
	path := filepath.Join(dir, VersionsFile)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"version_id":"ev-torn","entity_ki`)
	f.Close()
	if vs, err := LoadVersions(dir); err != nil || len(vs) != 1 {
		t.Fatalf("load with torn tail = %d, %v", len(vs), err)
	}
	r2 := *r
	r2.Status = StatusActive
	v2 := VersionOfRule(&r2, st, "2026-11-20", "test")
	if n, err := AppendVersions(dir, []EntityVersion{v2}); err != nil || n != 1 {
		t.Fatalf("append after torn tail = %d, %v", n, err)
	}
	vs, err := LoadVersions(dir)
	if err != nil || len(vs) != 2 {
		t.Fatalf("load = %d, %v", len(vs), err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", fi.Mode().Perm())
	}
	key := EntityLedgerRule + "|lr-a"
	for _, c := range []struct {
		day, want string
	}{{"2026-11-10", ""}, {"2026-11-11", "proposed"}, {"2026-11-20", "proposed"}, {"2026-11-21", "active"}} {
		got := VersionsAsOf(vs, c.day)[key].Status
		if got != c.want {
			t.Fatalf("as of %s: status %q, want %q (valid_from < D slicing)", c.day, got, c.want)
		}
	}
}

func TestViolationRouteV07AndClassLeaf_IgnoreRejectedFieldAlone(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["i-act-rej-only"] = &entry.Entry{
		ID:       "i-act-rej-only",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Type:     "rule",
		Status:   entry.Stable,
		Text:     "Always stir jam slowly before jarring",
		Rejected: "boil jam uncovered at high heat",
		Evidence: []entry.Evidence{
			v07Ev("2026-11-03", entry.SrcAssistant, "chats/kitchen-1", "stir jam slowly before jarring"),
			v07Ev("2026-11-12", entry.SrcAssistant, "chats/kitchen-2", "keep stirring slowly before filling jars"),
			v07Ev("2026-11-25", entry.SrcAssistant, "chats/kitchen-3", "slow stir before jarring every batch"),
		},
	}
	st.Entries["i-act-corr"] = &entry.Entry{
		ID:     "i-act-corr",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "correction",
		Status: entry.Stable,
		Text:   "Always skim foam off simmering plum jam",
		Evidence: []entry.Evidence{
			v07Ev("2026-11-15", entry.SrcAssistant, "chats/kitchen-4", "you forgot to skim the foam"),
		},
	}
	st.Entries["i-cls-rej"] = &entry.Entry{
		ID:      "i-cls-rej",
		Facet:   entry.Interaction,
		Grain:   entry.Class,
		Type:    "rule",
		Status:  entry.Stable,
		Text:    "Jam simmering habits",
		Members: []string{"i-act-rej-only", "i-act-corr"},
	}

	if events, days, pass := ViolationRouteV07(st, []string{"i-act-rej-only"}, "2026-11-30"); len(events) != 0 || days != 0 || pass {
		t.Fatalf("non-correction entry with Rejected counted in ViolationRouteV07: events=%d days=%d pass=%t", len(events), days, pass)
	}
	if events, days, _ := ViolationRouteV07(st, []string{"i-act-corr"}, "2026-11-30"); len(events) != 1 || days != 1 {
		t.Fatalf("explicit correction entry missed in ViolationRouteV07: events=%d days=%d", len(events), days)
	}

	seenCorr := map[string]bool{}
	visitClassMemberLeaves(st, st.Entries["i-cls-rej"], func(q classLeafQuote) bool {
		if q.IsCorr {
			seenCorr[q.LeafID] = true
		}
		return true
	})
	if seenCorr["i-act-rej-only"] {
		t.Fatal("hot class leaf with non-correction Type and Rejected field marked IsCorr=true")
	}
	if !seenCorr["i-act-corr"] {
		t.Fatal("hot class leaf with Type=correction must remain IsCorr=true")
	}
}
