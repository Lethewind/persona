package main

// Synthetic, offline tests for the applicability-import command. The state,
// input and expectation files are generated in a temporary directory; every
// id is a synth-* placeholder and no entry body or message text is real.

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthImportSeedEntry(id string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Seed,
		Text:   "Synthetic legacy-import rule.",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Seed: &entry.SeedInfo{Source: "legacy-archive", ID: "r-" + id, Kind: "rule", Confirmed: "2026-11-10",
			Imported: "2026-11-30T00:00:00Z", Text: "Synthetic legacy-import rule."},
	}
}

func synthImportMainEntry(id string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Synthetic main-conversation rule.", First: "2026-12-01", Last: "2026-12-01",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-main-" + id, Day: "2026-12-01",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	}
}

// buildApplicabilityImportFixture writes a synthetic state directory with
// legacy-import style entries, main-conversation entries, two hard-boundary
// stand-ins, and one fact correction line.
func buildApplicabilityImportFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"synth-60", "synth-69", "synth-55", "synth-3"} {
		st.S.Entries[id] = synthImportSeedEntry(id)
	}
	for _, id := range []string{"synth-51", "synth-62", "synth-84", "synth-12", "synth-74", "synth-58", "synth-70", "synth-hard-a", "synth-hard-b"} {
		st.S.Entries[id] = synthImportMainEntry(id)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendCorrection(dir, settle.CorrectionEvent{
		ID: "ct-synth-fact-1", At: "2026-12-05T08:00:00Z", Type: settle.CorrectionTombstone,
		Slot: "self|career.level", ValueFP: settle.Fingerprint("self|career.level", "synth-level-a"),
		Ref: settle.CorrectionRef{Source: "S1", Ref: "chats/synth-fact-unit", Day: "2026-12-04", N: 2},
		By:  settle.CorrectionByTool,
	}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func userBasis(ref string) map[string]any {
	return map[string]any{"kind": "user_said", "source": "S1", "ref": ref, "day": "2026-12-06", "n": 1}
}

func readingBasis(ref string) map[string]any {
	return map[string]any{"kind": "draft_ruling", "ref": ref, "day": "2026-12-06"}
}

// synthImportInput is a synthetic one-off batch: narrowings, a reshaped
// main-conversation rule, and reading narrowings.
func synthImportInput() map[string]any {
	return map[string]any{
		"events": []map[string]any{
			{"label": "seed-narrow-a", "entry": "synth-60", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "user", "basis": userBasis("chats/synth-main-u1")},
			{"label": "seed-narrow-b", "entry": "synth-69", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "user", "basis": userBasis("chats/synth-main-u2")},
			{"label": "main-reshape", "entry": "synth-51", "type": "not_applicable_here", "dimension": "place", "all": true, "by": "user", "basis": userBasis("chats/synth-main-u3")},
			{"label": "main-reshape", "entry": "synth-51", "type": "applies_here_too", "dimension": "place", "place": map[string]any{"system": "persona", "task": "chats/synth-task-51"}, "by": "user", "basis": userBasis("chats/synth-main-u3")},
			{"label": "main-reshape", "entry": "synth-51", "type": "not_applicable_here", "dimension": "actor", "all": true, "by": "user", "basis": userBasis("chats/synth-main-u3")},
			{"label": "main-reshape", "entry": "synth-51", "type": "applies_here_too", "dimension": "actor", "actor": "worker", "by": "user", "basis": userBasis("chats/synth-main-u3")},
			{"label": "seed-reading-narrow", "entry": "synth-55", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-row-55")},
			{"label": "worker-reading-a", "entry": "synth-62", "type": "not_applicable_here", "dimension": "actor", "actor": "worker", "by": "reading", "basis": readingBasis("draft/synth-row-62")},
			{"label": "worker-reading-b", "entry": "synth-84", "type": "not_applicable_here", "dimension": "actor", "actor": "worker", "by": "reading", "basis": readingBasis("draft/synth-row-84")},
		},
	}
}

// seedSynthPairs writes two pre-existing pair lines directly to
// applicability-pairs.jsonl so -revoke pair tests exercise revocation without
// relying on batch pair import (which is refused while no runtime reads pairs).
func seedSynthPairs(t *testing.T, dir string) []string {
	t.Helper()
	p1 := store.FinalizeApplicabilityPairEvent(store.ApplicabilityPairEvent{
		At:     "2026-12-07T10:00:00Z",
		Type:   store.ApplicabilityPairType,
		A:      "synth-12",
		B:      "synth-74",
		By:     settle.ApplicabilityByReading,
		Basis:  settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-pair-1", Day: "2026-12-06"},
		Reason: "synthetic pair a",
	})
	p2 := store.FinalizeApplicabilityPairEvent(store.ApplicabilityPairEvent{
		At:     "2026-12-07T10:00:00Z",
		Type:   store.ApplicabilityPairType,
		A:      "synth-58",
		B:      "synth-70",
		By:     settle.ApplicabilityByReading,
		Basis:  settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-pair-2", Day: "2026-12-06"},
		Reason: "synthetic pair b",
	})
	written, _, err := store.AppendApplicabilityPairs(dir, []store.ApplicabilityPairEvent{p1, p2})
	if err != nil || len(written) != 2 {
		t.Fatalf("seedSynthPairs: written=%v err=%v", written, err)
	}
	return written
}

func synthImportExpect() map[string]any {
	row := func(id, main string) map[string]any { return map[string]any{"entry": id, "main": main} }
	return map[string]any{"entries": []map[string]any{
		row("synth-60", "hidden"), row("synth-69", "hidden"), row("synth-51", "hidden"), row("synth-55", "hidden"),
		row("synth-62", "shown"), row("synth-84", "shown"), row("synth-12", "shown"), row("synth-74", "shown"),
		row("synth-58", "shown"), row("synth-70", "shown"), row("synth-3", "shown"),
		row("synth-hard-a", "shown"), row("synth-hard-b", "shown"),
	}}
}

func writeSynthJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "synth.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// snapshotTree records every file under dir (relative path, mode, bytes).
func snapshotTree(t *testing.T, dir string) string {
	t.Helper()
	var rows []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		row := rel + " " + info.Mode().String()
		if !d.IsDir() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			row += " " + string(b)
		}
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(rows)
	return strings.Join(rows, "\n")
}

func fixedImportClock(t *testing.T) {
	t.Helper()
	old := applicabilityImportNow
	applicabilityImportNow = func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { applicabilityImportNow = old })
}

func applicabilityEntryRow(t *testing.T, rep *applicabilityImportReport, id string) applicabilityImportEntryRow {
	t.Helper()
	for _, r := range rep.Entries {
		if r.Entry == id {
			return r
		}
	}
	t.Fatalf("entry %s not in report %+v", id, rep.Entries)
	return applicabilityImportEntryRow{}
}

// Import: the dry run writes nothing, reports before/after, and matches the
// expectation (the intended hides, nothing else goes from shown to hidden, the
// hard-boundary stand-ins unaffected).
func TestApplicabilityImportDryRunWritesNothing(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	before := snapshotTree(t, dir)
	rep, err := runApplicabilityImport(applicabilityImportOpts{
		StateDir: dir, InputPath: writeSynthJSON(t, synthImportInput()), ExpectPath: writeSynthJSON(t, synthImportExpect()), DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if after := snapshotTree(t, dir); after != before {
		t.Fatalf("dry run changed the state directory:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if rep.Mode != "dry_run" || rep.Written != 0 || len(rep.Events) != 9 || len(rep.Pairs) != 0 {
		t.Fatalf("report header = mode %s written %d events %d pairs %d", rep.Mode, rep.Written, len(rep.Events), len(rep.Pairs))
	}
	for _, ev := range rep.Events {
		if ev.Status != "new" || !strings.HasPrefix(ev.ID, settle.ApplicabilityLogIDPrefix) {
			t.Errorf("event row %+v", ev)
		}
	}
	if len(rep.Mismatches) != 0 {
		t.Fatalf("mismatches = %+v", rep.Mismatches)
	}
	hidden := append([]string{}, rep.ShownToHidden...)
	sort.Strings(hidden)
	if strings.Join(hidden, ",") != "synth-51,synth-55,synth-60,synth-69" {
		t.Fatalf("shown_to_hidden = %v", hidden)
	}
	if r := applicabilityEntryRow(t, rep, "synth-60"); !r.Before.Shown || r.After.Shown || r.After.Reason != string(settle.HideActorCorrected) || !r.Changed {
		t.Fatalf("synth-60 row = %+v", r)
	}
	if r := applicabilityEntryRow(t, rep, "synth-51"); r.After.Shown || r.After.Reason != string(settle.HideActorCorrected) {
		t.Fatalf("synth-51 must be hidden in the main conversation by the actor narrowing: %+v", r)
	}
	if r := applicabilityEntryRow(t, rep, "synth-62"); !r.After.Shown || r.Changed {
		t.Fatalf("synth-62 (worker-only narrowing) must stay shown in the main conversation: %+v", r)
	}
	for _, id := range []string{"synth-hard-a", "synth-hard-b"} {
		if r := applicabilityEntryRow(t, rep, id); !r.Before.Shown || !r.After.Shown {
			t.Fatalf("%s must be unaffected: %+v", id, r)
		}
	}

	// A wrong expectation is reported, not silently accepted.
	wrong := synthImportExpect()
	wrong["entries"] = append(wrong["entries"].([]map[string]any), map[string]any{"entry": "synth-missing", "main": "shown"})
	wrong["entries"].([]map[string]any)[0]["main"] = "shown"
	rep2, err := runApplicabilityImport(applicabilityImportOpts{
		StateDir: dir, InputPath: writeSynthJSON(t, synthImportInput()), ExpectPath: writeSynthJSON(t, wrong), DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep2.Mismatches) != 2 {
		t.Fatalf("want 2 mismatches, got %+v", rep2.Mismatches)
	}
}

// Import: the same input run twice writes once.
func TestApplicabilityImportTwiceWritesOnce(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	in := writeSynthJSON(t, synthImportInput())
	rep, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: in})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != "write" || rep.Written != 9 || rep.Skipped != 0 {
		t.Fatalf("first run: mode %s written %d skipped %d", rep.Mode, rep.Written, rep.Skipped)
	}
	logBytes, err := os.ReadFile(store.ApplicabilityCorrectionsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(logBytes, []byte("\n")); n != 9 {
		t.Fatalf("log lines = %d, want 9", n)
	}
	if _, err := os.Stat(store.ApplicabilityPairsPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("pairs file must not be created when no pairs are written: err=%v", err)
	}
	info, err := os.Stat(store.ApplicabilityCorrectionsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("%s: perm %o, want 0600", store.ApplicabilityCorrectionsFile, perm)
	}

	// A later run of the same input: nothing new.
	applicabilityImportNow = func() time.Time { return time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC) }
	rep2, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: in})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Written != 0 || rep2.Skipped != 9 {
		t.Fatalf("second run: written %d skipped %d", rep2.Written, rep2.Skipped)
	}
	for _, ev := range rep2.Events {
		if ev.Status != "already_present" {
			t.Fatalf("second run event status %+v", ev)
		}
	}
	logAgain, _ := os.ReadFile(store.ApplicabilityCorrectionsPath(dir))
	if !bytes.Equal(logBytes, logAgain) {
		t.Fatal("the second run changed the log file")
	}
	// Written lines read back cleanly and keep their grades.
	events, issues, err := store.LoadApplicabilityCorrections(dir)
	if err != nil || len(issues) != 0 || len(events) != 9 {
		t.Fatalf("read back: %d events, issues %+v, err %v", len(events), issues, err)
	}
	users := 0
	for _, ev := range events {
		if ev.By == settle.ApplicabilityByUser {
			users++
		}
	}
	if users != 6 {
		t.Fatalf("user lines = %d, want 6", users)
	}
}

// Import and pairs: a revoke only appends and restores the earlier result; a
// pair revoke only appends to the pair file; repeating a revoke writes
// nothing.
func TestApplicabilityImportRevokeOnlyAppends(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	rep, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: writeSynthJSON(t, synthImportInput())})
	if err != nil {
		t.Fatal(err)
	}
	seededPairs := seedSynthPairs(t, dir)
	var target, pairID string
	for _, ev := range rep.Events {
		if ev.Entry == "synth-60" {
			target = ev.ID
		}
	}
	pairID = seededPairs[0]
	stateBefore, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	logBefore, _ := os.ReadFile(store.ApplicabilityCorrectionsPath(dir))
	pairsBefore, _ := os.ReadFile(store.ApplicabilityPairsPath(dir))

	// Dry-run revoke: reports the entry coming back, writes nothing.
	dry, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Revoke: target, Reason: "synthetic: speaker mislabelled", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if r := applicabilityEntryRow(t, dry, "synth-60"); r.Before.Shown || !r.After.Shown || dry.Mode != "revoke_dry_run" {
		t.Fatalf("dry revoke row %+v mode %s", r, dry.Mode)
	}
	if b, _ := os.ReadFile(store.ApplicabilityCorrectionsPath(dir)); !bytes.Equal(b, logBefore) {
		t.Fatal("a dry revoke wrote to the log")
	}

	rv, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, Revoke: target, Reason: "synthetic: speaker mislabelled"})
	if err != nil {
		t.Fatal(err)
	}
	if rv.Written != 1 || rv.Events[0].Type != string(settle.ApplicabilityRevoke) || rv.Events[0].By != "user" {
		t.Fatalf("revoke report %+v", rv)
	}
	logAfter, _ := os.ReadFile(store.ApplicabilityCorrectionsPath(dir))
	if !bytes.HasPrefix(logAfter, logBefore) || bytes.Count(logAfter, []byte("\n")) != bytes.Count(logBefore, []byte("\n"))+1 {
		t.Fatal("revoke must append exactly one line and keep every earlier byte")
	}
	if r := applicabilityEntryRow(t, rv, "synth-60"); !r.After.Shown {
		t.Fatalf("synth-60 must be carried again after the revoke: %+v", r)
	}

	again, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, Revoke: target, Reason: "synthetic: speaker mislabelled"})
	if err != nil {
		t.Fatal(err)
	}
	if again.Written != 0 {
		t.Fatalf("repeating a revoke wrote %d lines", again.Written)
	}

	prv, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, Revoke: pairID, Reason: "synthetic: not a pair"})
	if err != nil {
		t.Fatal(err)
	}
	pairsAfter, _ := os.ReadFile(store.ApplicabilityPairsPath(dir))
	if prv.Written != 1 || !bytes.HasPrefix(pairsAfter, pairsBefore) || len(pairsAfter) <= len(pairsBefore) {
		t.Fatalf("pair revoke must only append: written %d", prv.Written)
	}
	all, _, _ := store.LoadApplicabilityPairs(dir)
	if active := store.ActiveApplicabilityPairs(all); len(active) != 1 || active[0].A != "synth-58" || active[0].B != "synth-70" {
		t.Fatalf("active pairs after revoke = %+v", active)
	}
	// The paired entries, their ids and evidence are untouched.
	if stateAfter, _ := os.ReadFile(filepath.Join(dir, "state.json")); !bytes.Equal(stateBefore, stateAfter) {
		t.Fatal("state.json changed")
	}
	if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, Revoke: "ac-synth-unknown", Reason: "x"}); err == nil {
		t.Fatal("revoking an unknown id must fail")
	}
	if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, Revoke: target}); err == nil {
		t.Fatal("a revoke without a reason must fail")
	}
}

