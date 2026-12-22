package store

// Synthetic, offline tests for the applicability correction and pair files
// (applicability_corrections.go), including a five-step replay over the file.
// Every id, group, place and reference is an invented placeholder.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func synthApplicabilityEvent(group string, place settle.Place, ref string) settle.ApplicabilityLogEvent {
	p := place
	return settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T09:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     group,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &p,
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: ref, Day: "2026-12-06"},
	})
}

func synthApplicabilityRevoke(target settle.ApplicabilityLogEvent, ref string) settle.ApplicabilityLogEvent {
	return settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:      "2026-12-06T12:00:00Z",
		Type:    settle.ApplicabilityRevoke,
		Group:   target.Group,
		Revokes: target.ID,
		By:      target.By,
		Basis:   settle.ApplicabilityBasis{Kind: settle.BasisSupervisorRelayed, Ref: ref, Day: "2026-12-06"},
		Reason:  "synthetic: changed mind",
	})
}

// synthApplicabilityGroup is a test-only stand-in for the merge package's
// group rule: "<id>-ap<N>" belongs to the group "<id>".
func synthApplicabilityGroup(id string) string {
	if i := strings.LastIndex(id, "-ap"); i > 0 {
		if n := id[i+3:]; n != "" && strings.Trim(n, "0123456789") == "" {
			return id[:i]
		}
	}
	return id
}

func readFileOrEmpty(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []byte{}
		}
		t.Fatal(err)
	}
	return b
}

func mustPerm0600(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("%s perm = %o, want 0600", path, perm)
	}
}

// seedFactCorrections writes one synthetic fact correction so tests can prove
// corrections.jsonl and its reader output never change.
func seedFactCorrections(t *testing.T, dir string) ([]byte, []byte) {
	t.Helper()
	ev := settle.CorrectionEvent{
		ID: "ct-synth-fact-1", At: "2026-12-05T08:00:00Z", Type: settle.CorrectionTombstone,
		Slot: "self|career.level", ValueFP: settle.Fingerprint("self|career.level", "synth-level-a"),
		Ref: settle.CorrectionRef{Source: "S1", Ref: "chats/synth-fact-unit", Day: "2026-12-04", N: 2},
		By:  settle.CorrectionByTool,
	}
	if err := AppendCorrection(dir, ev); err != nil {
		t.Fatal(err)
	}
	return factCorrectionsSnapshot(t, dir)
}

func factCorrectionsSnapshot(t *testing.T, dir string) ([]byte, []byte) {
	t.Helper()
	events, issues, err := LoadCorrectionIssues(dir)
	if err != nil {
		t.Fatal(err)
	}
	read, err := json.Marshal(struct {
		Events []settle.CorrectionEvent `json:"events"`
		Issues []settle.DecodeIssue     `json:"issues"`
	}{events, issues})
	if err != nil {
		t.Fatal(err)
	}
	return readFileOrEmpty(t, CorrectionsPath(dir)), read
}

// Store: concurrent appends never lose or interleave a line.
func TestApplicabilityAppendConcurrentNoLoss(t *testing.T) {
	dir := t.TempDir()
	const workers, per = 12, 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				ev := synthApplicabilityEvent(fmt.Sprintf("synth-g-%02d-%02d", w, i), settle.Place{System: "persona"}, "chats/synth-said")
				if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	events, issues, err := LoadApplicabilityCorrections(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 || len(events) != workers*per {
		t.Fatalf("events=%d issues=%+v, want %d events and no issues", len(events), issues, workers*per)
	}
	seen := map[string]bool{}
	for _, ev := range events {
		seen[ev.Group] = true
	}
	if len(seen) != workers*per {
		t.Fatalf("distinct groups = %d, want %d", len(seen), workers*per)
	}
	mustPerm0600(t, ApplicabilityCorrectionsPath(dir))
}

// Store: an existing file with broader bits is tightened to 0600 on append.
func TestApplicabilityAppendTightensPermissions(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{ApplicabilityCorrectionsPath(dir), ApplicabilityPairsPath(dir)} {
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ev := synthApplicabilityEvent("synth-g1", settle.Place{System: "persona"}, "chats/synth-said-1")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}
	pair := synthPair(t, "synth-g2", "synth-g3")
	if _, _, err := AppendApplicabilityPairs(dir, []ApplicabilityPairEvent{pair}); err != nil {
		t.Fatal(err)
	}
	mustPerm0600(t, ApplicabilityCorrectionsPath(dir))
	mustPerm0600(t, ApplicabilityPairsPath(dir))
}

// Store: a missing file reads as empty, without error and without creating it.
func TestApplicabilityLoadMissingIsEmpty(t *testing.T) {
	dir := t.TempDir()
	events, issues, err := LoadApplicabilityCorrections(dir)
	if err != nil || events == nil || issues == nil || len(events) != 0 || len(issues) != 0 {
		t.Fatalf("missing log: events=%v issues=%v err=%v", events, issues, err)
	}
	pairs, pissues, err := LoadApplicabilityPairs(dir)
	if err != nil || pairs == nil || pissues == nil || len(pairs) != 0 || len(pissues) != 0 {
		t.Fatalf("missing pairs: pairs=%v issues=%v err=%v", pairs, pissues, err)
	}
	if _, err := os.Stat(ApplicabilityCorrectionsPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("load must not create the log: %v", err)
	}
}

// Store: an invalid event refuses the whole batch; a known id is skipped; a
// periodic line is never written.
func TestApplicabilityAppendValidatesAndDedups(t *testing.T) {
	dir := t.TempDir()
	good := synthApplicabilityEvent("synth-g1", settle.Place{System: "persona"}, "chats/synth-said-1")
	bad := good
	bad.Basis.Kind = settle.BasisDraftRuling // a user line backed by a draft reading
	bad = settle.FinalizeApplicabilityLogEvent(bad)
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{good, bad}); err == nil {
		t.Fatal("a batch with an invalid line must be refused")
	}
	if _, err := os.Stat(ApplicabilityCorrectionsPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("a refused batch must write nothing: %v", err)
	}
	periodic := good
	periodic.By = settle.ApplicabilityByPeriodic
	periodic.Basis = settle.ApplicabilityBasis{Kind: settle.BasisPeriodicSuggestion, Ref: "suggestions/synth-1", Day: "2026-12-06"}
	periodic = settle.FinalizeApplicabilityLogEvent(periodic)
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{periodic}); err == nil {
		t.Fatal("a periodic line must be refused")
	}

	written, skipped, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{good, good})
	if err != nil || len(written) != 1 || len(skipped) != 1 {
		t.Fatalf("first append: written=%v skipped=%v err=%v", written, skipped, err)
	}
	first := readFileOrEmpty(t, ApplicabilityCorrectionsPath(dir))
	again := good
	again.At = "2026-12-07T09:00:00Z" // a re-run at a later time is the same fact
	written, skipped, err = AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{again})
	if err != nil || len(written) != 0 || len(skipped) != 1 {
		t.Fatalf("re-run: written=%v skipped=%v err=%v", written, skipped, err)
	}
	if !bytes.Equal(first, readFileOrEmpty(t, ApplicabilityCorrectionsPath(dir))) {
		t.Fatal("a re-run of the same fact must not change the file")
	}
}

