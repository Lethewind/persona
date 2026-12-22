package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures below use synthetic, neutral English placeholders.

const v06FixtureToday = "2026-10-25"

func v06Evidence() []entry.Evidence {
	return []entry.Evidence{
		{Source: entry.SrcAssistant, Ref: "chats/persona-1", Day: "2026-10-05", Role: "user", Authority: entry.AuthDirectSelfCorrection, Quote: "Check primary logs first"},
		{Source: entry.SrcAsk, Ref: "asks/card-2", Day: "2026-10-14", Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Verify logs before reporting"},
		{Source: entry.SrcAgent, Ref: "agents/sess-3", Day: "2026-10-22", SessionClass: entry.SessionDirectHuman, Role: "user", Quote: "Check source records first"},
	}
}

// buildV06FixtureDir writes a 0.5.4-shaped state directory: L0 entries without any v0.6 field, a ledger whose rules
// carry only legacy fields, and one Tools procedure entry the v0.6 classifier files as env_procedure.
func buildV06FixtureDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	st := &store.State{
		Version:    store.Version,
		Installed:  "2026-09-01T00:00:00Z",
		ActiveDays: []string{"2026-10-05", "2026-10-14", "2026-10-22", v06FixtureToday},
		Entries: map[string]*entry.Entry{
			"i-a": {
				ID: "i-a", Facet: entry.Interaction, Grain: entry.Class, Type: "correction", Origin: entry.Behavior,
				Text: "Verify jar labels before stocking pantry shelves", Status: entry.Stable, Count: 3,
				First: "2026-10-05", Last: "2026-10-22", ActiveDays: []string{"2026-10-05", "2026-10-14", "2026-10-22"},
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, LedgerRef: "lr-prop-a", Updated: "2026-10-22T10:00:00Z",
				Evidence: v06Evidence(),
			},
			"i-h": {
				ID: "i-h", Facet: entry.Interaction, Grain: entry.Class, Type: "correction", Origin: entry.Behavior,
				Text: "Never fake jam labels when the printer fails", Status: entry.Stable, Count: 3,
				First: "2026-10-05", Last: "2026-10-22", ActiveDays: []string{"2026-10-05", "2026-10-14", "2026-10-22"},
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, LedgerRef: "lr-hard-a", Updated: "2026-10-22T10:00:00Z",
				Evidence: v06Evidence(),
			},
			"t-env": {
				ID: "t-env", Facet: entry.Tools, Grain: entry.Class, Type: "tool", Origin: entry.Behavior,
				Text: "Run the container build before pushing a branch", Status: entry.Stable, Count: 2,
				First: "2026-10-05", Last: "2026-10-14", Object: "build-box",
				Scopes:   []entry.Scope{{Kind: entry.ScopeObject, Name: "build-box"}},
				Updated:  "2026-10-14T10:00:00Z",
				Evidence: v06Evidence()[:2],
			},
		},
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-prop-a"] = &ledger.LedgerRule{
		ID: "lr-prop-a", Kind: ledger.KindRule, Scope: "global", Text: "Verify jar labels before stocking pantry shelves",
		Status: ledger.StatusProposed, Origin: ledger.OriginExtracted, EvidenceIDs: []string{"i-a"}, EvidenceCount: 3,
		DistinctDays: []string{"2026-10-05"}, FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-22",
	}
	ls.Rules["lr-hard-a"] = &ledger.LedgerRule{
		ID: "lr-hard-a", Kind: ledger.KindRule, Scope: "global", Text: "Never fake jam labels when the printer fails",
		Status: ledger.StatusActive, Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", ConfirmedAt: "2026-10-06",
		EvidenceIDs: []string{"i-h"}, EvidenceCount: 4, DistinctDays: []string{"2026-10-05", "2026-10-06"},
		ViolationCount: 2, ViolationDays: []string{"2026-10-20", "2026-10-22"},
		ViolationEvents: []ledger.SightingEvent{{ID: "vh1", Day: "2026-10-20"}, {ID: "vh2", Day: "2026-10-22"}},
		RecentViol14d:   2, FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-22", LastViolationAt: "2026-10-22",
	}
	ls.Rules["lr-user-hard"] = &ledger.LedgerRule{
		ID: "lr-user-hard", Kind: ledger.KindRule, Scope: "global", Text: "Never prune the shared hedges in spring",
		Status: ledger.StatusHard, Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-09-01",
		HardReason: ledger.HardUserConfirmed, DistinctDays: []string{"2026-09-01"}, FirstSeen: "2026-09-01", LastEvidenceAt: "2026-09-01",
	}
	ls.RejectedLineages = []entry.LineageTombstone{{LedgerRef: "lr-old", EvidenceIDs: []string{"i-old"}, MarkedBy: "hub_mark_wrong", MarkedAt: "2026-10-01"}}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}
	return dir
}