// Import: a user line without a main-conversation, phone or relayed basis
// refuses the whole batch; so do unknown fields, periodic lines, a reading
// revoke of a user line, and an entry that is not in the state.
func TestApplicabilityImportRefusesWholeBatch(t *testing.T) {
	fixedImportClock(t)
	cases := map[string]func(map[string]any){
		"user line without basis": func(in map[string]any) {
			delete(in["events"].([]map[string]any)[0], "basis")
		},
		"user line from a draft": func(in map[string]any) {
			in["events"].([]map[string]any)[1]["basis"] = readingBasis("draft/synth-x")
		},
		"user line from a coding session": func(in map[string]any) {
			in["events"].([]map[string]any)[1]["basis"] = map[string]any{"kind": "coding_session", "ref": "agents/synth-x", "day": "2026-12-06"}
		},
		"body text field": func(in map[string]any) {
			in["events"].([]map[string]any)[0]["text"] = "synthetic body"
		},
		"periodic line": func(in map[string]any) {
			e := in["events"].([]map[string]any)[6]
			e["by"] = "periodic"
			e["basis"] = map[string]any{"kind": "periodic_suggestion", "ref": "suggestions/synth-1", "day": "2026-12-06"}
		},
		"reading widens everywhere": func(in map[string]any) {
			e := in["events"].([]map[string]any)[6]
			e["type"] = "applies_here_too"
			delete(e, "actor")
			e["all"] = true
		},
		"user said from a coding-session source": func(in map[string]any) {
			in["events"].([]map[string]any)[1]["basis"] = map[string]any{"kind": "user_said", "source": "S3", "ref": "chats/synth-x", "day": "2026-12-06"}
		},
		"user said from an agents ref": func(in map[string]any) {
			in["events"].([]map[string]any)[1]["basis"] = map[string]any{"kind": "user_said", "source": "S1", "ref": "agents/synth-host/s1", "day": "2026-12-06"}
		},
		"user said from a draft ref": func(in map[string]any) {
			in["events"].([]map[string]any)[1]["basis"] = map[string]any{"kind": "user_said", "ref": "draft/synth-row-x", "day": "2026-12-06"}
		},
		"reading widens a whole system": func(in map[string]any) {
			e := in["events"].([]map[string]any)[6]
			e["type"] = "applies_here_too"
			e["dimension"] = "place"
			delete(e, "actor")
			e["place"] = map[string]any{"system": "persona"}
		},
		"unknown entry": func(in map[string]any) {
			in["events"].([]map[string]any)[0]["entry"] = "synth-not-in-state"
		},
		"pairs refused without runtime reader": func(in map[string]any) {
			in["pairs"] = []map[string]any{
				{"label": "pair-a", "a": "synth-12", "b": "synth-74", "by": "reading", "basis": readingBasis("draft/synth-pair-1")},
			}
		},
		"portrait carrier refused": func(in map[string]any) {
			in["events"].([]map[string]any)[0]["entry"] = "pt-0011223344"
		},
		"whole_system on project exclusion refused": func(in map[string]any) {
			e := in["events"].([]map[string]any)[0]
			e["dimension"] = "place"
			delete(e, "actor")
			e["place"] = map[string]any{"system": "persona", "project": "project-orchard"}
			e["whole_system"] = true
		},
		"whole_system on actor exclusion refused": func(in map[string]any) {
			in["events"].([]map[string]any)[0]["whole_system"] = true
		},
		"whole_system on applies_here_too refused": func(in map[string]any) {
			e := in["events"].([]map[string]any)[0]
			e["type"] = "applies_here_too"
			e["dimension"] = "place"
			delete(e, "actor")
			e["place"] = map[string]any{"system": "persona"}
			e["whole_system"] = true
		},
		"revoke of an unknown id": func(in map[string]any) {
			in["events"] = append(in["events"].([]map[string]any), map[string]any{
				"entry": "synth-60", "type": "revoke_applicability", "revokes": "ac-synth-unknown", "by": "user", "basis": userBasis("chats/synth-main-u9"),
			})
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			dir := buildApplicabilityImportFixture(t)
			before := snapshotTree(t, dir)
			in := synthImportInput()
			mutate(in)
			if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: writeSynthJSON(t, in)}); err == nil {
				t.Fatal("batch accepted, want refused")
			}
			if after := snapshotTree(t, dir); after != before {
				t.Fatal("a refused batch changed the state directory")
			}
		})
	}

	// A reading revoke of a user line already in the log is refused too.
	dir := buildApplicabilityImportFixture(t)
	rep, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: writeSynthJSON(t, synthImportInput())})
	if err != nil {
		t.Fatal(err)
	}
	userID := rep.Events[0].ID
	bad := map[string]any{"events": []map[string]any{{
		"entry": "synth-60", "type": "revoke_applicability", "revokes": userID, "by": "reading", "basis": readingBasis("draft/synth-row-60"),
	}}}
	logBefore, _ := os.ReadFile(store.ApplicabilityCorrectionsPath(dir))
	if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: writeSynthJSON(t, bad)}); err == nil {
		t.Fatal("a reading revoke of a user line must be refused")
	}
	if logAfter, _ := os.ReadFile(store.ApplicabilityCorrectionsPath(dir)); !bytes.Equal(logBefore, logAfter) {
		t.Fatal("a refused revoke wrote to the log")
	}

	// A revoke that names a line of another entry group would never take
	// effect, so it is refused.
	cross := map[string]any{"events": []map[string]any{{
		"entry": "synth-69", "type": "revoke_applicability", "revokes": userID, "by": "user", "basis": userBasis("chats/synth-main-u9"),
	}}}
	if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: writeSynthJSON(t, cross)}); err == nil {
		t.Fatal("a revoke across entry groups must be refused")
	}
	// Anything after the one JSON object in the input is refused.
	raw, err := json.Marshal(synthImportInput())
	if err != nil {
		t.Fatal(err)
	}
	trailing := filepath.Join(t.TempDir(), "trailing.json")
	if err := os.WriteFile(trailing, append(raw, []byte(` {"events":[]}`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, InputPath: trailing}); err == nil {
		t.Fatal("trailing content after the input object must be refused")
	}
	if logAfter, _ := os.ReadFile(store.ApplicabilityCorrectionsPath(dir)); !bytes.Equal(logBefore, logAfter) {
		t.Fatal("a refused batch wrote to the log")
	}
}