// Store: the applicability files never touch corrections.jsonl or what its
// readers load from it.
func TestApplicabilityFilesLeaveFactCorrectionsUnchanged(t *testing.T) {
	dir := t.TempDir()
	rawBefore, readBefore := seedFactCorrections(t, dir)
	settleOverLog := func() []byte {
		t.Helper()
		events, _, err := LoadCorrections(dir)
		if err != nil {
			t.Fatal(err)
		}
		rec := settle.Record{ID: "e-synth-level", Slot: "self|career.level", Value: "synth-level-a",
			Evs: []entry.Evidence{{Source: "S1", Ref: "chats/synth-fact-unit", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user"}}}
		b, err := json.Marshal(settle.Settle(settle.Input{Slot: "self|career.level", Records: []settle.Record{rec}, Corrections: events, AsOf: "2026-12-07"}))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	decisionBefore := settleOverLog()

	ev := synthApplicabilityEvent("synth-g1", settle.Place{System: "persona"}, "chats/synth-said-1")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev, synthApplicabilityRevoke(ev, "relay/synth-1")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := AppendApplicabilityPairs(dir, []ApplicabilityPairEvent{synthPair(t, "synth-g2", "synth-g3")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadApplicabilityCorrections(dir); err != nil {
		t.Fatal(err)
	}

	rawAfter, readAfter := factCorrectionsSnapshot(t, dir)
	if !bytes.Equal(rawBefore, rawAfter) {
		t.Fatalf("corrections.jsonl changed:\nbefore %s\nafter  %s", rawBefore, rawAfter)
	}
	if !bytes.Equal(readBefore, readAfter) {
		t.Fatalf("corrections.jsonl readers see a different log:\nbefore %s\nafter  %s", readBefore, readAfter)
	}
	// The fact settler fed from the log returns the same decision.
	if after := settleOverLog(); !bytes.Equal(decisionBefore, after) {
		t.Fatalf("fact settlement over corrections.jsonl changed:\nbefore %s\nafter  %s", decisionBefore, after)
	}
}

func synthPair(t *testing.T, a, b string) ApplicabilityPairEvent {
	t.Helper()
	return FinalizeApplicabilityPairEvent(ApplicabilityPairEvent{
		At:    "2026-12-06T09:00:00Z",
		Type:  ApplicabilityPairType,
		A:     a,
		B:     b,
		By:    settle.ApplicabilityByReading,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-pair", Day: "2026-12-06"},
	})
}

// Pairs: a pair names both groups as they are, its id does not depend on input
// order, and revoking it only appends.
func TestApplicabilityPairsAppendAndRevoke(t *testing.T) {
	dir := t.TempDir()
	p1 := synthPair(t, "synth-g74", "synth-g12")
	p1swap := synthPair(t, "synth-g12", "synth-g74")
	if p1.ID != p1swap.ID || p1.A != "synth-g12" || p1.B != "synth-g74" {
		t.Fatalf("pair is not canonical: %+v vs %+v", p1, p1swap)
	}
	p2 := synthPair(t, "synth-g58", "synth-g70")
	written, _, err := AppendApplicabilityPairs(dir, []ApplicabilityPairEvent{p1, p2, p1swap})
	if err != nil || len(written) != 2 {
		t.Fatalf("written=%v err=%v", written, err)
	}
	before := readFileOrEmpty(t, ApplicabilityPairsPath(dir))

	rv := FinalizeApplicabilityPairEvent(ApplicabilityPairEvent{
		At: "2026-12-06T13:00:00Z", Type: ApplicabilityPairRevokeType, Revokes: p1.ID,
		By: settle.ApplicabilityByReading, Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-pair-revoke", Day: "2026-12-06"},
	})
	if _, _, err := AppendApplicabilityPairs(dir, []ApplicabilityPairEvent{rv}); err != nil {
		t.Fatal(err)
	}
	after := readFileOrEmpty(t, ApplicabilityPairsPath(dir))
	if !bytes.HasPrefix(after, before) || len(after) <= len(before) {
		t.Fatal("revoking a pair must only append")
	}
	all, issues, err := LoadApplicabilityPairs(dir)
	if err != nil || len(issues) != 0 || len(all) != 3 {
		t.Fatalf("pairs=%d issues=%+v err=%v", len(all), issues, err)
	}
	active := ActiveApplicabilityPairs(all)
	if len(active) != 1 || active[0].ID != p2.ID || active[0].A != "synth-g58" || active[0].B != "synth-g70" {
		t.Fatalf("active pairs = %+v", active)
	}

	bad := map[string]ApplicabilityPairEvent{
		"same group": synthPair(t, "synth-g1", "synth-g1"),
		"one side":   synthPair(t, "synth-g1", ""),
		"periodic": FinalizeApplicabilityPairEvent(ApplicabilityPairEvent{
			At: "2026-12-06T09:00:00Z", Type: ApplicabilityPairType, A: "synth-g1", B: "synth-g2",
			By: settle.ApplicabilityByPeriodic, Basis: settle.ApplicabilityBasis{Kind: settle.BasisPeriodicSuggestion, Ref: "s/1", Day: "2026-12-06"},
		}),
	}
	for name, p := range bad {
		if _, _, err := AppendApplicabilityPairs(dir, []ApplicabilityPairEvent{p}); err == nil {
			t.Errorf("%s: accepted, want refused", name)
		}
	}
	if !bytes.Equal(after, readFileOrEmpty(t, ApplicabilityPairsPath(dir))) {
		t.Fatal("refused pairs must write nothing")
	}
}

// synthLegacyGlobalSeedEntry has the shape of a legacy-import rule: a single
// imported-seed origin from another platform, a global scope, no local
// evidence.
func synthLegacyGlobalSeedEntry(id string) *entry.Entry {
	return &entry.Entry{
		ID:     id,
		Facet:  entry.Interaction,
		Kind:   entry.KindRule,
		Text:   "Synthetic legacy-import rule body.",
		Status: entry.Stable,
		Origin: entry.Seed,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Seed: &entry.SeedInfo{
			Source: "legacy-archive", ID: "r-synth", Kind: "rule", Confirmed: "2026-11-10",
			Imported: "2026-11-30T00:00:00Z", Text: "Synthetic legacy-import rule body.",
		},
	}
}

var (
	synthMainSession   = settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: "2026-12-07"}
	synthLeaderSession = settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-alpha"}, Actor: settle.ActorLeader, Now: "2026-12-07"}
)

// replayFromFile reads the log back from disk and evaluates one entry the
// way an exit will: select the group's corrections, compute, match.
func replayFromFile(t *testing.T, dir string, e *entry.Entry, s settle.SessionFacts) ([]byte, settle.MatchResult) {
	t.Helper()
	log, issues, err := LoadApplicabilityCorrections(dir)
	if err != nil || len(issues) != 0 {
		t.Fatalf("load: issues=%+v err=%v", issues, err)
	}
	corr, _ := settle.SelectApplicabilityCorrections(log, e.ID, synthApplicabilityGroup)
	app := settle.ComputeApplicability(settle.ApplicabilityFromEntry(e, true, corr, nil))
	m := settle.Match(app, s)
	out, err := json.Marshal(struct {
		App   settle.Applicability `json:"app"`
		Match settle.MatchResult   `json:"match"`
	}{app, m})
	if err != nil {
		t.Fatal(err)
	}
	return out, m
}

// The five-step replay over the file, on a synthetic entry with the shape of a
// legacy-import global rule.
func TestApplicabilityReplayFiveSteps(t *testing.T) {
	dir := t.TempDir()
	factRaw, factRead := seedFactCorrections(t, dir)
	original := synthLegacyGlobalSeedEntry("synth-60")
	sibling := synthLegacyGlobalSeedEntry("synth-60-ap1")
	path := ApplicabilityCorrectionsPath(dir)

	// Step 1: Empty log: carried in the main conversation, with its source note.
	step1, m1 := replayFromFile(t, dir, original, synthMainSession)
	if !m1.Shown || !m1.Cite {
		t.Fatalf("step 1: want shown with a source note, got %+v", m1)
	}
	file1 := readFileOrEmpty(t, path)

	// Step 2: One user "not applicable" at this system: hidden in the main
	// conversation and in a project leader session, reason corrected.
	narrow := synthApplicabilityEvent(settle.ApplicabilityGroupOf(original.ID, synthApplicabilityGroup), settle.Place{System: settle.SystemPersona}, "chats/synth-said-60")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{narrow}); err != nil {
		t.Fatal(err)
	}
	_, m2 := replayFromFile(t, dir, original, synthMainSession)
	_, m2leader := replayFromFile(t, dir, original, synthLeaderSession)
	if m2.Shown || m2.Reason != settle.HidePlaceCorrected || m2leader.Shown || m2leader.Reason != settle.HidePlaceCorrected {
		t.Fatalf("step 2: want hidden as corrected, got main %+v leader %+v", m2, m2leader)
	}
	file2 := readFileOrEmpty(t, path)
	mustPerm0600(t, path)
	if raw, read := factCorrectionsSnapshot(t, dir); !bytes.Equal(raw, factRaw) || !bytes.Equal(read, factRead) {
		t.Fatal("step 2: corrections.jsonl or its readers changed")
	}

	// Step 3: A revoke: the result is byte-identical to step 1.
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{synthApplicabilityRevoke(narrow, "relay/synth-60")}); err != nil {
		t.Fatal(err)
	}
	step3, _ := replayFromFile(t, dir, original, synthMainSession)
	if !bytes.Equal(step1, step3) {
		t.Fatalf("step 3: revoke must restore step 1 byte for byte:\n1: %s\n3: %s", step1, step3)
	}
	file3 := readFileOrEmpty(t, path)
	mustPerm0600(t, path)

	// Step 4: Append-only: each file is a prefix of the next; the fact correction
	// log and its readers did not change at any step.
	if !bytes.HasPrefix(file2, file1) || !bytes.HasPrefix(file3, file2) || len(file3) <= len(file2) || len(file2) <= len(file1) {
		t.Fatalf("step 4: the log was not append-only:\n1=%q\n2=%q\n3=%q", file1, file2, file3)
	}
	raw, read := factCorrectionsSnapshot(t, dir)
	if !bytes.Equal(raw, factRaw) || !bytes.Equal(read, factRead) {
		t.Fatal("step 4: corrections.jsonl or its readers changed")
	}

	// Step 5: The same narrowing recorded through the split sibling id hides the
	// original id too (one group), while an unrelated entry stays carried.
	dir5 := t.TempDir()
	viaSibling := synthApplicabilityEvent(settle.ApplicabilityGroupOf(sibling.ID, synthApplicabilityGroup), settle.Place{System: settle.SystemPersona}, "chats/synth-said-60")
	if viaSibling.ID != narrow.ID {
		t.Fatalf("step 5: the same fact on the same group must have the same id")
	}
	if _, _, err := AppendApplicabilityCorrections(dir5, []settle.ApplicabilityLogEvent{viaSibling}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*entry.Entry{original, sibling, synthLegacyGlobalSeedEntry("synth-60-ap2")} {
		if _, m := replayFromFile(t, dir5, e, synthMainSession); m.Shown || m.Reason != settle.HidePlaceCorrected {
			t.Errorf("step 5: %s want hidden as corrected, got %+v", e.ID, m)
		}
	}
	if _, m := replayFromFile(t, dir5, synthLegacyGlobalSeedEntry("synth-61"), synthMainSession); !m.Shown {
		t.Errorf("step 5: an unrelated entry must stay carried, got %+v", m)
	}
}

func synthReadingRevoke(target settle.ApplicabilityLogEvent, ref string) settle.ApplicabilityLogEvent {
	return settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:      "2026-12-06T12:30:00Z",
		Type:    settle.ApplicabilityRevoke,
		Group:   target.Group,
		Revokes: target.ID,
		By:      settle.ApplicabilityByReading,
		Basis:   settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: ref, Day: "2026-12-06"},
		Reason:  "synthetic: reading disagrees",
	})
}

func synthPairBy(t *testing.T, a, b string, by settle.ApplicabilityLogBy) ApplicabilityPairEvent {
	t.Helper()
	basis := settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-pair", Day: "2026-12-06"}
	if by == settle.ApplicabilityByUser {
		basis = settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-pair-user", Day: "2026-12-06"}
	}
	return FinalizeApplicabilityPairEvent(ApplicabilityPairEvent{
		At: "2026-12-06T09:00:00Z", Type: ApplicabilityPairType, A: a, B: b, By: by, Basis: basis,
	})
}

func synthPairRevoke(t *testing.T, target string, by settle.ApplicabilityLogBy, ref string) ApplicabilityPairEvent {
	t.Helper()
	basis := settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: ref, Day: "2026-12-06"}
	if by == settle.ApplicabilityByUser {
		basis = settle.ApplicabilityBasis{Kind: settle.BasisSupervisorRelayed, Ref: ref, Day: "2026-12-06"}
	}
	return FinalizeApplicabilityPairEvent(ApplicabilityPairEvent{
		At: "2026-12-06T14:00:00Z", Type: ApplicabilityPairRevokeType, Revokes: target, By: by, Basis: basis,
		Reason: "synthetic: changed mind",
	})
}

