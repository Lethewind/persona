package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	exits "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// buildExitAuditFixture writes a synthetic state directory with two
// main-conversation entries and one user correction whose group no entry
// maps to.
func buildExitAuditFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"synth-garden", "synth-library"} {
		st.S.Entries[id] = synthImportMainEntry(id)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-06T10:00:00Z", Type: settle.ApplicabilityNotHere, Group: "synth-gone",
		Dimension: settle.CorrectionDimensionActor, Actor: settle.ActorMain, By: settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-said-gone", Day: "2026-12-06", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestExitAuditIsReadOnlyAndReports(t *testing.T) {
	dir := buildExitAuditFixture(t)
	before := snapshotTree(t, dir)
	rep, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	if after := snapshotTree(t, dir); after != before {
		t.Fatalf("the audit changed the state directory:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if rep.Today != "2026-12-07" || len(rep.Exits) < 2 || rep.Exits[0].Name != exitAuditPerTurn || rep.Exits[0].Room != memsrc.ResidentBytes {
		t.Fatalf("report head: %+v", rep)
	}
	instructions := false
	for _, x := range rep.Exits {
		if x.Name == exits.InstructionsPath && x.Room == exits.InstructionsMax {
			instructions = true
		}
		if x.Name == exits.NeverQuotePath {
			continue
		}
		// Every carried line is read, unchecked, or listed as resting on no entry.
		if x.Lines != x.Checked+len(x.Unchecked)+len(x.NoEntry) {
			t.Errorf("%s: lines %d != checked %d + unchecked %d + no entry %d", x.Name, x.Lines, x.Checked, len(x.Unchecked), len(x.NoEntry))
		}
	}
	if !instructions {
		t.Fatalf("the instructions file is not audited: %+v", rep.Exits)
	}
	if rep.PerTurn.List != memsrc.StandingProfileLegacy || rep.PerTurn.Room != memsrc.ResidentBytes || len(rep.NotSeen) == 0 || len(rep.Skipped) != 0 {
		t.Fatalf("per turn %+v not seen %v skipped %v", rep.PerTurn, rep.NotSeen, rep.Skipped)
	}
	if rep.Log.Events != 1 || len(rep.Log.MissingGroups) != 1 || len(rep.Regression.Unverifiable) != 1 || rep.Pass {
		t.Fatalf("log and regression: %+v %+v pass=%v", rep.Log, rep.Regression, rep.Pass)
	}
	if rep.LineStatsProvided {
		t.Fatal("line stats reported without input")
	}
	// The state file path reads the same as its directory.
	rep2, err := runExitAudit(exitAuditOpts{State: filepath.Join(dir, "state.json"), Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(rep)
	b, _ := json.Marshal(rep2)
	if string(a) != string(b) {
		t.Fatalf("file and directory differ:\n%s\n%s", a, b)
	}
}

func TestExitAuditListOption(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"legacy", ""},
		{" Legacy ", ""},
		{"core15", memsrc.StandingProfileCore15},
		{"CORE15", memsrc.StandingProfileCore15},
	} {
		got, err := exitAuditAllocMode(c.in)
		if err != nil || got != c.want {
			t.Errorf("%q: got %q, %v", c.in, got, err)
		}
	}
	if _, err := exitAuditAllocMode("top-ten"); err == nil {
		t.Fatal("an unknown list was accepted")
	}
	dir := buildExitAuditFixture(t)
	before := snapshotTree(t, dir)
	rep, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", List: memsrc.StandingProfileCore15})
	if err != nil {
		t.Fatal(err)
	}
	// core15 is compiled at its own total budget when none is given.
	if len(rep.Exits) < 1 || rep.Exits[0].Name != exitAuditPerTurn || rep.Exits[0].Room != memsrc.Core15TotalBudgetBytes ||
		rep.PerTurn.List != memsrc.StandingProfileCore15 || rep.PerTurn.Room != memsrc.Core15TotalBudgetBytes {
		t.Fatalf("core15 report: %+v %+v", rep.PerTurn, rep.Exits)
	}
	rep, err = runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", List: memsrc.StandingProfileCore15, ResidentBytes: 4096})
	if err != nil || rep.PerTurn.Room != 4096 {
		t.Fatalf("core15 at a given budget: %+v %v", rep, err)
	}
	// The legacy list's budget is the hub's and must be given; a negative
	// one is refused for either list.
	for _, o := range []exitAuditOpts{
		{State: dir, Today: "2026-12-07"},
		{State: dir, Today: "2026-12-07", List: memsrc.StandingProfileLegacy},
		{State: dir, Today: "2026-12-07", ResidentBytes: -1},
		{State: dir, Today: "2026-12-07", List: memsrc.StandingProfileCore15, ResidentBytes: -1},
	} {
		if _, err := runExitAudit(o); err == nil || !strings.Contains(err.Error(), "-resident-bytes") {
			t.Errorf("%+v: %v", o, err)
		}
	}
	if after := snapshotTree(t, dir); after != before {
		t.Fatal("the core15 audit changed the state directory")
	}
	if _, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", List: "top-ten"}); err == nil {
		t.Fatal("runExitAudit accepted an unknown list")
	}
}

func TestExitAuditCmdArguments(t *testing.T) {
	dir := buildExitAuditFixture(t)
	if err := exitAuditCmd(nil); err == nil || !strings.Contains(err.Error(), "-state") {
		t.Fatalf("missing -state: %v", err)
	}
	if err := exitAuditCmd([]string{"-state", dir, "-today", "2026-12-07", "stray"}); err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("stray argument: %v", err)
	}
	if err := exitAuditCmd([]string{"-state", dir, "-today", "2026-12-07"}); err == nil || !strings.Contains(err.Error(), "-resident-bytes") {
		t.Fatalf("missing -resident-bytes: %v", err)
	}
	// The fixture's correction has no entry to hold on: the audit fails.
	if err := exitAuditCmd([]string{"-state", dir, "-today", "2026-12-07", "-resident-bytes", "1400"}); !errors.Is(err, ErrExitAuditFailed) {
		t.Fatalf("failing audit: %v", err)
	}
}

func TestExitAuditLineStatsInput(t *testing.T) {
	dir := buildExitAuditFixture(t)
	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "line-stats.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ok := write(`{"Total":3,"Emitted":2,"OverBudgetDropped":1,"TailTrimmed":1,"TailDropped":0,"DroppedIDs":["synth-kitchen"]}`)
	rep, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes, LineStats: ok})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.LineStatsProvided || rep.LineStats.OverBudgetDropped != 1 || rep.LineStats.TailTrimmed != 1 || len(rep.LineStats.DroppedIDs) != 1 {
		t.Fatalf("line stats: %+v", rep.LineStats)
	}
	if slices.Contains(rep.NotSeen, exitAuditNotSeenLineStats) {
		t.Fatalf("counts passed, still listed as not seen: %v", rep.NotSeen)
	}
	rep, err = runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	if rep.LineStatsProvided || !slices.Contains(rep.NotSeen, exitAuditNotSeenLineStats) {
		t.Fatalf("no counts: provided %v, not seen %v", rep.LineStatsProvided, rep.NotSeen)
	}
	for _, bad := range []string{`{"Total":1,"Bogus":2}`, `{"Total":1} {"Total":2}`, `not json`, `null`, ` null `, `{"Total":1,"TailDropped":-1}`} {
		if _, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes, LineStats: write(bad)}); err == nil {
			t.Errorf("line stats %q accepted", bad)
		}
	}
}