// Acceptance: the fact correction file and what its readers produce are
// byte-identical before and after a full import, revoke and pair run.
func TestApplicabilityImportLeavesFactCorrectionReadersUnchanged(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	snapshot := func() (raw, read, selfCard []byte) {
		raw, err := os.ReadFile(store.CorrectionsPath(dir))
		if err != nil {
			t.Fatal(err)
		}
		events, issues, err := store.LoadCorrectionIssues(dir)
		if err != nil {
			t.Fatal(err)
		}
		read, _ = json.Marshal(struct {
			E []settle.CorrectionEvent `json:"e"`
			I []settle.DecodeIssue     `json:"i"`
		}{events, issues})
		st, err := store.Load(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		selfCard, _ = json.Marshal(selfCardSlotInputsFromStateWithSharedClaims(st, dir, "2026-12-07", buildSharedClaimsInput(st, dir, curate.NormalizeClaimsRead(os.Getenv(curate.ClaimsReadEnv)), nil, nil, false), nil))
		return raw, read, selfCard
	}
	raw1, read1, card1 := snapshot()

	seededPairs := seedSynthPairs(t, dir)
	rep, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: writeSynthJSON(t, synthImportInput())})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, Revoke: rep.Events[0].ID, Reason: "synthetic"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, Revoke: seededPairs[0], Reason: "synthetic"}); err != nil {
		t.Fatal(err)
	}

	raw2, read2, card2 := snapshot()
	if !bytes.Equal(raw1, raw2) {
		t.Fatal("corrections.jsonl changed")
	}
	if !bytes.Equal(read1, read2) {
		t.Fatal("the corrections.jsonl reader output changed")
	}
	if !bytes.Equal(card1, card2) {
		t.Fatal("the self-card slot inputs changed")
	}
}

// The command entry point parses its flags and refuses ambiguous use.
func TestApplicabilityImportCmdFlags(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	if err := applicabilityImportCmd([]string{"-state", dir}); err == nil {
		t.Fatal("neither -in nor -revoke must fail")
	}
	if err := applicabilityImportCmd([]string{"-state", dir, "-in", "x", "-revoke", "y"}); err == nil {
		t.Fatal("both -in and -revoke must fail")
	}
	if err := applicabilityImportCmd([]string{"-in", "x"}); err == nil {
		t.Fatal("missing -state must fail")
	}
	before := snapshotTree(t, dir)
	stdout := os.Stdout
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	os.Stdout = devnull
	err = applicabilityImportCmd([]string{"-state", dir, "-in", writeSynthJSON(t, synthImportInput()), "-dry-run"})
	os.Stdout = stdout
	if err != nil {
		t.Fatal(err)
	}
	if snapshotTree(t, dir) != before {
		t.Fatal("-dry-run through the command wrote to the state directory")
	}
}

// runImportCmdJSON runs the command entry point and decodes the report it
// prints. A failed run returns its error and no report.
func runImportCmdJSON(t *testing.T, args ...string) (*applicabilityImportReport, error) {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "report-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stdout := os.Stdout
	os.Stdout = out
	runErr := applicabilityImportCmd(args)
	os.Stdout = stdout
	if runErr != nil {
		return nil, runErr
	}
	raw, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	var rep applicabilityImportReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("decode report: %v\n%s", err, raw)
	}
	return &rep, nil
}

// The command reads by default and writes only with -apply; a stray
// positional argument and an expectation that does not hold both refuse to
// write.
func TestApplicabilityImportCmdWritesOnlyWithApply(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	in := writeSynthJSON(t, synthImportInput())
	before := snapshotTree(t, dir)

	rep, err := runImportCmdJSON(t, "-state", dir, "-in", in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != "dry_run" || rep.Written != 0 || snapshotTree(t, dir) != before {
		t.Fatalf("without -apply the command must only read: mode %s written %d", rep.Mode, rep.Written)
	}
	if _, err := runImportCmdJSON(t, "-state", dir, "-in", in, "dry-run"); err == nil {
		t.Fatal("a stray positional argument must be refused")
	}
	if _, err := runImportCmdJSON(t, "-state", dir, "-in", in, "-apply", "extra"); err == nil {
		t.Fatal("a stray positional argument after -apply must be refused")
	}
	wrong := synthImportExpect()
	wrong["entries"].([]map[string]any)[0]["main"] = "shown"
	if _, err := runImportCmdJSON(t, "-state", dir, "-in", in, "-expect", writeSynthJSON(t, wrong), "-apply"); err == nil {
		t.Fatal("-apply with an expectation that does not hold must be refused")
	}
	if snapshotTree(t, dir) != before {
		t.Fatal("a refused run changed the state directory")
	}

	rep, err = runImportCmdJSON(t, "-state", dir, "-in", in, "-expect", writeSynthJSON(t, synthImportExpect()), "-apply")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != "write" || rep.Written != 9 {
		t.Fatalf("-apply: mode %s written %d", rep.Mode, rep.Written)
	}
}

// The before/after report reads a global scope on an old entry as the old
// default fill unless told otherwise, and always does so for an entry marked
// as default-filled: a legacy-import rule keeps its source note.
func TestApplicabilityImportLegacyGlobalCite(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	in := writeSynthJSON(t, synthImportInput())
	yes, no := true, false
	expectCite := func(cite *bool) string {
		return writeSynthJSON(t, map[string]any{"entries": []map[string]any{{"entry": "synth-3", "main": "shown", "cite": cite}}})
	}

	rep, err := runImportCmdJSON(t, "-state", dir, "-in", in, "-expect", expectCite(&yes))
	if err != nil {
		t.Fatal(err)
	}
	if r := applicabilityEntryRow(t, rep, "synth-3"); !r.After.Shown || !r.After.Cite || len(rep.Mismatches) != 0 {
		t.Fatalf("default: a legacy-import rule must be shown with its source note: %+v mismatches %+v", r, rep.Mismatches)
	}
	rep, err = runImportCmdJSON(t, "-state", dir, "-in", in, "-expect", expectCite(&no))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Mismatches) != 1 {
		t.Fatalf("default: cite=false must be reported as a mismatch: %+v", rep.Mismatches)
	}
	rep, err = runImportCmdJSON(t, "-state", dir, "-in", in, "-legacy-global=false", "-expect", expectCite(&no))
	if err != nil {
		t.Fatal(err)
	}
	if r := applicabilityEntryRow(t, rep, "synth-3"); !r.After.Shown || r.After.Cite || len(rep.Mismatches) != 0 {
		t.Fatalf("-legacy-global=false: an explicit global carries no source note: %+v mismatches %+v", r, rep.Mismatches)
	}

	// An entry marked as default-filled reads as unstated even with
	// -legacy-global=false.
	e := synthImportSeedEntry("synth-defaulted")
	e.ScopeDefaulted = true
	plain := synthImportSeedEntry("synth-explicit")
	emptyIdx := settle.NewApplicabilityCorrectionIndex(nil)
	emptyClaims := buildSharedClaimsInputFromLog(nil, curate.ClaimsReadOff, nil, nil, nil)
	if got := applicabilityMainMatchIndexed(e, emptyClaims, emptyIdx, false, "2026-12-07", curate.ClaimsReadOff); !got.Shown || !got.Cite {
		t.Fatalf("a default-filled global must keep its source note: %+v", got)
	}
	if got := applicabilityMainMatchIndexed(plain, emptyClaims, emptyIdx, false, "2026-12-07", curate.ClaimsReadOff); !got.Shown || got.Cite {
		t.Fatalf("an explicit global with legacy reading off carries no source note: %+v", got)
	}
}

