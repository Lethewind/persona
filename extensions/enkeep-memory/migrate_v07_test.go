package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ovmigrate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
)

// All fixtures below use synthetic, neutral English placeholders.

// buildV07FixtureDir is the v0.6 fixture plus an overview state with a used contract, principle and profile pattern.
func buildV07FixtureDir(t *testing.T) string {
	t.Helper()
	dir := buildV06FixtureDir(t)
	ov := &overview.State{Version: 1, Patterns: map[string]*overview.Pattern{
		"ov:0123456789": {ID: "ov:0123456789", Kind: overview.KindContract, Facet: string(entry.Interaction),
			Lifecycle: overview.Core, Text: "Do not claim a step passed without its log", EvidenceIDs: []string{"i-h"},
			Created: "2026-10-20", LastEvidence: "2026-10-22", ScenesCount: 3, SourcesCount: 3, UniqueQuotes: 3, ViolationCount: 2},
		"ov:abcdefabcd": {ID: "ov:abcdefabcd", Kind: overview.KindPrinciple, Facet: string(entry.Judgement),
			Lifecycle: overview.Core, Text: "Weigh reversible options before irreversible ones", EvidenceIDs: []string{"i-a"},
			Created: "2026-10-21", LastEvidence: "2026-10-22", ScenesCount: 3, SourcesCount: 3, UniqueQuotes: 3},
		"ov:fedcbafedc": {ID: "ov:fedcbafedc", Kind: overview.KindProfileCore, Facet: string(entry.Persona),
			Lifecycle: overview.Core, Text: "Keeps the south greenhouse seed catalog", EvidenceIDs: []string{"i-a"},
			Created: "2026-10-22", LastEvidence: "2026-10-22", ScenesCount: 3, SourcesCount: 3, UniqueQuotes: 3},
	}}
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, overview.File), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runV07(t *testing.T, dir, mode string) *MigrateV07Report {
	t.Helper()
	rep, err := RunMigrateV07(MigrateV07Options{StateDir: dir, Mode: mode, Today: v06FixtureToday,
		ReportPath: filepath.Join(t.TempDir(), "report.json"), ResidentBytes: []int{4096, 16384},
		PromoteMode: ledger.StandingAutoPromoteShadow, Thresholds: ledger.DefaultClassThresholds()})
	if err != nil {
		t.Fatalf("migrate-v07 %s: %v", mode, err)
	}
	return rep
}

// -dry never writes the state directory and reports the invariants at 0.
func TestMigrateV07_DryNeverWritesAndChecksZero(t *testing.T) {
	dir := buildV07FixtureDir(t)
	before := treeHashes(t, dir)
	rep := runV07(t, dir, "dry")
	if after := treeHashes(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatalf("-dry changed the state directory:\nbefore=%v\nafter=%v", before, after)
	}
	if !rep.StateTree.Unchanged || rep.StateTree.Files != len(before) || rep.StateTree.Same != len(before) {
		t.Fatalf("state tree evidence: %+v", rep.StateTree)
	}
	if len(rep.Written) != 0 || rep.ModelCalls != 0 {
		t.Fatalf("dry run wrote %v / called a model %d times", rep.Written, rep.ModelCalls)
	}
	if rep.Migration.Patterns != 3 || len(rep.Rooms) != 2 {
		t.Fatalf("migration %+v rooms %d", rep.Migration, len(rep.Rooms))
	}
	for _, r := range rep.Rooms {
		if r.Diff.OvDirectNew != 0 || !r.ChecksOK {
			t.Fatalf("room %d: ov direct %d checks %+v", r.Room, r.Diff.OvDirectNew, r.Checks)
		}
	}
	if !rep.AllChecksOK {
		t.Fatalf("all checks: %+v", rep)
	}
	// The JSON report carries no wording of a rule, claim or quote.
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"claim a step", "reversible", "greenhouse seed catalog", "Check primary logs"} {
		if strings.Contains(string(raw), w) {
			t.Fatalf("report leaks wording %q", w)
		}
	}
}

