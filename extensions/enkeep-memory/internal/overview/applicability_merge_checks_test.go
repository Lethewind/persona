package overview

// Cases for applicability_merge "on" behaviour settled in the reviews: new
// patterns that pass the tightened gate are promoted by the weekly pass (never
// by the refresh), same-text groups are counted by the union of their source
// keys, the stock keeps its categories through reconcile, exits judge
// exemptions by backing entries, and user actions are never undone by the
// narrow-only rule. Synthetic English fixtures only, zero real model calls.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

// A new principle that passes the tightened gate is promoted by the weekly pass
// under on, and gets no promote suggestion (that is left for the stock).
func TestApplicabilityMergeOnWeeklyPromotesNewPatternThatPassesTheGate(t *testing.T) {
	clearApplicabilityEnv(t)
	st := fixture()
	s := newState()
	dir := t.TempDir()
	r := runner(&fakeModel{})
	r.ApplicabilityMerge, r.StateDir = ApplicabilityMergeOn, dir
	if _, err := r.Weekly(context.Background(), st, s, "2026-W47", ""); err != nil {
		t.Fatal(err)
	}
	p := byText(s, "tries a small pilot before any rollout")
	if p == nil {
		t.Fatal("pilot pattern not synthesized")
	}
	if sg, _, _ := evaluateScopedGateWithClaims(st, p, "", curate.ClaimsReadOff, nil); sg != "" {
		t.Fatalf("fixture pilot does not pass the tightened gate: %s", sg)
	}
	if !p.Used() {
		t.Fatalf("new pattern passing the tightened gate not promoted under on: %+v", p)
	}
	for _, sg := range readOverviewJSONL[PeriodicSuggestionRecord](t, filepath.Join(dir, PeriodicSuggestionsFile)) {
		if sg.TargetID == p.ID && sg.Action == SuggestionPromoteUniversal {
			t.Fatalf("promoted new pattern also got a promote suggestion: %+v", sg)
		}
	}
	if tabs := byText(s, "uses tabs"); tabs != nil && tabs.Used() {
		t.Fatalf("single-project pattern promoted under on: %+v", tabs)
	}
}

// Under on the refresh never promotes a candidate: promotion is left to the
// counter-example review of the weekly and monthly passes, so a candidate whose
// review did not answer and one never reviewed both stay candidates, with no
// suggestion written for them.
func TestApplicabilityMergeOnRefreshLeavesCandidatesToTheReview(t *testing.T) {
	for _, reason := range []string{"counter-search not answered", ""} {
		st, s, p := reworkUsedPilot(t)
		p.Lifecycle, p.Withdrawn, p.Gate, p.Reason = Candidate, "", GateScenes, reason
		dir := t.TempDir()
		RefreshWithOptions(st, s, now, RefreshOptions{ApplicabilityMerge: ApplicabilityMergeOn, StateDir: dir})
		if p.Lifecycle != Candidate || p.Used() {
			t.Fatalf("reason %q: candidate promoted by the refresh: %+v", reason, p)
		}
		for _, sg := range readOverviewJSONL[PeriodicSuggestionRecord](t, filepath.Join(dir, PeriodicSuggestionsFile)) {
			if sg.TargetID == p.ID {
				t.Fatalf("reason %q: refresh wrote a suggestion for a candidate: %+v", reason, sg)
			}
		}
	}
}