// treeHashes hashes every regular file under dir (relative path -> sha256).
func treeHashes(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		h, err := fileSHA256(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[rel] = h
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func runV06(t *testing.T, opts MigrateV06Options) *MigrateV06Report {
	t.Helper()
	if opts.Today == "" {
		opts.Today = v06FixtureToday
	}
	opts.Now = func() time.Time { return time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC) }
	rep, err := RunMigrateV06(opts)
	if err != nil {
		t.Fatalf("migrate-v06 %s: %v", opts.Mode, err)
	}
	return rep
}

// -dry never writes the source and keeps the migrated copy in -out-dir; the manifest lists every section.
func TestMigrateV06_DryNeverWritesSource(t *testing.T) {
	for _, mode := range []string{ledger.StandingAutoPromoteShadow, ledger.StandingAutoPromoteActive} {
		dir := buildV06FixtureDir(t)
		before := treeHashes(t, dir)
		out := filepath.Join(t.TempDir(), "out")
		manifestPath := filepath.Join(t.TempDir(), "manifest.json")
		rep := runV06(t, MigrateV06Options{StateDir: dir, Mode: "dry", OutDir: out, PromoteMode: mode, ManifestPath: manifestPath})
		if after := treeHashes(t, dir); !reflect.DeepEqual(before, after) {
			t.Fatalf("[%s] -dry changed the source directory:\nbefore=%v\nafter=%v", mode, before, after)
		}
		if _, err := os.Stat(filepath.Join(out, "state.json")); err != nil {
			t.Fatalf("[%s] -out-dir copy missing state.json: %v", mode, err)
		}
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		var m MigrateV06Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if m.Schema != migrateV06ManifestV || m.Ledger == nil || m.AsOfDay != v06FixtureToday {
			t.Fatalf("[%s] manifest header: %+v", mode, m)
		}
		if len(m.Ledger.StandingCandidates) != 1 || m.Ledger.StandingCandidates[0].RuleID != "lr-prop-a" {
			t.Fatalf("[%s] standing promotion candidates = %+v", mode, m.Ledger.StandingCandidates)
		}
		if b := m.Basis["lr-prop-a"]; b == nil || b.ISOWeeks < 3 || len(b.SceneTypes) < 2 || len(b.QuoteIDs) < 1 {
			t.Fatalf("[%s] promotion basis = %+v", mode, b)
		}
		if len(m.Ledger.HardCandidates) != 1 || m.Summary.SingleDayPromotions != 0 {
			t.Fatalf("[%s] hard candidates=%d single-day=%d", mode, len(m.Ledger.HardCandidates), m.Summary.SingleDayPromotions)
		}
		for _, c := range m.S6Backflow {
			if !c.FromS6 || c.NonS6UserQuoteCount < 1 || c.ReportingScript {
				t.Fatalf("[%s] invalid S6 backflow candidate %+v", mode, c)
			}
		}
		if mode == ledger.StandingAutoPromoteShadow {
			if !m.Summary.ShadowModeZeroStatusChanges || m.Summary.StatusChangesThisRun != 0 {
				t.Fatalf("shadow dry run changed statuses: %+v", m.Summary)
			}
		} else if m.Summary.StatusChangesThisRun == 0 {
			t.Fatalf("active dry run promoted nothing in the copy: %+v", m.Summary)
		}
		if rep.WorkDir != out {
			t.Fatalf("[%s] report work dir = %q", mode, rep.WorkDir)
		}
	}
}

// -apply is idempotent: a second run writes nothing and leaves every file byte-identical.
func TestMigrateV06_ApplyIdempotent(t *testing.T) {
	for _, mode := range []string{ledger.StandingAutoPromoteShadow, ledger.StandingAutoPromoteActive} {
		dir := buildV06FixtureDir(t)
		first := runV06(t, MigrateV06Options{StateDir: dir, Mode: "apply", PromoteMode: mode})
		if !first.LedgerWritten || !first.StateWritten {
			t.Fatalf("[%s] first apply wrote nothing: %+v", mode, first)
		}
		h1 := treeHashes(t, dir)
		second := runV06(t, MigrateV06Options{StateDir: dir, Mode: "apply", PromoteMode: mode})
		if second.LedgerWritten || second.StateWritten || second.PortraitWritten {
			t.Fatalf("[%s] second apply was not a no-op: %+v", mode, second)
		}
		if second.Manifest.Summary.StatusChangesThisRun != 0 {
			t.Fatalf("[%s] second apply changed statuses: %+v", mode, second.Manifest.Summary)
		}
		if h2 := treeHashes(t, dir); !reflect.DeepEqual(h1, h2) {
			t.Fatalf("[%s] second apply changed files", mode)
		}
		ls, err := ledger.LoadState(dir)
		if err != nil {
			t.Fatal(err)
		}
		got := ls.Rules["lr-prop-a"].Status
		if mode == ledger.StandingAutoPromoteShadow && got != ledger.StatusProposed {
			t.Fatalf("shadow apply promoted lr-prop-a to %q", got)
		}
		if mode == ledger.StandingAutoPromoteActive && got != ledger.StatusActive {
			t.Fatalf("active apply did not promote lr-prop-a: %q", got)
		}
		if d := ls.Rules["lr-prop-a"].DistinctDays; len(d) != 1 {
			t.Fatalf("[%s] apply polluted legacy distinct_days: %v", mode, d)
		}
	}
}

// legacy054ClassifyOpsRunbook replicates the head of 0.5.4 entry.ClassifyOpsRunbook: an entry whose legacy class is
// ops_runbook (or a Tools entry) is recall-only and never enters standing.
func legacy054ClassifyOpsRunbook(e *entry.Entry) bool {
	return e.MemoryClass == entry.ClassOpsRunbook || e.Facet == entry.Tools
}

// legacy054WouldPromote replicates the 0.5.4 Record() auto-promotion predicate (>= 2 legacy distinct days).
func legacy054WouldPromote(r *ledger.LedgerRule) bool {
	return r != nil && r.MergedInto == "" && r.Status == ledger.StatusProposed && r.Origin != ledger.OriginSeedHypothesis &&
		len(r.DistinctDays) >= 2 && r.Kind != ledger.KindGuardrail
}

// N-1 "0.5.4 downgrade replay": apply (active) -> post-migration L0, user edit and tombstone -> rollback -> replay the
// 0.5.4 Record() and ClassifyOpsRunbook() predicates over every rule and entry.
func TestMigrateV06_RollbackLegacyReplay(t *testing.T) {
	dir := buildV06FixtureDir(t)
	runV06(t, MigrateV06Options{StateDir: dir, Mode: "apply", PromoteMode: ledger.StandingAutoPromoteActive})

	// The migrated state carries v0.6 fields and automatic promotions.
	ls, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r := ls.Rules["lr-prop-a"]; r.Status != ledger.StatusActive || r.PromotionBasis == nil || len(r.HydratedDays) == 0 {
		t.Fatalf("apply did not auto-promote with a basis: %+v", r)
	}
	if r := ls.Rules["lr-hard-a"]; r.Status != ledger.StatusActive || r.HardReason != "" {
		t.Fatalf("apply must not auto-escalate lr-hard-a: %+v", r)
	}
	// Seed a legacy violation_promoted hard rule so rollback coverage still verifies reverting it.
	ls.Rules["lr-hard-a"].Status = ledger.StatusHard
	ls.Rules["lr-hard-a"].HardReason = ledger.HardViolationPromoted
	stStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	envBefore := map[string]bool{}
	for id, e := range stStore.S.Entries {
		if e.MemoryClassV06 == entry.ClassEnvProcedure {
			envBefore[id] = true
		}
	}
	if len(envBefore) == 0 {
		t.Fatal("fixture: no env_procedure entry after apply")
	}

	// Post-migration activity: a new L0 entry, a user wording edit and a mark_wrong lineage tombstone.
	newEntry := &entry.Entry{
		ID: "i-new", Facet: entry.Judgement, Grain: entry.Action, Origin: entry.Behavior, Status: entry.Candidate,
		Text: "Prefer reversible changes when the blast radius is unclear", Count: 1, First: "2026-10-24", Last: "2026-10-24",
		Updated: "2026-10-24T09:00:00Z", Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-7",
			Day: "2026-10-24", Role: "user", Quote: "Keep it reversible"}},
	}
	stStore.S.Entries[newEntry.ID] = newEntry
	edit := &entry.UserEdit{Text: "Verify jar labels before stocking any pantry shelf", At: "2026-10-24T09:05:00Z"}
	stStore.S.Entries["i-a"].User = edit
	if err := stStore.Save(); err != nil {
		t.Fatal(err)
	}
	ls.Rules["lr-prop-a"].Text = edit.Text
	ls.Rules["lr-prop-a"].UserEdited = true
	ls.RejectedLineages = append(ls.RejectedLineages, entry.LineageTombstone{LedgerRef: "lr-wrong", EvidenceIDs: []string{"i-wrong"},
		MarkedBy: "hub_mark_wrong", MarkedAt: "2026-10-24"})
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	rep := runV06(t, MigrateV06Options{StateDir: dir, Mode: "rollback"})
	if rep.Rollback == nil || rep.Rollback.AutoPromotionsReverted != 1 || rep.Rollback.HardEscalationsReverted != 1 {
		t.Fatalf("rollback stats = %+v", rep.Rollback)
	}
	if !rep.LedgerWritten || !rep.StateWritten {
		t.Fatalf("rollback did not persist: %+v", rep)
	}

	// Ledger: every automatic promotion reverted, v0.6 fields gone, edits and tombstones kept, 0.5.4 replay inert.
	ls2, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ls2.HasV06Fields() {
		t.Fatal("ledger still carries v0.6 fields after rollback")
	}
	if r := ls2.Rules["lr-prop-a"]; r.Status != ledger.StatusProposed || !r.UserEdited || r.Text != edit.Text {
		t.Fatalf("lr-prop-a after rollback: %+v", r)
	}
	if r := ls2.Rules["lr-hard-a"]; r.Status != ledger.StatusActive || r.HardReason != "" || r.ConfirmedBy != "evidence_auto" {
		t.Fatalf("lr-hard-a after rollback: %+v", r)
	}
	if r := ls2.Rules["lr-user-hard"]; r.Status != ledger.StatusHard || r.HardReason != ledger.HardUserConfirmed {
		t.Fatalf("user [硬] touched by rollback: %+v", r)
	}
	if len(ls2.RejectedLineages) != 2 {
		t.Fatalf("tombstones after rollback = %+v", ls2.RejectedLineages)
	}
	for id, r := range ls2.Rules {
		if legacy054WouldPromote(r) {
			t.Errorf("0.5.4 Record() replay would promote %s", id)
		}
	}

	// Entries: no v0.6 field, the new entry and the user edit kept, env_procedure stays out of 0.5.4 standing.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for id, e := range st2.S.Entries {
		if entry.HasV06Fields(e) {
			t.Errorf("entry %s still carries v0.6 fields", id)
		}
	}
	ne := st2.S.Entries["i-new"]
	if ne == nil || ne.Text != newEntry.Text || len(ne.Evidence) != 1 || ne.Status != newEntry.Status {
		t.Fatalf("post-migration L0 entry lost or changed: %+v", ne)
	}
	if u := st2.S.Entries["i-a"].User; u == nil || *u != *edit {
		t.Fatalf("user edit lost: %+v", u)
	}
	envInStanding := 0
	for id := range envBefore {
		if !legacy054ClassifyOpsRunbook(st2.S.Entries[id]) {
			envInStanding++
		}
	}
	if envInStanding != 0 {
		t.Fatalf("%d env_procedure entries would enter 0.5.4 standing", envInStanding)
	}

	// Rollback is idempotent.
	h1 := treeHashes(t, dir)
	again := runV06(t, MigrateV06Options{StateDir: dir, Mode: "rollback"})
	if again.LedgerWritten || again.StateWritten || again.PortraitWritten || again.Rollback.Changed() {
		t.Fatalf("second rollback was not a no-op: %+v", again)
	}
	if h2 := treeHashes(t, dir); !reflect.DeepEqual(h1, h2) {
		t.Fatal("second rollback changed files")
	}
}