// A mistaken revoke can itself be revoked: the entry goes back to the result
// of the original correction, and repeating that revoke writes nothing.
func TestApplicabilityImportRevokeOfRevoke(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	rep, err := runImportCmdJSON(t, "-state", dir, "-in", writeSynthJSON(t, synthImportInput()), "-apply")
	if err != nil {
		t.Fatal(err)
	}
	var target string
	for _, ev := range rep.Events {
		if ev.Entry == "synth-60" {
			target = ev.ID
		}
	}
	rv, err := runImportCmdJSON(t, "-state", dir, "-revoke", target, "-reason", "synthetic: wrong call", "-apply")
	if err != nil {
		t.Fatal(err)
	}
	if r := applicabilityEntryRow(t, rv, "synth-60"); !r.After.Shown {
		t.Fatalf("after the revoke synth-60 must be carried: %+v", r)
	}
	back, err := runImportCmdJSON(t, "-state", dir, "-revoke", rv.Events[0].ID, "-reason", "synthetic: the revoke was the mistake", "-apply")
	if err != nil {
		t.Fatalf("revoking a revoke must be allowed: %v", err)
	}
	if back.Written != 1 {
		t.Fatalf("revoke of a revoke wrote %d lines", back.Written)
	}
	if r := applicabilityEntryRow(t, back, "synth-60"); r.After.Shown || r.After.Reason != string(settle.HideActorCorrected) {
		t.Fatalf("after revoking the revoke synth-60 must be hidden again: %+v", r)
	}
	seededPairs := seedSynthPairs(t, dir)
	// The pair file: a revoke of a pair revoke brings the pair back.
	prv, err := runImportCmdJSON(t, "-state", dir, "-revoke", seededPairs[0], "-reason", "synthetic: not a pair", "-apply")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runImportCmdJSON(t, "-state", dir, "-revoke", prv.Pairs[0].ID, "-reason", "synthetic: it was a pair", "-apply"); err != nil {
		t.Fatalf("revoking a pair revoke must be allowed: %v", err)
	}
	all, _, _ := store.LoadApplicabilityPairs(dir)
	if active := store.ActiveApplicabilityPairs(all); len(active) != 2 {
		t.Fatalf("both pairs must be active again: %+v", active)
	}
}

func synthImportLevelEntry(id, value, ref string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Persona, Grain: entry.Action, Type: "career.level",
		Text:    "Synthetic slot entry " + id,
		Subject: "self", Predicate: "career.level", Target: value,
		Status: entry.Stable, First: "2026-12-01", Last: "2026-12-04",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: ref, Day: "2026-12-01", N: 2, Who: entry.WhoSelf, Role: "user"}},
	}
}

// The shadow settlement report and the history lane's slot settlement read
// corrections.jsonl only: an import, a revoke and a pair revoke leave both of
// their results byte-identical.
func TestApplicabilityImportLeavesShadowAndHistoryReadersUnchanged(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries["synth-level-1"] = synthImportLevelEntry("synth-level-1", "synth-level-a", "chats/synth-fact-unit")
	st.S.Entries["synth-level-2"] = synthImportLevelEntry("synth-level-2", "synth-level-b", "chats/synth-fact-unit-2")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	snapshot := func() (shadow, hist []byte) {
		t.Helper()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		cfg := curate.Defaults()
		cfg.SettleV2 = curate.SettleV2Shadow
		c := &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return fixed }}
		rep, err := c.RunSettleV2("2026-12-07", &store.Run{ID: "synth-run", Kind: "daily", Period: "2026-12-07", Counts: map[string]int{}})
		if err != nil || rep == nil {
			t.Fatalf("shadow report: rep=%v err=%v", rep, err)
		}
		if len(rep.Slots) == 0 {
			t.Fatal("the shadow report must cover the synthetic slot")
		}
		shadow, _ = json.Marshal(rep)

		corrections, _, err := store.LoadCorrections(dir)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(st.S.Entries))
		for id := range st.S.Entries {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		population := make([]*entry.Entry, 0, len(ids))
		for _, id := range ids {
			population = append(population, st.S.Entries[id])
		}
		p := &history.UnitProjection{AsOf: "2026-12-07", Entries: []*entry.Entry{
			synthImportLevelEntry("synth-hist-1", "synth-level-a", "chats/synth-fact-unit"),
			synthImportLevelEntry("synth-hist-2", "synth-level-c", "chats/synth-hist-unit"),
		}}
		history.SettleUnitProjection(p, population, corrections, "2026-12-07", nil)
		hist, _ = json.Marshal(p)
		return shadow, hist
	}
	shadow1, hist1 := snapshot()

	seededPairs := seedSynthPairs(t, dir)
	rep, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: writeSynthJSON(t, synthImportInput())})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, Revoke: rep.Events[0].ID, Reason: "synthetic"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, Revoke: seededPairs[0], Reason: "synthetic"}); err != nil {
		t.Fatal(err)
	}

	shadow2, hist2 := snapshot()
	if !bytes.Equal(shadow1, shadow2) {
		t.Fatalf("the shadow settlement report changed:\nbefore %s\nafter  %s", shadow1, shadow2)
	}
	if !bytes.Equal(hist1, hist2) {
		t.Fatalf("the history slot settlement changed:\nbefore %s\nafter  %s", hist1, hist2)
	}
}

// A place exclusion at a bare system root is how a "not applicable here" said
// in the main conversation would have to be stored, and the input cannot tell
// it from an explicit whole-system statement. Such a line is not imported yet:
// the whole batch is refused with the reason and nothing is written. A place
// exclusion at a concrete project still imports.
func TestApplicabilityImportRefusesMainConversationPlaceExclusion(t *testing.T) {
	fixedImportClock(t)
	for name, by := range map[string]string{"user": "user", "reading": "reading"} {
		t.Run(name, func(t *testing.T) {
			dir := buildApplicabilityImportFixture(t)
			before := snapshotTree(t, dir)
			in := synthImportInput()
			e := in["events"].([]map[string]any)[0]
			e["dimension"] = "place"
			delete(e, "actor")
			e["place"] = map[string]any{"system": "persona", "space": " "}
			if by == "reading" {
				e["by"] = "reading"
				e["basis"] = readingBasis("draft/synth-row-x")
			}
			_, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: writeSynthJSON(t, in)})
			if err == nil || !strings.Contains(err.Error(), "main-conversation place exclusions are not supported yet") || !strings.Contains(err.Error(), "all: true") {
				t.Fatalf("want the batch refused with whole_system/all:true guidance, got %v", err)
			}
			if snapshotTree(t, dir) != before {
				t.Fatal("a refused batch changed the state directory")
			}
		})
	}

	dir := buildApplicabilityImportFixture(t)
	in := map[string]any{"events": []map[string]any{{
		"entry": "synth-3", "type": "not_applicable_here", "dimension": "place",
		"place": map[string]any{"system": "persona", "project": "project-alpha"}, "by": "user", "basis": userBasis("chats/synth-said-p1"),
	}}}
	rep, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, Apply: true, InputPath: writeSynthJSON(t, in)})
	if err != nil {
		t.Fatalf("a project place exclusion must import: %v", err)
	}
	if rep.Written != 1 {
		t.Fatalf("written %d, want 1", rep.Written)
	}
	if r := applicabilityEntryRow(t, rep, "synth-3"); !r.After.Shown || r.Changed {
		t.Fatalf("a project exclusion must leave the main conversation as it was: %+v", r)
	}
}

func TestApplicabilityImportClaimsReadSwitch(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)
	in := map[string]any{"events": []map[string]any{{
		"label":     "main-space-excl",
		"entry":     "synth-51",
		"type":      "not_applicable_here",
		"dimension": "place",
		"place":     map[string]any{"system": "persona", "space": "main"},
		"by":        "user",
		"basis":     userBasis("chats/synth-main-u9"),
	}}}
	inPath := writeSynthJSON(t, in)

	t.Setenv(curate.ClaimsReadEnv, "")
	repBase, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, InputPath: inPath})
	if err != nil {
		t.Fatalf("unset env run: %v", err)
	}
	if repBase.ClaimsRead != curate.ClaimsReadOff || repBase.ClaimsReadSource != claimsReadSourceDefault {
		t.Fatalf("unset env mode/source = (%q, %q), want (off, default)", repBase.ClaimsRead, repBase.ClaimsReadSource)
	}
	baseStrip := *repBase
	baseStrip.ClaimsRead = ""
	baseStrip.ClaimsReadSource = ""
	baseJSON, err := json.Marshal(&baseStrip)
	if err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{curate.ClaimsReadOff, curate.ClaimsReadShadow} {
		t.Setenv(curate.ClaimsReadEnv, mode)
		repMode, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, InputPath: inPath})
		if err != nil {
			t.Fatalf("mode %s run: %v", mode, err)
		}
		if repMode.ClaimsRead != mode || repMode.ClaimsReadSource != claimsReadSourceEnv {
			t.Fatalf("mode %s mode/source = (%q, %q), want (%q, env)", mode, repMode.ClaimsRead, repMode.ClaimsReadSource, mode)
		}
		modeStrip := *repMode
		modeStrip.ClaimsRead = ""
		modeStrip.ClaimsReadSource = ""
		gotJSON, err := json.Marshal(&modeStrip)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(baseJSON, gotJSON) {
			t.Fatalf("mode %s output diverged from legacy baseline:\nwant: %s\ngot:  %s", mode, baseJSON, gotJSON)
		}
		if r := applicabilityEntryRow(t, repMode, "synth-51"); !r.After.Shown {
			t.Fatalf("mode %s must keep legacy main match behavior (Shown=true), got %+v", mode, r)
		}
	}

	t.Setenv(curate.ClaimsReadEnv, curate.ClaimsReadOn)
	repOn, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, InputPath: inPath})
	if err != nil {
		t.Fatalf("mode on run: %v", err)
	}
	if repOn.ClaimsRead != curate.ClaimsReadOn || repOn.ClaimsReadSource != claimsReadSourceEnv {
		t.Fatalf("mode on mode/source = (%q, %q), want (on, env)", repOn.ClaimsRead, repOn.ClaimsReadSource)
	}
	if r := applicabilityEntryRow(t, repOn, "synth-51"); !r.Before.Shown || r.After.Shown || !r.Changed {
		t.Fatalf("mode on must hide main-space-excluded entry in main conversation, got %+v", r)
	}
}