// Same-text siblings: their different evidence counts as two sources, the same
// evidence landing on both counts once.
func TestApplicabilityMergeSameTextSiblingSourcesAreTheUnionOfKeys(t *testing.T) {
	clearApplicabilityEnv(t)
	a := action("cx", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "state the blast radius first")
	b := action("cx-ap1", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-11-18", "state the blast radius first")
	b.Evidence[0].Quote = "quote said again in another project"
	c := action("cy", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "name the owner first")
	d := action("cy-ap1", entry.Interaction, "ProjectBeta", entry.SrcAssistant, "2026-11-10", "name the owner first")
	d.Evidence = slices.Clone(c.Evidence)
	st := state(a, b, c, d)
	if n := len(countScoped(st, []string{"cx", "cx-ap1"}, "").sources); n != 2 {
		t.Fatalf("siblings with different evidence: sources = %d, want 2", n)
	}
	if n := len(countScoped(st, []string{"cy", "cy-ap1"}, "").sources); n != 1 {
		t.Fatalf("one evidence line on two siblings: sources = %d, want 1", n)
	}
	p := &Pattern{ID: "ov:sib", Facet: string(entry.Interaction), Kind: KindContract, EvidenceIDs: []string{"cx", "cx-ap1"}}
	if g, _, _ := evaluateScopedGateWithClaims(st, p, "", curate.ClaimsReadOff, nil); g != "" {
		t.Fatalf("cross-scene sibling contract gate = %q, want pass (splitting must not decide the gate)", g)
	}
}

// Candidate selection counts a same-text group as one item with the union of
// its weeks and scenes, in the weekly principle synthesis and the profile core.
func TestApplicabilityMergeSameTextGroupIsOneCandidate(t *testing.T) {
	clearApplicabilityEnv(t)
	g1 := action("gx", entry.Judgement, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "write the risk list first")
	g2 := action("gx-ap1", entry.Judgement, "ProjectBeta", entry.SrcAsk, "2026-11-18", "write the risk list first")
	g2.Evidence[0].Quote = "risk list again"
	o1 := action("go1", entry.Judgement, "ProjectAlpha", entry.SrcAssistant, "2026-11-11", "ask for the owner")
	o2 := action("go2", entry.Judgement, "ProjectBeta", entry.SrcAsk, "2026-11-19", "check the calendar")
	p1 := action("px", entry.Persona, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "prefers handwritten seed labels")
	p2 := action("px-ap1", entry.Persona, "ProjectBeta", entry.SrcAsk, "2026-11-18", "prefers handwritten seed labels")
	p2.Evidence[0].Quote = "seed labels again"
	st := state(g1, g2, o1, o2, p1, p2)
	var mu sync.Mutex
	var synthItems []synthItem
	var coreItems []profileCoreItemInput
	m := stubFnModel(func(_ context.Context, r model.Request) (model.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Step {
		case "overview_synth":
			var in synthInput
			_ = json.Unmarshal([]byte(r.User), &in)
			synthItems = append(synthItems, in.Items...)
		case "overview_profile_core":
			var in profileCoreInput
			_ = json.Unmarshal([]byte(r.User), &in)
			coreItems = append(coreItems, in.Items...)
		}
		return model.Response{Text: `{}`}, nil
	})
	r := &Runner{M: m, Lang: "en", Now: func() time.Time { return now }, ApplicabilityMerge: ApplicabilityMergeOn, StateDir: t.TempDir()}
	if _, err := r.Weekly(context.Background(), st, newState(), "2026-W47", ""); err != nil {
		t.Fatal(err)
	}
	risk := 0
	for _, it := range synthItems {
		if strings.Contains(it.Text, "risk list") {
			risk++
			if it.Weeks != 2 || it.Evidence != 2 {
				t.Fatalf("group candidate tally weeks=%d evidence=%d, want 2/2", it.Weeks, it.Evidence)
			}
		}
	}
	if risk != 1 {
		t.Fatalf("same-text group offered %d times to the synthesis, want once", risk)
	}
	status := 0
	for _, it := range coreItems {
		if strings.Contains(it.Text, "seed labels") {
			status++
			if it.Weeks != 2 || it.Scenes < 2 {
				t.Fatalf("profile core group tally weeks=%d scenes=%d, want 2 weeks across scenes", it.Weeks, it.Scenes)
			}
		}
	}
	if status != 1 {
		t.Fatalf("same-text persona group offered %d times to the profile core, want once", status)
	}
}

// Reconcile step 0 diverts a used contract to a runbook; under on the stock
// keeps its categories (only narrowing), off is unchanged.
func TestApplicabilityMergeReconcileStepZeroKeepsStockCategories(t *testing.T) {
	clearApplicabilityEnv(t)
	got := map[string][]string{}
	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeOn} {
		e1 := action("rk1", entry.Tools, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "pin the build cache")
		e2 := action("rk2", entry.Tools, "ProjectBeta", entry.SrcAsk, "2026-11-18", "pin the build cache again")
		st := state(e1, e2)
		s := newState()
		p := &Pattern{ID: "ov:rk", Facet: string(entry.Tools), Kind: KindContract, Lifecycle: Core,
			Text: "Pin the build cache", Categories: []string{entry.CatFinance}, EvidenceIDs: []string{"rk1", "rk2"}}
		s.Patterns[p.ID] = p
		r := &Runner{M: stubFnModel(func(context.Context, model.Request) (model.Response, error) {
			return model.Response{Text: `{}`}, nil
		}), Lang: "en", Now: func() time.Time { return now }, ApplicabilityMerge: mode, StateDir: t.TempDir()}
		if _, err := r.Reconcile(context.Background(), st, s, &Run{Counts: map[string]int{}}, "", stamp(now)); err != nil {
			t.Fatal(err)
		}
		if !p.IsOpsRunbook() {
			t.Fatalf("%s: tools contract not diverted to a runbook", mode)
		}
		got[mode] = slices.Clone(p.Categories)
	}
	if len(got[ApplicabilityMergeOff]) != 0 {
		t.Fatalf("off: runbook categories = %v, want none (legacy)", got[ApplicabilityMergeOff])
	}
	if !slices.Equal(got[ApplicabilityMergeOn], []string{entry.CatFinance}) {
		t.Fatalf("on: stock categories after diversion = %v, want kept", got[ApplicabilityMergeOn])
	}
}