func TestMigrateV06Cmd_Flags(t *testing.T) {
	dir := buildV06FixtureDir(t)
	if err := migrateV06Cmd([]string{"-state", dir, "-dry", "-apply"}); err == nil {
		t.Fatal("two modes must be rejected")
	}
	if err := migrateV06Cmd([]string{"-state", dir, "-apply", "-out-dir", t.TempDir()}); err == nil {
		t.Fatal("-out-dir outside -dry must be rejected")
	}
	before := treeHashes(t, dir)
	if err := migrateV06Cmd([]string{"-state", dir, "-today", v06FixtureToday}); err != nil {
		t.Fatalf("default dry run: %v", err)
	}
	if after := treeHashes(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatal("default mode is not a dry run")
	}
}

// standing_auto_promote resolves env > setting > shadow, and shadow blocks all three paths through the policy
// the runtime hands to the ledger; active releases them.
func TestStandingAutoPromoteSwitch(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	cfg := curate.Defaults()
	if cfg.StandingAutoPromote != ledger.StandingAutoPromoteShadow || cfg.LedgerPolicy().IsActive() {
		t.Fatalf("default must be shadow, got %q", cfg.StandingAutoPromote)
	}
	cfg.StandingAutoPromote = "active"
	if !cfg.LedgerPolicy().IsActive() {
		t.Fatal("setting active must release the gate")
	}
	t.Setenv(curate.StandingAutoPromoteEnv, "shadow")
	if cfg.LedgerPolicy().IsActive() {
		t.Fatal("environment variable must override the setting")
	}
	t.Setenv(curate.StandingAutoPromoteEnv, "bogus")
	if cfg.LedgerPolicy().IsActive() {
		t.Fatal("an unknown value must mean shadow")
	}
	t.Setenv(curate.StandingAutoPromoteEnv, "")

	build := func() *ledger.State {
		s := ledger.NewState()
		s.Rules["lr-prop-a"] = &ledger.LedgerRule{
			ID: "lr-prop-a", Kind: ledger.KindRule, Scope: "global", Text: "Verify jar labels before stocking pantry shelves",
			Status: ledger.StatusProposed, Origin: ledger.OriginExtracted, EvidenceIDs: []string{"i-a"}, EvidenceCount: 3,
			DistinctDays: []string{"2026-10-05"}, HydratedDays: []string{"2026-10-05", "2026-10-14", "2026-10-22"},
			HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43"},
			HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
			FirstSeen:          "2026-10-05", LastEvidenceAt: "2026-10-22",
		}
		s.Rules["lr-hard-a"] = &ledger.LedgerRule{
			ID: "lr-hard-a", Kind: ledger.KindRule, Scope: "global", Text: "Never fake jam labels when the printer fails",
			Status: ledger.StatusActive, Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", EvidenceIDs: []string{"i-h"},
			EvidenceCount: 4, DistinctDays: []string{"2026-10-05"}, HydratedDays: []string{"2026-10-05", "2026-10-14", "2026-10-22"},
			HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43"},
			HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneHumanSession},
			ViolationCount:     2, ViolationDays: []string{"2026-10-20", "2026-10-22"},
			ViolationEvents: []ledger.SightingEvent{{ID: "vh1", Day: "2026-10-20"}, {ID: "vh2", Day: "2026-10-22"}},
			RecentViol14d:   2, FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-22", LastViolationAt: "2026-10-22",
		}
		s.Rules["lr-hot"] = &ledger.LedgerRule{
			ID: "lr-hot", Kind: ledger.KindRule, Scope: "global", Text: "Always sketch planting options in a structured chalk plan before digging",
			Status: ledger.StatusProposed, Origin: ledger.OriginExtracted, EvidenceIDs: []string{"i-hot"}, EvidenceCount: 1,
			DistinctDays: []string{"2026-10-22"}, HydratedDays: []string{"2026-10-22"}, HydratedWeeks: []string{"2026-W43"},
			HydratedSceneTypes: []string{entry.SceneAssistantChat}, ViolationCount: 1, ViolationDays: []string{"2026-10-22"},
			FirstSeen: "2026-10-22", LastEvidenceAt: "2026-10-22", LastViolationAt: "2026-10-22",
		}
		return s
	}

	cfg.StandingAutoPromote = "shadow"
	shadow := build()
	pol := cfg.LedgerPolicy()
	m := shadow.EvaluateAutoPromotions(nil, "2026-10-23", pol)
	if shadow.Rules["lr-prop-a"].Status != ledger.StatusProposed {
		t.Fatal("shadow: standing auto-promotion went live")
	}
	if shadow.Rules["lr-hard-a"].Status != ledger.StatusActive {
		t.Fatal("shadow: [硬] escalation went live")
	}
	if shadow.HotSlotEligible(shadow.Rules["lr-hot"], nil, "2026-10-23", pol) {
		t.Fatal("shadow: a new rule entered the Band 0 hot slot")
	}
	for _, it := range shadow.ExportStandingAsOf(nil, "2026-10-23", pol) {
		if it.ID == "lr-prop-a" || it.ID == "lr-hot" {
			t.Fatalf("shadow: %s exported as permanent standing", it.ID)
		}
	}
	for _, it := range shadow.ExportResidentWithPolicy(nil, "2026-10-23", pol) {
		if (it.ID == "lr-prop-a" || it.ID == "lr-hot") && (it.HotSlotEligible || !it.StandingDisqualified) {
			t.Fatalf("shadow: %s leaked into standing/hot-slot: %+v", it.ID, it)
		}
	}
	t.Run("shadow_tier1_disabled", func(t *testing.T) {
		t.Setenv(ledger.RecallTier1Env, "0")
		for _, it := range shadow.ExportResidentWithPolicy(nil, "2026-10-23", pol) {
			if it.ID == "lr-prop-a" || it.ID == "lr-hot" {
				t.Fatalf("shadow with Tier 1 disabled: %s exported as resident", it.ID)
			}
		}
	})
	if len(m.StandingCandidates) != 1 || len(m.HardCandidates) != 1 || len(m.HotSlotCandidates) != 1 {
		t.Fatalf("shadow manifest standing=%d hard=%d hot=%d", len(m.StandingCandidates), len(m.HardCandidates), len(m.HotSlotCandidates))
	}

	cfg.StandingAutoPromote = "active"
	active := build()
	pol = cfg.LedgerPolicy()
	mActive := active.EvaluateAutoPromotions(nil, "2026-10-23", pol)
	if r := active.Rules["lr-prop-a"]; r.Status != ledger.StatusActive || r.PromotionBasis == nil {
		t.Fatalf("active: standing promotion blocked: %+v", r)
	}
	if r := active.Rules["lr-hard-a"]; r.Status != ledger.StatusActive || r.HardReason != "" {
		t.Fatalf("active: lr-hard-a must remain active (auto hard escalation disabled): %+v", r)
	}
	if len(mActive.HardCandidates) != 1 || mActive.HardCandidates[0].RuleID != "lr-hard-a" {
		t.Fatalf("active: expected lr-hard-a listed in shadow HardCandidates: %+v", mActive.HardCandidates)
	}
	if !active.HotSlotEligible(active.Rules["lr-hot"], nil, "2026-10-23", pol) {
		t.Fatal("active: Band 0 hot slot still blocked")
	}
}