func TestExitAuditKnownProjects(t *testing.T) {
	st := &store.State{Exits: &entry.Exits{Projects: []entry.KBProject{
		{ID: "kb-synth-1", Name: "Garden Beds", Aliases: []string{"beds", " "}},
		{ID: "kb-synth-2", Name: " Library Shelves "},
	}}}
	got := strings.Join(exitAuditKnownProjects(st), "|")
	if got != "kb-synth-1|Garden Beds|beds|kb-synth-2|Library Shelves" {
		t.Fatalf("known projects: %q", got)
	}
	if exitAuditKnownProjects(&store.State{}) != nil {
		t.Fatal("no exits state")
	}
}

// Whole lines left out over budget are listed as not seen only when the
// formatter's counts were not passed and the unified line switch was off.
func TestExitAuditNotSeenLineStats(t *testing.T) {
	const note = "over_budget_lines: whole lines left out over budget are not counted with the unified line switch off; pass -line-stats to report them"
	for _, c := range []struct {
		stats       *exitline.AuditStats
		unifiedLine bool
		want        bool
	}{
		{nil, false, true},
		{&exitline.AuditStats{OverBudgetDropped: 1}, false, false},
		{nil, true, false},
		{&exitline.AuditStats{}, true, false},
	} {
		got := exitAuditNotSeenFor(c.stats, c.unifiedLine)
		if slices.Contains(got, note) != c.want || len(got) != len(exitAuditNotSeen)+map[bool]int{true: 1}[c.want] {
			t.Errorf("stats %v unified %v: %v", c.stats != nil, c.unifiedLine, got)
		}
	}
}

func candidateLines(cands []memsrc.Candidate) []string {
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.ID+" | "+c.Text)
	}
	return out
}

