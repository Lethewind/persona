package main

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
)

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Synthetic engineering-domain fixtures only: tests overview one-tap mark-hard/unhard
// (scoped UpdateExplicitUser, overview:<id> ledger rule create/reuse, bystander hard isolation,
// text-free audit logs) and ledger page step-down buttons across all StatusHard origins.
func TestOverviewOneTapHardToggleAndLedgerSync(t *testing.T) {
	a, _, _ := v05UIApp(t)
	a.c.St.Lock()
	for _, spec := range []struct {
		id, proj, src, day, text string
	}{
		{"ev-10a", "repo-alpha", entry.SrcAssistant, "2026-11-10", "run lint check on alpha"},
		{"ev-10b", "repo-beta", entry.SrcAsk, "2026-11-18", "run lint check on beta"},
		{"ev-10c", "repo-beta", entry.SrcChat, "2026-11-26", "verify lint before tag"},
		{"ev-11a", "repo-alpha", entry.SrcAssistant, "2026-11-10", "preserve standby contract alpha"},
		{"ev-11b", "repo-beta", entry.SrcAsk, "2026-11-18", "preserve standby contract beta"},
		{"ev-11c", "repo-beta", entry.SrcChat, "2026-11-26", "preserve standby contract gamma"},
	} {
		a.c.St.S.Entries[spec.id] = &entry.Entry{
			ID:       spec.id,
			Facet:    entry.Interaction,
			Grain:    entry.Action,
			Text:     spec.text,
			Status:   entry.Stable,
			Origin:   entry.Behavior,
			Tagged:   true,
			First:    spec.day,
			Last:     spec.day,
			Count:    1,
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: spec.proj}},
			Evidence: []entry.Evidence{{Source: spec.src, Ref: "unit/" + spec.id, Day: spec.day, Quote: "quote " + spec.text}},
			Updated:  "2026-11-28T00:00:00Z",
		}
	}
	a.c.St.Unlock()

	if err := a.ov.UpdateExplicitUser("test_seed", []string{"ov:0000000010", "ov:0000000011", "ov:0000000012"}, func(os *overview.State) (bool, error) {
		os.Patterns["ov:0000000010"] = &overview.Pattern{
			ID:           "ov:0000000010",
			Facet:        string(entry.Interaction),
			Kind:         overview.KindContract,
			Lifecycle:    overview.Core,
			Text:         "Run deterministic lint checks before tagging release artifacts",
			Polarity:     overview.PolarityCheck,
			ScenesCount:  2,
			SourcesCount: 3,
			ActiveWeeks:  []string{"2026-W46", "2026-W47", "2026-W48"},
			EvidenceIDs:  []string{"ev-10a", "ev-10b", "ev-10c"},
			Created:      "2026-11-20T00:00:00Z",
			LastEvidence: "2026-11-26",
		}
		os.Patterns["ov:0000000011"] = &overview.Pattern{
			ID:           "ov:0000000011",
			Facet:        string(entry.Interaction),
			Kind:         overview.KindContract,
			Lifecycle:    overview.Core,
			Text:         "Preserve standby hard contract untouched during sibling updates",
			Hard:         true,
			Rooted:       true,
			HardSource:   overview.HardSourceLegacyGrandfathered,
			ScenesCount:  2,
			SourcesCount: 3,
			ActiveWeeks:  []string{"2026-W46", "2026-W47", "2026-W48"},
			EvidenceIDs:  []string{"ev-11a", "ev-11b", "ev-11c"},
			Created:      "2026-11-18T00:00:00Z",
			LastEvidence: "2026-11-26",
		}
		os.Patterns["ov:0000000012"] = &overview.Pattern{
			ID:           "ov:0000000012",
			Facet:        string(entry.Judgement),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Prefer incremental canary rollouts over single-step cutovers",
			ScenesCount:  2,
			SourcesCount: 3,
			ActiveWeeks:  []string{"2026-W47", "2026-W48"},
			Created:      "2026-11-18T00:00:00Z",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed overview: %v", err)
	}

	for _, loc := range []string{"zh-Hans", "en"} {
		_, viewJSON := render(t, a, page{Tab: tabStart, Open: "overview"}, loc)
		if !strings.Contains(viewJSON, "overview:hard:ov:0000000010") {
			t.Fatalf("%s overview page missing mark-hard button for active contract: %s", loc, viewJSON)
		}
		if strings.Contains(viewJSON, "overview:unhard:ov:0000000010") {
			t.Fatalf("%s overview page unexpectedly showed unhard button on non-hard contract", loc)
		}
		if !strings.Contains(viewJSON, "overview:unhard:ov:0000000011") {
			t.Fatalf("%s overview page missing unhard button for hard contract", loc)
		}
		if strings.Contains(viewJSON, "overview:hard:ov:0000000012") || strings.Contains(viewJSON, "overview:unhard:ov:0000000012") {
			t.Fatalf("%s overview page must not show hard buttons for non-contract principle", loc)
		}
	}

	var logBuf syncLogBuffer
	origLog := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origLog)

	// 1. Mark ov:0000000010 hard.
	res, _ := act(t, a, page{Tab: tabStart, Open: "overview"}, "overview:hard:ov:0000000010", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "已设为必须遵守") {
		t.Fatalf("mark-hard toast = %q", res.Toast)
	}
	ovSnap := a.ov.Snapshot()
	p10 := ovSnap.Patterns["ov:0000000010"]
	if !p10.Hard || !p10.Rooted || p10.HardSource != overview.HardSourceUserConfirmed || p10.Lifecycle != overview.Core {
		t.Fatalf("unexpected overview pattern after mark-hard: %+v", p10)
	}
	p11 := ovSnap.Patterns["ov:0000000011"]
	if !p11.Hard || !p11.Rooted || p11.HardSource != overview.HardSourceLegacyGrandfathered {
		t.Fatalf("bystander hard pattern was mutated: %+v", p11)
	}

	ledRule := findOverviewLedgerRule(a.ledgerSnapshot(), "ov:0000000010")
	if ledRule == nil {
		t.Fatal("expected overview:ov:0000000010 ledger rule to be created")
	}
	if ledRule.Status != ledger.StatusHard || ledRule.HardReason != ledger.HardUserConfirmed || ledRule.Provenance != "overview:ov:0000000010" {
		t.Fatalf("unexpected synced ledger rule after mark-hard: %+v", ledRule)
	}
	createdRuleID := ledRule.ID

	// After marking hard, the page offers unhard instead of mark-hard for ov:0000000010.
	_, afterHardView := render(t, a, page{Tab: tabStart, Open: "overview"}, "zh-Hans")
	if !strings.Contains(afterHardView, "overview:unhard:ov:0000000010") || strings.Contains(afterHardView, "overview:hard:ov:0000000010") {
		t.Fatalf("unexpected buttons after mark-hard: %s", afterHardView)
	}

	// 2. Unhard ov:0000000010: keeps active lifecycle, clears HardSource, steps down synced ledger rule.
	res, _ = act(t, a, page{Tab: tabStart, Open: "overview"}, "overview:unhard:ov:0000000010", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "已取消必须遵守") {
		t.Fatalf("unhard toast = %q", res.Toast)
	}
	ovSnap = a.ov.Snapshot()
	p10 = ovSnap.Patterns["ov:0000000010"]
	if p10.Hard || p10.HardSource != overview.HardSourceNone || p10.Lifecycle != overview.Core {
		t.Fatalf("unexpected overview pattern after unhard: %+v", p10)
	}
	p11 = ovSnap.Patterns["ov:0000000011"]
	if !p11.Hard || p11.HardSource != overview.HardSourceLegacyGrandfathered {
		t.Fatalf("bystander hard pattern must stay intact after unhard: %+v", p11)
	}
	ledRule = findOverviewLedgerRule(a.ledgerSnapshot(), "ov:0000000010")
	if ledRule == nil || ledRule.ID != createdRuleID || ledRule.Status != ledger.StatusActive || ledRule.HardReason != "" {
		t.Fatalf("unexpected synced ledger rule after unhard: %+v", ledRule)
	}

	// 3. Re-mark hard: must reuse existing overview:ov:0000000010 ledger rule instead of duplicating.
	_, _ = act(t, a, page{Tab: tabStart, Open: "overview"}, "overview:hard:ov:0000000010", nil, "en")
	ledRule = findOverviewLedgerRule(a.ledgerSnapshot(), "ov:0000000010")
	if ledRule == nil || ledRule.ID != createdRuleID || ledRule.Status != ledger.StatusHard || ledRule.HardReason != ledger.HardUserConfirmed {
		t.Fatalf("re-marking hard did not reuse ledger rule %s: %+v", createdRuleID, ledRule)
	}

	// Audit logs must be strictly text-free.
	logs := logBuf.String()
	if !strings.Contains(logs, `"op":"user_mark_hard"`) || !strings.Contains(logs, `"op":"user_unhard"`) {
		t.Fatalf("expected user_mark_hard and user_unhard audit logs, got:\n%s", logs)
	}
	if strings.Contains(logs, "deterministic lint checks") || strings.Contains(logs, "standby hard contract") {
		t.Fatalf("overview audit log leaked rule text:\n%s", logs)
	}
}

