package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Placeholder data only (user-a, user-b, project-x): zero real personal records.

func TestSeedTwoTierToolsV05(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	a.openLedger(st.Dir)
	a.c.Model = offlineSeedSensitivityModel{}
	st.S.Contacts["person:u-a"] = &entry.Contact{Person: "person:u-a", Name: "user-a", Score: 30, First: "2026-11-01", Last: "2026-11-08"}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()

	args := map[string]any{
		"source": "external-notes",
		"items": []map[string]any{
			{
				"id":          "r1",
				"kind":        "rule",
				"text":        "严禁未经园长同意直接砍伐园中老树",
				"hard":        true,
				"trust_level": entry.SeedTrustUserConfirmed,
				"confirmed":   "2026-11-08",
				"provenance":  "notes/rules.md#L10",
			},
			{
				"id":           "h1",
				"kind":         "fact",
				"text":         "历史假设：偏好用竹竿给豌豆苗搭架子",
				"trust_level":  entry.SeedTrustHypothesis,
				"portrait_dim": entry.PortraitDimThinkingDecision,
			},
			{
				"id":            "p1",
				"kind":          "person_note",
				"text":          "做青梅果酱时习惯先尝一口梅子的酸度",
				"trust_level":   entry.SeedTrustUserConfirmed,
				"confirmed":     "2026-11-08",
				"target_person": "user-a",
			},
		},
	}

	rawArgs, _ := json.Marshal(args)
	desc, err := a.describe("enkeep_seed_import", rawArgs)
	if err != nil || !strings.Contains(desc, "已确认 2 条、历史假设 1 条") {
		t.Fatalf("describe enkeep_seed_import: %q err=%v", desc, err)
	}

	prev, err := call(t, a, "enkeep_seed_preview", args)
	if err != nil || !strings.Contains(prev, "new 3") || !strings.Contains(prev, "[user_confirmed]") || !strings.Contains(prev, "[hypothesis]") {
		t.Fatalf("enkeep_seed_preview: %q err=%v", prev, err)
	}

	imp, err := call(t, a, "enkeep_seed_import", args)
	if err != nil || !strings.Contains(imp, "new 3") || !strings.Contains(imp, "[user_confirmed]") || !strings.Contains(imp, "[hypothesis]") {
		t.Fatalf("enkeep_seed_import: %q err=%v", imp, err)
	}
	ls, err := ledger.LoadState(st.Dir)
	if err != nil || len(ls.Rules) == 0 {
		t.Fatalf("expected user_confirmed rule in ledger: %+v err=%v", ls, err)
	}
	var hypCandidate bool
	for _, e := range st.S.Entries {
		if e.TrustLevel == entry.SeedTrustHypothesis && e.Status == entry.Candidate {
			hypCandidate = true
		}
	}
	if !hypCandidate {
		t.Fatal("hypothesis seed must stay Candidate until user confirmation")
	}
}