// Store, called directly: a reading revoke of a user line is refused whether
// the user line is already in the file or earlier in the same batch, and the
// file is left byte-identical.
func TestApplicabilityAppendRefusesReadingRevokeOfUser(t *testing.T) {
	dir := t.TempDir()
	user := synthApplicabilityEvent("synth-g1", settle.Place{System: "persona"}, "chats/synth-said-1")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{user}); err != nil {
		t.Fatal(err)
	}
	before := readFileOrEmpty(t, ApplicabilityCorrectionsPath(dir))
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{synthReadingRevoke(user, "draft/synth-r1")}); err == nil {
		t.Fatal("a reading revoke of a user line in the file must be refused")
	}
	user2 := synthApplicabilityEvent("synth-g2", settle.Place{System: "persona"}, "chats/synth-said-2")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{user2, synthReadingRevoke(user2, "draft/synth-r2")}); err == nil {
		t.Fatal("a reading revoke of a user line earlier in the batch must be refused")
	}
	if !bytes.Equal(before, readFileOrEmpty(t, ApplicabilityCorrectionsPath(dir))) {
		t.Fatal("a refused batch changed the log")
	}
	// A reading revoke of a reading line, and a user revoke of a user line,
	// are fine.
	reading := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-06T09:00:00Z", Type: settle.ApplicabilityNotHere, Group: "synth-g3",
		Dimension: settle.CorrectionDimensionActor, Actor: settle.ActorWorker, By: settle.ApplicabilityByReading,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-row-3", Day: "2026-12-06"},
	})
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{reading, synthReadingRevoke(reading, "draft/synth-r3"), synthApplicabilityRevoke(user, "relay/synth-1")}); err != nil {
		t.Fatal(err)
	}
}