func TestLedgerPageUnhardButtonAllHardOrigins(t *testing.T) {
	a, _, _ := v05UIApp(t)
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-user-h1"] = &ledger.LedgerRule{
			ID: "lr-user-h1", Kind: ledger.KindRule, Scope: "global",
			Text: "Always pin dependency digests in build manifests", Status: ledger.StatusHard,
			Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-11-10",
			HardReason: ledger.HardUserConfirmed, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28",
		}
		ls.Rules["lr-seed-h1"] = &ledger.LedgerRule{
			ID: "lr-seed-h1", Kind: ledger.KindRule, Scope: "global",
			Text: "Verify backup checksums before rotating archive snapshots", Status: ledger.StatusHard,
			Origin: ledger.OriginSeedConfirmed, ConfirmedBy: "seed", ConfirmedAt: "2026-11-10",
			HardReason: ledger.HardSeedHard, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28",
		}
		ls.Rules["lr-viol-h1"] = &ledger.LedgerRule{
			ID: "lr-viol-h1", Kind: ledger.KindRule, Scope: "global",
			Text: "Require canary metrics before lifting deployment freezes", Status: ledger.StatusHard,
			Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", ConfirmedAt: "2026-11-10",
			HardReason: ledger.HardViolationPromoted, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"lr-user-h1", "lr-seed-h1"} {
		for _, loc := range []string{"zh-Hans", "en"} {
			_, detail := render(t, a, page{Tab: tabStart, Open: "lr:" + id}, loc)
			if !strings.Contains(detail, "ledger:unhard:"+id) {
				t.Fatalf("%s (%s) missing ledger:unhard button: %s", id, loc, detail)
			}
			if !strings.Contains(detail, "ledger:demote:"+id) || !strings.Contains(detail, "ledger:retire:"+id) {
				t.Fatalf("%s (%s) missing demote or retire button", id, loc)
			}
		}
		res, _ := act(t, a, page{Tab: tabStart, Open: "lr:" + id}, "ledger:unhard:"+id, nil, "zh-Hans")
		if !strings.Contains(res.Toast, "已取消必须遵守") || strings.Contains(res.Toast, "自动调整") {
			t.Fatalf("%s unexpected non-violation unhard toast = %q", id, res.Toast)
		}
		r := a.ledgerSnapshot().Rules[id]
		if r.Status != ledger.StatusActive || r.HardReason != "" {
			t.Fatalf("%s not stepped down to active: %+v", id, r)
		}
	}
	res, _ := act(t, a, page{Tab: tabStart, Open: "lr:lr-viol-h1"}, "ledger:unhard:lr-viol-h1", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "已改回日常要求") {
		t.Fatalf("violation_promoted unhard toast = %q, want automatic-adjustment toast", res.Toast)
	}
	if r := a.ledgerSnapshot().Rules["lr-viol-h1"]; r.Status != ledger.StatusActive || r.HardReason != "" {
		t.Fatalf("lr-viol-h1 not stepped down to active: %+v", r)
	}
}