// The audit's per-turn list reads the overview exits by the
// applicability_merge rule, as the hub does: on, the restricted-space
// guardrail stays a guardrail and the agent-only profile is left out. The
// list also carries the hard ledger guardrail from the ledger sidecar.
func TestExitAuditPerTurnApplicabilityMergeOffAndOn(t *testing.T) {
	dir := writeOfflineExitFixture(t)
	st, src := loadOfflineExitFixture(t, dir)

	setApplicabilityMerge(t, overview.ApplicabilityMergeOff)
	off := candidateLines(exitAuditCandidatesWithExtrasAndClaims(st, exitAuditExtrasWithClaims(st, src, offlineExitToday, "en", sharedClaimsInput{}, nil), offlineExitToday, memsrc.ResidentBytes, "", sharedClaimsInput{}))
	wantOff := []string{
		"lg-synth-frost | [界]Frost on the garden leaves is weather, not pests.",
		"ov:guardrail:synthgh | [界]Do not mistake dormant greenhouse cuttings for dead twigs.",
		"ov:profile:synthlib | [画]Library shelves on the north wall are sorted by spine colour.",
		"ov:pattern:synthkitchen | [原]Check the kitchen thermometer before proofing the dough.",
	}
	if !slices.Equal(off, wantOff) {
		t.Fatalf("merge off:\ngot  %q\nwant %q", off, wantOff)
	}
	rep, err := runExitAudit(exitAuditOpts{State: dir, Today: offlineExitToday, ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Exits[0].Lines != 4 || rep.Exits[0].Checked != 3 || !slices.Equal(rep.Exits[0].Unchecked, []string{"lg-synth-frost"}) {
		t.Fatalf("merge off, per turn: %+v", rep.Exits[0])
	}

	setApplicabilityMerge(t, overview.ApplicabilityMergeOn)
	on := candidateLines(exitAuditCandidatesWithExtrasAndClaims(st, exitAuditExtrasWithClaims(st, src, offlineExitToday, "en", sharedClaimsInput{}, nil), offlineExitToday, memsrc.ResidentBytes, "", sharedClaimsInput{}))
	wantOn := []string{
		"lg-synth-frost | [界]Frost on the garden leaves is weather, not pests.",
		"ov:guardrail:synthgh | [界]Do not mistake dormant greenhouse cuttings for dead twigs.",
		"ov:pattern:synthkitchen | [原]Check the kitchen thermometer before proofing the dough.",
	}
	if !slices.Equal(on, wantOn) {
		t.Fatalf("merge on:\ngot  %q\nwant %q", on, wantOn)
	}
	rep, err = runExitAudit(exitAuditOpts{State: dir, Today: offlineExitToday, ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Exits[0].Lines != 3 || rep.Exits[0].Checked != 2 || !slices.Equal(rep.Exits[0].Unchecked, []string{"lg-synth-frost"}) {
		t.Fatalf("merge on, per turn: %+v", rep.Exits[0])
	}
}

// TestExitAuditWireApplicabilitySharedBoundaryAndHardCheck verifies that
// exit-audit recomputes wire applicability through the shared memsrc wire
// boundary (reusing offline exit sources and correction logs), surfaces
// omission/degradation/violation counts without entry text, and fails the
// wire_fold_violation hard check when fold violations are non-zero.
func TestExitAuditWireApplicabilitySharedBoundaryAndHardCheck(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	eOver := synthImportMainEntry("synth-garden")
	eOver.Origin = entry.SelfReport
	eOver.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
	eOver.Text = "Water the sunlit terracotta herbs before breakfast."
	st.S.Entries[eOver.ID] = eOver
	st.S.Entries["synth-library"] = synthImportMainEntry("synth-library")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	// Clean run: WireAudit populated via shared wire boundary with zero violations.
	repClean, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	if repClean.WireAudit == nil || repClean.WireAudit.Evaluated < 2 || repClean.WireAudit.TotalViolations() != 0 {
		t.Fatalf("clean wire audit = %+v, want Evaluated>=2 Violations=0", repClean.WireAudit)
	}

	// Append 33 user-grade place exclusions for synth-garden: shared wire boundary
	// counts user_exclusions_over_32 + NoSendIDs (zero entry text) WITHOUT failing
	// the wire_fold_violation hard check (33 user exclusions is a valid user state,
	// not a fold self-check violation).
	var evs []settle.ApplicabilityLogEvent
	for i := 0; i < 33; i++ {
		evs = append(evs, settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "synth-garden",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: fmt.Sprintf("plot-%02d", i)},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/synth-said-%02d", i), Day: "2026-12-06", N: 1},
		}))
	}
	if _, _, err := store.AppendApplicabilityCorrections(dir, evs); err != nil {
		t.Fatal(err)
	}

	before := snapshotTree(t, dir)
	repOver32, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	if after := snapshotTree(t, dir); after != before {
		t.Fatal("wire audit modified state directory")
	}
	if repOver32.WireAudit == nil {
		t.Fatal("expected WireAudit on report")
	}
	if repOver32.WireAudit.NoSend < 1 || repOver32.WireAudit.UserExclusionsOver32 != 1 ||
		repOver32.WireAudit.NoSendReasons[settle.FoldNoSendUserExclusionsOver32] != 1 ||
		repOver32.WireAudit.TotalViolations() != 0 ||
		!slices.Contains(repOver32.WireAudit.NoSendIDs, "synth-garden") ||
		!slices.Contains(repOver32.WireAudit.UserExclusionsOver32IDs, "synth-garden") {
		t.Fatalf("unexpected WireAudit counts for 33 user exclusions: %+v", repOver32.WireAudit)
	}
	wireJSON, _ := json.Marshal(repOver32.WireAudit)
	if strings.Contains(string(wireJSON), "terracotta herbs") {
		t.Fatalf("WireAudit JSON must never carry entry text: %s", string(wireJSON))
	}
	for _, f := range repOver32.Failures {
		if f.Check == exitaudit.CheckWireFoldViolation {
			t.Fatalf("33 user exclusions must NOT fail %s: %+v", exitaudit.CheckWireFoldViolation, repOver32.Failures)
		}
	}
}

// TestExitAuditWireHubCapsAssumptionFlag verifies -wire-hub-caps parsing,
// reporting of wire_assumptions in the audit JSON, and switching HubReincluded
// behavior (triggering exclusion_not_expressible omission when reincluded is absent).
func TestExitAuditWireHubCapsAssumptionFlag(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := synthImportMainEntry("synth-garden")
	e.Origin = entry.SelfReport
	e.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
	e.Text = "Water the sunlit terracotta herbs before breakfast."
	st.S.Entries[e.ID] = e
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha"}}}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	evs := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-05T10:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "synth-garden",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Space: "botanical"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-excl", Day: "2026-12-05", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:00:00Z",
			Type:      settle.ApplicabilityHereToo,
			Group:     "synth-garden",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Space: "botanical", Project: "orchard-alpha"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-reinc", Day: "2026-12-06", N: 1},
		}),
	}
	if _, _, err := store.AppendApplicabilityCorrections(dir, evs); err != nil {
		t.Fatal(err)
	}

	// 1. Default assumes both capabilities (HubReincluded=true): entry attaches.
	repBoth, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	if !repBoth.Pass || repBoth.WireAssumptions == nil || !repBoth.WireAssumptions.HubReincluded ||
		repBoth.WireAssumptions.Status != exitaudit.WireStatusEvaluated || repBoth.WireAssumptions.Reason != "" ||
		!slices.Equal(repBoth.WireAssumptions.HubCapabilities, []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}) {
		t.Fatalf("default WireAssumptions = %+v (pass=%v), want status=evaluated + both caps + HubReincluded=true", repBoth.WireAssumptions, repBoth.Pass)
	}
	if repBoth.WireAudit == nil || repBoth.WireAudit.NoSend != 0 || repBoth.WireAudit.Attached != 1 {
		t.Fatalf("both caps WireAudit = %+v, want Attached=1 NoSend=0", repBoth.WireAudit)
	}

	// 2. memory_applicability ONLY (HubReincluded=false): exclusion_not_expressible omits whole entry.
	repAppOnly, err := runExitAudit(exitAuditOpts{
		State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes,
		WireHubCaps: wire.HubCapabilityMemoryApplicability,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !repAppOnly.Pass || repAppOnly.WireAssumptions == nil || repAppOnly.WireAssumptions.HubReincluded ||
		repAppOnly.WireAssumptions.Status != exitaudit.WireStatusEvaluated || repAppOnly.WireAssumptions.Reason != "" ||
		!slices.Equal(repAppOnly.WireAssumptions.HubCapabilities, []string{wire.HubCapabilityMemoryApplicability}) {
		t.Fatalf("app-only WireAssumptions = %+v (pass=%v)", repAppOnly.WireAssumptions, repAppOnly.Pass)
	}
	if repAppOnly.WireAudit == nil || repAppOnly.WireAudit.NoSend != 1 ||
		repAppOnly.WireAudit.NoSendReasons[memsrc.WireNoSendExclusionNotExpressible] != 1 {
		t.Fatalf("app-only WireAudit = %+v, want NoSend=1 exclusion_not_expressible=1", repAppOnly.WireAudit)
	}

	// 3. none: explicitly marks wire evaluation as skipped AND exits non-zero
	// (wire_not_evaluated) so exit-code-only checks never mistake skipped for passed.
	repNone, err := runExitAudit(exitAuditOpts{
		State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes,
		WireHubCaps: "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	if repNone.Pass {
		t.Fatalf("none WireHubCaps must fail Pass (wire_not_evaluated), got %+v", repNone)
	}
	if len(repNone.Failures) != 1 || repNone.Failures[0] != (exitaudit.Failure{Check: exitaudit.CheckWireNotEvaluated, Count: 1}) {
		t.Fatalf("none Failures = %+v, want single %s=1", repNone.Failures, exitaudit.CheckWireNotEvaluated)
	}
	if repNone.WireAssumptions == nil || repNone.WireAssumptions.HubReincluded || len(repNone.WireAssumptions.HubCapabilities) != 0 ||
		repNone.WireAssumptions.Status != exitaudit.WireStatusSkipped ||
		repNone.WireAssumptions.Reason != "hub lacks memory_applicability capability" {
		t.Fatalf("none WireAssumptions = %+v, want empty caps + status=skipped + reason", repNone.WireAssumptions)
	}
	if repNone.WireAudit != nil {
		t.Fatalf("none WireAudit must be nil, got %+v", repNone.WireAudit)
	}
	if repNone.WireAssumptions.PlacesCacheStatus != "" || repNone.WireAssumptions.PlacesCacheReason != "" {
		t.Fatalf("none WireAssumptions must leave places_cache fields empty, got %+v", repNone.WireAssumptions)
	}
	rawNone, err := json.Marshal(repNone)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawNone), `"status":"skipped"`) || strings.Contains(string(rawNone), `"wire_applicability"`) || strings.Contains(string(rawNone), `"places_cache`) {
		t.Fatalf("none report JSON must mark wire status=skipped and omit wire_applicability and places_cache fields: %s", string(rawNone))
	}
	if cmdNoneErr := exitAuditCmd([]string{"-state", dir, "-today", "2026-12-07", "-resident-bytes", fmt.Sprintf("%d", memsrc.ResidentBytes), "-wire-hub-caps", "none"}); !errors.Is(cmdNoneErr, ErrExitAuditFailed) {
		t.Fatalf("exitAuditCmd -wire-hub-caps none = %v, want ErrExitAuditFailed", cmdNoneErr)
	}
	// Verify CLI and direct ResolveWireEvaluation agree identically on skipped outcome.
	directSkipAssump, directSkipAudit, directSkipNotEv := exitaudit.ResolveWireEvaluation([]string{}, nil, nil)
	if !directSkipNotEv || directSkipAudit != nil ||
		directSkipAssump.Status != repNone.WireAssumptions.Status ||
		directSkipAssump.Reason != repNone.WireAssumptions.Reason {
		t.Fatalf("CLI/ResolveWireEvaluation mismatch on skipped: cli=%+v direct=%+v", repNone.WireAssumptions, directSkipAssump)
	}

	// 4. Unknown capability token fails loudly.
	if _, err := runExitAudit(exitAuditOpts{
		State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes,
		WireHubCaps: "bogus_cap",
	}); err == nil || !strings.Contains(err.Error(), "-wire-hub-caps") {
		t.Fatalf("expected -wire-hub-caps error for unknown cap, got %v", err)
	}

	// 5. HubPageWith error during wire evaluation must fail the audit non-zero via
	// wire_not_evaluated and record status="error" + reason (distinct from skipped
	// and from evaluated 0 violations), agreeing identically with ResolveWireEvaluation.
	origHubPage := exitAuditWireHubPage
	t.Cleanup(func() { exitAuditWireHubPage = origHubPage })
	injectedErr := errors.New("simulated hub page read failure")
	exitAuditWireHubPage = func(_ *store.State, _ []memsrc.Extra, _ memsrc.Params) (memsrc.Result, memsrc.Counts, error) {
		return memsrc.Result{}, memsrc.Counts{}, injectedErr
	}
	repErr, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	if repErr.Pass {
		t.Fatalf("expected Pass=false when wire HubPageWith fails, got %+v", repErr)
	}
	if repErr.WireAudit != nil {
		t.Fatalf("expected nil WireAudit when HubPageWith fails, got %+v", repErr.WireAudit)
	}
	if repErr.WireAssumptions == nil || repErr.WireAssumptions.Status != exitaudit.WireStatusError ||
		repErr.WireAssumptions.Reason != "simulated hub page read failure" {
		t.Fatalf("error WireAssumptions = %+v, want status=error + reason", repErr.WireAssumptions)
	}
	if len(repErr.Failures) != 1 || repErr.Failures[0] != (exitaudit.Failure{Check: exitaudit.CheckWireNotEvaluated, Count: 1}) {
		t.Fatalf("error Failures = %+v, want single %s=1", repErr.Failures, exitaudit.CheckWireNotEvaluated)
	}
	directErrAssump, directErrAudit, directErrNotEv := exitaudit.ResolveWireEvaluation(
		[]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}, nil, injectedErr,
	)
	if !directErrNotEv || directErrAudit != nil ||
		directErrAssump.Status != repErr.WireAssumptions.Status ||
		directErrAssump.Reason != repErr.WireAssumptions.Reason {
		t.Fatalf("CLI/ResolveWireEvaluation mismatch on error: cli=%+v direct=%+v", repErr.WireAssumptions, directErrAssump)
	}
	cmdErr := exitAuditCmd([]string{"-state", dir, "-today", "2026-12-07", "-resident-bytes", fmt.Sprintf("%d", memsrc.ResidentBytes)})
	if !errors.Is(cmdErr, ErrExitAuditFailed) {
		t.Fatalf("exitAuditCmd when wire evaluation fails = %v, want ErrExitAuditFailed", cmdErr)
	}
}

