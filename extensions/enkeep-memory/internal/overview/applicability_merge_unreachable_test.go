package overview

// applicability_merge "on" is not open from outside the code: an
// ENKEEP_APPLICABILITY_MERGE=on in the environment runs as shadow (no periodic
// sidecar, only the shadow snapshot), while code and tests that pass the on
// constant keep it. Synthetic English fixtures only, zero real model calls.

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// assertShadowOnly: dir holds the overview shadow snapshot and no periodic
// sidecar.
func assertShadowOnly(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{PeriodicEvidenceFile, PeriodicSuggestionsFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s written under an environment on (err %v)", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, OverviewShadowFile)); err != nil {
		t.Fatalf("no shadow snapshot under an environment on: %v", err)
	}
}

// A used single-scene contract the legacy gate keeps and the tightened gate
// would not: on writes a suggestion for it, the environment on must not.
func TestApplicabilityMergeEnvOnRefreshRunsAsShadow(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, ApplicabilityMergeOn)
	folded := EnvOnFoldedToShadow()
	u := action("eo1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "show the diff before applying")
	u.Origin = entry.SelfReport
	st := state(u)
	s := newState()
	p := &Pattern{ID: "ov:eo", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Show the diff before applying", EvidenceIDs: []string{"eo1"}, Created: "2026-11-11T00:00:00Z"}
	s.Patterns[p.ID] = p
	dir := t.TempDir()
	RefreshWithOptions(st, s, now, RefreshOptions{StateDir: dir})
	assertShadowOnly(t, dir)
	if EnvOnFoldedToShadow() <= folded {
		t.Fatal("an environment on run as shadow was not counted")
	}
	if p.Lifecycle != Core {
		t.Fatalf("legacy gate does not keep the contract under an environment on: %+v", p)
	}
}

// The weekly pass with no mode passed and the environment on runs as shadow:
// the same patterns in use as an explicit shadow run, and no periodic sidecar.
func TestApplicabilityMergeEnvOnWeeklyRunsAsShadow(t *testing.T) {
	used := map[string]map[string]bool{}
	for _, c := range []struct{ name, env, mode string }{
		{"environment on", ApplicabilityMergeOn, ""},
		{"explicit shadow", "", ApplicabilityMergeShadow},
	} {
		t.Setenv(ApplicabilityMergeEnv, c.env)
		dir := t.TempDir()
		r := runner(&fakeModel{})
		r.ApplicabilityMerge, r.StateDir = c.mode, dir
		s := newState()
		if _, err := r.Weekly(context.Background(), fixture(), s, "2026-W47", ""); err != nil {
			t.Fatal(err)
		}
		if c.env != "" {
			assertShadowOnly(t, dir)
		}
		used[c.name] = usedSet(s)
	}
	a, b := used["environment on"], used["explicit shadow"]
	if len(a) != len(b) {
		t.Fatalf("patterns in use: environment on %v, explicit shadow %v", a, b)
	}
	for id := range a {
		if !b[id] {
			t.Fatalf("patterns in use: environment on %v, explicit shadow %v", a, b)
		}
	}
}

// Exits under an environment on classify as off does: the model-given RuleType
// still takes part.
func TestApplicabilityMergeEnvOnExitsMatchOff(t *testing.T) {
	useExitMode(t, "")
	e := action("ee1", entry.Persona, "", entry.SrcAsk, "2026-11-10", "keeps a tidy potting bench")
	st := state(e)
	s := newState()
	p := &Pattern{ID: "ov:ee", Facet: string(entry.Persona), Kind: KindProfileCore, Lifecycle: Core, RuleType: "boundary",
		Text: "Keeps a tidy potting bench", Categories: []string{entry.CatHealth}, EvidenceIDs: []string{"ee1"}}
	s.Patterns[p.ID] = p
	t.Setenv(ApplicabilityMergeEnv, "")
	if got := resolveApplicabilityMerge(ApplicabilityMergeOn); got != ApplicabilityMergeOn {
		t.Fatalf("the on constant passed in code = %q, want on", got)
	}
	t.Setenv(ApplicabilityMergeEnv, ApplicabilityMergeOff)
	off := ExitClass(st, p)
	t.Setenv(ApplicabilityMergeEnv, ApplicabilityMergeOn)
	if got := ExitClass(st, p); got != off {
		t.Fatalf("exit class under an environment on = %q, off %q", got, off)
	}
	if ex := ExitsWithState(st, s); len(ex) != 1 || !ex[0].GuardrailExempt {
		t.Fatalf("exits under an environment on differ from off: %+v", ex)
	}
}

// useExitMode injects the exits' configured mode inside the package and puts
// the previous one back after the test.
func useExitMode(t *testing.T, mode string) {
	t.Helper()
	prev, _ := exitMode.Load().(string)
	exitMode.Store(mode)
	t.Cleanup(func() { exitMode.Store(prev) })
}