// Exits under on do not let the model-given RuleType exempt a profile core
// item from category routing; off keeps the legacy routing.
func TestApplicabilityMergeExitsIgnoreModelRuleTypeUnderOn(t *testing.T) {
	clearApplicabilityEnv(t)
	e := action("eb1", entry.Persona, "", entry.SrcAsk, "2026-11-10", "keeps a tidy potting bench")
	st := state(e)
	s := newState()
	p := &Pattern{ID: "ov:eb", Facet: string(entry.Persona), Kind: KindProfileCore, Lifecycle: Core, RuleType: "boundary",
		Text: "Keeps a tidy potting bench", Categories: []string{entry.CatHealth}, EvidenceIDs: []string{"eb1"}}
	s.Patterns[p.ID] = p
	for _, c := range []struct{ mode, class string }{
		{ApplicabilityMergeOff, ExitClassProfile},
		{ApplicabilityMergeOn, ExitClassSensitive},
	} {
		useExitMode(t, c.mode)
		if got := ExitClass(st, p); got != c.class {
			t.Fatalf("%s: exit class = %q, want %q", c.mode, got, c.class)
		}
		ex := ExitsWithState(st, s)
		if len(ex) != 1 {
			t.Fatalf("%s: %d exits", c.mode, len(ex))
		}
		if exempt := ex[0].GuardrailExempt; exempt != (c.mode == ApplicabilityMergeOff) {
			t.Fatalf("%s: exit GuardrailExempt = %v", c.mode, exempt)
		}
	}
}