// TestExitAuditWireAlignmentCategoriesAndGradeSeparation verifies end-to-end
// offline exit-audit reporting of aligned_exact, aligned_coarsened,
// aligned_degraded, and aligned_no_send (ID only, never entry text), plus
// user-grade vs reading-grade unaligned exclusion separation through the shared
// memsrc.HubPageWith wire boundary.
func TestExitAuditWireAlignmentCategoriesAndGradeSeparation(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "orchard-alpha", Name: "Orchard Alpha", Aliases: []string{"North Orchard"}},
		},
	}

	makeScoped := func(id, text, proj string) *entry.Entry {
		e := synthImportMainEntry(id)
		e.Text = text
		e.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: proj}}
		e.Evidence = []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agents/node-north/sess-" + id, Day: "2026-12-05",
			Workspace: proj, Space: "botanical",
		}}
		return e
	}
	makeGlobal := func(id, text string) *entry.Entry {
		e := synthImportMainEntry(id)
		e.Origin = entry.SelfReport
		e.Text = text
		e.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
		return e
	}

	// 1. Exact project alignment ("orchard-alpha" -> "orchard-alpha").
	st.S.Entries["synth-exact"] = makeScoped("synth-exact", "Inspect cedar cold-frame hinges before winter.", "orchard-alpha")
	// 2. Coarsened project alias alignment ("North Orchard" -> "orchard-alpha").
	st.S.Entries["synth-coarse"] = makeScoped("synth-coarse", "Clean copper watering roses after each bloom.", "North Orchard")
	// 3. Unaligned limited project with no user exclusions -> aligned_degraded (unaligned_project).
	st.S.Entries["synth-unaligned-pos"] = makeScoped("synth-unaligned-pos", "Label heirloom squash seed tins every autumn.", "unmapped-shed")
	// 4. Unaligned USER-GRADE exclusion -> aligned_no_send (unaligned_user_exclusion, ID only, no text).
	st.S.Entries["synth-user-excl"] = makeGlobal("synth-user-excl", "Store potted lilac cuttings in damp cedar moss.")
	// 5. Unaligned READING-GRADE exclusion -> aligned_degraded (unaligned_reading_exclusion_dropped, NOT NoSend).
	st.S.Entries["synth-read-excl"] = makeGlobal("synth-read-excl", "Stack terracotta pots beside the south trellis.")
	// 6. User-grade exclusion targeting unresolved external coding-agent session -> aligned_no_send + aligned_unaligned_agent_sessions=1.
	st.S.Entries["synth-agent-excl"] = makeGlobal("synth-agent-excl", "Flush rainwater cistern screen after storms.")
	// 7. User-grade exclusion targeting segmented conversation remapped to logical root -> aligned_coarsened (logical_root=1), allowed to send.
	st.S.Entries["synth-logical-root"] = makeGlobal("synth-logical-root", "Turn winter leaf mold piles every third Sunday.")

	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	sidecar := &wirePlacesSidecar{
		Version:   wirePlacesCacheVersion,
		UpdatedAt: "2026-12-07T10:00:00Z",
		Sessions: map[string]memsrc.WireSessionPlace{
			"conv-seg-01":   {Found: true, LogicalID: "conv-root-01", Space: "botanical"},
			"coding-sess-1": {Found: false},
		},
	}
	if err := saveWirePlacesSidecar(dir, sidecar); err != nil {
		t.Fatal(err)
	}

	evs := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "synth-user-excl",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "unmapped-barn"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u-excl", Day: "2026-12-06", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "synth-read-excl",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "unmapped-barn"},
			By:        settle.ApplicabilityByReading,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Source: entry.SrcAssistant, Ref: "draft/synth-r-excl", Day: "2026-12-06", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "synth-agent-excl",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Task: "agents/node-north/coding-sess-1"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u-agent", Day: "2026-12-06", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "synth-logical-root",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Task: "chats/persona-conv-seg-01"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u-root", Day: "2026-12-06", N: 1},
		}),
	}
	if _, _, err := store.AppendApplicabilityCorrections(dir, evs); err != nil {
		t.Fatal(err)
	}

	rep, err := runExitAudit(exitAuditOpts{State: dir, Today: "2026-12-07", ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	if rep.WireAssumptions == nil || rep.WireAssumptions.Status != exitaudit.WireStatusEvaluated {
		t.Fatalf("WireAssumptions = %+v, want status=evaluated", rep.WireAssumptions)
	}
	wa := rep.WireAudit
	if wa == nil {
		t.Fatal("expected WireAudit on report")
	}
	if wa.Evaluated != 7 || wa.Attached != 5 || wa.NoSend != 2 || wa.TotalViolations() != 0 {
		t.Fatalf("WireAudit totals = %+v, want Evaluated=7 Attached=5 NoSend=2 Violations=0", wa)
	}
	if wa.AlignedExact != 1 || wa.AlignedCoarsened != 2 || wa.AlignedDegraded != 2 || wa.AlignedNoSend != 2 {
		t.Fatalf("WireAudit alignment counts = %+v, want exact=1 coarsened=2 degraded=2 no_send=2", wa)
	}
	if wa.AlignedCoarsenedReasons[memsrc.WireCoarsenLogicalRoot] != 1 || wa.AlignedCoarsenedReasons[memsrc.WireCoarsenProjectSlug] != 1 {
		t.Fatalf("AlignedCoarsenedReasons = %+v, want logical_root=1 project_slug=1", wa.AlignedCoarsenedReasons)
	}
	if wa.AlignedUnalignedAgents != 1 {
		t.Fatalf("AlignedUnalignedAgents = %d, want 1", wa.AlignedUnalignedAgents)
	}
	if !slices.Contains(wa.AlignedNoSendIDs, "synth-user-excl") || !slices.Contains(wa.AlignedNoSendIDs, "synth-agent-excl") ||
		len(wa.AlignedNoSendIDs) != 2 ||
		wa.NoSendReasons[memsrc.WireNoSendUnalignedUserExclusion] != 2 ||
		wa.DegradedReasons[memsrc.WireDegradeUnalignedProject] != 1 ||
		wa.DegradedReasons[memsrc.WireDegradeUnalignedReadingExclusionDropped] != 1 {
		t.Fatalf("WireAudit reasons/IDs = %+v", wa)
	}
	rawWire, err := json.Marshal(wa)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawWire), `"aligned_unaligned_agent_sessions":1`) ||
		!strings.Contains(string(rawWire), `"logical_root":1`) ||
		!strings.Contains(string(rawWire), `"project_slug":1`) {
		t.Fatalf("WireAudit JSON missing new alignment breakdown fields: %s", string(rawWire))
	}
	if strings.Contains(string(rawWire), "lilac cuttings") || strings.Contains(string(rawWire), "cistern screen") {
		t.Fatalf("WireAudit JSON must never carry entry text: %s", string(rawWire))
	}
	for _, f := range rep.Failures {
		if f.Check == exitaudit.CheckWireFoldViolation || f.Check == exitaudit.CheckWireNotEvaluated {
			t.Fatalf("alignment omissions must NOT fail wire hard checks: %+v", rep.Failures)
		}
	}
}