// -apply writes the ledger, the portrait and the versions once; a second run writes nothing.
func TestMigrateV07_ApplyIdempotent(t *testing.T) {
	dir := buildV07FixtureDir(t)
	rep := runV07(t, dir, "apply")
	if rep.Written["versions"] == 0 {
		t.Fatalf("first apply appended no versions: %+v", rep.Written)
	}
	ls, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	synth := 0
	for _, r := range ls.Rules {
		if r.Origin == ledger.OriginOverviewSynth {
			synth++
		}
	}
	if synth == 0 {
		t.Fatal("apply handed no pattern to the ledger")
	}
	vs, err := ledger.LoadVersions(dir)
	if err != nil || len(vs) != rep.Written["versions"] {
		t.Fatalf("versions on disk %d, %v; appended %d", len(vs), err, rep.Written["versions"])
	}
	for _, v := range vs {
		if v.ValidFrom < "2026-10-20" {
			t.Fatalf("back-dated version %+v", v)
		}
	}
	before := treeHashes(t, dir)
	again := runV07(t, dir, "apply")
	if again.Written["ledger"] != 0 || again.Written["portrait"] != 0 || again.Written["versions"] != 0 {
		t.Fatalf("second apply wrote %v", again.Written)
	}
	after := treeHashes(t, dir)
	for p, h := range before {
		if p == "state.json" {
			continue // store.Open may normalise state.json on open, exactly as migrate-v06 -apply does
		}
		if after[p] != h {
			t.Fatalf("second apply changed %s", p)
		}
	}
}

func TestMigrateV07Cmd_Flags(t *testing.T) {
	if err := migrateV07Cmd([]string{"-dry"}); err == nil {
		t.Fatal("-state is required")
	}
	if err := migrateV07Cmd([]string{"-state", t.TempDir(), "-dry", "-apply"}); err == nil {
		t.Fatal("-dry and -apply are exclusive")
	}
	if err := migrateV07Cmd([]string{"-state", t.TempDir(), "-resident-bytes", "x"}); err == nil {
		t.Fatal("bad budget must fail")
	}
}

// In single mode the shadow diff compiles the 0.6 side without the overview's products.
func TestRunShadowStanding_SingleModeStripsSynthForTheOldSide(t *testing.T) {
	dir := buildV07FixtureDir(t)
	runV07(t, dir, "apply")
	rep := runV07(t, dir, "dry")
	if rep.Migration.RulesNew != 0 {
		t.Fatalf("after apply the shadow compile in shadow mode sees the products as existing: %+v", rep.Migration)
	}
	ls, _ := ledger.LoadState(dir)
	pt, _ := portrait.LoadExisting(dir)
	l2, p2 := withoutSynth(ls, pt)
	for _, r := range l2.Rules {
		if r.Origin == ledger.OriginOverviewSynth {
			t.Fatal("withoutSynth kept a synth rule")
		}
	}
	if p2 != nil {
		for _, s := range p2.Sections {
			for _, c := range s.Claims {
				if c.SourceKind == portrait.SourceOverviewSynth {
					t.Fatal("withoutSynth kept a synth claim")
				}
			}
		}
	}
	synth := 0
	for _, r := range ls.Rules {
		if r.Origin == ledger.OriginOverviewSynth {
			synth++
		}
	}
	if synth == 0 {
		t.Fatal("withoutSynth must not change its input")
	}
}

func TestWriteShadowStandingFile_KeepsNewestAnd0600(t *testing.T) {
	dir := filepath.Join(t.TempDir(), shadowStandingDir)
	for i := 1; i <= shadowStandingKeep+3; i++ {
		day := fmt.Sprintf("2026-10-%02d", i)
		if err := writeShadowStandingFile(dir, ShadowStanding{Schema: shadowStandingV, Day: day,
			Diff: ovmigrate.StandingDiff{Day: day}}); err != nil {
			t.Fatal(err)
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != shadowStandingKeep || ents[0].Name() != "2026-10-04.json" {
		t.Fatalf("kept %d files, first %s", len(ents), ents[0].Name())
	}
	fi, _ := os.Stat(filepath.Join(dir, ents[0].Name()))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if err := writeShadowStandingFile(dir, ShadowStanding{Day: "bad"}); err == nil {
		t.Fatal("a bad day must be refused")
	}
}

func TestOverviewStandingMode_EnvAndSetting(t *testing.T) {
	cases := map[string]string{"": curate.OverviewStandingShadow, "single": curate.OverviewStandingSingle,
		"Single-Source": curate.OverviewStandingSingle, "legacy": curate.OverviewStandingDirect, "bogus": curate.OverviewStandingShadow}
	for in, want := range cases {
		if got := curate.NormalizeOverviewStanding(in); got != want {
			t.Fatalf("NormalizeOverviewStanding(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv(curate.OverviewStandingEnv, "single")
	if got := (curate.Config{OverviewStanding: "direct"}).OverviewStandingMode(); got != curate.OverviewStandingSingle {
		t.Fatalf("env must win over the setting, got %q", got)
	}
	t.Setenv(curate.OverviewStandingEnv, "")
	if got := (curate.Config{OverviewStanding: "direct"}).OverviewStandingMode(); got != curate.OverviewStandingDirect {
		t.Fatalf("setting = %q", got)
	}
}
