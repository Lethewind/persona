package featurechannel_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
)

// someFeature is a valid feature.
func someFeature(t *testing.T) featurechannel.Feature {
	t.Helper()
	return domaintest.Ok(t, featurechannel.ParseFeature("review_report"))
}

// someModule is a valid module.
func someModule(t *testing.T) featurechannel.Module {
	t.Helper()
	return domaintest.Ok(t, featurechannel.ParseModule("module 1"))
}

// raises fails the test unless do raises the defect want ("<op>: <cause>").
func raises(t *testing.T, want string, do func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if d, ok := r.(defect.Defect); !ok || d.Error() != want {
			t.Errorf("raised %v, want the defect %q", r, want)
		}
	}()
	do()
}

func TestParseFeatureNeverMakesTheZeroFeature(t *testing.T) {
	var zero featurechannel.Feature
	if someFeature(t) == zero {
		t.Error("ParseFeature made the zero Feature")
	}
}

func TestParseFeatureRefusesInvalidInput(t *testing.T) {
	got := domaintest.Fails(t, featurechannel.ParseFeature(" "))
	if want := "invalid featurechannel.feature.empty feature"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	got = domaintest.Fails(t, featurechannel.ParseFeature("not_registered"))
	if want := "invalid featurechannel.feature.unknown feature"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestParseFeatureIsTheGeneratedConstructor(t *testing.T) {
	if someFeature(t) != featurechannel.FeatureReviewReport() {
		t.Error("ParseFeature(review_report) is not FeatureReviewReport()")
	}
}

func TestParseModuleNeverMakesTheZeroModule(t *testing.T) {
	var zero featurechannel.Module
	if someModule(t) == zero {
		t.Error("ParseModule made the zero Module")
	}
}

func TestParseModuleRefusesInvalidInput(t *testing.T) {
	got := domaintest.Fails(t, featurechannel.ParseModule(" "))
	if want := "invalid featurechannel.module.empty module"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTheZeroToggleIsADefect(t *testing.T) {
	var zero featurechannel.Toggle
	raises(t, "featurechannel.Toggle.Accept: the zero Toggle", func() { zero.Accept(nil) })
}

// toggleNames is the test's own visitor: it keeps the name of each toggle it is told.
type toggleNames struct{ names []string }

func (r *toggleNames) VisitOn()  { r.names = append(r.names, "on") }
func (r *toggleNames) VisitOff() { r.names = append(r.names, "off") }

func TestToggleAcceptTellsEachToggle(t *testing.T) {
	var got toggleNames
	for _, x := range []featurechannel.Toggle{featurechannel.ToggleOn(), featurechannel.ToggleOff()} {
		x.Accept(&got)
	}
	if want := []string{"on", "off"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestTheZeroChannelIsADefect(t *testing.T) {
	var zero featurechannel.Channel
	raises(t, "featurechannel.Channel.Accept: the zero Channel", func() { zero.Accept(nil) })
}

// channelNames is the test's own visitor: it keeps the name of each channel it is told.
type channelNames struct{ names []string }

func (r *channelNames) VisitStable() { r.names = append(r.names, "stable") }
func (r *channelNames) VisitBeta()   { r.names = append(r.names, "beta") }
func (r *channelNames) VisitDev()    { r.names = append(r.names, "dev") }

func TestChannelAcceptTellsEachChannel(t *testing.T) {
	var got channelNames
	for _, x := range []featurechannel.Channel{featurechannel.ChannelStable(), featurechannel.ChannelBeta(), featurechannel.ChannelDev()} {
		x.Accept(&got)
	}
	if want := []string{"stable", "beta", "dev"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestTheZeroSourceIsADefect(t *testing.T) {
	var zero featurechannel.Source
	raises(t, "featurechannel.Source.Accept: the zero Source", func() { zero.Accept(nil) })
}

// sourceNames is the test's own visitor: it keeps the name of each source it is told.
type sourceNames struct{ names []string }

func (r *sourceNames) VisitLock()        { r.names = append(r.names, "lock") }
func (r *sourceNames) VisitDependency()  { r.names = append(r.names, "dependency") }
func (r *sourceNames) VisitOverride()    { r.names = append(r.names, "override") }
func (r *sourceNames) VisitFiledefault() { r.names = append(r.names, "filedefault") }
func (r *sourceNames) VisitChannel()     { r.names = append(r.names, "channel") }
func (r *sourceNames) VisitRemoved()     { r.names = append(r.names, "removed") }

func TestSourceAcceptTellsEachSource(t *testing.T) {
	var got sourceNames
	for _, x := range []featurechannel.Source{featurechannel.SourceLock(), featurechannel.SourceDependency(), featurechannel.SourceOverride(), featurechannel.SourceFiledefault(), featurechannel.SourceChannel(), featurechannel.SourceRemoved()} {
		x.Accept(&got)
	}
	if want := []string{"lock", "dependency", "override", "filedefault", "channel", "removed"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}

func TestStageRefusesPayloadsThatAreNoValue(t *testing.T) {
	var noToggle featurechannel.Toggle
	raises(t, "featurechannel.StageRemoved: the zero Toggle", func() { featurechannel.StageRemoved(noToggle) })
}

// stageNames is the test's own visitor: it keeps the name of each stage it is told.
type stageNames struct{ names []string }

func (r *stageNames) VisitDev()                          { r.names = append(r.names, "dev") }
func (r *stageNames) VisitBeta()                         { r.names = append(r.names, "beta") }
func (r *stageNames) VisitStable()                       { r.names = append(r.names, "stable") }
func (r *stageNames) VisitDeprecated()                   { r.names = append(r.names, "deprecated") }
func (r *stageNames) VisitRemoved(featurechannel.Toggle) { r.names = append(r.names, "removed") }

func TestStageAcceptTellsEachStage(t *testing.T) {
	var got stageNames
	for _, x := range []featurechannel.Stage{featurechannel.StageDev(), featurechannel.StageBeta(), featurechannel.StageStable(), featurechannel.StageDeprecated(), featurechannel.StageRemoved(featurechannel.ToggleOn())} {
		x.Accept(&got)
	}
	if want := []string{"dev", "beta", "stable", "deprecated", "removed"}; !slices.Equal(got.names, want) {
		t.Errorf("Accept told %q, want %q", got.names, want)
	}
}