func TestExitAuditCarrierColdBackingFrontierDoesNotExpandUnrelated(t *testing.T) {
	const day = "2026-12-07"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	coldClass := func(id, text string, members ...string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Class, Kind: entry.KindRule,
			Status: entry.Dormant, Origin: entry.Behavior, Text: text,
			First: "2026-09-01", Last: "2026-09-10", Count: 2,
			Members: members,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/synth-" + id, Day: "2026-09-10",
				Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			}},
		}
	}
	stH.Lock()
	stH.S.ActiveDays = []string{"2026-09-01", "2026-09-10", day}
	// Carrier backing hierarchy (all cold): cls -> m1 -> m2.
	stH.S.Entries["synth-cold-carrier-cls"] = coldClass("synth-cold-carrier-cls", "Verify greenhouse valve pressure before opening.", "synth-cold-carrier-m1")
	stH.S.Entries["synth-cold-carrier-m1"] = coldClass("synth-cold-carrier-m1", "Check valve gauge level one.", "synth-cold-carrier-m2")
	stH.S.Entries["synth-cold-carrier-m2"] = coldClass("synth-cold-carrier-m2", "Check valve gauge leaf.")
	// Unrelated 4-level hierarchy: hot-0 -> cold-1 -> cold-2 -> cold-3 (depth 3).
	stH.S.Entries["synth-hot-unrel-0"] = &entry.Entry{
		ID: "synth-hot-unrel-0", Facet: entry.Interaction, Grain: entry.Class, Kind: entry.KindRule,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Keep library tables clear.",
		First: "2026-11-01", Last: day, Count: 2,
		Members: []string{"synth-cold-unrel-1"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-unrel-0", Day: day,
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		}},
	}
	stH.S.Entries["synth-cold-unrel-1"] = coldClass("synth-cold-unrel-1", "Unrelated cold level 1.", "synth-cold-unrel-2")
	stH.S.Entries["synth-cold-unrel-2"] = coldClass("synth-cold-unrel-2", "Unrelated cold level 2.", "synth-cold-unrel-3")
	stH.S.Entries["synth-cold-unrel-3"] = coldClass("synth-cold-unrel-3", "Unrelated cold level 3.")
	if err := stH.Retier(day); err != nil {
		stH.Unlock()
		t.Fatalf("Retier: %v", err)
	}
	stH.Unlock()

	ls := ledger.NewState()
	ls.Rules["lr-cold-1"] = &ledger.LedgerRule{
		ID: "lr-cold-1", Kind: ledger.KindRule, Scope: "global",
		Text: "Verify greenhouse valve pressure before opening.", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, EvidenceIDs: []string{"synth-cold-carrier-cls"}, EvidenceCount: 2,
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	stRe, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stRe.S.Entries["synth-cold-carrier-cls"] != nil || stRe.S.Entries["synth-cold-unrel-3"] != nil {
		t.Fatalf("expected cold entries to be absent from hot Entries map")
	}
	if stRe.S.ColdEntryByID("synth-cold-carrier-cls") == nil || stRe.S.ColdEntryByID("synth-cold-unrel-3") == nil {
		t.Fatalf("expected cold entries to be resolvable from coldStore")
	}

	src, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	carrierGroups := exitAuditCarrierGroups(stRe.S, src)
	if !slices.Equal(carrierGroups["lr-cold-1"], []string{"synth-cold-carrier-cls"}) {
		t.Fatalf("carrierGroups = %+v, want lr-cold-1 -> [synth-cold-carrier-cls]", carrierGroups)
	}

	carrierEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-06T10:00:00Z", Type: settle.ApplicabilityNotHere, Group: "lr-cold-1",
		Dimension: settle.CorrectionDimensionActor, Actor: settle.ActorMain, By: settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-cold-u1", Day: "2026-12-06"},
	})
	unrelEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-06T10:01:00Z", Type: settle.ApplicabilityNotHere, Group: "synth-hot-unrel-0",
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-unrel-u1", Day: "2026-12-06"},
	})

	// Run 1: carrier event present triggers cold loading for lr-cold-1.
	logWith := []settle.ApplicabilityLogEvent{carrierEv, unrelEv}
	entriesWith := exitAuditEntries(stRe.S, nil, nil, logWith)
	exitAuditLoadCarrierColdEntries(stRe.S, entriesWith, carrierGroups, logWith)
	for _, wantID := range []string{"synth-cold-carrier-cls", "synth-cold-carrier-m1", "synth-cold-carrier-m2"} {
		if entriesWith[wantID] == nil {
			t.Fatalf("carrier cold backing/member %s was not loaded", wantID)
		}
	}
	if entriesWith["synth-cold-unrel-1"] == nil || entriesWith["synth-cold-unrel-2"] == nil {
		t.Fatalf("expected exitAuditEntries to load unrelated depth-1 and depth-2 members")
	}
	if entriesWith["synth-cold-unrel-3"] != nil {
		t.Fatalf("unrelated depth-3 cold member synth-cold-unrel-3 must not be expanded by carrier cold loader")
	}

	// Run 2: without carrier event; unrelated audit output must match Run 1.
	logWithout := []settle.ApplicabilityLogEvent{unrelEv}
	entriesWithout := exitAuditEntries(stRe.S, nil, nil, logWithout)
	exitAuditLoadCarrierColdEntries(stRe.S, entriesWithout, carrierGroups, logWithout)

	unrelExit := exitaudit.Exit{
		Name:  exitAuditPerTurn,
		Facts: settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: day},
		Lines: []exitaudit.Line{{ID: "synth-cold-unrel-2", Text: "Unrelated cold level 2.", Entries: []string{"synth-cold-unrel-2"}}},
	}
	repWithCarrier := exitaudit.Run(exitaudit.Input{
		Today:         day,
		ClaimsRead:    exitline.ClaimsReadOn,
		Exits:         []exitaudit.Exit{unrelExit},
		Entries:       entriesWith,
		CarrierGroups: carrierGroups,
		Log:           logWith,
	})
	if len(repWithCarrier.Log.MissingGroups) != 0 || len(repWithCarrier.Regression.Unverifiable) != 0 {
		t.Fatalf("cold-backed carrier must be recognized and verifiable: missing=%+v unverifiable=%+v",
			repWithCarrier.Log.MissingGroups, repWithCarrier.Regression.Unverifiable)
	}
	repUnrelOnlyWith := exitaudit.Run(exitaudit.Input{
		Today:      day,
		ClaimsRead: exitline.ClaimsReadOn,
		Exits:      []exitaudit.Exit{unrelExit},
		Entries:    entriesWith,
		Log:        logWithout,
	})
	repUnrelOnlyWithout := exitaudit.Run(exitaudit.Input{
		Today:      day,
		ClaimsRead: exitline.ClaimsReadOn,
		Exits:      []exitaudit.Exit{unrelExit},
		Entries:    entriesWithout,
		Log:        logWithout,
	})
	rawA, err := json.Marshal(repUnrelOnlyWith)
	if err != nil {
		t.Fatal(err)
	}
	rawB, err := json.Marshal(repUnrelOnlyWithout)
	if err != nil {
		t.Fatal(err)
	}
	if string(rawA) != string(rawB) {
		t.Fatalf("unrelated group audit output changed when carrier cold entries loaded:\nwith:    %s\nwithout: %s", rawA, rawB)
	}
}

