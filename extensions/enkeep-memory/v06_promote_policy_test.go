package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures are synthetic, neutral English examples with zero personal data.

const (
	pr7SchemeAText = "Verify jar labels before stocking pantry shelves"
	pr7HotText     = "Never call a jam batch set before checking the cold saucer"
	pr7LegacyText  = "Prefer short garden rows over long winding flower beds"
)

func pr7Ev(day, src, ref string, auth entry.SpeakerAuthority) entry.Evidence {
	return entry.Evidence{Source: src, Ref: ref, Day: day, Who: entry.WhoSelf, Role: "user", Authority: auth, Quote: "synthetic quote " + day}
}

// pr7Fixture holds three rules: a multi-week strict promotion written by migrate-v06 -promote active (three ISO weeks, two
// scene types, user quotes), a Day-1 user correction eligible for the Band 0 hot slot, and a legacy evidence_auto
// rule that fails multi-week qualification (one week) and must stay out of permanent standing under every policy.
func pr7Fixture() (*store.State, *ledger.State) {
	st := &store.State{
		ActiveDays: []string{"2026-10-05", "2026-10-14", "2026-10-22", "2026-10-25", "2026-10-27"},
		Entries: map[string]*entry.Entry{
			"i-sa": {
				ID: "i-sa", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
				Type: "rule", Text: "Synthetic backing note alpha", Count: 3, First: "2026-10-05", Last: "2026-10-22",
				Evidence: []entry.Evidence{
					pr7Ev("2026-10-05", entry.SrcAssistant, "chats/persona-1", entry.AuthDirectSelfStatement),
					pr7Ev("2026-10-14", entry.SrcAsk, "asks/card-1", entry.AuthDirectSelfStatement),
					pr7Ev("2026-10-22", entry.SrcAssistant, "chats/persona-2", entry.AuthDirectSelfStatement),
				},
			},
			"i-hot": {
				ID: "i-hot", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Candidate, Origin: entry.Behavior,
				Type: "correction", Text: "Synthetic backing note beta", Count: 1, First: "2026-10-25", Last: "2026-10-25",
				Evidence: []entry.Evidence{pr7Ev("2026-10-25", entry.SrcAssistant, "chats/persona-3", entry.AuthDirectSelfCorrection)},
			},
			"i-legacy": {
				ID: "i-legacy", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
				Type: "rule", Text: "Synthetic backing note gamma", Count: 2, First: "2026-10-12", Last: "2026-10-13",
				Evidence: []entry.Evidence{
					pr7Ev("2026-10-12", entry.SrcAssistant, "chats/persona-4", entry.AuthDirectSelfStatement),
					pr7Ev("2026-10-13", entry.SrcAssistant, "chats/persona-4", entry.AuthDirectSelfStatement),
				},
			},
		},
	}
	ls := ledger.NewState()
	ls.Rules["lr-scheme-a"] = &ledger.LedgerRule{
		ID: "lr-scheme-a", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: pr7SchemeAText, Status: ledger.StatusActive, Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto",
		EvidenceIDs: []string{"i-sa"}, EvidenceCount: 3, DistinctDays: []string{"2026-10-05", "2026-10-14", "2026-10-22"},
		HydratedDays:       []string{"2026-10-05", "2026-10-14", "2026-10-22"},
		HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
		PromotionBasis: &ledger.PromotionBasis{
			ISOWeeks: 3, SceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
			QuoteIDs: []string{"i-sa"}, Method: ledger.PromotionMethod1107Strict,
		},
		FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-22",
	}
	ls.Rules["lr-hot"] = &ledger.LedgerRule{
		ID: "lr-hot", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: pr7HotText, Status: ledger.StatusProposed, Origin: ledger.OriginExtracted,
		EvidenceIDs: []string{"i-hot"}, EvidenceCount: 1, DistinctDays: []string{"2026-10-25"},
		HydratedDays: []string{"2026-10-25"}, HydratedWeeks: []string{"2026-W43"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat},
		ViolationCount:     1, ViolationDays: []string{"2026-10-25"},
		FirstSeen: "2026-10-25", LastEvidenceAt: "2026-10-25", LastViolationAt: "2026-10-25",
	}
	ls.Rules["lr-legacy"] = &ledger.LedgerRule{
		ID: "lr-legacy", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: pr7LegacyText, Status: ledger.StatusActive, Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto",
		EvidenceIDs: []string{"i-legacy"}, EvidenceCount: 2, DistinctDays: []string{"2026-10-12", "2026-10-13"},
		HydratedDays: []string{"2026-10-12", "2026-10-13"}, HydratedWeeks: []string{"2026-W42"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat},
		FirstSeen:          "2026-10-12", LastEvidenceAt: "2026-10-13",
	}
	return st, ls
}

