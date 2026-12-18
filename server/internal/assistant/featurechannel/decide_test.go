package featurechannel_test

import (
	"slices"
	"testing"

	fc "github.com/nwverse/persona/server/internal/assistant/featurechannel"
)

// words is the test's own toggle and source visitor: it keeps the last word it was told.
type words struct{ word string }

func (w *words) VisitOn()          { w.word = "on" }
func (w *words) VisitOff()         { w.word = "off" }
func (w *words) VisitLock()        { w.word = "lock" }
func (w *words) VisitDependency()  { w.word = "dependency" }
func (w *words) VisitOverride()    { w.word = "override" }
func (w *words) VisitFiledefault() { w.word = "filedefault" }
func (w *words) VisitChannel()     { w.word = "channel" }
func (w *words) VisitRemoved()     { w.word = "removed" }

// stageWord is the test's own stage visitor: a removed stage reads "removed(on)" or "removed(off)".
type stageWord struct{ word string }

func (w *stageWord) VisitDev()        { w.word = "dev" }
func (w *stageWord) VisitBeta()       { w.word = "beta" }
func (w *stageWord) VisitStable()     { w.word = "stable" }
func (w *stageWord) VisitDeprecated() { w.word = "deprecated" }
func (w *stageWord) VisitRemoved(graduated fc.Toggle) {
	var g words
	graduated.Accept(&g)
	w.word = "removed(" + g.word + ")"
}

// answers is the test's own features visitor: one "<feature> <on|off> <source>" line per feature, and its stage, in
// the order it is told.
type answers struct {
	lines, stages, ons []string
}

func (a *answers) VisitFeature(f fc.Feature, stage fc.Stage, on fc.Toggle, from fc.Source) {
	var toggle, source words
	var st stageWord
	on.Accept(&toggle)
	from.Accept(&source)
	stage.Accept(&st)
	a.lines = append(a.lines, name(f)+" "+toggle.word+" "+source.word)
	a.stages = append(a.stages, st.word)
	a.ons = append(a.ons, toggle.word)
}

// name is the id of a feature these tests use, by its constructor; any other registered feature is "other".
func name(f fc.Feature) string {
	for _, known := range []struct {
		id string
		f  fc.Feature
	}{
		{"review_report", fc.FeatureReviewReport()}, {"verify_drawer", fc.FeatureVerifyDrawer()},
		{"code_projects", fc.FeatureCodeProjects()}, {"health_workspace", fc.FeatureHealthWorkspace()},
		{"health_dashboard", fc.FeatureHealthDashboard()},
	} {
		if f == known.f {
			return known.id
		}
	}
	return "other"
}

// decided is every answer of Decide(r, c), as lines.
func decided(r fc.Registry, c fc.Choices) []string {
	var a answers
	fc.Decide(r, c).Accept(&a)
	return a.lines
}

// one is a registry of one feature at stage s.
func one(f fc.Feature, s fc.Stage) fc.Registry {
	var r fc.Registry
	return r.With(fc.NewEntry(f, s))
}

func TestTheChannelOpensStagesUpToItself(t *testing.T) {
	f := fc.FeatureReviewReport()
	stages := []struct {
		name string
		s    fc.Stage
	}{{"dev", fc.StageDev()}, {"beta", fc.StageBeta()}, {"stable", fc.StageStable()}, {"deprecated", fc.StageDeprecated()}}
	channels := []struct {
		name string
		c    fc.Channel
		open []string // the stages the channel turns on
	}{
		{"stable", fc.ChannelStable(), []string{"stable", "deprecated"}},
		{"beta", fc.ChannelBeta(), []string{"beta", "stable", "deprecated"}},
		{"dev", fc.ChannelDev(), []string{"dev", "beta", "stable", "deprecated"}},
	}
	for _, channel := range channels {
		for _, stage := range stages {
			want := "review_report off channel"
			if slices.Contains(channel.open, stage.name) {
				want = "review_report on channel"
			}
			if got := decided(one(f, stage.s), fc.NewChoices(channel.c)); !slices.Equal(got, []string{want}) {
				t.Errorf("%s feature on the %s channel: got %q, want %q", stage.name, channel.name, got, want)
			}
		}
	}
}