// #20694: write_policies in persona-extension.json equal the connector initialize manifest, name only rulebook
// write actions the connector serves with a top-level string `rulebook` argument, and pass the hub's name checks.
func TestWritePoliciesMatchInitializeManifest(t *testing.T) {
	type policy struct {
		Action      string `json:"action"`
		Reversible  bool   `json:"reversible"`
		ResourceArg string `json:"resource_arg"`
		Ledger      string `json:"ledger"`
	}
	type connector struct {
		ID            string   `json:"id"`
		WritePolicies []policy `json:"write_policies"`
	}
	var pkg struct {
		Contributes struct {
			Connectors []connector `json:"connectors"`
		} `json:"contributes"`
		Permissions struct {
			Hub []string `json:"hub"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(authorManifest, &pkg); err != nil {
		t.Fatal(err)
	}
	// initialize returns {"connectors": manifestConnectors()} (app.init), byte-for-byte the packaged manifest's list.
	var packaged struct {
		Contributes struct {
			Connectors json.RawMessage `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &packaged); err != nil {
		t.Fatal(err)
	}
	if string(manifestConnectors()) != string(packaged.Contributes.Connectors) {
		t.Fatal("initialize connectors differ from the packaged manifest")
	}
	var initConns []connector
	if err := json.Unmarshal(manifestConnectors(), &initConns); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(initConns, pkg.Contributes.Connectors) {
		t.Fatalf("manifestConnectors() differs from contributes.connectors")
	}
	if len(pkg.Contributes.Connectors) != 1 {
		t.Fatalf("connectors = %+v", pkg.Contributes.Connectors)
	}
	c := pkg.Contributes.Connectors[0]
	var actions []string
	for _, p := range c.WritePolicies {
		actions = append(actions, p.Action)
		if p != (policy{Action: p.Action, Reversible: true, ResourceArg: "rulebook", Ledger: "rulebook"}) {
			t.Errorf("policy %+v is not {reversible, rulebook, rulebook}", p)
		}
	}
	sort.Strings(actions)
	if want := []string{"enkeep_rule_import", "enkeep_rule_retire", "enkeep_rule_upsert"}; !reflect.DeepEqual(actions, want) {
		t.Fatalf("write_policies actions = %v, want %v", actions, want)
	}

	// The hub refuses outbound, financial, irreversible and credential words in a policy's action name.
	refused := map[string]bool{}
	for _, w := range strings.Fields("send reply forward comment publish share invite react buy purchase pay charge order " +
		"subscribe delete remove destroy erase purge trash archive move close cancel revoke reset drop wipe uninstall " +
		"secret credential token password key login logout auth oauth signin pin otp") {
		refused[w] = true
	}
	served := map[string]tool{}
	for _, tl := range writeTools {
		served[tl.Name] = tl
	}
	for _, act := range actions {
		if !strings.HasPrefix(act, c.ID+"_") {
			t.Errorf("%s does not start with the connector id", act)
		}
		for _, w := range strings.Split(strings.TrimPrefix(act, c.ID+"_"), "_") {
			if refused[w] {
				t.Errorf("%s contains the refused word %q", act, w)
			}
		}
		tl, ok := served[act]
		if !ok {
			t.Errorf("%s is not a served write tool", act)
			continue
		}
		raw, _ := json.Marshal(tl.InputSchema)
		var sch struct {
			Required   []string                  `json:"required"`
			Properties map[string]map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(raw, &sch); err != nil {
			t.Fatal(err)
		}
		if sch.Properties["rulebook"]["type"] != "string" {
			t.Errorf("%s has no top-level string rulebook argument", act)
		}
		required := false
		for _, r := range sch.Required {
			required = required || r == "rulebook"
		}
		if !required {
			t.Errorf("%s does not require rulebook", act)
		}
	}
	hasScope := false
	for _, s := range pkg.Permissions.Hub {
		hasScope = hasScope || s == "assistant.entries.write"
	}
	if !hasScope {
		t.Fatal("permissions.hub lacks assistant.entries.write")
	}
}
