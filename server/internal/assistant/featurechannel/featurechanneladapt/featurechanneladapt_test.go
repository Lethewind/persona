package featurechanneladapt_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel/featurechanneladapt"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
)

func TestFeatureFromWireKnowsOnlyRegisteredFeatures(t *testing.T) {
	got := domaintest.Ok(t, featurechanneladapt.FeatureFromWire("review_report"))
	if got != featurechannel.FeatureReviewReport() {
		t.Errorf("review_report parsed as %s", featurechanneladapt.Log(got))
	}
	if want, f := "invalid featurechannel.feature.unknown feature",
		domaintest.Fails(t, featurechanneladapt.FeatureFromWire("not_registered")); f != want {
		t.Errorf("got %q, want %q", f, want)
	}
}

func TestModuleFromWireRefusesAnEmptyID(t *testing.T) {
	if got := domaintest.Ok(t, featurechanneladapt.ModuleFromWire("health")); got != featurechannel.ModuleHealth() {
		t.Error("health is not ModuleHealth()")
	}
	if want, f := "invalid featurechannel.module.empty module",
		domaintest.Fails(t, featurechanneladapt.ModuleFromWire("")); f != want {
		t.Errorf("got %q, want %q", f, want)
	}
}

func TestChannelFromWireKnowsThreeChannels(t *testing.T) {
	cases := []struct {
		value string
		want  featurechannel.Channel
	}{{"stable", featurechannel.ChannelStable()}, {"beta", featurechannel.ChannelBeta()}, {"dev", featurechannel.ChannelDev()}}
	for _, tc := range cases {
		got := featurechanneladapt.ChannelFromWire(tc.value)
		if got.IsNone() {
			t.Errorf("%q is no channel", tc.value)
			continue
		}
		got.Match(func(c featurechannel.Channel) {
			if c != tc.want {
				t.Errorf("%q is the wrong channel", tc.value)
			}
		}, func() {})
	}
	for _, value := range []string{"", "Stable", "canary", "release"} {
		if !featurechanneladapt.ChannelFromWire(value).IsNone() {
			t.Errorf("%q should be no channel", value)
		}
	}
}