// Pairs, called directly: a reading revoke_pair of a user pair is refused on
// append and ignored when folding; revokes resolve in order, so a revoke of a
// revoke brings the pair back.
func TestApplicabilityPairsGradesAndRevokeChain(t *testing.T) {
	dir := t.TempDir()
	userPair := synthPairBy(t, "synth-g1", "synth-g2", settle.ApplicabilityByUser)
	if _, _, err := AppendApplicabilityPairs(dir, []ApplicabilityPairEvent{userPair}); err != nil {
		t.Fatal(err)
	}
	before := readFileOrEmpty(t, ApplicabilityPairsPath(dir))
	readingRevoke := synthPairRevoke(t, userPair.ID, settle.ApplicabilityByReading, "draft/synth-pr1")
	if _, _, err := AppendApplicabilityPairs(dir, []ApplicabilityPairEvent{readingRevoke}); err == nil {
		t.Fatal("a reading revoke_pair of a user pair must be refused")
	}
	if !bytes.Equal(before, readFileOrEmpty(t, ApplicabilityPairsPath(dir))) {
		t.Fatal("a refused revoke changed the pair file")
	}
	// A hand-made file that still carries such a line: the fold ignores it.
	if active := ActiveApplicabilityPairs([]ApplicabilityPairEvent{userPair, readingRevoke}); len(active) != 1 || active[0].ID != userPair.ID {
		t.Fatalf("a reading revoke of a user pair must not take effect: %+v", active)
	}

	readingPair := synthPairBy(t, "synth-g3", "synth-g4", settle.ApplicabilityByReading)
	rv := synthPairRevoke(t, readingPair.ID, settle.ApplicabilityByReading, "draft/synth-pr2")
	rvrv := synthPairRevoke(t, rv.ID, settle.ApplicabilityByReading, "draft/synth-pr3")
	if _, _, err := AppendApplicabilityPairs(dir, []ApplicabilityPairEvent{readingPair, rv, rvrv}); err != nil {
		t.Fatal(err)
	}
	all, issues, err := LoadApplicabilityPairs(dir)
	if err != nil || len(issues) != 0 {
		t.Fatalf("issues=%+v err=%v", issues, err)
	}
	active := ActiveApplicabilityPairs(all)
	ids := map[string]bool{}
	for _, p := range active {
		ids[p.ID] = true
	}
	if len(active) != 2 || !ids[userPair.ID] || !ids[readingPair.ID] {
		t.Fatalf("a revoke of a revoke must restore the pair: %+v", active)
	}
	// Order matters: a revoke that comes before the line it names revokes
	// nothing.
	early := synthPairRevoke(t, readingPair.ID, settle.ApplicabilityByReading, "draft/synth-pr4")
	if active := ActiveApplicabilityPairs([]ApplicabilityPairEvent{early, readingPair}); len(active) != 1 {
		t.Fatalf("a revoke before its target must not take effect: %+v", active)
	}
}