func TestExitAuditZeroCarrierEventsByteIdenticalWithSidecars(t *testing.T) {
	const today = "2026-12-07"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stH.S.Entries["synth-garden"] = synthImportMainEntry("synth-garden")
	stH.S.Entries["synth-ledger-ev"] = synthImportMainEntry("synth-ledger-ev")
	stH.S.Entries["synth-ov-ev"] = synthImportMainEntry("synth-ov-ev")
	stH.S.ActiveDays = []string{today}
	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-1122334455"] = &ledger.LedgerRule{
		ID: "lr-1122334455", Kind: ledger.KindRule, Scope: "global",
		Text: "Always run valve dry-run checks before opening the greenhouse line.", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, EvidenceIDs: []string{"synth-ledger-ev"}, EvidenceCount: 2,
	}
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
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Only a regular entry event in the log (zero carrier events).
	entryEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-06T10:00:00Z", Type: settle.ApplicabilityNotHere, Group: "synth-garden",
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u1", Day: "2026-12-06"},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{entryEv}); err != nil {
		t.Fatal(err)
	}

	// CLI runExitAudit must succeed without emitting imported_whole_system_exclusions.
	cliRep, err := runExitAudit(exitAuditOpts{State: dir, ClaimsRead: curate.ClaimsReadOn, Today: today, ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatal(err)
	}
	cliJSON, err := json.Marshal(cliRep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cliJSON), `"imported_whole_system_exclusions"`) {
		t.Fatalf("zero imported_whole_system_exclusions must be omitted from CLI exit-audit JSON: %s", cliJSON)
	}

	// Compare exitaudit.Run with populated CarrierGroups vs nil CarrierGroups on the exact CLI inputs.
	st, err := readState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	claimsIn := buildSharedClaimsInput(st, dir, curate.ClaimsReadOn, nil, nil, true)
	extras := exitAuditExtrasWithClaims(st, src, today, "zh-Hans", claimsIn, nil)
	cands := exitAuditCandidatesWithExtrasAndClaims(st, extras, today, memsrc.ResidentBytes, "", claimsIn)
	files, _, err := exitAuditFilesWithClaims(st, today, "zh-Hans", claimsIn)
	if err != nil {
		t.Fatal(err)
	}
	entries := exitAuditEntries(st, cands, files, claimsIn.Corrections)
	carrierGroups := exitAuditCarrierGroups(st, src)
	if len(carrierGroups) != 2 {
		t.Fatalf("carrierGroups = %+v, want 2 active carriers from sidecars", carrierGroups)
	}
	facts := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: today}
	perTurn := exitaudit.Exit{Name: exitAuditPerTurn, Facts: facts, Room: memsrc.ResidentBytes, Lines: exitAuditLinesWithSources(cands, entries, src)}
	baseIn := exitaudit.Input{
		Today:      today,
		ClaimsRead: curate.ClaimsReadOn,
		Exits:      append([]exitaudit.Exit{perTurn}, files...),
		Entries:    entries,
		Base:       claimsIn.Base,
		Log:        claimsIn.Corrections,
		LogIssues:  claimsIn.CorrectionsIssues,
	}
	withIn := baseIn
	withIn.CarrierGroups = carrierGroups
	rawWith, err := json.Marshal(exitaudit.Run(withIn))
	if err != nil {
		t.Fatal(err)
	}
	rawNil, err := json.Marshal(exitaudit.Run(baseIn))
	if err != nil {
		t.Fatal(err)
	}
	if string(rawWith) != string(rawNil) {
		t.Fatalf("zero-carrier audit JSON diverged between populated and nil CarrierGroups:\nwith: %s\nnil:  %s", rawWith, rawNil)
	}
}