// Verifies payload-first write isolation: marking an overview contract hard must NOT copy
// Categories or OriginSpace onto a newly created KindRule in the ledger.
func TestOverviewOneTapMarkHard_PayloadFirstNoMetaLeak(t *testing.T) {
	a, _, _ := v05UIApp(t)
	if err := a.ov.UpdateExplicitUser("test_seed", []string{"ov:0000000020"}, func(osState *overview.State) (bool, error) {
		osState.Patterns["ov:0000000020"] = &overview.Pattern{
			ID:           "ov:0000000020",
			Facet:        string(entry.Interaction),
			Kind:         overview.KindContract,
			Lifecycle:    overview.Core,
			Text:         "Validate artifact signatures before publishing container images",
			Categories:   []string{entry.CatHealth},
			OriginSpace:  "restricted-space",
			Subjects:     []string{"release-pipeline"},
			Created:      "2026-11-20T00:00:00Z",
			LastEvidence: "2026-11-26",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed overview: %v", err)
	}

	_, _ = act(t, a, page{Tab: tabStart, Open: "overview"}, "overview:hard:ov:0000000020", nil, "zh-Hans")
	r := findOverviewLedgerRule(a.ledgerSnapshot(), "ov:0000000020")
	if r == nil {
		t.Fatal("expected synced ledger rule to be created")
	}
	if len(r.Categories) != 0 || r.OriginSpace != "" {
		t.Fatalf("new KindRule leaked overview metadata: categories=%v origin_space=%q", r.Categories, r.OriginSpace)
	}
}

// Verifies that marking hard an overview contract whose derived ledger rule was previously retired
// clears both the ledger RejectedLineages tombstone and the matching portrait.json tombstone.
func TestOverviewOneTapMarkHard_ClearsRetiredLedgerAndPortraitTombstones(t *testing.T) {
	a, _, _ := v05UIApp(t)
	ruleText := "Verify staging rollback scripts before releasing database migrations"
	ruleID := ledger.RuleID(ledger.KindRule, "global", ruleText)

	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules[ruleID] = &ledger.LedgerRule{
			ID: ruleID, Kind: ledger.KindRule, Scope: "global", Text: ruleText,
			Status: ledger.StatusRetired, Origin: ledger.OriginExtracted,
			EvidenceIDs: []string{"ev-old-1"}, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-10",
		}
		ls.RejectedLineages = append(ls.RejectedLineages, entry.LineageTombstone{
			LedgerRef:   ruleID,
			EvidenceIDs: []string{"ev-old-1"},
			MarkedBy:    "ledger_retire",
			MarkedAt:    "2026-11-01",
			Reason:      "retired",
		})
		return true, nil
	}); err != nil {
		t.Fatalf("seed retired ledger rule: %v", err)
	}

	pt := portrait.New("zh-Hans")
	pt.RejectedLineages = []entry.LineageTombstone{{
		LedgerRef:   ruleID,
		EvidenceIDs: []string{"ev-old-1"},
		MarkedBy:    "ledger_retire",
		MarkedAt:    "2026-11-01",
		Reason:      "ledger_retired",
	}}
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatalf("save portrait: %v", err)
	}

	if err := a.ov.UpdateExplicitUser("test_seed", []string{"ov:0000000021"}, func(osState *overview.State) (bool, error) {
		osState.Patterns["ov:0000000021"] = &overview.Pattern{
			ID:           "ov:0000000021",
			Facet:        string(entry.Interaction),
			Kind:         overview.KindContract,
			Lifecycle:    overview.Core,
			Text:         ruleText,
			EvidenceIDs:  []string{"ev-new-1"},
			Created:      "2026-11-20T00:00:00Z",
			LastEvidence: "2026-11-26",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed overview: %v", err)
	}

	_, _ = act(t, a, page{Tab: tabStart, Open: "overview"}, "overview:hard:ov:0000000021", nil, "zh-Hans")

	ls := a.ledgerSnapshot()
	r := ls.Rules[ruleID]
	if r == nil || r.Status != ledger.StatusHard || r.HardReason != ledger.HardUserConfirmed {
		t.Fatalf("expected revived hard ledger rule %s, got %+v", ruleID, r)
	}
	if ls.IsRuleTombstoned(r) || len(ls.RejectedLineages) != 0 {
		t.Fatalf("expected ledger tombstone cleared, tombstoned=%v remaining=%+v", ls.IsRuleTombstoned(r), ls.RejectedLineages)
	}
	ptAfter, err := portrait.LoadExisting(a.c.St.Dir)
	if err != nil {
		t.Fatalf("reload portrait: %v", err)
	}
	if ptAfter == nil || len(ptAfter.RejectedLineages) != 0 {
		t.Fatalf("expected portrait tombstone cleared, got %+v", ptAfter)
	}
}

// Verifies that when ledger Reload/Update fails during overview mark-hard, overview state is
// rolled back to its pre-mutation snapshot, a text-free rollback audit log is written, and
// the mark-hard button remains rendered for retry.
func TestOverviewOneTapMarkHard_RollsBackOverviewOnLedgerFailure(t *testing.T) {
	a, _, _ := v05UIApp(t)
	if err := a.ov.UpdateExplicitUser("test_seed", []string{"ov:0000000022"}, func(osState *overview.State) (bool, error) {
		osState.Patterns["ov:0000000022"] = &overview.Pattern{
			ID:           "ov:0000000022",
			Facet:        string(entry.Interaction),
			Kind:         overview.KindContract,
			Lifecycle:    overview.Core,
			Text:         "Freeze staging schema edits during active benchmark runs",
			Created:      "2026-11-20T00:00:00Z",
			LastEvidence: "2026-11-26",
			UpdatedAt:    "2026-11-26T00:00:00Z",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("seed overview: %v", err)
	}

	// Corrupt ledger-state.json on disk so h.Reload() returns a parse error.
	if err := os.WriteFile(filepath.Join(a.c.St.Dir, ledger.File), []byte("{corrupt json"), 0o600); err != nil {
		t.Fatalf("corrupt ledger file: %v", err)
	}

	var logBuf syncLogBuffer
	origLog := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origLog)

	_, handled, err := a.overviewAction(context.Background(), &page{Tab: tabStart, Open: "overview"}, "overview:hard:ov:0000000022", nil, trOf("zh-Hans"))
	if !handled || err == nil {
		t.Fatalf("expected handled error on corrupt ledger, got handled=%v err=%v", handled, err)
	}

	p := a.ov.Snapshot().Patterns["ov:0000000022"]
	if p == nil || p.Hard || p.Rooted || p.HardSource != overview.HardSourceNone || p.UpdatedAt != "2026-11-26T00:00:00Z" {
		t.Fatalf("overview pattern was not rolled back cleanly: %+v", p)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, `"op":"user_mark_hard_rolled_back"`) {
		t.Fatalf("expected user_mark_hard_rolled_back audit log, got:\n%s", logs)
	}
	if strings.Contains(logs, "Freeze staging schema") {
		t.Fatalf("rollback audit log leaked rule text:\n%s", logs)
	}
	_, viewJSON := render(t, a, page{Tab: tabStart, Open: "overview"}, "zh-Hans")
	if !strings.Contains(viewJSON, "overview:hard:ov:0000000022") {
		t.Fatalf("mark-hard button disappeared after rollback: %s", viewJSON)
	}
}