func TestApplicabilityImportWholeSystemAndOriginPreservation(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)

	// Frozen pre-origin log literal: a normal project exclusion (without
	// whole_system) must produce the exact same JSON bytes and content ID.
	const wantNormalID = "ac-5db2ff997d1cf4333626dab519bae1f3"
	const wantNormalLine = `{"v":1,"id":"ac-5db2ff997d1cf4333626dab519bae1f3","at":"2026-12-07T10:00:00Z","type":"not_applicable_here","group":"synth-3","dimension":"place","place":{"system":"persona","project":"project-orchard"},"by":"user","basis":{"kind":"user_said","source":"S1","ref":"chats/synth-main-u10","day":"2026-12-06","n":1},"reason":"synthetic project exclusion"}`

	in := map[string]any{
		"events": []map[string]any{
			{
				"label": "normal-proj", "entry": "synth-3", "type": "not_applicable_here", "dimension": "place",
				"place": map[string]any{"system": "persona", "project": "project-orchard"},
				"by":    "user", "basis": userBasis("chats/synth-main-u10"), "reason": "synthetic project exclusion",
			},
			{
				"label": "whole-sys-user", "entry": "synth-60", "type": "not_applicable_here", "dimension": "place",
				"place": map[string]any{"system": "persona"}, "whole_system": true,
				"by": "user", "basis": userBasis("chats/synth-main-u11"), "reason": "legacy rule excluded in persona",
			},
			{
				"label": "whole-sys-reading", "entry": "synth-55", "type": "not_applicable_here", "dimension": "place",
				"place": map[string]any{"system": "persona"}, "whole_system": true,
				"by": "reading", "basis": readingBasis("draft/synth-row-ws"), "reason": "external platform rule excluded in persona",
			},
		},
	}
	inPath := writeSynthJSON(t, in)
	rep, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, ClaimsRead: curate.ClaimsReadOn, Apply: true, InputPath: inPath})
	if err != nil {
		t.Fatalf("whole_system import failed: %v", err)
	}
	if rep.Written != 3 || rep.Skipped != 0 {
		t.Fatalf("written=%d skipped=%d, want 3/0", rep.Written, rep.Skipped)
	}
	rawBytes, err := os.ReadFile(store.ApplicabilityCorrectionsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	rawLines := strings.Split(strings.TrimSpace(string(rawBytes)), "\n")
	if len(rawLines) != 3 {
		t.Fatalf("raw log lines = %d, want 3", len(rawLines))
	}
	if rawLines[0] != wantNormalLine {
		t.Fatalf("normal event bytes changed:\nwant: %s\ngot:  %s", wantNormalLine, rawLines[0])
	}
	if rep.Events[0].ID != wantNormalID {
		t.Fatalf("normal event ID = %q, want %q", rep.Events[0].ID, wantNormalID)
	}
	if strings.Contains(rawLines[0], `"origin"`) {
		t.Fatalf("normal imported line must not carry origin: %s", rawLines[0])
	}
	for _, idx := range []int{1, 2} {
		if !strings.Contains(rawLines[idx], `"origin":"import"`) {
			t.Fatalf("whole_system line %d missing origin:import: %s", idx, rawLines[idx])
		}
	}
	if r := applicabilityEntryRow(t, rep, "synth-60"); !r.Before.Shown || r.After.Shown {
		t.Fatalf("synth-60 whole_system user exclusion must hide in main: %+v", r)
	}
	if r := applicabilityEntryRow(t, rep, "synth-55"); !r.Before.Shown || r.After.Shown {
		t.Fatalf("synth-55 whole_system reading exclusion must hide in main: %+v", r)
	}
	if len(rep.Events) != 3 {
		t.Fatalf("events count = %d, want 3", len(rep.Events))
	}
	if rep.Events[0].Scope != "" || rep.Events[0].Warning != "" {
		t.Fatalf("normal entry row must carry empty scope/warning, got %+v", rep.Events[0])
	}
	if rep.Events[1].Warning != applicabilityImportUserWholeSysWarn {
		t.Fatalf("user whole_system row warning = %q, want %q", rep.Events[1].Warning, applicabilityImportUserWholeSysWarn)
	}
	if rep.Events[2].Warning != applicabilityImportReadingWholeSysWarn {
		t.Fatalf("reading whole_system row warning = %q, want %q", rep.Events[2].Warning, applicabilityImportReadingWholeSysWarn)
	}
	if !slices.Contains(rep.Notes, applicabilityImportUserWholeSysWarn) || !slices.Contains(rep.Notes, applicabilityImportReadingWholeSysWarn) {
		t.Fatalf("report notes missing whole_system warnings: %+v", rep.Notes)
	}

	// Repeating the exact same batch writes nothing (idempotent dedup).
	rep2, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, ClaimsRead: curate.ClaimsReadOn, Apply: true, InputPath: inPath})
	if err != nil {
		t.Fatalf("re-run failed: %v", err)
	}
	if rep2.Written != 0 || rep2.Skipped != 3 {
		t.Fatalf("re-run written=%d skipped=%d, want 0/3", rep2.Written, rep2.Skipped)
	}
}