// Store: an earlier writer that died mid-line leaves a torn tail; the next
// append starts on a fresh line, so its first event is not glued to the torn
// bytes.
func TestApplicabilityAppendAfterTornTail(t *testing.T) {
	dir := t.TempDir()
	first := synthApplicabilityEvent("synth-g1", settle.Place{System: "persona"}, "chats/synth-said-1")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{first}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(ApplicabilityCorrectionsPath(dir), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"v":1,"id":"ac-torn`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	next := synthApplicabilityEvent("synth-g2", settle.Place{System: "persona"}, "chats/synth-said-2")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{next}); err != nil {
		t.Fatal(err)
	}
	events, issues, err := LoadApplicabilityCorrections(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].ID != first.ID || events[1].ID != next.ID {
		t.Fatalf("events after a torn tail = %+v", events)
	}
	if len(issues) != 1 || issues[0].Line != 2 {
		t.Fatalf("the torn line must be the only issue: %+v", issues)
	}
}

// Store: a write that fails half way is cut back, so the file keeps exactly
// its earlier bytes and the next append reads cleanly.
func TestApplicabilityAppendFailedWriteIsCutBack(t *testing.T) {
	dir := t.TempDir()
	first := synthApplicabilityEvent("synth-g1", settle.Place{System: "persona"}, "chats/synth-said-1")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{first}); err != nil {
		t.Fatal(err)
	}
	before := readFileOrEmpty(t, ApplicabilityCorrectionsPath(dir))
	old := applicabilityAppendWrite
	applicabilityAppendWrite = func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, fmt.Errorf("synthetic: device full")
	}
	next := synthApplicabilityEvent("synth-g2", settle.Place{System: "persona"}, "chats/synth-said-2")
	written, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{next})
	applicabilityAppendWrite = old
	if err == nil || len(written) != 0 {
		t.Fatalf("a failed write must report an error and nothing written: written=%v err=%v", written, err)
	}
	if !bytes.Equal(before, readFileOrEmpty(t, ApplicabilityCorrectionsPath(dir))) {
		t.Fatal("a failed write left bytes behind")
	}
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{next}); err != nil {
		t.Fatal(err)
	}
	events, issues, err := LoadApplicabilityCorrections(dir)
	if err != nil || len(issues) != 0 || len(events) != 2 {
		t.Fatalf("after the retry: events=%d issues=%+v err=%v", len(events), issues, err)
	}
}

// Store: when the file cannot be read to its end (a line longer than the
// reader's limit), the ids after it are unknown, so an append is refused
// rather than risking a duplicate or a missed grade check.
func TestApplicabilityAppendRefusesUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	long := append(bytes.Repeat([]byte("x"), 1<<20+16), '\n')
	if err := os.WriteFile(ApplicabilityCorrectionsPath(dir), long, 0o600); err != nil {
		t.Fatal(err)
	}
	ev := synthApplicabilityEvent("synth-g1", settle.Place{System: "persona"}, "chats/synth-said-1")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err == nil {
		t.Fatal("an append over a file that cannot be read to its end must be refused")
	}
	if !bytes.Equal(long, readFileOrEmpty(t, ApplicabilityCorrectionsPath(dir))) {
		t.Fatal("a refused append changed the file")
	}
}

// Store: many writers appending the same fact at once leave exactly one line.
func TestApplicabilityAppendConcurrentSameID(t *testing.T) {
	dir := t.TempDir()
	ev := synthApplicabilityEvent("synth-g1", settle.Place{System: "persona"}, "chats/synth-said-1")
	pair := synthPair(t, "synth-g2", "synth-g3")
	const workers = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	writtenEv, writtenPair := 0, 0
	errs := make(chan error, 2*workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev})
			if err != nil {
				errs <- err
				return
			}
			b, _, err := AppendApplicabilityPairs(dir, []ApplicabilityPairEvent{pair})
			if err != nil {
				errs <- err
				return
			}
			mu.Lock()
			writtenEv += len(a)
			writtenPair += len(b)
			mu.Unlock()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if writtenEv != 1 || writtenPair != 1 {
		t.Fatalf("written: events %d pairs %d, want 1 and 1", writtenEv, writtenPair)
	}
	if n := bytes.Count(readFileOrEmpty(t, ApplicabilityCorrectionsPath(dir)), []byte("\n")); n != 1 {
		t.Fatalf("log lines = %d, want 1", n)
	}
	if n := bytes.Count(readFileOrEmpty(t, ApplicabilityPairsPath(dir)), []byte("\n")); n != 1 {
		t.Fatalf("pair lines = %d, want 1", n)
	}
}

// Pairs: the reader skips and reports every unreadable or invalid line and
// keeps the rest; the line checks refuse each malformed shape.
func TestApplicabilityPairsTolerantReadAndShapes(t *testing.T) {
	good := synthPair(t, "synth-g1", "synth-g2")
	goodLine, err := json.Marshal(good)
	if err != nil {
		t.Fatal(err)
	}
	unsorted := good
	unsorted.A, unsorted.B = good.B, good.A
	lines := []string{
		string(goodLine),
		`{"v":1,"id":"ap-x",`,
		strings.Replace(string(goodLine), `"v":1`, `"v":2`, 1),
		strings.Replace(string(goodLine), `"type":"pair"`, `"type":"merge"`, 1),
		"",
		strings.Replace(string(goodLine), `"by":"reading"`, `"by":"tool"`, 1),
		mustJSON(t, unsorted),
		strings.Replace(string(goodLine), `"id":"`+good.ID+`"`, `"id":"ap-"`, 1),
	}
	events, issues := DecodeApplicabilityPairs(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if len(events) != 1 || events[0].ID != good.ID {
		t.Fatalf("events = %+v", events)
	}
	got := []int{}
	for _, is := range issues {
		got = append(got, is.Line)
	}
	if fmt.Sprint(got) != "[2 3 4 6 7 8]" {
		t.Fatalf("issue lines = %v (%+v)", got, issues)
	}

	shapes := map[string]func(*ApplicabilityPairEvent){
		"no version":         func(e *ApplicabilityPairEvent) { e.V = 0 },
		"no at":              func(e *ApplicabilityPairEvent) { e.At = "" },
		"pair with revokes":  func(e *ApplicabilityPairEvent) { e.Revokes = "ap-x" },
		"revoke with groups": func(e *ApplicabilityPairEvent) { e.Type = ApplicabilityPairRevokeType; e.Revokes = "ap-x" },
		"revoke without id":  func(e *ApplicabilityPairEvent) { e.Type = ApplicabilityPairRevokeType; e.A, e.B = "", "" },
		"user from a draft":  func(e *ApplicabilityPairEvent) { e.By = settle.ApplicabilityByUser },
		"long reason":        func(e *ApplicabilityPairEvent) { e.Reason = strings.Repeat("r", settle.MaxApplicabilityReasonRunes+1) },
		"padded id":          func(e *ApplicabilityPairEvent) { e.ID = " " + e.ID },
		"user from a session": func(e *ApplicabilityPairEvent) {
			e.By = settle.ApplicabilityByUser
			e.Basis = settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S3", Ref: "agents/synth", Day: "2026-12-06"}
		},
	}
	for name, f := range shapes {
		ev := good
		f(&ev)
		if r := ValidateApplicabilityPairEvent(ev); r == "" {
			t.Errorf("%s: accepted, want refused", name)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func synthImportedWholeSystemEvent(group string, by settle.ApplicabilityLogBy, ref string) settle.ApplicabilityLogEvent {
	basis := settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: ref, Day: "2026-12-06"}
	if by == settle.ApplicabilityByReading {
		basis = settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: ref, Day: "2026-12-06"}
	}
	return settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     group,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona},
		By:        by,
		Basis:     basis,
		Origin:    settle.OriginImport,
	})
}

