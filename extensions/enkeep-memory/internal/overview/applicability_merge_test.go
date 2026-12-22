package overview

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	settlepkg "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func readOverviewJSONL[T any](t *testing.T, path string) []T {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var v T
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("unmarshal %s: %v", path, err)
		}
		out = append(out, v)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return out
}

type stubFnModel func(ctx context.Context, r model.Request) (model.Response, error)

func (f stubFnModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

func clearApplicabilityEnv(t *testing.T) {
	t.Helper()
	t.Setenv(ApplicabilityMergeEnv, "")
}

// selfFactEntry is a persona fact the user stated about themself.
func selfFactEntry(id, project, day, text string) *entry.Entry {
	e := action(id, entry.Persona, project, entry.SrcAbout, day, text)
	e.Origin = entry.SelfReport
	e.Type = "role"
	e.Evidence[0].Who = entry.WhoSelf
	e.Evidence[0].Role = "user"
	return e
}

func TestApplicabilityMergeScopedPromptSelection(t *testing.T) {
	clearApplicabilityEnv(t)
	if strings.Contains(contractsScopedPrompt, "MANDATORY DE-SHELLING") {
		t.Fatal("contracts_scoped.md must not mandate de-shelling")
	}
	if !strings.Contains(contractsPrompt, "MANDATORY DE-SHELLING") {
		t.Fatal("legacy contracts.md must stay unchanged for off/shadow")
	}
	if synthScopedPrompt == synthPrompt || !strings.Contains(synthScopedPrompt, "PRESERVE CONDITIONS") {
		t.Fatal("synth_scoped.md must be its own prompt that keeps conditions")
	}
	if profileCoreScopedPrompt == profileCorePrompt || strings.Contains(profileCoreScopedPrompt, "Strip single-incident names") {
		t.Fatal("profile_core_scoped.md must be its own prompt that keeps conditions")
	}
	seen := map[string]string{}
	rec := stubFnModel(func(_ context.Context, r model.Request) (model.Response, error) {
		seen[r.Step] = r.System
		switch r.Step {
		case "overview_contracts":
			return model.Response{Text: `{"contracts":[]}`}, nil
		case "overview_synth":
			return model.Response{Text: `{"patterns":[]}`}, nil
		case "overview_profile_core":
			return model.Response{Text: `{"items":[]}`}, nil
		}
		return model.Response{Text: `{}`}, nil
	})
	i1 := action("i1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-14", "show rollback plan before shared config edits")
	i1.Count = 6
	i1.Flags = []string{"durable"}
	i1.Leverage = &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonLasting}
	st := state(i1)
	run := func() *Run { return &Run{Period: "2026-W49", Counts: map[string]int{}} }
	for _, mode := range []string{ApplicabilityMergeOn, ApplicabilityMergeOff} {
		seen = map[string]string{}
		r := &Runner{M: rec, Lang: "en", ApplicabilityMerge: mode, StateDir: t.TempDir()}
		if _, err := r.SyncContracts(context.Background(), st, newState(), run(), "", "2026-12-06T12:00:00Z"); err != nil {
			t.Fatalf("SyncContracts %s: %v", mode, err)
		}
		f := fixture()
		cands := candidates(f, entry.Judgement, "2026-11-01", "", nil)
		if _, err := r.synthesize(context.Background(), f, newState(), run(), entry.Judgement, cands, "", "2026-12-06T12:00:00Z"); err != nil {
			t.Fatalf("synthesize %s: %v", mode, err)
		}
		want := map[string]string{"overview_contracts": contractsPrompt, "overview_synth": synthPrompt}
		if mode == ApplicabilityMergeOn {
			want = map[string]string{"overview_contracts": contractsScopedPrompt, "overview_synth": synthScopedPrompt}
		}
		for step, sys := range want {
			if seen[step] != sys {
				t.Fatalf("%s: %s used the wrong system prompt", mode, step)
			}
		}
	}
}