func pr7Items(items []entry.ResidentLedgerItem) map[string]entry.ResidentLedgerItem {
	out := map[string]entry.ResidentLedgerItem{}
	for _, it := range items {
		out[it.ID] = it
	}
	return out
}

// The offline slice (collab-run, people-delivery) must project the ledger under the requested policy with the
// day's state, exactly as memory_source.go does online: active admits qualified standing and Band 0 hot-slot
// rules, shadow holds both back, and a legacy rule failing qualification stays out of standing in both.
func TestDayBundleHonoursPromoteMode(t *testing.T) {
	st, ls := pr7Fixture()
	f := heFilter{leak: map[string]bool{}, units: map[string]bool{}}
	const day = "2026-10-28"

	active := pr7Items(buildHeV05DayBundle(st, nil, f, day, prevDay(day), heV05Options{Ledger: ls, SourceState: st, PromoteMode: "active"}).ledgerItems)
	sa, ok := active["lr-scheme-a"]
	if !ok || sa.StandingDisqualified {
		t.Fatalf("active: qualified multi-week promotion must reach standing, got present=%v %+v", ok, sa)
	}
	hot, ok := active["lr-hot"]
	if !ok || !hot.HotSlotEligible {
		t.Fatalf("active: Day-1 correction within 7 days must be hot-slot eligible, got present=%v %+v", ok, hot)
	}
	if lg, ok := active["lr-legacy"]; !ok || !lg.StandingDisqualified {
		t.Fatalf("active: legacy rule failing multi-week qualification must stay out of standing, got present=%v %+v", ok, lg)
	}

	for _, mode := range []string{"shadow", ""} {
		shadow := pr7Items(buildHeV05DayBundle(st, nil, f, day, prevDay(day), heV05Options{Ledger: ls, SourceState: st, PromoteMode: mode}).ledgerItems)
		if sa, ok := shadow["lr-scheme-a"]; !ok || !sa.StandingDisqualified {
			t.Fatalf("shadow(%q): qualified multi-week promotion must be held back from standing, got present=%v %+v", mode, ok, sa)
		}
		if hot, ok := shadow["lr-hot"]; ok && (hot.HotSlotEligible || !hot.StandingDisqualified) {
			t.Fatalf("shadow(%q): hot-slot rule must stay out of standing/hot-slot, got %+v", mode, hot)
		}
		if lg, ok := shadow["lr-legacy"]; !ok || !lg.StandingDisqualified {
			t.Fatalf("shadow(%q): legacy rule failing multi-week qualification must stay out of standing, got present=%v %+v", mode, ok, lg)
		}
	}
	// With Tier 1 recall disabled, shadow mode omits non-hot proposed rules entirely.
	t.Run("shadow_tier1_disabled", func(t *testing.T) {
		t.Setenv(ledger.RecallTier1Env, "0")
		shadow := pr7Items(buildHeV05DayBundle(st, nil, f, day, prevDay(day), heV05Options{Ledger: ls, SourceState: st, PromoteMode: "shadow"}).ledgerItems)
		if hot, ok := shadow["lr-hot"]; ok {
			t.Fatalf("shadow with Tier 1 disabled: proposed rule must not be exported, got %+v", hot)
		}
	})

	// The offline slice agrees with the online projection over the same state and policy.
	online := pr7Items(ls.ExportResidentWithPolicy(st, "2026-10-27", ledgerPolicyFor("active")))
	for id, it := range active {
		if o := online[id]; o.StandingDisqualified != it.StandingDisqualified || o.HotSlotEligible != it.HotSlotEligible {
			t.Fatalf("offline/online mismatch for %s: offline=%+v online=%+v", id, it, o)
		}
	}
}

// Slicing before the third ISO week must not let that week (carried undated in hydrated and observed week sets)
// promote the rule early, and a correction first seen after the cutoff never enters the hot slot.
func TestDayBundleActiveHasNoFutureLeak(t *testing.T) {
	st, ls := pr7Fixture()
	st.Entries["i-sa"].ObservedUserWeeks = []string{"2026-W41", "2026-W42", "2026-W43"}
	f := heFilter{leak: map[string]bool{}, units: map[string]bool{}}
	items := pr7Items(buildHeV05DayBundle(st, nil, f, "2026-10-20", prevDay("2026-10-20"), heV05Options{Ledger: ls, SourceState: st, PromoteMode: "active"}).ledgerItems)
	if sa, ok := items["lr-scheme-a"]; ok && !sa.StandingDisqualified {
		t.Fatalf("multi-week standing leaked a week at or after the cutoff: %+v", sa)
	}
	if hot, ok := items["lr-hot"]; ok {
		t.Fatalf("correction first seen after the cutoff leaked into the slice: %+v", hot)
	}
}