func TestEachWordWinsOverTheOnesAfterIt(t *testing.T) {
	f := fc.FeatureReviewReport()
	beta := fc.NewChoices(fc.ChannelBeta()) // turns a beta feature on, so each word below is seen to win
	cases := []struct {
		name        string
		stage       fc.Stage
		needsModule bool
		c           fc.Choices
		want        string
	}{
		{"a removed feature keeps its graduated value over a lock", fc.StageRemoved(fc.ToggleOn()), false,
			beta.WithLock(f, fc.ToggleOff()), "review_report on removed"},
		{"a lock wins over a module that is off", fc.StageBeta(), true,
			beta.WithLock(f, fc.ToggleOn()), "review_report on lock"},
		{"a module that is off wins over an explicit choice", fc.StageBeta(), true,
			beta.WithOverride(f, fc.ToggleOn()), "review_report off dependency"},
		{"an explicit choice wins over a manager.json default", fc.StageBeta(), false,
			beta.WithFileDefault(f, fc.ToggleOn()).WithOverride(f, fc.ToggleOff()), "review_report off override"},
		{"a manager.json default wins over the channel", fc.StageBeta(), false,
			beta.WithFileDefault(f, fc.ToggleOff()), "review_report off filedefault"},
		{"a later word of one kind replaces an earlier one", fc.StageBeta(), false,
			beta.WithOverride(f, fc.ToggleOff()).WithOverride(f, fc.ToggleOn()), "review_report on override"},
		{"a dev feature stays off on beta unless chosen", fc.StageDev(), false, beta, "review_report off channel"},
		{"an explicit choice turns a dev feature on", fc.StageDev(), false,
			beta.WithOverride(f, fc.ToggleOn()), "review_report on override"},
	}
	for _, tc := range cases {
		entry := fc.NewEntry(f, tc.stage)
		if tc.needsModule {
			entry = entry.NeedingModule(fc.ModuleHealth())
		}
		var r fc.Registry
		if got := decided(r.With(entry), tc.c); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDependenciesTurnAFeatureOff(t *testing.T) {
	base, dependent := fc.FeatureHealthWorkspace(), fc.FeatureHealthDashboard()
	var r fc.Registry
	r = r.With(fc.NewEntry(dependent, fc.StageBeta()).Needing(base).NeedingModule(fc.ModuleHealth()))
	r = r.With(fc.NewEntry(base, fc.StageBeta()))
	health := fc.NewChoices(fc.ChannelBeta()).WithModule(fc.ModuleHealth())
	cases := []struct {
		name string
		c    fc.Choices
		want []string
	}{
		{"both on, whatever the order", health,
			[]string{"health_dashboard on channel", "health_workspace on channel"}},
		{"the module is off", fc.NewChoices(fc.ChannelBeta()),
			[]string{"health_dashboard off dependency", "health_workspace on channel"}},
		{"the needed feature is off", health.WithOverride(base, fc.ToggleOff()),
			[]string{"health_dashboard off dependency", "health_workspace off override"}},
		{"an explicit choice cannot turn on what a dependency holds off", health.WithOverride(base, fc.ToggleOff()).
			WithOverride(dependent, fc.ToggleOn()), []string{"health_dashboard off dependency", "health_workspace off override"}},
	}
	for _, tc := range cases {
		if got := decided(r, tc.c); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOnAnswersEachFeature(t *testing.T) {
	r := one(fc.FeatureReviewReport(), fc.StageStable())
	r = r.With(fc.NewEntry(fc.FeatureVerifyDrawer(), fc.StageDev()))
	got := fc.Decide(r, fc.NewChoices(fc.ChannelStable()))
	if !got.On(fc.FeatureReviewReport()) || got.On(fc.FeatureVerifyDrawer()) {
		t.Error("On disagrees with the decision")
	}
	raises(t, "featurechannel.Features.On: a feature the registry does not hold: code_projects",
		func() { got.On(fc.FeatureCodeProjects()) })
}

func TestProgrammerErrorsAreDefects(t *testing.T) {
	var noFeature fc.Feature
	var noToggle fc.Toggle
	var noChoices fc.Choices
	var noModule fc.Module
	var noChannel fc.Channel
	f := fc.FeatureReviewReport()
	stable := fc.NewChoices(fc.ChannelStable())
	raises(t, "featurechannel.NewEntry: the zero Feature", func() { fc.NewEntry(noFeature, fc.StageBeta()) })
	raises(t, "featurechannel.NewEntry: the zero Stage", func() { fc.NewEntry(f, nil) })
	raises(t, "featurechannel.Entry.Needing: the zero Feature", func() { fc.NewEntry(f, fc.StageBeta()).Needing(noFeature) })
	raises(t, "featurechannel.Entry.NeedingModule: the zero Module",
		func() { fc.NewEntry(f, fc.StageBeta()).NeedingModule(noModule) })
	var noEntry fc.Entry
	raises(t, "featurechannel.Registry.With: the zero Entry", func() { one(f, fc.StageBeta()).With(noEntry) })
	raises(t, "featurechannel.Registry.With: a feature the registry already holds: review_report",
		func() { one(f, fc.StageBeta()).With(fc.NewEntry(f, fc.StageDev())) })
	raises(t, "featurechannel.NewChoices: the zero Channel", func() { fc.NewChoices(noChannel) })
	raises(t, "featurechannel.Choices.WithModule: the zero Module", func() { stable.WithModule(noModule) })
	raises(t, "featurechannel.Choices.WithOverride: the zero Toggle", func() { stable.WithOverride(f, noToggle) })
	raises(t, "featurechannel.Choices.WithLock: the zero Feature", func() { stable.WithLock(noFeature, fc.ToggleOn()) })
	raises(t, "featurechannel.Decide: the zero Choices", func() { fc.Decide(one(f, fc.StageBeta()), noChoices) })
	raises(t, "featurechannel.Decide: a needed feature the registry does not hold: verify_drawer", func() {
		var r fc.Registry
		fc.Decide(r.With(fc.NewEntry(f, fc.StageBeta()).Needing(fc.FeatureVerifyDrawer())), stable)
	})
	raises(t, "featurechannel.Decide: a cycle of needs through review_report", func() {
		var r fc.Registry
		r = r.With(fc.NewEntry(f, fc.StageBeta()).Needing(fc.FeatureVerifyDrawer()))
		fc.Decide(r.With(fc.NewEntry(fc.FeatureVerifyDrawer(), fc.StageBeta()).Needing(f)), stable)
	})
}

// The registered features, as spec/features.yaml stages them: with nothing chosen, a dev feature is never on in the
// stable or beta channel, a beta one is on from beta, stable and deprecated ones always, and a removed one keeps its
// graduated value.
func TestTheRegisteredFeaturesFollowTheChannelRule(t *testing.T) {
	for _, channel := range []struct {
		name string
		c    fc.Channel
		open []string
	}{
		{"stable", fc.ChannelStable(), []string{"stable", "deprecated"}},
		{"beta", fc.ChannelBeta(), []string{"beta", "stable", "deprecated"}},
		{"dev", fc.ChannelDev(), []string{"dev", "beta", "stable", "deprecated"}},
	} {
		var got answers
		fc.Decide(fc.RegistryAll(), fc.NewChoices(channel.c).WithModule(fc.ModuleHealth())).Accept(&got)
		if len(got.lines) == 0 {
			t.Fatal("RegistryAll holds no feature")
		}
		for i, stage := range got.stages {
			want := "off"
			switch {
			case stage == "removed(on)":
				want = "on"
			case slices.Contains(channel.open, stage):
				want = "on"
			}
			if got.ons[i] != want {
				t.Errorf("%s channel: %s (%s), want %s", channel.name, got.lines[i], stage, want)
			}
		}
	}
}