func TestAppendJSONLDedupReopensOnConcurrentAtomicRename(t *testing.T) {
	dir := t.TempDir()
	path := ApplicabilityCorrectionsPath(dir)

	evKeep := synthApplicabilityEvent("synth-keep", settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, "chats/synth-keep")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evKeep}); err != nil {
		t.Fatal(err)
	}
	keptBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Hold an open handle to the original inode before atomic rename.
	oldFile, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer oldFile.Close()
	if err := syscall.Flock(int(oldFile.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	origFlock := applicabilityFlock
	defer func() { applicabilityFlock = origFlock }()
	var lockCalls atomic.Int32
	openedOldCh := make(chan struct{})
	renamedCh := make(chan struct{})
	applicabilityFlock = func(fd int, how int) error {
		if how == syscall.LOCK_EX && lockCalls.Add(1) == 1 {
			close(openedOldCh)
			<-renamedCh
		}
		return origFlock(fd, how)
	}

	evNew := synthApplicabilityEvent("synth-new", settle.Place{System: settle.SystemPersona, Project: "project-meadow"}, "chats/synth-new")
	errCh := make(chan error, 1)
	go func() {
		_, _, aerr := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evNew})
		errCh <- aerr
	}()

	// Wait deterministically until the writer opened the old inode.
	<-openedOldCh
	// Atomically replace path with a brand new inode, then release old flock.
	if err := writeFileAtomic0600(dir, path, keptBytes); err != nil {
		t.Fatal(err)
	}
	if err := origFlock(int(oldFile.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	close(renamedCh)

	if err := <-errCh; err != nil {
		t.Fatalf("AppendApplicabilityCorrections across atomic rename: %v", err)
	}
	if got := lockCalls.Load(); got != 2 {
		t.Fatalf("lock attempts = %d, want 2 (stale inode reopen retry)", got)
	}

	// Verify the replacement file has BOTH evKeep and evNew.
	evs, issues, ok, err := LoadApplicabilityCorrectionsStrict(dir)
	if err != nil || !ok || len(issues) != 0 {
		t.Fatalf("strict load after rename race: ok=%v issues=%+v err=%v", ok, issues, err)
	}
	if len(evs) != 2 || evs[0].ID != evKeep.ID || evs[1].ID != evNew.ID {
		t.Fatalf("events in replacement file = %+v, want [%s, %s]", evs, evKeep.ID, evNew.ID)
	}
	// Verify zero bytes were appended to the unlinked old inode.
	if _, err := oldFile.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	var oldBuf bytes.Buffer
	if _, err := oldBuf.ReadFrom(oldFile); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(oldBuf.Bytes(), keptBytes) {
		t.Fatalf("unlinked old inode received writes: got %d bytes, want %d", oldBuf.Len(), len(keptBytes))
	}
}

func TestStripImportedConcurrentWithAppendZeroLostLines(t *testing.T) {
	dir := t.TempDir()
	evKeep := synthApplicabilityEvent("synth-base", settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, "chats/synth-base")
	evImp := synthImportedWholeSystemEvent("synth-imp", settle.ApplicabilityByReading, "draft/synth-imp")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evKeep, evImp}); err != nil {
		t.Fatal(err)
	}

	const writers = 12
	var wg sync.WaitGroup
	errs := make(chan error, writers+2)
	wantIDs := make([]string, 0, writers+1)
	wantIDs = append(wantIDs, evKeep.ID)
	for i := 0; i < writers; i++ {
		ev := synthApplicabilityEvent(fmt.Sprintf("synth-conc-%d", i), settle.Place{System: settle.SystemPersona, Project: "project-meadow"}, fmt.Sprintf("chats/synth-conc-%d", i))
		wantIDs = append(wantIDs, ev.ID)
		wg.Add(1)
		go func(e settle.ApplicabilityLogEvent) {
			defer wg.Done()
			if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{e}); err != nil {
				errs <- err
			}
		}(ev)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := StripImportedApplicabilityCorrections(dir, true); err != nil {
			errs <- err
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent strip/append error: %v", err)
	}

	evs, issues, ok, err := LoadApplicabilityCorrectionsStrict(dir)
	if err != nil || !ok || len(issues) != 0 {
		t.Fatalf("strict load after concurrent strip/append: ok=%v issues=%+v err=%v", ok, issues, err)
	}
	gotSet := map[string]bool{}
	for _, ev := range evs {
		gotSet[ev.ID] = true
		if ev.Origin == settle.OriginImport {
			t.Fatalf("imported line %s survived strip", ev.ID)
		}
	}
	for _, id := range wantIDs {
		if !gotSet[id] {
			t.Fatalf("concurrently appended line %s lost during strip", id)
		}
	}
}