func TestApplicabilityImportCarriersSkipRetiredMergedAndRefuseUnsupported(t *testing.T) {
	fixedImportClock(t)
	dir := t.TempDir()

	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries["synth-live"] = synthImportMainEntry("synth-live")
	eMerged := synthImportMainEntry("synth-e-merged")
	eMerged.MergedInto = "synth-live"
	st.S.Entries["synth-e-merged"] = eMerged
	eRetired := synthImportMainEntry("synth-e-retired")
	eRetired.Status = entry.Retired
	st.S.Entries["synth-e-retired"] = eRetired
	eLedgerEv := synthImportMainEntry("synth-ledger-ev")
	st.S.Entries["synth-ledger-ev"] = eLedgerEv
	eOvEv := synthImportMainEntry("synth-ov-ev")
	st.S.Entries["synth-ov-ev"] = eOvEv
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-1122334455"] = &ledger.LedgerRule{
		ID: "lr-1122334455", Kind: ledger.KindRule, Scope: "global",
		Text: "Always run dry-run checks before opening the greenhouse line.", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, EvidenceIDs: []string{"synth-ledger-ev"}, EvidenceCount: 2,
	}
	ls.Rules["lr-merged1111"] = &ledger.LedgerRule{
		ID: "lr-merged1111", Kind: ledger.KindRule, Scope: "global",
		Text: "Older duplicate greenhouse valve rule.", Status: ledger.StatusRetired,
		MergedInto: "lr-1122334455", EvidenceIDs: []string{"synth-ledger-ev"},
	}
	ls.Rules["lr-retired111"] = &ledger.LedgerRule{
		ID: "lr-retired111", Kind: ledger.KindRule, Scope: "global",
		Text: "Retired greenhouse valve rule.", Status: ledger.StatusRetired,
		EvidenceIDs: []string{"synth-ledger-ev"},
	}
	ls.Rules["lr-demoted111"] = &ledger.LedgerRule{
		ID: "lr-demoted111", Kind: ledger.KindRule, Scope: "global",
		Text: "Demoted greenhouse valve rule.", Status: ledger.StatusDemoted,
		EvidenceIDs: []string{"synth-ledger-ev"},
	}
	ls.Rules["lr-tombstone1"] = &ledger.LedgerRule{
		ID: "lr-tombstone1", Kind: ledger.KindRule, Scope: "global",
		Text: "Tombstoned greenhouse valve rule.", Status: ledger.StatusActive,
		EvidenceIDs: []string{"synth-ledger-ev"},
	}
	ls.RejectedLineages = append(ls.RejectedLineages, entry.LineageTombstone{
		LedgerRef: "lr-tombstone1",
		Reason:    "rejected by user",
	})
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:aabbccdd11"] = &overview.Pattern{
			ID: "ov:aabbccdd11", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Core, Text: "Prefer ceramic pots when repotting winter ferns.",
			EvidenceIDs: []string{"synth-ov-ev"}, ScenesCount: 3, SourcesCount: 4, UniqueQuotes: 3, LastEvidence: "2026-12-06",
		}
		s.Patterns["ov:deadbeef01"] = &overview.Pattern{
			ID: "ov:deadbeef01", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Retired, Reason: "merged into ov:aabbccdd11",
			Text: "Earlier duplicate fern repotting note.", EvidenceIDs: []string{"synth-ov-ev"},
		}
		s.Patterns["ov:deadbeef02"] = &overview.Pattern{
			ID: "ov:deadbeef02", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Retired, Reason: "overturned",
			Text: "Retired fern repotting note.", EvidenceIDs: []string{"synth-ov-ev"},
		}
		s.Patterns["ov:deadbeef03"] = &overview.Pattern{
			ID: "ov:deadbeef03", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.EraClosed, Text: "Era-closed fern note.", EvidenceIDs: []string{"synth-ov-ev"},
		}
		s.Patterns["ov:deadbeef04"] = &overview.Pattern{
			ID: "ov:deadbeef04", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Candidate, Text: "Candidate fern note.", EvidenceIDs: []string{"synth-ov-ev"},
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	pt := portrait.New("en")
	pt.GeneratedAt = "2026-12-07T00:00:00Z"
	pt.DataThrough = "2026-12-06"
	pt.Sections[0].Claims = append(pt.Sections[0].Claims, portrait.PortraitClaim{
		ID: "pt-0011223344", Dimension: pt.Sections[0].Dimension, Text: "Synthetic portrait claim.",
		Status: entry.PortraitStatusConfirmed, EvidenceIDs: []string{"synth-live"}, UpdatedAt: "2026-12-06",
	})
	if err := portrait.Save(dir, pt); err != nil {
		t.Fatal(err)
	}

	// Refusal cases: bare overview ID, wrong overview exit class, portrait carrier, pairs.
	refuseCases := []struct {
		name    string
		in      map[string]any
		wantSub string
	}{
		{
			name: "overview_bare_id",
			in: map[string]any{"events": []map[string]any{{
				"entry": "ov:aabbccdd11", "type": "not_applicable_here", "dimension": "actor", "actor": "main",
				"by": "reading", "basis": readingBasis("draft/synth-ov-bare"),
			}}},
			wantSub: "ov:pattern:aabbccdd11",
		},
		{
			name: "overview_wrong_exit_class",
			in: map[string]any{"events": []map[string]any{{
				"entry": "ov:guardrail:aabbccdd11", "type": "not_applicable_here", "dimension": "actor", "actor": "main",
				"by": "reading", "basis": readingBasis("draft/synth-ov-wrong-cls"),
			}}},
			wantSub: "ov:pattern:aabbccdd11",
		},
		{
			name: "portrait_carrier",
			in: map[string]any{"events": []map[string]any{{
				"entry": "pt-0011223344", "type": "not_applicable_here", "dimension": "actor", "actor": "main",
				"by": "user", "basis": userBasis("chats/synth-pt-1"),
			}}},
			wantSub: "portrait carrier",
		},
		{
			name: "pairs_not_imported",
			in: map[string]any{"pairs": []map[string]any{{
				"a": "lr-1122334455", "b": "ov:pattern:aabbccdd11", "by": "reading", "basis": readingBasis("draft/synth-pair"),
			}}},
			wantSub: "no runtime path reads applicability-pairs.jsonl",
		},
		{
			name: "missing_target_refused",
			in: map[string]any{"events": []map[string]any{
				{"label": "ok-ledger", "entry": "lr-1122334455", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-lr-ok")},
				{"label": "missing-id", "entry": "synth-not-in-state", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-missing")},
			}},
			wantSub: "target not found in state, ledger or overview",
		},
		{
			name: "missing_overview_target_refused",
			in: map[string]any{"events": []map[string]any{{
				"label": "missing-ov", "entry": "ov:pattern:9988776655", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-missing-ov"),
			}}},
			wantSub: "target not found in state, ledger or overview",
		},
	}
	before := snapshotTree(t, dir)
	for _, tc := range refuseCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runApplicabilityImport(applicabilityImportOpts{StateDir: dir, ClaimsRead: curate.ClaimsReadOn, Apply: true, InputPath: writeSynthJSON(t, tc.in)})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("case %s err = %v, want substring %q", tc.name, err, tc.wantSub)
			}
			if snapshotTree(t, dir) != before {
				t.Fatalf("case %s modified state dir on refusal", tc.name)
			}
		})
	}

	// Mixed batch: 2 active carriers + 10 inactive/merged/retired/tombstoned targets.
	mixed := map[string]any{
		"events": []map[string]any{
			{"label": "ok-ledger", "entry": "lr-1122334455", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-lr-ok")},
			{"label": "ok-overview", "entry": "ov:pattern:aabbccdd11", "type": "not_applicable_here", "dimension": "place", "place": map[string]any{"system": "persona"}, "whole_system": true, "by": "reading", "basis": readingBasis("draft/synth-ov-ok")},
			{"label": "skip-e-merged", "entry": "synth-e-merged", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s1")},
			{"label": "skip-e-retired", "entry": "synth-e-retired", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s2")},
			{"label": "skip-lr-merged", "entry": "lr-merged1111", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s3")},
			{"label": "skip-lr-retired", "entry": "lr-retired111", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s4")},
			{"label": "skip-lr-demoted", "entry": "lr-demoted111", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s5")},
			{"label": "skip-lr-tombstoned", "entry": "lr-tombstone1", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s5b")},
			{"label": "skip-ov-merged", "entry": "ov:pattern:deadbeef01", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s6")},
			{"label": "skip-ov-retired", "entry": "ov:pattern:deadbeef02", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s7")},
			{"label": "skip-ov-eraclosed", "entry": "ov:pattern:deadbeef03", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s8")},
			{"label": "skip-ov-cand", "entry": "ov:pattern:deadbeef04", "type": "not_applicable_here", "dimension": "actor", "actor": "main", "by": "reading", "basis": readingBasis("draft/synth-s9")},
		},
	}
	expect := map[string]any{
		"entries": []map[string]any{
			{"entry": "lr-1122334455", "main": "hidden"},
			{"entry": "ov:pattern:aabbccdd11", "main": "hidden"},
		},
	}
	rep, err := runApplicabilityImport(applicabilityImportOpts{
		StateDir: dir, ClaimsRead: curate.ClaimsReadOn, Apply: true,
		InputPath: writeSynthJSON(t, mixed), ExpectPath: writeSynthJSON(t, expect),
	})
	if err != nil {
		t.Fatalf("mixed carrier import failed: %v", err)
	}
	if rep.Written != 2 || rep.Skipped != 10 || len(rep.Mismatches) != 0 {
		t.Fatalf("mixed report = written:%d skipped:%d mismatches:%+v", rep.Written, rep.Skipped, rep.Mismatches)
	}
	if rep.Events[0].Scope != applicabilityImportCarrierScopeNote || rep.Events[0].Warning != "" {
		t.Fatalf("ledger carrier row scope/warning = (%q, %q)", rep.Events[0].Scope, rep.Events[0].Warning)
	}
	if rep.Events[1].Scope != applicabilityImportCarrierScopeNote || rep.Events[1].Warning != applicabilityImportReadingWholeSysWarn {
		t.Fatalf("overview carrier row scope/warning = (%q, %q)", rep.Events[1].Scope, rep.Events[1].Warning)
	}
	if !slices.Contains(rep.Notes, applicabilityImportExpectWireNote) {
		t.Fatalf("report notes missing -expect wire applicability note: %+v", rep.Notes)
	}
	wantSkipped := map[string]struct{ reason, mergedInto string }{
		"synth-e-merged":        {"merged", "synth-live"},
		"synth-e-retired":       {"retired", ""},
		"lr-merged1111":         {"merged", "lr-1122334455"},
		"lr-retired111":         {"retired", ""},
		"lr-demoted111":         {"demoted", ""},
		"lr-tombstone1":         {"tombstoned", ""},
		"ov:pattern:deadbeef01": {"merged", "ov:pattern:aabbccdd11"},
		"ov:pattern:deadbeef02": {"retired", ""},
		"ov:pattern:deadbeef03": {"era_closed", ""},
		"ov:pattern:deadbeef04": {"inactive:candidate", ""},
	}
	if len(rep.SkippedTargets) != len(wantSkipped) {
		t.Fatalf("skipped_targets count = %d, want %d: %+v", len(rep.SkippedTargets), len(wantSkipped), rep.SkippedTargets)
	}
	for _, sk := range rep.SkippedTargets {
		want, ok := wantSkipped[sk.Entry]
		if !ok {
			t.Errorf("unexpected skipped target %+v", sk)
			continue
		}
		if sk.Reason != want.reason || sk.MergedInto != want.mergedInto {
			t.Errorf("skipped target %s = (reason=%q merged_into=%q), want (%q %q)", sk.Entry, sk.Reason, sk.MergedInto, want.reason, want.mergedInto)
		}
	}
	loaded, issues, err := store.LoadApplicabilityCorrections(dir)
	if err != nil || len(issues) != 0 || len(loaded) != 2 {
		t.Fatalf("persisted log = %d events issues=%+v err=%v", len(loaded), issues, err)
	}
	gotGroups := []string{loaded[0].Group, loaded[1].Group}
	if !slices.Equal(gotGroups, []string{"lr-1122334455", "ov:pattern:aabbccdd11"}) {
		t.Fatalf("persisted groups = %v, want [lr-1122334455 ov:pattern:aabbccdd11] (must not rewrite skipped targets)", gotGroups)
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	cg := exitAuditCarrierGroups(st.S, src)
	if len(cg) != 2 || len(cg["lr-1122334455"]) == 0 || len(cg["ov:pattern:aabbccdd11"]) == 0 {
		t.Fatalf("exitAuditCarrierGroups = %+v, want only active non-tombstoned lr-1122334455 and ov:pattern:aabbccdd11", cg)
	}
}

func synthNonDirectClaims(t *testing.T, unitRef, day string, ev []entry.Evidence) *entry.Claims {
	t.Helper()
	c := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimDefaulted},
		"", "", unitRef, day, false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	)
	if err != nil {
		t.Fatalf("NewClaimObs: %v", err)
	}
	if _, err := c.Observe(obs); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	c.SetSeen(ev)
	return c
}

// TestApplicabilityImportCarrierProductionEndToEnd verifies the full
// production chain after importing carrier-keyed reading-grade corrections:
//  1. Session-aware production per-turn compilation (CompileResidentWithOptions):
//     the worker-only ledger carrier is hidden in the main conversation and
//     shown in a worker session; the whole-system-excluded overview carrier is
//     hidden across all four persona occasions (main, space, project, task).
//  2. Wire applicability delivery (HubPageWith with WireApplicability=true):
//     both carriers emit the expected wire who/where blocks with zero fold violations.
//  3. Offline exit-audit (runExitAudit): both carrier groups are recognized
//     (zero missing groups, zero unverifiable regressions) and the imported
//     whole-system exclusion count equals 1.
func TestApplicabilityImportCarrierProductionEndToEnd(t *testing.T) {
	fixedImportClock(t)
	const today = "2026-12-07"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ledgerEv := []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/synth-e2e-l1", Day: "2026-12-06",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		Quote: "Always run valve dry-run checks before opening the greenhouse line.",
	}}
	eLedger := &entry.Entry{
		ID: "e-synth-ledger-1", Facet: entry.Interaction, Grain: entry.Class, Kind: entry.KindRule,
		Status: entry.Stable, Origin: entry.Behavior, Tagged: true,
		Text:  "Always run valve dry-run checks before opening the greenhouse line.",
		Count: 3, First: "2026-11-20", Last: "2026-12-06",
		Evidence: ledgerEv,
		Claims:   synthNonDirectClaims(t, "chats/synth-e2e-l1", "2026-12-06", ledgerEv),
	}
	ovEv := []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/synth-e2e-ov1", Day: "2026-12-06",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		Quote: "Prefer ceramic pots when repotting winter ferns.",
	}}
	eOv := &entry.Entry{
		ID: "e-synth-ov-1", Facet: entry.Judgement, Grain: entry.Class, Kind: entry.KindTrait,
		Status: entry.Stable, Origin: entry.Behavior, Tagged: true,
		Text:  "Prefer ceramic pots when repotting winter ferns.",
		Count: 4, First: "2026-11-15", Last: "2026-12-06",
		Evidence: ovEv,
		Claims:   synthNonDirectClaims(t, "chats/synth-e2e-ov1", "2026-12-06", ovEv),
	}
	plainEv := []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/synth-e2e-plain", Day: "2026-12-06",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		Quote: "Keep greenhouse watering notes brief.",
	}}
	ePlain := &entry.Entry{
		ID: "e-synth-plain-1", Facet: entry.Persona, Grain: entry.Class, Kind: entry.KindTrait,
		Status: entry.Stable, Origin: entry.SelfReport, Pinned: true, Tagged: true,
		Text:  "Keep greenhouse watering notes brief.",
		Count: 2, First: "2026-12-01", Last: "2026-12-06",
		Evidence: plainEv,
		Claims:   synthNonDirectClaims(t, "chats/synth-e2e-plain", "2026-12-06", plainEv),
	}
	stH.S.Entries[eLedger.ID] = eLedger
	stH.S.Entries[eOv.ID] = eOv
	stH.S.Entries[ePlain.ID] = ePlain
	stH.S.ActiveDays = []string{today}
	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	const ledgerID = "lr-1122334455"
	ls := ledger.NewState()
	ls.Rules[ledgerID] = &ledger.LedgerRule{
		ID:                 ledgerID,
		Kind:               ledger.KindRule,
		Scope:              "global",
		Polarity:           ledger.PolarityCheck,
		Text:               "Always run valve dry-run checks before opening the greenhouse line.",
		Status:             ledger.StatusHard,
		Origin:             ledger.OriginUserAuthored,
		ConfirmedBy:        "user",
		HardReason:         ledger.HardUserConfirmed,
		PermissionPolarity: entry.PermissionRestrictOrVerify,
		EvidenceIDs:        []string{eLedger.ID},
		EvidenceCount:      3,
		DistinctDays:       []string{"2026-11-20", "2026-12-01", "2026-12-06"},
		DistinctScenes:     []string{"chats", "agents"},
		FirstSeen:          "2026-11-20",
		LastEvidenceAt:     "2026-12-06",
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	const ovBaseID = "ov:aabbccdd11"
	const ovExitID = "ov:pattern:aabbccdd11"
	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns[ovBaseID] = &overview.Pattern{
			ID:           ovBaseID,
			Facet:        string(entry.Judgement),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Prefer ceramic pots when repotting winter ferns.",
			EvidenceIDs:  []string{eOv.ID},
			ScenesCount:  3,
			SourcesCount: 4,
			UniqueQuotes: 3,
			LastEvidence: "2026-12-06",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Sanity check before import: both carriers enter standing in production compilation.
	st, err := store.Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	extras := offlineExitExtras(st, src, nil, today, ledger.DefaultPolicy())
	hasCand := func(cands []memsrc.Candidate, id string) bool {
		for _, c := range cands {
			if c.ID == id {
				return true
			}
		}
		return false
	}
	preClaims := buildSharedClaimsInput(st, dir, curate.ClaimsReadOn, nil, nil, true)
	preMainSess := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: today}
	preOpts := newResidentCompileOptions(today, "", preClaims)
	preOpts.UnifiedLineOptions = &exitline.Options{Session: &preMainSess}
	preCands, _ := memsrc.CompileResidentWithOptions(st, extras, memsrc.ResidentBytes, preOpts)
	if !hasCand(preCands, ledgerID) || !hasCand(preCands, ovExitID) {
		t.Fatalf("pre-import standing must contain both carriers (%s and %s), got %+v", ledgerID, ovExitID, preCands)
	}

	// Import via applicability-import CLI:
	// - ledger carrier: reading-grade worker-only (actor all not_applicable_here + worker applies_here_too)
	// - overview carrier: reading-grade explicit whole-system exclusion on persona
	in := map[string]any{
		"events": []map[string]any{
			{
				"label": "ledger-no-actors", "entry": ledgerID, "type": "not_applicable_here",
				"dimension": "actor", "all": true, "by": "reading",
				"basis": readingBasis("draft/synth-e2e-lr-1"), "reason": "worker-only checklist",
			},
			{
				"label": "ledger-worker-only", "entry": ledgerID, "type": "applies_here_too",
				"dimension": "actor", "actor": "worker", "by": "reading",
				"basis": readingBasis("draft/synth-e2e-lr-2"), "reason": "worker-only checklist",
			},
			{
				"label": "ov-whole-system", "entry": ovExitID, "type": "not_applicable_here",
				"dimension": "place", "place": map[string]any{"system": "persona"}, "whole_system": true,
				"by": "reading", "basis": readingBasis("draft/synth-e2e-ov-1"), "reason": "legacy external rule",
			},
		},
	}
	expect := map[string]any{
		"entries": []map[string]any{
			{"entry": ledgerID, "main": "hidden"},
			{"entry": ovExitID, "main": "hidden"},
		},
	}
	impRep, err := runApplicabilityImport(applicabilityImportOpts{
		StateDir: dir, ClaimsRead: curate.ClaimsReadOn, Apply: true,
		InputPath: writeSynthJSON(t, in), ExpectPath: writeSynthJSON(t, expect),
	})
	if err != nil {
		t.Fatalf("applicability-import apply failed: %v", err)
	}
	if impRep.Written != 3 || len(impRep.Mismatches) != 0 || len(impRep.SkippedTargets) != 0 {
		t.Fatalf("import report = written:%d mismatches:%+v skipped:%+v", impRep.Written, impRep.Mismatches, impRep.SkippedTargets)
	}

	// Part 1: Session-aware production per-turn compilation via CompileResidentWithOptions.
	claimsIn := buildSharedClaimsInput(st, dir, curate.ClaimsReadOn, nil, nil, true)
	compileAt := func(sess settle.SessionFacts) []memsrc.Candidate {
		opts := newResidentCompileOptions(today, "", claimsIn)
		opts.UnifiedLineOptions = &exitline.Options{Session: &sess}
		cands, _ := memsrc.CompileResidentWithOptions(st, extras, memsrc.ResidentBytes, opts)
		return cands
	}
	mainCands := compileAt(settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: today,
	})
	if hasCand(mainCands, ledgerID) {
		t.Fatalf("ledger carrier %s must be hidden in main conversation", ledgerID)
	}
	if hasCand(mainCands, ovExitID) {
		t.Fatalf("overview carrier %s must be hidden in main conversation", ovExitID)
	}
	if !hasCand(mainCands, ePlain.ID) {
		t.Fatalf("unaffected plain entry %s must remain in main conversation", ePlain.ID)
	}

	workerCands := compileAt(settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, Actor: settle.ActorWorker, Now: today,
	})
	if !hasCand(workerCands, ledgerID) {
		t.Fatalf("ledger carrier %s must appear in worker occasion", ledgerID)
	}
	if hasCand(workerCands, ovExitID) {
		t.Fatalf("overview carrier %s must be hidden in project/worker occasion", ovExitID)
	}

	for name, sess := range map[string]settle.SessionFacts{
		"space":   {Place: settle.Place{System: settle.SystemPersona, Space: "studio"}, Actor: settle.ActorMain, Now: today},
		"project": {Place: settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, Actor: settle.ActorLeader, Now: today},
		"task":    {Place: settle.Place{System: settle.SystemPersona, Project: "project-orchard", Task: "task-42"}, Actor: settle.ActorWorker, Now: today},
	} {
		cands := compileAt(sess)
		if hasCand(cands, ovExitID) {
			t.Fatalf("overview carrier %s must be hidden in %s occasion", ovExitID, name)
		}
	}

	// Part 2: Wire applicability delivery via HubPageWith (wire_applicability=true).
	memsrc.ClearPagePoolCache()
	wireRes, wireCounts, err := memsrc.HubPageWith(st, nil, extras, memsrc.Params{
		Contribution:      memorySourceID,
		Limit:             200,
		ResidentBytes:     memsrc.ResidentBytes,
		AsOfDay:           today,
		ClaimsSource:      claimsIn.Source,
		WireApplicability: true,
		WireHubReincluded: true,
		WireBase: memsrc.WireReadingBase{
			KnownProjects:  claimsIn.Base.KnownProjects,
			MainSpaceNames: claimsIn.Base.MainSpaceNames,
			TodoClosed:     claimsIn.Base.TodoClosed,
		},
		WireSource: claimsIn.Source,
	})
	if err != nil {
		t.Fatalf("HubPageWith wire failed: %v", err)
	}
	if wireCounts.WireAudit == nil || wireCounts.WireAudit.TotalViolations() != 0 {
		t.Fatalf("wire audit violations = %+v, want 0", wireCounts.WireAudit)
	}
	byID := map[string]memsrc.Entry{}
	for _, ent := range wireRes.Entries {
		byID[ent.ID] = ent
	}
	gotLedger, ok := byID[ledgerID]
	if !ok {
		t.Fatalf("ledger carrier %s missing from wire HubPageWith entries", ledgerID)
	}
	if gotLedger.Who == nil || gotLedger.Who.Mode != settle.WireModeLimited || !slices.Equal(gotLedger.Who.Executors, []string{"worker"}) {
		t.Fatalf("ledger carrier wire Who = %+v, want mode=limited executors=[worker]", gotLedger.Who)
	}
	gotOv, ok := byID[ovExitID]
	if !ok {
		t.Fatalf("overview carrier %s missing from wire HubPageWith entries", ovExitID)
	}
	wantOvExcl := []settle.WirePlace{{Kind: settle.WirePlaceSystem, ID: settle.SystemPersona}}
	if gotOv.Where == nil || !slices.Equal(gotOv.Where.Excluded, wantOvExcl) {
		t.Fatalf("overview carrier wire Where = %+v, want excluded=%+v", gotOv.Where, wantOvExcl)
	}

	// Part 3: Offline exit-audit recognizes both carrier groups and counts the
	// imported whole-system exclusion without group-missing or unverifiable failures.
	auditRep, err := runExitAudit(exitAuditOpts{
		State:         dir,
		ClaimsRead:    curate.ClaimsReadOn,
		Today:         today,
		ResidentBytes: memsrc.ResidentBytes,
	})
	if err != nil {
		t.Fatalf("runExitAudit failed: %v", err)
	}
	if auditRep.Log.Events != 3 || auditRep.Log.Reading != 3 || len(auditRep.Log.Unreadable) != 0 {
		t.Fatalf("audit log summary = %+v, want events=3 reading=3 unreadable=0", auditRep.Log)
	}
	if len(auditRep.Log.MissingGroups) != 0 {
		t.Fatalf("audit MissingGroups = %+v, want empty (both ledger and overview carriers recognized)", auditRep.Log.MissingGroups)
	}
	if auditRep.Log.ImportedWholeSystemExclusions != 1 {
		t.Fatalf("audit ImportedWholeSystemExclusions = %d, want 1", auditRep.Log.ImportedWholeSystemExclusions)
	}
	if len(auditRep.Regression.Unverifiable) != 0 {
		t.Fatalf("audit Regression.Unverifiable = %+v, want empty", auditRep.Regression.Unverifiable)
	}
	wantFailures := []exitaudit.Failure{{Check: exitaudit.CheckMismatch, Count: 2}}
	if auditRep.Pass || !slices.Equal(auditRep.Failures, wantFailures) {
		t.Fatalf("audit pass=%v failures=%+v, want pass=false failures=%+v", auditRep.Pass, auditRep.Failures, wantFailures)
	}
	var mismatchIDs []string
	for _, x := range auditRep.Exits {
		for _, m := range x.Mismatch {
			mismatchIDs = append(mismatchIDs, m.Line)
		}
	}
	sort.Strings(mismatchIDs)
	wantMismatchIDs := []string{ledgerID, ovExitID}
	if !slices.Equal(mismatchIDs, wantMismatchIDs) {
		t.Fatalf("audit mismatch line IDs = %v, want %v", mismatchIDs, wantMismatchIDs)
	}
}

func TestApplicabilityImportAcceptsGuardrailOverviewCarrierAndThreeLevelBacking(t *testing.T) {
	fixedImportClock(t)
	t.Setenv(overview.ApplicabilityMergeEnv, "")
	dir := t.TempDir()

	// L0 guardrail-exempt leaf nested under a 3-level Abstract -> Class -> Action tree.
	act := &entry.Entry{
		ID: "synth-ovg-act", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior, GuardrailExempt: true,
		Text:  "Never run production database migrations without a verified backup.",
		First: "2026-12-01",
		Last:  "2026-12-01",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-ovg-1", Day: "2026-12-01",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			Authority: entry.AuthDirectSelfCorrection,
		}},
	}
	cls := &entry.Entry{
		ID: "synth-ovg-cls", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Database migration backup guardrail class.",
		Members: []string{act.ID},
	}
	abs := &entry.Entry{
		ID: "synth-ovg-abs", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Abstract,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Database migration safety guardrail abstract.",
		Members: []string{cls.ID},
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries[act.ID] = act
	st.S.Entries[cls.ID] = cls
	st.S.Entries[abs.ID] = abs
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	// Pattern has empty RuleType/Dimension; its ov:guardrail:* exit ID relies on
	// resolving GuardrailExempt from st.Entries[act.ID]. Passing nil state would
	// misclassify it as ov:pattern:* and wrongly refuse the import.
	pat := &overview.Pattern{
		ID:           "ov:1122aabbcc",
		Facet:        string(entry.Interaction),
		Kind:         overview.KindContract,
		Text:         "Never run production database migrations without a verified backup.",
		Lifecycle:    overview.Core,
		EvidenceIDs:  []string{act.ID, abs.ID},
		CoveredIDs:   []string{abs.ID},
		ScenesCount:  3,
		SourcesCount: 3,
		UniqueQuotes: 3,
		LastEvidence: "2026-12-01",
	}
	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns[pat.ID] = pat
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Precondition: ExitID(nil, pat) != ov:guardrail:*, while ExitID(st, pat) == ov:guardrail:1122aabbcc.
	if gotNil := overview.ExitID(nil, pat); gotNil == "ov:guardrail:1122aabbcc" {
		t.Fatalf("precondition failed: expected nil-state ExitID to differ from ov:guardrail:1122aabbcc, got %q", gotNil)
	}
	if gotLive := overview.ExitID(st.S, pat); gotLive != "ov:guardrail:1122aabbcc" {
		t.Fatalf("ExitID(st, pat) = %q, want ov:guardrail:1122aabbcc", gotLive)
	}

	inPath := filepath.Join(dir, "in.json")
	rawIn, err := json.Marshal(map[string]any{
		"events": []map[string]any{{
			"label":     "guardrail-actor-main",
			"entry":     "ov:guardrail:1122aabbcc",
			"type":      "not_applicable_here",
			"dimension": "actor",
			"actor":     "main",
			"by":        "user",
			"basis":     userBasis("chats/synth-ovg-u1"),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inPath, rawIn, 0o600); err != nil {
		t.Fatal(err)
	}

	dryOff, err := runApplicabilityImport(applicabilityImportOpts{
		StateDir:   dir,
		ClaimsRead: curate.ClaimsReadOff,
		InputPath:  inPath,
		Day:        "2026-12-07",
		DryRun:     true,
	})
	if err != nil {
		t.Fatalf("dry-run (claims_read=off) wrongly refused ov:guardrail:* carrier: %v", err)
	}
	if len(dryOff.Entries) != 1 || dryOff.Entries[0].Entry != "ov:guardrail:1122aabbcc" || !dryOff.Entries[0].Before.Shown || dryOff.Entries[0].After.Shown {
		t.Fatalf("unexpected dry-run (off) main-match transition for ov:guardrail:*: %+v", dryOff.Entries)
	}

	rep, err := runApplicabilityImport(applicabilityImportOpts{
		StateDir:   dir,
		ClaimsRead: curate.ClaimsReadOn,
		InputPath:  inPath,
		Day:        "2026-12-07",
		Apply:      true,
	})
	if err != nil {
		t.Fatalf("runApplicabilityImport wrongly refused ov:guardrail:* carrier: %v", err)
	}
	if rep.Written != 1 || len(rep.SkippedTargets) != 0 {
		t.Fatalf("unexpected import result: written=%d skipped=%+v", rep.Written, rep.SkippedTargets)
	}
	if len(rep.Entries) != 1 || rep.Entries[0].Entry != "ov:guardrail:1122aabbcc" || !rep.Entries[0].Before.Shown || rep.Entries[0].After.Shown {
		t.Fatalf("unexpected main-match transition for ov:guardrail:*: %+v", rep.Entries)
	}
}