func TestExitAuditProbeYieldedRecallSummaryIsTextFree(t *testing.T) {
	// The yielded-recall probe this exit audit runs classifies entries with regexps, which the race detector slows
	// many times over (about 280 s against 16 s); scripts/ci.sh's limits step runs it without -race instead.
	if raceEnabled {
		t.Skip("race detector on: checked by scripts/ci.sh's limits step without -race")
	}
	memsrc.ClearPagePoolCache()
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stH.S.ActiveDays = []string{"2026-12-08", "2026-12-09"}
	stH.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "project-orchard", Name: "Orchard"},
			{ID: "project-shed", Name: "Shed"},
		},
	}

	const secretBodySentinel = "SYNTHETIC_BODY_SENTINEL_NEVER_IN_PROBE"
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	shedCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-shed", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	orchardCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-orchard", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	pad := strings.Repeat("botanical-specimen-catalog ", 15)

	// 65 Tier-3 evidence_here contracts (~450 B each -> ~29.2 KB).
	for i := 0; i < 65; i++ {
		id := fmt.Sprintf("synth-probe-t3-%02d", i)
		text := fmt.Sprintf("Main greenhouse log rule %02d for kiln schedule: %s", i, pad)
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-11-01", Last: "2026-12-08",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-08",
				SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildRootApplicabilityClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			mainCoord, "2026-12-08",
		)
		stH.S.Entries[id] = e
	}

	// 15 Tier-2 no_evidence_here contracts (~480 B each -> ~7.2 KB; overflows 32768 B so Tier-2 yields).
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("synth-probe-t2-%02d", i)
		text := fmt.Sprintf("Shed drying bench note %02d %s: %s", i, secretBodySentinel, pad)
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-11-01", Last: "2026-12-08",
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-08",
				Workspace: "project-shed", SessionClass: entry.SessionCodingAgent, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildRootApplicabilityClaims(t, e,
			entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			shedCoord, "2026-12-08",
		)
		stH.S.Entries[id] = e
	}

	// 12 Tier-1 primarily_elsewhere contracts (project-orchard, ~480 B each -> all 12 yield).
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("synth-probe-t1-%02d", i)
		text := fmt.Sprintf("Orchard trellis pruning rule %02d for project-orchard %s: %s", i, secretBodySentinel, pad)
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-11-01", Last: "2026-12-08",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-orchard"}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-08",
				Workspace: "project-orchard", SessionClass: entry.SessionCodingAgent, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildRootApplicabilityClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-orchard"}}, Ss: entry.ClaimStated, D: true},
			orchardCoord, "2026-12-08",
		)
		stH.S.Entries[id] = e
	}

	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	rep, probe, err := runExitAuditWithProbe(exitAuditOpts{
		State:              dir,
		Today:              "2026-12-09",
		Lang:               "en",
		List:               memsrc.StandingProfileApplicability,
		ResidentBytes:      memsrc.ApplicabilityMaxResidentBytes,
		ClaimsRead:         curate.ClaimsReadOn,
		ProbeYieldedRecall: true,
	})
	if err != nil {
		t.Fatalf("runExitAuditWithProbe: %v", err)
	}
	if !rep.Pass {
		t.Fatalf("audit failed unexpectedly: failures=%+v", rep.Failures)
	}
	ys := rep.PerTurn.YieldedByTier
	if ys == nil {
		t.Fatal("yielded_by_tier must be populated")
	}
	tier1IDs := ys.YieldedIDsByTier[memsrc.YieldTierPrimarilyElsewhere]
	tier2IDs := ys.YieldedIDsByTier[memsrc.YieldTierNoEvidenceHere]
	if len(tier1IDs) != 12 || len(tier2IDs) == 0 {
		t.Fatalf("expected both tier-1 (12) and tier-2 (>0) yielded IDs, got tier1=%d tier2=%d (stats=%+v)", len(tier1IDs), len(tier2IDs), ys)
	}
	if ys.HardYielded != 0 || ys.UsedBytes <= memsrc.MaxResidentBytes || ys.UsedBytes > memsrc.ApplicabilityMaxResidentBytes {
		t.Fatalf("unexpected yield stats totals: %+v", ys)
	}
	if probe == nil {
		t.Fatal("expected non-nil yielded recall probe")
	}
	wantProbed := len(tier1IDs) + len(tier2IDs)
	if probe.Probed != wantProbed || probe.Hit != wantProbed || len(probe.MissedIDs) != 0 {
		t.Fatalf("probe = %+v, want probed=%d hit=%d missed=[]", probe, wantProbed, wantProbed)
	}
	probeJSON, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(probeJSON), secretBodySentinel) {
		t.Fatalf("probe JSON leaked entry body text: %s", probeJSON)
	}

	// Verify CLI -probe-yielded-recall flag serializes yielded_recall_probe with {probed, hit, missed_ids} and zero body text.
	origStdout := os.Stdout
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = wPipe
	cmdErr := exitAuditCmd([]string{
		"-state", dir,
		"-today", "2026-12-09",
		"-lang", "en",
		"-list", memsrc.StandingProfileApplicability,
		"-resident-bytes", "32768",
		"-claims-read", curate.ClaimsReadOn,
		"-probe-yielded-recall",
	})
	_ = wPipe.Close()
	os.Stdout = origStdout
	cliOut, readErr := io.ReadAll(rPipe)
	_ = rPipe.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if cmdErr != nil {
		t.Fatalf("exitAuditCmd(-probe-yielded-recall): %v", cmdErr)
	}
	var decoded struct {
		YieldedRecallProbe *yieldedRecallProbe `json:"yielded_recall_probe"`
	}
	if err := json.Unmarshal(cliOut, &decoded); err != nil {
		t.Fatalf("unmarshal CLI output: %v\n%s", err, cliOut)
	}
	if decoded.YieldedRecallProbe == nil || decoded.YieldedRecallProbe.Probed != wantProbed || decoded.YieldedRecallProbe.Hit != wantProbed || len(decoded.YieldedRecallProbe.MissedIDs) != 0 {
		t.Fatalf("CLI yielded_recall_probe = %+v, want probed=%d hit=%d missed=[]", decoded.YieldedRecallProbe, wantProbed, wantProbed)
	}
	if strings.Contains(string(cliOut), secretBodySentinel) {
		t.Fatalf("CLI output leaked yielded body text")
	}

	// Verify an unrecallable yielded ID is reported in missed_ids cleanly.
	missedProbe := probeYieldedRecall(stH.S, offlineExitSources{}, sharedClaimsInput{}, "2026-12-09", &memsrc.StandingYieldStats{
		NoEvidenceHere: 1,
		YieldedIDsByTier: map[string][]string{
			memsrc.YieldTierNoEvidenceHere: {"synth-missing-entry"},
		},
	})
	if missedProbe.Probed != 1 || missedProbe.Hit != 0 || !slices.Equal(missedProbe.MissedIDs, []string{"synth-missing-entry"}) {
		t.Fatalf("missed probe = %+v, want probed=1 hit=0 missed=[synth-missing-entry]", missedProbe)
	}
}