// Categories the user removed from the backing entries are dropped from the
// stock under on exactly as under off; narrow-only binds only the periodic and
// model-made changes.
func TestApplicabilityMergeUserRemovedCategoryIsNotPutBack(t *testing.T) {
	clearApplicabilityEnv(t)
	got := map[string][]string{}
	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeOn} {
		u1 := action("cr1", entry.Persona, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "waters the ferns at noon")
		u2 := action("cr2", entry.Persona, "ProjectBeta", entry.SrcAsk, "2026-11-18", "fern watering at noon")
		u3 := action("cr3", entry.Persona, "ProjectBeta", entry.SrcAgent, "2026-11-19", "noon ferns again")
		for _, u := range []*entry.Entry{u1, u2, u3} {
			u.Categories = []entry.Category{{Name: entry.CatHealth, By: entry.ByUser}}
			u.CatsRemoved = []string{entry.CatHealth}
		}
		st := state(u1, u2, u3)
		s := newState()
		p := &Pattern{ID: "ov:cr", Facet: string(entry.Persona), Kind: KindPrinciple, Lifecycle: Core,
			Text: "Waters the ferns at noon", DefaultContrast: "Waters them all day", Categories: []string{entry.CatHealth},
			EvidenceIDs: []string{"cr1", "cr2", "cr3"}}
		s.Patterns[p.ID] = p
		RefreshWithOptions(st, s, now, RefreshOptions{ApplicabilityMerge: mode, StateDir: t.TempDir()})
		got[mode] = slices.Clone(p.Categories)
	}
	if !slices.Equal(got[ApplicabilityMergeOn], got[ApplicabilityMergeOff]) || slices.Contains(got[ApplicabilityMergeOn], entry.CatHealth) {
		t.Fatalf("user-removed category: on %v, off %v", got[ApplicabilityMergeOn], got[ApplicabilityMergeOff])
	}
}