func TestBackupApplicabilityCorrectionsRotationAndPruneToThree(t *testing.T) {
	dir := t.TempDir()
	baseTime := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

	for cycle := 0; cycle < 4; cycle++ {
		reg := synthApplicabilityEvent(fmt.Sprintf("synth-cyc-%d", cycle), settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, fmt.Sprintf("chats/synth-cyc-%d", cycle))
		if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{reg}); err != nil {
			t.Fatal(err)
		}
		preBytes, err := os.ReadFile(ApplicabilityCorrectionsPath(dir))
		if err != nil {
			t.Fatal(err)
		}

		imp := synthImportedWholeSystemEvent(fmt.Sprintf("synth-imp-%d", cycle), settle.ApplicabilityByUser, fmt.Sprintf("chats/synth-imp-%d", cycle))
		_, _, bak, err := AppendApplicabilityCorrectionsWithPreImportBackup(dir, []settle.ApplicabilityLogEvent{imp}, baseTime.Add(time.Duration(cycle)*time.Hour))
		if err != nil {
			t.Fatalf("cycle %d append with backup: %v", cycle, err)
		}
		if !bak.Created {
			t.Fatalf("cycle %d expected backup creation when log had zero import lines", cycle)
		}
		if cycle > 0 && bak.RotatedTo == "" {
			t.Fatalf("cycle %d expected prior backup rotation", cycle)
		}
		gotBak, err := os.ReadFile(bak.Path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotBak, preBytes) {
			t.Fatalf("cycle %d backup bytes differ from pre-import log", cycle)
		}
		info, err := os.Stat(bak.Path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("cycle %d backup perm = %o, want 0600", cycle, info.Mode().Perm())
		}

		// A second import while origin="import" is already in the log must NOT create or rotate backups.
		imp2 := synthImportedWholeSystemEvent(fmt.Sprintf("synth-imp2-%d", cycle), settle.ApplicabilityByReading, fmt.Sprintf("draft/synth-imp2-%d", cycle))
		_, _, bak2, err := AppendApplicabilityCorrectionsWithPreImportBackup(dir, []settle.ApplicabilityLogEvent{imp2}, baseTime.Add(time.Duration(cycle)*time.Hour+time.Minute))
		if err != nil {
			t.Fatalf("cycle %d second import: %v", cycle, err)
		}
		if bak2.Created || bak2.RotatedTo != "" {
			t.Fatalf("cycle %d second import must not overwrite or rotate backup: %+v", cycle, bak2)
		}

		// Strip imported lines to start the next import round with zero origin="import" lines.
		if _, err := StripImportedApplicabilityCorrections(dir, true); err != nil {
			t.Fatalf("cycle %d strip: %v", cycle, err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var backups []string
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), "applicability-corrections.pre-import.bak.") {
			backups = append(backups, ent.Name())
		}
	}
	if len(backups) != maxApplicabilityPreImportBackups {
		t.Fatalf("total backup files after 4 cycles = %d (%v), want %d", len(backups), backups, maxApplicabilityPreImportBackups)
	}
	// Oldest timestamp (10:00Z, rotated at 11:00Z) must have been pruned, leaving 12:00Z, 13:00Z, and active .bak.jsonl.
	for _, name := range backups {
		if strings.Contains(name, "20261206T110000Z") {
			t.Fatalf("oldest rotated backup %s was not pruned: %v", name, backups)
		}
	}
}