func TestResolvePromoteMode(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	if m, err := resolvePromoteMode(""); err != nil || m != ledger.StandingAutoPromoteShadow {
		t.Fatalf("default = %q, %v; want shadow", m, err)
	}
	t.Setenv(curate.StandingAutoPromoteEnv, "active")
	if m, err := resolvePromoteMode(""); err != nil || m != ledger.StandingAutoPromoteActive {
		t.Fatalf("env fallback = %q, %v; want active", m, err)
	}
	if m, err := resolvePromoteMode("Shadow"); err != nil || m != ledger.StandingAutoPromoteShadow {
		t.Fatalf("explicit flag must win over env: %q, %v", m, err)
	}
	if _, err := resolvePromoteMode("on"); err == nil {
		t.Fatal("an unknown mode must be rejected")
	}
}

func pr7WriteStateDir(t *testing.T) string {
	t.Helper()
	st, ls := pr7Fixture()
	dir := t.TempDir()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}
	return dir
}

// review-bundle renders resident-v04.md under the requested policy: the multi-week qualified rule and the [热] hot-slot rule
// appear only in active mode, and the legacy rule failing qualification never reaches standing.
func TestReviewBundleHonoursPromoteMode(t *testing.T) {
	dir := pr7WriteStateDir(t)
	read := func(mode string) string {
		out := t.TempDir()
		if _, err := generateReviewBundle(dir, out, "en", 4096, "2026-10-27", "", mode); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(out, "resident-v04.md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	active := read("active")
	if !strings.Contains(active, pr7SchemeAText) {
		t.Fatalf("active resident lacks the qualified multi-week rule:\n%s", active)
	}
	hotSection := active
	if i := strings.Index(hotSection, "## 热槽"); i >= 0 {
		hotSection = hotSection[i+len("## 热槽"):]
		if j := strings.Index(hotSection, "\n## "); j >= 0 {
			hotSection = hotSection[:j]
		}
	} else {
		hotSection = ""
	}
	if !strings.Contains(hotSection, pr7HotText) {
		t.Fatalf("active resident lacks the [热] hot-slot rule in the hot section:\n%s", active)
	}
	if strings.Contains(active, pr7LegacyText) {
		t.Fatalf("legacy rule failing qualification reached standing in active mode:\n%s", active)
	}
	shadow := read("shadow")
	for _, txt := range []string{pr7SchemeAText, pr7HotText, pr7LegacyText} {
		if strings.Contains(shadow, txt) {
			t.Fatalf("shadow resident must hold back %q:\n%s", txt, shadow)
		}
	}
}

// memory.entries (PageWith and the hub's HubPageWith) marks a proposed Band 0 hot-slot rule as standing in active mode,
// as compileStanding chose it; in shadow mode the ledger never marks it hot, so it stays a plain candidate.
func TestHubPageCarriesHotSlotRule(t *testing.T) {
	st, ls := pr7Fixture()
	standing := func(mode string, hub bool) map[string]memsrc.Entry {
		extras := []memsrc.Extra{{LedgerItems: ls.ExportResidentWithPolicy(st, "", ledgerPolicyFor(mode))}}
		p := memsrc.Params{Contribution: memorySourceID, Limit: memsrc.MaxLimit, ResidentBytes: 4096}
		page := memsrc.PageWith
		if hub {
			page = memsrc.HubPageWith
		}
		res, _, err := page(st, nil, extras, p)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]memsrc.Entry{}
		for _, e := range res.Entries {
			if e.Standing {
				out[e.ID] = e
			}
		}
		return out
	}
	for _, hub := range []bool{false, true} {
		got := standing("active", hub)
		if _, ok := got["lr-hot"]; !ok {
			t.Fatalf("active (hub=%v) standing lacks lr-hot: %v", hub, got)
		}
		if _, ok := got["lr-scheme-a"]; !ok {
			t.Fatalf("active (hub=%v) standing lacks lr-scheme-a: %v", hub, got)
		}
		if _, ok := got["lr-legacy"]; ok {
			t.Fatalf("active (hub=%v) standing must never carry lr-legacy: %v", hub, got)
		}
		for id, e := range got {
			if e.Status != "active" {
				t.Errorf("active (hub=%v) standing %s has wire status %q, want active", hub, id, e.Status)
			}
		}
		if e := got["lr-hot"]; e.Status != "active" {
			t.Fatalf("active (hub=%v) proposed hot-slot rule status = %q, want active", hub, e.Status)
		}
		if got := standing("shadow", hub); got["lr-hot"].ID != "" || got["lr-scheme-a"].ID != "" || got["lr-legacy"].ID != "" {
			t.Fatalf("shadow (hub=%v) standing = %v; want none of the automatic rules", hub, got)
		}
	}
}