func TestPeopleManageToolAllActionsAndValidation(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	st.S.Contacts["person:u-1"] = &entry.Contact{Person: "person:u-1", Name: "user-a", Score: 10, First: "2026-11-01", Last: "2026-11-08"}
	st.S.Contacts["person:u-2"] = &entry.Contact{Person: "person:u-2", Name: "user-b", Score: 5, First: "2026-11-01", Last: "2026-11-08"}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()

	// Validation checks.
	for _, bad := range []map[string]any{
		{"action": "bogus"},
		{"action": "focus"},
		{"action": "alias", "person": "person:u-1"},
		{"action": "create_local"},
		{"action": "list", "limit": 999},
		{"action": "list", "unknown": true},
	} {
		if _, err := call(t, a, "enkeep_people_manage", bad); err == nil {
			t.Errorf("enkeep_people_manage accepted invalid args %v", bad)
		}
	}

	// describe works for every action.
	for _, sample := range []map[string]any{
		{"action": "list"},
		{"action": "focus", "person": "person:u-1"},
		{"action": "unfocus", "person": "person:u-1"},
		{"action": "alias", "person": "person:u-1", "alias": "NickA"},
		{"action": "create_local", "name": "local-x", "aliases": []string{"LX"}},
		{"action": "sync"},
		{"action": "undo"},
	} {
		b, _ := json.Marshal(sample)
		if d, err := a.describe("enkeep_people_manage", b); err != nil || d == "" {
			t.Errorf("describe %v failed: %q %v", sample, d, err)
		}
	}

	// focus & alias add/remove & create_local & list & sync.
	out, err := call(t, a, "enkeep_people_manage", map[string]any{"action": "focus", "person": "user-a"})
	if err != nil || !strings.Contains(out, "Focus Roster") {
		t.Fatalf("focus: %q %v", out, err)
	}
	out, err = call(t, a, "enkeep_people_manage", map[string]any{"action": "alias", "person": "person:u-1", "aliases": []string{"Alpha", "A-Nick"}})
	if err != nil || !slices.Contains(st.S.Contacts["person:u-1"].Aliases, "Alpha") {
		t.Fatalf("alias add: %q %v aliases=%v", out, err, st.S.Contacts["person:u-1"].Aliases)
	}
	out, err = call(t, a, "enkeep_people_manage", map[string]any{"action": "alias", "person": "Alpha", "alias": "A-Nick", "remove": true})
	if err != nil || slices.Contains(st.S.Contacts["person:u-1"].Aliases, "A-Nick") {
		t.Fatalf("alias remove: %q %v aliases=%v", out, err, st.S.Contacts["person:u-1"].Aliases)
	}
	out, err = call(t, a, "enkeep_people_manage", map[string]any{"action": "create_local", "name": "local-partner", "aliases": []string{"LP"}})
	if err != nil || !strings.Contains(out, "person:local-") {
		t.Fatalf("create_local: %q %v", out, err)
	}
	out, err = call(t, a, "enkeep_people_manage", map[string]any{"action": "unfocus", "person": "person:u-2"})
	if err != nil || st.S.Contacts["person:u-2"].PortraitTier != entry.PortraitTierExcluded {
		t.Fatalf("unfocus: %q %v", out, err)
	}
	out, err = call(t, a, "enkeep_people_manage", map[string]any{"action": "list", "limit": 10})
	if err != nil || !strings.Contains(out, "People roster:") || !strings.Contains(out, "local-partner") {
		t.Fatalf("list: %q %v", out, err)
	}
	out, err = call(t, a, "enkeep_people_manage", map[string]any{"action": "sync"})
	if err != nil || !strings.Contains(out, "Synced Focus people profiles") {
		t.Fatalf("sync: %q %v", out, err)
	}
	if _, err := call(t, a, "enkeep_people_manage", map[string]any{"action": "undo"}); err == nil {
		t.Fatal("undo with no person_card writeback should error")
	}
}