func TestExitAuditProbeYieldedRecallOverviewCarrierIDsAndMultiPlace(t *testing.T) {
	// The yielded-recall probe this exit audit runs classifies entries with regexps, which the race detector slows
	// many times over (about 50 s against 3 s); scripts/ci.sh's limits step runs it without -race instead.
	if raceEnabled {
		t.Skip("race detector on: checked by scripts/ci.sh's limits step without -race")
	}
	memsrc.ClearPagePoolCache()
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stH.S.ActiveDays = []string{"2026-12-08", "2026-12-09"}

	const secretOverviewSentinel = "SYNTHETIC_OVERVIEW_SENTINEL_NEVER_IN_PROBE"
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	shedCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-shed", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	vineyardCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-vineyard", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	studioCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Sp: "studio-north", Ws: "project-shed", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	pad := strings.Repeat("ceramic-glaze-catalog ", 18)

	// Fill >32768 B with higher-importance contracts so class-1 overview carriers yield.
	for i := 0; i < 65; i++ {
		id := fmt.Sprintf("synth-ovprobe-t3-%02d", i)
		text := fmt.Sprintf("Main kiln schedule rule %02d for studio log: %s", i, pad)
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-11-01", Last: "2026-12-08",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-08",
				SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildRootApplicabilityClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			mainCoord, "2026-12-08",
		)
		stH.S.Entries[id] = e
	}
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("synth-ovprobe-t2-%02d", i)
		text := fmt.Sprintf("Shed lumber seasoning rule %02d: %s", i, pad)
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-11-01", Last: "2026-12-08",
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-08",
				Workspace: "project-shed", SessionClass: entry.SessionCodingAgent, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildRootApplicabilityClaims(t, e,
			entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			shedCoord, "2026-12-08",
		)
		stH.S.Entries[id] = e
	}

	// Backing entry for ov:pattern:aabbcc1122 with two LimitedTo projects (project-orchard, project-vineyard)
	// while the live entry itself is scoped to project-vineyard, verifying both prefixed overview ID resolution
	// and per-place recall probing without space-joined dilution.
	patText := "Brace hillside cedar stakes in project-vineyard before coastal frost " + secretOverviewSentinel
	patEv := &entry.Entry{
		ID: "synth-ov-pat-ev", Facet: entry.Judgement, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: patText, Choice: patText, Count: 3, First: "2026-11-01", Last: "2026-12-08",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-vineyard"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-ov-pat-ev", Day: "2026-12-08",
			Workspace: "project-vineyard", SessionClass: entry.SessionCodingAgent, Role: "user", Who: entry.WhoSelf, Quote: patText,
		}},
	}
	patEv.Claims = buildRootApplicabilityClaims(t, patEv,
		entry.ClaimKey{
			Sc: []entry.ClaimScope{
				{K: entry.ScopeProject, N: "project-orchard"},
				{K: entry.ScopeProject, N: "project-vineyard"},
			},
			Ss: entry.ClaimStated,
			D:  true,
		},
		vineyardCoord, "2026-12-08",
	)
	stH.S.Entries[patEv.ID] = patEv

	// Backing entry for ov:profile:ddeeff3344 in Tier 2 (no_evidence_here) from a non-main space.
	profText := "Catalogs pressed coastal lichen specimens inside the north herbarium " + secretOverviewSentinel
	profEv := &entry.Entry{
		ID: "synth-ov-prof-ev", Facet: entry.Judgement, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: profText, Choice: profText, Count: 3, First: "2026-11-01", Last: "2026-12-08",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-ov-prof-ev", Space: "studio-north", Workspace: "project-shed",
			SessionClass: entry.SessionDirectHuman, Day: "2026-12-08", Role: "user", Who: entry.WhoSelf, Quote: profText,
		}},
	}
	profEv.Claims = buildRootApplicabilityClaims(t, profEv,
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		studioCoord, "2026-12-08",
	)
	stH.S.Entries[profEv.ID] = profEv

	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:aabbcc1122"] = &overview.Pattern{
			ID: "ov:aabbcc1122", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Core, Text: "Brace hillside cedar stakes before coastal frost " + secretOverviewSentinel,
			EvidenceIDs: []string{patEv.ID}, ScenesCount: 3, SourcesCount: 4, UniqueQuotes: 3, LastEvidence: "2026-12-08",
		}
		s.Patterns["ov:ddeeff3344"] = &overview.Pattern{
			ID: "ov:ddeeff3344", Facet: string(entry.Persona), Kind: overview.KindProfileCore,
			Lifecycle: overview.Core, Text: "Catalogs pressed coastal lichen specimens in the north herbarium " + secretOverviewSentinel,
			EvidenceIDs: []string{profEv.ID}, ScenesCount: 3, SourcesCount: 4, UniqueQuotes: 3, LastEvidence: "2026-12-08",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	rep, probe, err := runExitAuditWithProbe(exitAuditOpts{
		State:              dir,
		Today:              "2026-12-09",
		Lang:               "en",
		List:               memsrc.StandingProfileApplicability,
		ResidentBytes:      memsrc.ApplicabilityMaxResidentBytes,
		ClaimsRead:         curate.ClaimsReadOn,
		ProbeYieldedRecall: true,
	})
	if err != nil {
		t.Fatalf("runExitAuditWithProbe: %v", err)
	}
	if !rep.Pass {
		t.Fatalf("audit failed unexpectedly: failures=%+v", rep.Failures)
	}
	ys := rep.PerTurn.YieldedByTier
	if ys == nil {
		t.Fatal("yielded_by_tier must be populated")
	}
	tier1IDs := ys.YieldedIDsByTier[memsrc.YieldTierPrimarilyElsewhere]
	tier2IDs := ys.YieldedIDsByTier[memsrc.YieldTierNoEvidenceHere]
	if !slices.Contains(tier1IDs, "ov:pattern:aabbcc1122") {
		t.Fatalf("expected ov:pattern:aabbcc1122 in primarily_elsewhere yielded IDs, got %v", tier1IDs)
	}
	if !slices.Contains(tier2IDs, "ov:profile:ddeeff3344") {
		t.Fatalf("expected ov:profile:ddeeff3344 in no_evidence_here yielded IDs, got %v", tier2IDs)
	}
	wantProbed := len(tier1IDs) + len(tier2IDs)
	if probe == nil || probe.Probed != wantProbed || probe.Hit != wantProbed || len(probe.MissedIDs) != 0 {
		t.Fatalf("probe = %+v, want probed=%d hit=%d missed=[]", probe, wantProbed, wantProbed)
	}
	probeRaw, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(probeRaw), secretOverviewSentinel) {
		t.Fatalf("probe JSON leaked overview body text: %s", probeRaw)
	}

	// Verify dead/retired backing entries are filtered out by resolveYieldedProbeBacking
	// and both prefixed (ov:guardrail:<hex>) and bare (ov:<hex>) overview IDs resolve cleanly.
	deadEv := &entry.Entry{
		ID: "synth-ov-dead-ev", Facet: entry.Judgement, Kind: entry.KindRule, Status: entry.Retired, Origin: entry.SelfReport,
		Text: "OBSOLETE_DEAD_BACKING_TEXT_MUST_NOT_BE_USED", Count: 1, First: "2026-10-01", Last: "2026-10-02",
	}
	stH.S.Entries[deadEv.ID] = deadEv
	srcWithDead := offlineExitSources{
		Overview: &overview.State{
			Patterns: map[string]*overview.Pattern{
				"ov:9988776655": {
					ID:          "ov:9988776655",
					Text:        "Fallback pattern text for pottery slip sieve",
					EvidenceIDs: []string{deadEv.ID, patEv.ID},
				},
			},
		},
	}
	for _, cid := range []string{"ov:guardrail:9988776655", "ov:9988776655"} {
		tids, backing := resolveYieldedProbeBacking(stH.S, cid, srcWithDead)
		if !tids[patEv.ID] || tids[deadEv.ID] || len(backing) != 1 || backing[0].ID != patEv.ID {
			t.Fatalf("resolveYieldedProbeBacking(%q) = (ids=%v, len=%d), want only live %s", cid, tids, len(backing), patEv.ID)
		}
		cue := probeYieldedTopicCue(cid, backing, srcWithDead)
		if strings.Contains(cue, "OBSOLETE_DEAD_BACKING_TEXT") {
			t.Fatalf("probeYieldedTopicCue(%q) used dead backing entry text: %q", cid, cue)
		}
	}
}