func TestStripImportedApplicabilityCorrectionsTransitiveAndFailClosed(t *testing.T) {
	dir := t.TempDir()
	keep1 := synthApplicabilityEvent("synth-keep-1", settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, "chats/synth-k1")
	impUser := synthImportedWholeSystemEvent("synth-ws-user", settle.ApplicabilityByUser, "chats/synth-ws-u")
	impReading := synthImportedWholeSystemEvent("synth-ws-read", settle.ApplicabilityByReading, "draft/synth-ws-r")
	// Normal non-import revoke of impUser, plus a revoke of that revoke (depth 2 transitive chain).
	rev1 := synthApplicabilityRevoke(impUser, "chats/synth-rev1")
	rev2 := synthApplicabilityRevoke(rev1, "chats/synth-rev2")
	keep2 := synthApplicabilityEvent("synth-keep-2", settle.Place{System: settle.SystemPersona, Project: "project-meadow"}, "chats/synth-k2")

	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{keep1, impUser, impReading, rev1, rev2, keep2}); err != nil {
		t.Fatal(err)
	}
	origBytes, err := os.ReadFile(ApplicabilityCorrectionsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	origLines := strings.Split(strings.TrimSuffix(string(origBytes), "\n"), "\n")

	// Dry-run preview must list stripped_user_by_group and warning without modifying disk.
	preview, err := StripImportedApplicabilityCorrections(dir, false)
	if err != nil {
		t.Fatalf("dry-run strip: %v", err)
	}
	if preview.Mode != "dry_run" || preview.TotalLines != 6 || preview.KeptLines != 2 || preview.StrippedTotal != 4 || preview.StrippedImported != 2 || preview.StrippedRevokes != 2 {
		t.Fatalf("preview counts = %+v, want total=6 kept=2 stripped=4 (imported=2 revokes=2)", preview)
	}
	if preview.StrippedUserTotal != 3 || preview.StrippedUserByGroup["synth-ws-user"] != 3 {
		t.Fatalf("preview user breakdown = total:%d by_group:%+v, want 3 on synth-ws-user", preview.StrippedUserTotal, preview.StrippedUserByGroup)
	}
	if preview.Warning != ApplicabilityStripUserWarning {
		t.Fatalf("preview warning = %q, want %q", preview.Warning, ApplicabilityStripUserWarning)
	}
	afterPreview, err := os.ReadFile(ApplicabilityCorrectionsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterPreview, origBytes) {
		t.Fatalf("dry-run modified file on disk")
	}

	// Apply must strip all 4 lines and preserve exact raw bytes of keep1 and keep2.
	applied, err := StripImportedApplicabilityCorrections(dir, true)
	if err != nil {
		t.Fatalf("apply strip: %v", err)
	}
	if applied.Mode != "apply" || applied.KeptLines != 2 || applied.StrippedTotal != 4 {
		t.Fatalf("applied report = %+v", applied)
	}
	gotBytes, err := os.ReadFile(ApplicabilityCorrectionsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	wantBytes := origLines[0] + "\n" + origLines[5] + "\n"
	if string(gotBytes) != wantBytes {
		t.Fatalf("kept raw bytes mismatch:\nwant: %s\ngot:  %s", wantBytes, gotBytes)
	}
	evs, issues, ok, err := LoadApplicabilityCorrectionsStrict(dir)
	if err != nil || !ok || len(issues) != 0 || len(evs) != 2 || evs[0].ID != keep1.ID || evs[1].ID != keep2.ID {
		t.Fatalf("strict load after strip: ok=%v issues=%+v evs=%+v err=%v", ok, issues, evs, err)
	}

	// Corrupt log must fail closed and leave bytes untouched.
	badDir := t.TempDir()
	badPath := filepath.Join(badDir, ApplicabilityCorrectionsFile)
	badRaw := []byte(origLines[0] + "\n{\"broken\":\n")
	if err := os.WriteFile(badPath, badRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := StripImportedApplicabilityCorrections(badDir, true); err == nil {
		t.Fatalf("expected fail-closed error on corrupt log, got nil")
	}
	afterBad, err := os.ReadFile(badPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterBad, badRaw) {
		t.Fatalf("corrupt log was modified on failed strip")
	}
}

func TestBackupRotationSequenceWithinOneSecondIgnoresManualFiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	manual := filepath.Join(dir, "applicability-corrections.pre-import.bak.manual.jsonl")
	if err := os.WriteFile(manual, []byte("manual\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for cycle := 0; cycle < 4; cycle++ {
		regular := synthApplicabilityEvent(fmt.Sprintf("synth-same-sec-%d", cycle), settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, fmt.Sprintf("chats/synth-same-sec-%d", cycle))
		if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{regular}); err != nil {
			t.Fatal(err)
		}
		imp := synthImportedWholeSystemEvent(fmt.Sprintf("synth-same-sec-imp-%d", cycle), settle.ApplicabilityByUser, fmt.Sprintf("chats/synth-same-sec-imp-%d", cycle))
		if _, _, _, err := AppendApplicabilityCorrectionsWithPreImportBackup(dir, []settle.ApplicabilityLogEvent{imp}, now); err != nil {
			t.Fatalf("cycle %d backup: %v", cycle, err)
		}
		if _, err := StripImportedApplicabilityCorrections(dir, true); err != nil {
			t.Fatalf("cycle %d strip: %v", cycle, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var rotated []string
	for _, ent := range entries {
		name := ent.Name()
		if applicabilityRotatedBackupRE.MatchString(name) {
			rotated = append(rotated, name)
		}
	}
	if len(rotated) != 2 {
		t.Fatalf("rotated backups = %v, want the newest two sequence files", rotated)
	}
	for _, name := range rotated {
		if strings.HasSuffix(name, "Z.jsonl") {
			t.Fatalf("oldest no-sequence backup %s survived; rotated=%v", name, rotated)
		}
	}
	if _, err := os.Stat(manual); err != nil {
		t.Fatalf("manual backup must not be pruned: %v", err)
	}
}

func TestPreImportBackupSnapshotsBytesWhenLogHasBadLine(t *testing.T) {
	dir := t.TempDir()
	regular := synthApplicabilityEvent("synth-bad-line-keep", settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, "chats/synth-bad-line-keep")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{regular}); err != nil {
		t.Fatal(err)
	}
	path := ApplicabilityCorrectionsPath(dir)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{\"broken\":\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	preBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	imp := synthImportedWholeSystemEvent("synth-bad-line-import", settle.ApplicabilityByUser, "chats/synth-bad-line-import")
	_, _, bak, err := AppendApplicabilityCorrectionsWithPreImportBackup(dir, []settle.ApplicabilityLogEvent{imp}, time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("bad existing line must not reject import backup: %v", err)
	}
	if !bak.Created {
		t.Fatalf("backup was not created: %+v", bak)
	}
	gotBak, err := os.ReadFile(bak.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBak, preBytes) {
		t.Fatalf("backup is not the exact pre-import byte snapshot")
	}
}

func TestStripImportedAppendAcrossInodeWithoutProcessMutex(t *testing.T) {
	dir := t.TempDir()
	path := ApplicabilityCorrectionsPath(dir)
	keep := synthApplicabilityEvent("synth-strip-race-keep", settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, "chats/synth-strip-race-keep")
	imp := synthImportedWholeSystemEvent("synth-strip-race-imp", settle.ApplicabilityByReading, "draft/synth-strip-race-imp")
	if _, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{keep, imp}); err != nil {
		t.Fatal(err)
	}
	oldFile, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer oldFile.Close()
	if err := syscall.Flock(int(oldFile.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	oldProcessLocking := correctionsProcessLocksEnabled
	correctionsProcessLocksEnabled = false
	defer func() { correctionsProcessLocksEnabled = oldProcessLocking }()
	origFlock := applicabilityFlock
	defer func() { applicabilityFlock = origFlock }()
	var lockCalls atomic.Int32
	openedWriter := make(chan struct{})
	allowWriter := make(chan struct{})
	stripAttempt := make(chan struct{})
	applicabilityFlock = func(fd int, how int) error {
		if how == syscall.LOCK_EX {
			switch lockCalls.Add(1) {
			case 1:
				close(openedWriter)
				<-allowWriter
			case 2:
				close(stripAttempt)
			}
		}
		return origFlock(fd, how)
	}

	newEvent := synthApplicabilityEvent("synth-strip-race-new", settle.Place{System: settle.SystemPersona, Project: "project-meadow"}, "chats/synth-strip-race-new")
	writerErr := make(chan error, 1)
	go func() {
		_, _, err := AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{newEvent})
		writerErr <- err
	}()
	<-openedWriter
	stripErr := make(chan error, 1)
	go func() {
		_, err := StripImportedApplicabilityCorrections(dir, true)
		stripErr <- err
	}()
	<-stripAttempt
	if err := origFlock(int(oldFile.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-stripErr:
		if err != nil {
			t.Fatalf("strip across inode: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("strip did not finish")
	}
	close(allowWriter)
	select {
	case err := <-writerErr:
		if err != nil {
			t.Fatalf("append across inode: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("writer did not finish")
	}
	if lockCalls.Load() < 3 {
		t.Fatalf("lock attempts = %d, want stale-inode retry after strip rename", lockCalls.Load())
	}
	evs, issues, ok, err := LoadApplicabilityCorrectionsStrict(dir)
	if err != nil || !ok || len(issues) != 0 {
		t.Fatalf("strict load: ok=%v issues=%+v err=%v", ok, issues, err)
	}
	got := map[string]bool{}
	for _, ev := range evs {
		got[ev.ID] = true
		if ev.Origin == settle.OriginImport {
			t.Fatalf("imported line survived strip: %s", ev.ID)
		}
	}
	if !got[keep.ID] || !got[newEvent.ID] {
		t.Fatalf("kept or concurrently appended line lost: %+v", got)
	}
}