// The monthly pass that takes a used stock pattern out of use records its
// previous lifecycle, so it stays stock and can be restored.
func TestApplicabilityMergeMonthlyWithdrawalRecordsLifecycle(t *testing.T) {
	clearApplicabilityEnv(t)
	e := action("mw1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "summarize the change")
	st := state(e)
	s := newState()
	p := &Pattern{ID: "ov:mw", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Summarize the change", EvidenceIDs: []string{"mw1"}, Created: "2026-10-01T00:00:00Z"}
	s.Patterns[p.ID] = p
	r := &Runner{M: stubFnModel(func(context.Context, model.Request) (model.Response, error) {
		return model.Response{Text: `{}`}, nil
	}), Lang: "en", Now: func() time.Time { return now }, ApplicabilityMerge: ApplicabilityMergeOn, StateDir: t.TempDir()}
	if _, err := r.Monthly(context.Background(), st, s, "2026-11", "2026-12-01"); err != nil {
		t.Fatal(err)
	}
	if p.Lifecycle != Candidate || p.Withdrawn != Core {
		t.Fatalf("monthly withdrawal: lifecycle %q withdrawn %q, want candidate/%q", p.Lifecycle, p.Withdrawn, Core)
	}
}

// A retired contract proposed again under on keeps its old evidence and
// counters (their union with the new members) at the sync, as the legacy sync
// does; a later counter-example review recounts counters as it does for any
// pattern.
func TestApplicabilityMergeRevivedContractKeepsOldEvidence(t *testing.T) {
	clearApplicabilityEnv(t)
	b1 := action("rv1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "run linter before ProjectAlpha config edits")
	b2 := action("rv2", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-24", "check linter output before ProjectAlpha config edits")
	old := action("rvold", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-09-10", "lint config first")
	oc := action("rvoc", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-09-12", "skipped the lint step once")
	st := state(b1, b2, old, oc)
	s := newState()
	const sit, ch, text = "ProjectAlpha config edits", "Run linter first", "Run linter before ProjectAlpha config edits"
	id := patternID(string(entry.Interaction), sit, ch, text)
	s.Patterns[id] = &Pattern{ID: id, Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Retired,
		Text: text, Situation: sit, Choice: ch, EvidenceIDs: []string{"rvold"}, CounterIDs: []string{"rvoc"},
		Created: "2026-09-15T00:00:00Z"}
	r := &Runner{Lang: "en", Now: func() time.Time { return now }, ApplicabilityMerge: ApplicabilityMergeOn, StateDir: t.TempDir()}
	run := &Run{Period: "2026-W48", Counts: map[string]int{}}
	local := map[string]*entry.Entry{"r1": b1, "r2": b2}
	props := []contractProposal{{Rules: []string{"r1", "r2"}, Polarity: PolarityCheck, Text: text, Situation: sit, Choice: ch, Reason: "seen again"}}
	r.applyContractProposalsScoped(st, s, local, map[string]*Pattern{}, props, "", stamp(now), "en", run)
	p := s.Patterns[id]
	if p == nil || !slices.Contains(p.EvidenceIDs, "rvold") || !slices.Contains(p.CounterIDs, "rvoc") {
		t.Fatalf("revived contract lost its old evidence or counters: %+v", p)
	}
	if !slices.Contains(p.EvidenceIDs, "rv1") || !slices.Contains(p.EvidenceIDs, "rv2") {
		t.Fatalf("revived contract misses its new members: %+v", p.EvidenceIDs)
	}
	if p.Created != "2026-09-15T00:00:00Z" {
		t.Fatalf("revived contract got a new creation time: %q", p.Created)
	}
}

// The same revival through the weekly pass: at its end the old evidence is
// still there and the creation time is unchanged (the counter set is replaced
// by the counter-example review by design and is not asserted).
func TestApplicabilityMergeRevivedContractThroughWeekly(t *testing.T) {
	clearApplicabilityEnv(t)
	mk := func(id, day, text string) *entry.Entry {
		e := action(id, entry.Interaction, "ProjectAlpha", entry.SrcAssistant, day, text)
		e.Count = 6
		e.Flags = []string{"durable"}
		e.Leverage = &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonLasting}
		return e
	}
	b1 := mk("rw1", "2026-11-10", "run linter before staging config edits in ProjectAlpha")
	b2 := mk("rw2", "2026-11-24", "check linter output before ProjectAlpha config edits")
	old := action("rwold", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-09-10", "lint config first")
	oc := action("rwoc", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-09-12", "skipped the lint step once")
	st := state(b1, b2, old, oc)
	s := newState()
	s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
	const sit, ch, text = "ProjectAlpha config edits", "Run linter first", "Run linter before ProjectAlpha config edits"
	id := patternID(string(entry.Interaction), sit, ch, text)
	s.Patterns[id] = &Pattern{ID: id, Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Retired,
		Text: text, Situation: sit, Choice: ch, EvidenceIDs: []string{"rwold"}, CounterIDs: []string{"rwoc"},
		Created: "2026-09-15T00:00:00Z"}
	m := stubFnModel(func(_ context.Context, r model.Request) (model.Response, error) {
		if r.Step != "overview_contracts" {
			return model.Response{Text: `{}`}, nil
		}
		var in contractInput
		_ = json.Unmarshal([]byte(r.User), &in)
		var ids []string
		for _, rl := range in.Rules {
			if strings.Contains(rl.Text, "linter") {
				ids = append(ids, rl.ID)
			}
		}
		out := contractOutput{}
		if len(ids) > 0 {
			out.Contracts = []contractProposal{{Rules: ids, Polarity: PolarityCheck, Text: text, Situation: sit, Choice: ch,
				Reason: "seen again"}}
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b)}, nil
	})
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	r := &Runner{M: m, Lang: "en", Now: func() time.Time { return fixedNow }, ApplicabilityMerge: ApplicabilityMergeOn, StateDir: t.TempDir()}
	if _, err := r.Weekly(context.Background(), st, s, "2026-W49", ""); err != nil {
		t.Fatal(err)
	}
	p := s.Patterns[id]
	if p == nil || !slices.Contains(p.EvidenceIDs, "rwold") {
		t.Fatalf("revived contract lost its old evidence through the weekly pass: %+v", p)
	}
	if p.Created != "2026-09-15T00:00:00Z" {
		t.Fatalf("revived contract got a new creation time through the weekly pass: %q", p.Created)
	}
	if !slices.Contains(p.EvidenceIDs, "rw1") || p.Lifecycle == Retired {
		t.Fatalf("weekly did not revive the contract: %+v", p)
	}
}

// A single-scene pattern the legacy gate lets in (a user-owned contract) and
// the tightened gate would not: marking its evidence wrong withdraws it and
// marking it right restores it by the legacy gate, the same under on and off.
func TestApplicabilityMergeMarkWrongRoundTripLegacyOnlyPattern(t *testing.T) {
	clearApplicabilityEnv(t)
	type step struct{ lifecycle, withdrawn string }
	got := map[string][]step{}
	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeOn} {
		u := action("mu1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "show the diff before applying")
		u.Origin = entry.SelfReport
		st := state(u)
		s := newState()
		p := &Pattern{ID: "ov:mu", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
			Text: "Show the diff before applying", EvidenceIDs: []string{"mu1"}, Created: "2026-11-11T00:00:00Z"}
		s.Patterns[p.ID] = p
		opts := RefreshOptions{ApplicabilityMerge: mode, StateDir: t.TempDir()}
		RefreshWithOptions(st, s, now, opts)
		if p.Lifecycle != Core {
			t.Fatalf("%s: legacy gate does not keep the user-owned contract: %+v", mode, p)
		}
		if sg, _, _ := evaluateScopedGateWithClaims(st, p, "", curate.ClaimsReadOff, nil); sg == "" {
			t.Fatalf("%s: fixture passes the tightened gate; it must be a legacy-only pattern", mode)
		}
		u.Verdicts = append(u.Verdicts, entry.Verdict{Mark: "wrong", By: "user"})
		RefreshWithOptions(st, s, now, opts)
		got[mode] = append(got[mode], step{p.Lifecycle, p.Withdrawn})
		u.Verdicts = append(u.Verdicts, entry.Verdict{Mark: "right", By: "user"})
		RefreshWithOptions(st, s, now, opts)
		got[mode] = append(got[mode], step{p.Lifecycle, p.Withdrawn})
	}
	off, on := got[ApplicabilityMergeOff], got[ApplicabilityMergeOn]
	if off[0].lifecycle != Candidate || off[0].withdrawn != Core || off[1].lifecycle != Core || off[1].withdrawn != "" {
		t.Fatalf("off round trip %+v", off)
	}
	if !slices.Equal(on, off) {
		t.Fatalf("on round trip %+v differs from off %+v", on, off)
	}
}

// A refresh whose sidecar cannot be written reports it through Logf.
func TestApplicabilityMergeRefreshLogsUnwritableStateDir(t *testing.T) {
	clearApplicabilityEnv(t)
	ex1 := action("lw1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-05", "include rollback section in ProjectAlpha notes")
	ex2 := action("lw2", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-06", "rollback section first in ProjectAlpha notes")
	st := state(ex1, ex2)
	s := newState()
	s.Patterns["ov:lw"] = &Pattern{ID: "ov:lw", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Include rollback section in ProjectAlpha notes", EvidenceIDs: []string{"lw1", "lw2"}, Created: "2026-11-15T00:00:00Z"}
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logged []string
	RefreshWithOptions(st, s, now, RefreshOptions{ApplicabilityMerge: ApplicabilityMergeOn, StateDir: blocker,
		Logf: func(f string, args ...any) { logged = append(logged, f) }})
	if len(logged) == 0 {
		t.Fatal("unwritable state dir: no Logf call")
	}
}

// The in-process dedup index notices that another writer (the forget flow)
// rewrote the sidecar, so a suggestion removed there is written again.
func TestApplicabilityMergeSidecarIndexFollowsRewrites(t *testing.T) {
	clearApplicabilityEnv(t)
	dir := t.TempDir()
	e1 := action("ix1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "state the risk first")
	st := state(e1)
	em := periodicEmit{Pass: "overview_weekly", Period: "2026-W47", Day: "2026-11-23", TargetID: "ov:ix",
		EvidenceIDs: []string{"ix1"}, Summary: "test", Action: SuggestionSingleSceneNotUniversal, Reason: "test"}
	if _, sug, err := emitPeriodic(dir, st, em); err != nil || !sug {
		t.Fatalf("first emit: suggestion %v, err %v", sug, err)
	}
	if _, sug, _ := emitPeriodic(dir, st, em); sug {
		t.Fatal("duplicate suggestion written")
	}
	path := filepath.Join(dir, PeriodicSuggestionsFile)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, sug, err := emitPeriodic(dir, st, em); err != nil || !sug {
		t.Fatalf("after rewrite: suggestion %v, err %v (stale index)", sug, err)
	}
}