func TestApplicabilityMergeTightenedGate(t *testing.T) {
	clearApplicabilityEnv(t)
	sb1 := action("sb1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "summarize risks in ProjectAlpha")
	sb2 := action("sb2", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-20", "list rollback steps in ProjectAlpha")
	su1 := action("su1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-12", "show diff first in ProjectAlpha")
	su1.Origin = entry.SelfReport
	ss1 := action("ss1", entry.Interaction, "ProjectAlpha", "seed", "2026-11-12", "follow ProjectAlpha checklist")
	ss1.Origin = entry.Seed
	ss1.TrustLevel = entry.SeedTrustUserConfirmed
	ss1.Seed = &entry.SeedInfo{Source: "archive", ID: "S-1", Kind: "rule"}
	sdg1 := action("sdg1", entry.Interaction, "", entry.SrcAssistant, "2026-11-12", "show diff first")
	sdg1.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
	sdg1.ScopeDefaulted = true
	global := func(id, src, day, text string) *entry.Entry {
		e := action(id, entry.Interaction, "", src, day, text)
		e.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
		return e
	}
	// About me, account-wide by its channel and saying global: a basis derived
	// from the entry itself.
	ab1 := global("ab1", entry.SrcAbout, "2026-11-12", "never prune frosted branches")
	ab1.Origin = entry.SelfReport
	ab1.Evidence[0].Ref = "about/me"
	ab2 := global("ab2", entry.SrcAbout, "2026-11-13", "never water at noon")
	ab2.Origin = entry.SelfReport
	ab2.Evidence[0].Ref = "about/me"
	// The same channel and scene, from an entry with no basis of its own.
	an1 := global("an1", entry.SrcAbout, "2026-11-14", "never mow wet grass")
	an1.Evidence[0].Ref = "about/me"
	// First-run answers, account-wide by their channel: a derived basis.
	ob1 := global("ob1", "", "2026-11-12", "never paste secrets into chats")
	ob1.Origin = entry.FromOnboarding
	ob1.Evidence[0].Ref = "onboarding/interaction"
	ob2 := global("ob2", "", "2026-11-13", "keep secrets out of every chat")
	ob2.Origin = entry.FromOnboarding
	ob2.Evidence[0].Ref = "onboarding/interaction"
	// Confirmed seeds of this system that say global: a derived basis.
	seed := func(id, day, text string) *entry.Entry {
		e := global(id, "seed", day, text)
		e.Origin = entry.Seed
		e.TrustLevel = entry.SeedTrustUserConfirmed
		e.Seed = &entry.SeedInfo{Source: settlepkg.SystemPersona, ID: "S-" + id, Kind: "rule"}
		e.Evidence[0].Ref = "seed/" + settlepkg.SystemPersona + "/" + id
		return e
	}
	sd1 := seed("sd1", "2026-11-12", "label jars in large letters")
	sd2 := seed("sd2", "2026-11-14", "use large letters on jar labels")
	// Stated-global behavior lines: unknown.
	sg1 := global("sg1", entry.SrcAssistant, "2026-11-12", "always wear gloves everywhere")
	sg1.OriginVersion = "daily/21@ruleset"
	sg1.Evidence[0].SessionClass = entry.SessionDirectHuman
	sg1.Evidence[0].Authority = entry.AuthDirectSelfStatement
	sg2 := global("sg2", entry.SrcAssistant, "2026-11-14", "wear gloves in every garden bed")
	sg2.OriginVersion = "daily/21@ruleset"
	// Behavior lines that claim to apply everywhere, in the user's own words,
	// with nothing stored beside them: still unknown, the scene gate holds.
	claim := func(id, day, text string) *entry.Entry {
		e := global(id, entry.SrcAssistant, day, text)
		e.OriginVersion = "daily/21@ruleset"
		e.Evidence[0].SessionClass = entry.SessionDirectHuman
		e.Evidence[0].Authority = entry.AuthDirectSelfStatement
		e.Evidence[0].Quote = "this applies everywhere, in every project and every chat"
		return e
	}
	be1 := claim("be1", "2026-11-12", "rinse before juicing anything")
	be2 := claim("be2", "2026-11-14", "wash apples before juicing")
	cb1 := action("cb1", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-11-22", "summarize risks before edits")

	st := state(sb1, sb2, su1, ss1, sdg1, ab1, ab2, an1, ob1, ob2, sd1, sd2, sg1, sg2, be1, be2, cb1)
	contract := func(id string, ev ...string) *Pattern {
		return &Pattern{ID: id, Facet: string(entry.Interaction), Kind: KindContract, Hard: true, EvidenceIDs: ev}
	}
	cases := []struct {
		name string
		p    *Pattern
		want string
	}{
		{"hard single scene", contract("ov:hard", "sb1", "sb2"), GateScenes},
		{"user-owned single scene", contract("ov:uo", "su1"), GateScenes},
		{"confirmed seed single scene", contract("ov:seed", "ss1"), GateScenes},
		{"defaulted global", contract("ov:def", "sdg1"), GateScenes},
		{"about me, one source: unlimited never waives sources", contract("ov:ab1", "ab1"), GateSources},
		{"about me, two sources", contract("ov:ab", "ab1", "ab2"), ""},
		{"first-run answers, two sources", contract("ov:ob", "ob1", "ob2"), ""},
		{"confirmed global seeds of this system, two sources", contract("ov:sd", "sd1", "sd2"), ""},
		{"stated global behavior is unknown", contract("ov:sg", "sg1", "sg2"), GateScenes},
		{"behavior claiming everywhere with nothing stored is unknown", contract("ov:be", "be1", "be2"), GateScenes},
		{"one entry without a basis keeps the scene gate", contract("ov:mix", "ab1", "an1"), GateScenes},
		{"cross scene", contract("ov:cross", "sb1", "cb1"), ""},
		{"ops runbook", &Pattern{ID: "ov:ops", Facet: string(entry.Tools), Kind: KindOpsRunbook, EvidenceIDs: []string{"sb1"}}, ""},
	}
	for _, c := range cases {
		if g, _, _ := evaluateScopedGateWithClaims(st, c.p, "", curate.ClaimsReadOff, nil); g != c.want {
			t.Errorf("%s: gateScoped = %q, want %q", c.name, g, c.want)
		}
	}
}

func TestApplicabilityMergeProfileCoreFactAndRuleClasses(t *testing.T) {
	clearApplicabilityEnv(t)
	f1 := selfFactEntry("pf1", "", "2026-11-10", "I volunteer at the neighborhood library")
	fw := selfFactEntry("pfw", "ProjectAlpha", "2026-11-11", "I run the weekend bread stall")
	r1 := action("pr1", entry.Persona, "ProjectAlpha", entry.SrcAssistant, "2026-11-12", "prefers small clay pots")
	r1.Type = "habit"
	st := state(f1, fw, r1)
	fact := &Pattern{ID: "ov:pc-fact", Facet: string(entry.Persona), Kind: KindProfileCore, RuleType: "boundary", EvidenceIDs: []string{"pf1"}}
	if g, _, _ := evaluateScopedGateWithClaims(st, fact, "", curate.ClaimsReadOff, nil); g != "" {
		t.Fatalf("fact-class profile core gate = %q, want pass", g)
	}
	// A self fact with a workspace scope still follows the person.
	if !entryPlaceUnlimitedLegacy(st, fw) {
		t.Fatal("a self fact with a project scope must stay unlimited in place")
	}
	rule := &Pattern{ID: "ov:pc-rule", Facet: string(entry.Persona), Kind: KindProfileCore, RuleType: "identity", EvidenceIDs: []string{"pr1"}}
	if g, _, _ := evaluateScopedGateWithClaims(st, rule, "", curate.ClaimsReadOff, nil); g != GateScenes {
		t.Fatalf("rule-class profile core typed identity gate = %q, want %q", g, GateScenes)
	}
	mixed := &Pattern{ID: "ov:pc-mixed", Facet: string(entry.Persona), Kind: KindProfileCore, RuleType: "identity", EvidenceIDs: []string{"pf1", "pr1"}}
	if profileCoreFactClass(st, mixed.EvidenceIDs) {
		t.Fatal("a fact mixed with a rule-like entry is rule-class")
	}
	snap := shadowSnapshotWithClaims(st, &State{Patterns: map[string]*Pattern{rule.ID: rule}}, nil, nil, "overview_weekly", "", "", "", ApplicabilityMergeShadow, curate.ClaimsReadOff, nil)
	if !slices.Equal(snap.ProfileCoreTypedAsRule, []string{rule.ID}) {
		t.Fatalf("identity-typed rule-class item not listed: %+v", snap.ProfileCoreTypedAsRule)
	}
}

// History-lane evidence never counts toward the tightened gate; a suggestion
// whose basis is history only is not written, its evidence record is.
func TestApplicabilityMergeHistoryEvidence(t *testing.T) {
	clearApplicabilityEnv(t)
	cur := action("hc1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "summarize risks first")
	cur2 := action("hc2", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-12", "risks up front")
	old := action("hh1", entry.Interaction, "ProjectOld", entry.SrcChat, "2024-04-01", "summarize risks before edits")
	old.Evidence[0].Era = entry.EraHistory
	st := state(cur, cur2, old)
	mixed := &Pattern{ID: "ov:mixed", Facet: string(entry.Interaction), Kind: KindContract, EvidenceIDs: []string{"hc1", "hc2", "hh1"}}
	if !count(st, mixed.EvidenceIDs, "").crossScene() {
		t.Fatal("legacy tally must see the history project as a second scene")
	}
	if g, _, _ := evaluateScopedGateWithClaims(st, mixed, "", curate.ClaimsReadOff, nil); g != GateScenes {
		t.Fatalf("mixed history gate = %q, want %q", g, GateScenes)
	}
	dir := t.TempDir()
	ev, sug, err := emitPeriodic(dir, st, periodicEmit{Pass: "overview_weekly", Period: "2026-W49", Day: "2026-12-06",
		TargetID: mixed.ID, EvidenceIDs: mixed.EvidenceIDs, Action: SuggestionSingleSceneNotUniversal})
	if err != nil || !ev || !sug {
		t.Fatalf("mixed basis: evidence=%v suggestion=%v err=%v", ev, sug, err)
	}
	ev, sug, err = emitPeriodic(dir, st, periodicEmit{Pass: "overview_weekly", Period: "2026-W49", Day: "2026-12-06",
		TargetID: mixed.ID, EvidenceIDs: mixed.EvidenceIDs, Action: "overturn_review", RelatedIDs: []string{"hh1"}, SuggestBasis: []string{"hh1"}})
	if err != nil || !ev || sug {
		t.Fatalf("history-only counter basis: evidence=%v suggestion=%v err=%v", ev, sug, err)
	}
}

func TestApplicabilityMergeSidecarDedupAndProvenanceCap(t *testing.T) {
	clearApplicabilityEnv(t)
	var es []*entry.Entry
	var ids []string
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("dp%02d", i)
		es = append(es, action(id, entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "line "+id))
		ids = append(ids, id)
	}
	st := state(es...)
	dir := t.TempDir()
	e := periodicEmit{Pass: "overview_weekly", Period: "2026-W49", Day: "2026-12-06", TargetID: "ov:dp",
		EvidenceIDs: ids, Action: SuggestionSingleSceneNotUniversal}
	if ev, sug, err := emitPeriodic(dir, st, e); err != nil || !ev || !sug {
		t.Fatalf("first emit: %v %v %v", ev, sug, err)
	}
	e.Period, e.Day = "2026-W50", "2026-12-13"
	if ev, sug, err := emitPeriodic(dir, st, e); err != nil || ev || sug {
		t.Fatalf("same target, action and evidence must not be written again: %v %v %v", ev, sug, err)
	}
	evs := readOverviewJSONL[PeriodicEvidenceRecord](t, filepath.Join(dir, PeriodicEvidenceFile))
	sugs := readOverviewJSONL[PeriodicSuggestionRecord](t, filepath.Join(dir, PeriodicSuggestionsFile))
	if len(evs) != 1 || len(sugs) != 1 {
		t.Fatalf("records: %d evidence, %d suggestions", len(evs), len(sugs))
	}
	if len(sugs[0].Provenance) != maxPeriodicCitations || sugs[0].ProvenanceTotal != 40 {
		t.Fatalf("provenance %d of %d", len(sugs[0].Provenance), sugs[0].ProvenanceTotal)
	}
}

func TestApplicabilityMergeNarrowOnly(t *testing.T) {
	p := &Pattern{Categories: []string{"health"}, OriginSpace: ""}
	if narrowOnly(nil, p, []string{"health"}, "") {
		t.Fatal("no change is no widening")
	}
	p.Categories, p.OriginSpace = []string{"finance", "health"}, "work"
	if narrowOnly(nil, p, []string{"health"}, "") || p.OriginSpace != "work" {
		t.Fatal("more categories and a new source space narrow and are kept")
	}
	p.Categories, p.OriginSpace = nil, ""
	if !narrowOnly(nil, p, []string{"health"}, "work") || !slices.Equal(p.Categories, []string{"health"}) || p.OriginSpace != "work" {
		t.Fatalf("a lost category and a cleared space are put back: %+v", p)
	}
}

// A new single-scene ordinary behavior contract stays a candidate without a
// promote suggestion; an existing used contract that passes the old gate but
// not the tightened one stays used with a suggestion; refresh keeps it as off
// does.
func TestApplicabilityMergeSingleSceneOrdinaryBehaviorGapAndExistingPreserved(t *testing.T) {
	clearApplicabilityEnv(t)
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	b1 := action("ord1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "run linter before staging config edits in ProjectAlpha")
	b1.Count = 6
	b1.Flags = []string{"durable"}
	b1.Leverage = &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonLasting}
	b2 := action("ord2", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-24", "check linter output before ProjectAlpha config edits")
	b2.Count = 6
	b2.Flags = []string{"durable"}
	b2.Leverage = &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonLasting}
	ex1 := action("ex1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-05", "include rollback section in ProjectAlpha notes")
	ex2 := action("ex2", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-06", "rollback section first in ProjectAlpha notes")
	mk := func() (*store.State, *State) {
		st := state(b1, b2, ex1, ex2)
		s := newState()
		s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
		s.Patterns["ov:existing-used"] = &Pattern{
			ID: "ov:existing-used", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
			Text: "Include rollback section in ProjectAlpha notes", EvidenceIDs: []string{"ex1", "ex2"},
			Created: "2026-11-15T00:00:00Z",
		}
		return st, s
	}
	m := stubFnModel(func(_ context.Context, r model.Request) (model.Response, error) {
		if r.Step == "overview_contracts" {
			var in contractInput
			_ = json.Unmarshal([]byte(r.User), &in)
			var newIDs []string
			for _, rl := range in.Rules {
				if strings.Contains(rl.Text, "linter") {
					newIDs = append(newIDs, rl.ID)
				}
			}
			out := contractOutput{}
			if len(newIDs) > 0 {
				out.Contracts = []contractProposal{{Rules: newIDs, Polarity: PolarityCheck, Text: "Run linter before ProjectAlpha config edits",
					Situation: "ProjectAlpha config edits", Choice: "Run linter first", Reason: "single-scene ordinary behavior rule"}}
			}
			b, _ := json.Marshal(out)
			return model.Response{Text: string(b)}, nil
		}
		return model.Response{Text: `{}`}, nil
	})
	st, s := mk()
	r := &Runner{M: m, Lang: "en", Now: func() time.Time { return fixedNow }, ApplicabilityMerge: ApplicabilityMergeOn, StateDir: dir}
	if _, err := r.Weekly(context.Background(), st, s, "2026-W49", ""); err != nil {
		t.Fatalf("Weekly on: %v", err)
	}
	exP := s.Patterns["ov:existing-used"]
	if exP.Lifecycle != Core || exP.Gate != "" || exP.Text != "Include rollback section in ProjectAlpha notes" {
		t.Fatalf("existing used pattern changed under on: %+v", exP)
	}
	var newP *Pattern
	for id, p := range s.Patterns {
		if id != "ov:existing-used" {
			newP = p
		}
	}
	if newP == nil || newP.Lifecycle != Candidate || newP.Gate != GateScenes {
		t.Fatalf("new single-scene pattern = %+v, want candidate/scenes", newP)
	}
	sawExisting := false
	for _, sg := range readOverviewJSONL[PeriodicSuggestionRecord](t, filepath.Join(dir, PeriodicSuggestionsFile)) {
		if sg.TargetID == newP.ID && sg.Action == SuggestionPromoteUniversal {
			t.Fatalf("single-scene candidate must not get promote_universal: %+v", sg)
		}
		if sg.TargetID == "ov:existing-used" && sg.Action == SuggestionSingleSceneNotUniversal {
			sawExisting = len(sg.Scenes) > 0 && len(sg.Provenance) > 0
		}
	}
	if !sawExisting {
		t.Fatal("expected single_scene_not_universal with scenes and provenance for the existing used pattern")
	}
	// Refresh: on keeps the stock exactly as off does.
	stOff, sOff := mk()
	RefreshWithOptions(stOff, sOff, fixedNow, RefreshOptions{ApplicabilityMerge: ApplicabilityMergeOff})
	RefreshWithOptions(st, s, fixedNow, RefreshOptions{ApplicabilityMerge: ApplicabilityMergeOn, StateDir: t.TempDir()})
	if got, want := s.Patterns["ov:existing-used"].Lifecycle, sOff.Patterns["ov:existing-used"].Lifecycle; got != want || got != Core {
		t.Fatalf("refresh on lifecycle %q, off %q, want core", got, want)
	}
}

// The same fixture run on and off: every pattern in use before the second week
// is in use after it in both modes (the stock follows the legacy rules).
func TestApplicabilityMergeOnOffUsedCounts(t *testing.T) {
	clearApplicabilityEnv(t)
	base := fixture()
	s0 := newState()
	if _, err := runner(&fakeModel{}).Weekly(context.Background(), base, s0, "2026-W47", ""); err != nil {
		t.Fatal(err)
	}
	startUsed := usedSet(s0)
	if len(startUsed) == 0 {
		t.Fatal("fixture has no used pattern")
	}
	used := map[string]map[string]bool{}
	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeOn} {
		st := fixture()
		s := s0.clone()
		r := runner(&fakeModel{})
		r.ApplicabilityMerge, r.StateDir = mode, t.TempDir()
		if _, err := r.Weekly(context.Background(), st, s, "2026-W48", ""); err != nil {
			t.Fatalf("Weekly %s: %v", mode, err)
		}
		used[mode] = usedSet(s)
	}
	for id := range startUsed {
		if used[ApplicabilityMergeOff][id] && !used[ApplicabilityMergeOn][id] {
			t.Fatalf("%s used under off but not under on", id)
		}
	}
}

// A drifting pattern is counted on under on, but retiring it is a suggestion;
// alike patterns are not merged; history-only patterns get no suggestion.
func TestApplicabilityMergeMonthlyStock(t *testing.T) {
	clearApplicabilityEnv(t)
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	e1 := action("m1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "summarize risks first")
	e2 := action("m2", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-11-18", "state risks up front")
	d1 := action("md1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "summarize open risks")
	eHist := action("mh1", entry.Interaction, "ProjectOld", entry.SrcChat, "2024-04-01", "legacy historical habit")
	eHist.Evidence[0].Era = entry.EraHistory
	st := state(e1, e2, d1, eHist)
	s := newState()
	s.Patterns["ov:m-keep"] = &Pattern{ID: "ov:m-keep", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Summarize risks before edits", EvidenceIDs: []string{"m1", "m2"}, Created: "2026-11-01T00:00:00Z"}
	s.Patterns["ov:m-dup"] = &Pattern{ID: "ov:m-dup", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "State risks up front before edits", EvidenceIDs: []string{"m1", "m2"}, Created: "2026-11-05T00:00:00Z"}
	s.Patterns["ov:m-drift"] = &Pattern{ID: "ov:m-drift", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Drifting,
		DriftMonths: 1, Text: "Summarize open risks first", EvidenceIDs: []string{"md1"}, Created: "2026-09-01T00:00:00Z"}
	s.Patterns["ov:m-hist"] = &Pattern{ID: "ov:m-hist", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Legacy historical habit", EvidenceIDs: []string{"mh1"}, Created: "2024-04-05T00:00:00Z"}
	merger := stubFnModel(func(_ context.Context, r model.Request) (model.Response, error) {
		switch r.Step {
		case "overview_merge":
			var in mergeInput
			_ = json.Unmarshal([]byte(r.User), &in)
			var keep, dup string
			for _, p := range in.Patterns {
				switch p.Text {
				case "Summarize risks before edits":
					keep = p.ID
				case "State risks up front before edits":
					dup = p.ID
				}
			}
			out := mergeOutput{}
			if keep != "" && dup != "" {
				out.Groups = []mergeGroup{{Keep: keep, Merge: []string{dup}, Text: "Summarize risks before edits", Reason: "same"}}
			}
			b, _ := json.Marshal(out)
			return model.Response{Text: string(b)}, nil
		case "overview_counter":
			var in counterInput
			_ = json.Unmarshal([]byte(r.User), &in)
			var o counterOutput
			for _, p := range in.Patterns {
				o.Verdicts = append(o.Verdicts, counterVerdict{ID: p.ID, Counters: []string{}, Reason: "none"})
			}
			b, _ := json.Marshal(o)
			return model.Response{Text: string(b)}, nil
		}
		return model.Response{Text: `{}`}, nil
	})
	r := &Runner{M: merger, Lang: "en", Now: func() time.Time { return fixedNow }, ApplicabilityMerge: ApplicabilityMergeOn, StateDir: dir}
	if _, err := r.Monthly(context.Background(), st, s, "2026-11", "2026-12-01"); err != nil {
		t.Fatalf("Monthly on: %v", err)
	}
	if p := s.Patterns["ov:m-dup"]; p.Lifecycle == Retired {
		t.Fatalf("on must not merge alike patterns: %+v", p)
	}
	if p := s.Patterns["ov:m-drift"]; p.Lifecycle != Drifting || p.DriftMonths != 2 {
		t.Fatalf("drifting pattern under on = %s/%d, want drifting/2", p.Lifecycle, p.DriftMonths)
	}
	var actions []string
	for _, sg := range readOverviewJSONL[PeriodicSuggestionRecord](t, filepath.Join(dir, PeriodicSuggestionsFile)) {
		if sg.TargetID == "ov:m-hist" {
			t.Fatalf("history-only pattern must not get a suggestion: %+v", sg)
		}
		actions = append(actions, sg.TargetID+"="+sg.Action)
	}
	for _, want := range []string{"ov:m-keep=monthly_merge", "ov:m-drift=drift_review"} {
		if !slices.Contains(actions, want) {
			t.Fatalf("missing suggestion %s in %v", want, actions)
		}
	}
}

// A counter-example review that overturns a used pattern leaves it in use
// under on and writes an overturn suggestion.
func TestApplicabilityMergeCounterOverturnIsSuggestion(t *testing.T) {
	clearApplicabilityEnv(t)
	st, s, p := reworkUsedPilot(t)
	dir := t.TempDir()
	m := &fakeModel{counter: func(in counterInput) counterOutput {
		var o counterOutput
		for _, cp := range in.Patterns {
			v := counterVerdict{ID: cp.ID, Overturned: true, Reason: "user stopped doing this", Counters: []string{}}
			if len(cp.Candidates) > 0 {
				v.Counters = []string{cp.Candidates[0].ID}
			}
			o.Verdicts = append(o.Verdicts, v)
		}
		return o
	}}
	r := runner(m)
	r.ApplicabilityMerge, r.StateDir = ApplicabilityMergeOn, dir
	run := &Run{Period: "2026-W48", Counts: map[string]int{}}
	if err := r.counterSearch(context.Background(), st, s, run, []string{p.ID}, "2026-11-30", "", "2026-11-30T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if p.Lifecycle == Retired {
		t.Fatalf("overturn retired a used pattern under on: %+v", p)
	}
	found := false
	for _, sg := range readOverviewJSONL[PeriodicSuggestionRecord](t, filepath.Join(dir, PeriodicSuggestionsFile)) {
		found = found || (sg.TargetID == p.ID && sg.Action == "overturn_review")
	}
	if !found {
		t.Fatal("expected an overturn_review suggestion")
	}
}

// A backtest (cutoff set) writes no sidecar or shadow file in any mode.
func TestApplicabilityMergeBacktestWritesNothing(t *testing.T) {
	clearApplicabilityEnv(t)
	for _, mode := range []string{ApplicabilityMergeShadow, ApplicabilityMergeOn} {
		dir := t.TempDir()
		r := runner(&fakeModel{})
		r.ApplicabilityMerge, r.StateDir = mode, dir
		if _, err := r.Weekly(context.Background(), fixture(), newState(), "2026-W47", "2026-11-23"); err != nil {
			t.Fatalf("backtest %s: %v", mode, err)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Fatalf("backtest under %s wrote %d files", mode, len(ents))
		}
	}
}

// Shadow appends one snapshot per weekly pass, of pattern ids; a refresh that
// finds nothing new appends nothing. The effective state equals off.
func TestApplicabilityMergeOverviewShadowSnapshots(t *testing.T) {
	clearApplicabilityEnv(t)
	dir := t.TempDir()
	stOff, sOff := fixture(), newState()
	if _, err := runner(&fakeModel{}).Weekly(context.Background(), stOff, sOff, "2026-W47", ""); err != nil {
		t.Fatal(err)
	}
	st, s := fixture(), newState()
	r := runner(&fakeModel{})
	r.ApplicabilityMerge, r.StateDir = ApplicabilityMergeShadow, dir
	if _, err := r.Weekly(context.Background(), st, s, "2026-W47", ""); err != nil {
		t.Fatal(err)
	}
	offJSON, _ := json.Marshal(sOff.Patterns)
	shJSON, _ := json.Marshal(s.Patterns)
	if string(offJSON) != string(shJSON) {
		t.Fatal("shadow changed the effective overview state")
	}
	path := filepath.Join(dir, OverviewShadowFile)
	snaps := readOverviewJSONL[OverviewShadowSnapshot](t, path)
	if len(snaps) != 1 || snaps[0].Pass != "overview_weekly" {
		t.Fatalf("weekly shadow snapshots: %+v", snaps)
	}
	used := usedSet(s)
	for _, id := range snaps[0].NewBlocked {
		if !used[id] {
			t.Fatalf("blocked new pattern %s is not in use", id)
		}
	}
	if snaps[0].Counts["new_patterns_blocked"] != len(snaps[0].NewBlocked) {
		t.Fatalf("snapshot counts are not set sizes: %+v", snaps[0])
	}
	opts := RefreshOptions{ApplicabilityMerge: ApplicabilityMergeShadow, StateDir: dir}
	RefreshWithOptions(st, s, now, opts)
	RefreshWithOptions(st, s, now, opts)
	refreshes := 0
	for _, sn := range readOverviewJSONL[OverviewShadowSnapshot](t, path) {
		if sn.Pass == "overview_refresh" {
			refreshes++
		}
	}
	if refreshes != 1 {
		t.Fatalf("unchanged refresh appended %d snapshots, want 1", refreshes)
	}
}