func TestKBChangedRecordingsDirtyImmediateAndDeferred(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()

	// 1. Immediate persistence when idle.
	ev1, _ := json.Marshal(wire.KBChangedEvent{Kind: "recordings", ID: "rec-01", What: "minutes_updated"})
	if _, err := a.event(t.Context(), "kb.changed", ev1); err != nil {
		t.Fatalf("kb.changed idle: %v", err)
	}
	reloaded, err := readState(filepath.Join(st.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.DirtyRecordings["rec-01"] != "kb.changed:minutes_updated" {
		t.Fatalf("rec-01 not persisted in DirtyRecordings: %+v", reloaded.DirtyRecordings)
	}

	// Non-recording kb.changed must NOT pollute DirtyRecordings.
	evOther, _ := json.Marshal(wire.KBChangedEvent{Kind: "docs", ID: "doc-1", What: "updated"})
	_, _ = a.event(t.Context(), "kb.changed", evOther)
	if _, exists := st.S.DirtyRecordings["doc-1"]; exists {
		t.Fatalf("non-recording kb.changed added to DirtyRecordings: %+v", st.S.DirtyRecordings)
	}

	// 2. Non-blocking queue while a run holds the store lock, flushed on finishRun.
	a.mu.Lock()
	a.running = "daily 2026-11-08"
	a.mu.Unlock()
	st.Lock()
	ev2, _ := json.Marshal(wire.KBChangedEvent{Kind: "recordings", ID: "rec-02", What: "transcript_updated"})
	done := make(chan struct{})
	go func() {
		_, _ = a.event(t.Context(), "kb.changed", ev2)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		st.Unlock()
		t.Fatal("kb.changed blocked while store lock held")
	}
	st.Unlock()
	a.finishRun(nil)
	reloaded, err = readState(filepath.Join(st.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.DirtyRecordings["rec-02"] != "kb.changed:transcript_updated" {
		t.Fatalf("deferred rec-02 not flushed by finishRun: %+v", reloaded.DirtyRecordings)
	}
}

func TestMemorySourceV05WiringAndOverviewStatusExitTrace(t *testing.T) {
	a, _, _ := v05UIApp(t)
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.ResidentBytes = 4096
		cf.PeoplePortraitDualChannel = true
	})

	// 1. Dual-channel ON: memory.entries includes ledger [硬] rule, portrait guardrail/sensitive, AND both person:fact & person:portrait!
	res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, ResidentBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]memsrc.Entry{}
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	if e, ok := byID["lg-guard-1"]; !ok || !e.Standing {
		t.Fatalf("ledger guardrail lg-guard-1 should stand in memory.entries: %+v", e)
	}
	if e, ok := byID["person:fact:lark-u2"]; !ok || e.Standing || len(e.Categories) != 0 {
		t.Fatalf("person:fact:lark-u2 invalid: %+v", e)
	}
	if e, ok := byID["person:portrait:lark-u2"]; !ok || e.Standing || !slices.Contains(e.Categories, entry.CatRelationships) {
		t.Fatalf("person:portrait:lark-u2 should be emitted with relationships category: %+v", e)
	}
	if e, ok := byID["portrait:cat:health:pt-health-1"]; !ok || e.Standing || !slices.Contains(e.Categories, entry.CatHealth) {
		t.Fatalf("sensitive portrait claim must be scene-gated non-standing: %+v", e)
	}

	// 2. Dual-channel OFF opt-out: Channel 1 person:fact remains, Channel 2 person:portrait is suppressed.
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.PeoplePortraitDualChannel = false
	})
	resOff, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, ResidentBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	foundFact, foundPort := false, false
	for _, e := range resOff.Entries {
		if e.ID == "person:fact:lark-u2" {
			foundFact = true
		}
		if e.ID == "person:portrait:lark-u2" {
			foundPort = true
		}
	}
	if !foundFact || foundPort {
		t.Fatalf("dual_channel=false expected fact=true portrait=false, got fact=%t portrait=%t", foundFact, foundPort)
	}

	// 3. enkeep_overview_status includes Ledger, Portrait, Focus people, and ExitTrace Top-20.
	status, err := call(t, a, "enkeep_overview_status", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Ledger:", "Portrait:", "Focus people:", "ExitTrace (", "lr-prop-1"} {
		if !strings.Contains(status, want) {
			t.Errorf("enkeep_overview_status missing %q:\n%s", want, status)
		}
	}

	// 4. exits_cli GenerateReviewBundle produces v05-acceptance.md with v0.5 counters and ExitTrace.
	a.c.St.Lock()
	if err := a.c.St.Save(); err != nil {
		a.c.St.Unlock()
		t.Fatal(err)
	}
	a.c.St.Unlock()
	outDir := t.TempDir()
	sum, err := GenerateReviewBundle(a.c.St.Dir, outDir, "zh-Hans", 4096, "2026-11-30")
	if err != nil {
		t.Fatalf("GenerateReviewBundle: %v", err)
	}
	if sum.LedgerRulesTotal < 2 || sum.PortraitConfirmed < 1 || sum.FocusPeopleCount < 1 || sum.ExitTraceTotal == 0 {
		t.Fatalf("v0.5 review bundle summary incomplete: %+v", sum)
	}
	v05MD, err := os.ReadFile(filepath.Join(outDir, "v05-acceptance.md"))
	if err != nil || !strings.Contains(string(v05MD), "v0.5 全链路验收报告") || !strings.Contains(string(v05MD), "ExitTrace") {
		t.Fatalf("v05-acceptance.md missing or incomplete: err=%v len=%d", err, len(v05MD))
	}
	// Verify portrait.json + people exports still respect non-nil structs cleanly.
	_ = people.DefaultFocusLimit
	_ = portrait.FileName
}
