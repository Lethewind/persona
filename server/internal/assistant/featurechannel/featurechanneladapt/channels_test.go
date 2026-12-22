package featurechanneladapt

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// decision is the decision Channels lists for id, failing the test when it lists none.
func decision(t *testing.T, view assistantwire.FeatureChannels, id string) assistantwire.FeatureDecision {
	t.Helper()
	for _, d := range view.Features {
		if d.Feature == id {
			return d
		}
	}
	t.Fatalf("Channels does not list %s", id)
	return assistantwire.FeatureDecision{}
}

// A manager that chose nothing is on stable: Channels lists every feature it decides, in the registry's order, with
// what stable turns on, and leaves out removed features and those manager.json or the environment still decide.
func TestChannelsListsTheFeaturesTheManagerDecides(t *testing.T) {
	view := Channels(assistantwire.UILabs{}, Record{}, true)
	if view.FeatureChannel != "stable" {
		t.Fatalf("channel %q, want stable", view.FeatureChannel)
	}
	if got, want := len(view.Features), len(managerFields())+len(deviceFeatures()); got != want {
		t.Fatalf("%d features listed, want %d", got, want)
	}
	if first := view.Features[0]; first.Feature != "sidebar_keep_place" || first.Stage != "beta" || first.Effective ||
		first.Source != "channel" {
		t.Fatalf("first feature %+v, want sidebar_keep_place, beta, off by the channel", first)
	}
	for _, d := range view.Features {
		if d.Stage == "stable" && !d.Effective {
			t.Errorf("%s %+v, want a stable feature that stable turns on", d.Feature, d)
		}
		// removed features (terminal_webgl graduated, todo_detail_layout withdrawn, #36568) are not listed
		if slices.Contains([]string{"tasks_kernel", "terminal_webgl", "todo_detail_layout", "memory_dreaming", "sota_tool_surface", "attention_decay"}, d.Feature) {
			t.Errorf("Channels lists %s", d.Feature)
		}
	}
}

// On beta, every beta feature the owner did not choose is on; an explicit choice still wins, and dev features stay
// off.
func TestBetaTurnsOnTheBetaFeaturesTheOwnerDidNotChoose(t *testing.T) {
	labs, r := settingsWith(t, "review_report", "false")
	r.FeatureChannel = "beta"
	view := Channels(labs, r, false)
	if view.FeatureChannel != "beta" {
		t.Fatalf("channel %q, want beta", view.FeatureChannel)
	}
	if d := decision(t, view, "review_report"); d.Effective || d.Source != "override" {
		t.Errorf("review_report %+v, want off by the owner's choice", d)
	}
	if d := decision(t, view, "verify_drawer"); !d.Effective || d.Source != "channel" {
		t.Errorf("verify_drawer %+v, want on by the channel", d)
	}
	if d := decision(t, view, "visual_answers_lane2b"); d.Effective || d.Stage != "dev" {
		t.Errorf("visual_answers_lane2b %+v, want a dev feature beta leaves off", d)
	}
	if !FromSettings(r.Channel(), labs, r).On(featurechannel.FeatureVerifyDrawer()) {
		t.Error("the manager's own read of a beta feature is off on beta")
	}
}

// For each other channel, Channels lists what moving there turns on and off, leaving out what the owner chose.
func TestChannelsSaysWhatEachOtherChannelChanges(t *testing.T) {
	labs, r := settingsWith(t, "review_report", "false")
	stable := Channels(labs, r, false)
	if _, listed := stable.FeatureChannelChanges["stable"]; listed || len(stable.FeatureChannelChanges) != 2 {
		t.Fatalf("changes %v, want beta and dev only", stable.FeatureChannelChanges)
	}
	beta, dev := stable.FeatureChannelChanges["beta"], stable.FeatureChannelChanges["dev"]
	if !slices.Contains(beta.On, "verify_drawer") || slices.Contains(beta.On, "review_report") || len(beta.Off) != 0 {
		t.Errorf("moving to beta %+v, want verify_drawer on, review_report untouched, nothing off", beta)
	}
	if !slices.Contains(dev.On, "visual_answers_lane2b") || slices.Contains(beta.On, "visual_answers_lane2b") {
		t.Errorf("dev %+v and beta %+v: only dev turns on the dev feature", dev, beta)
	}
	r.FeatureChannel = "beta"
	back := Channels(labs, r, false).FeatureChannelChanges["stable"]
	if !slices.Contains(back.Off, "verify_drawer") || len(back.On) != 0 {
		t.Errorf("moving back to stable %+v, want verify_drawer off and nothing on", back)
	}
}

// A channel this version does not know, such as one a newer version wrote, is stable.
func TestAnUnknownStoredChannelIsStable(t *testing.T) {
	r := Record{FeatureChannel: "canary"}
	if r.Channel() != featurechannel.ChannelStable() {
		t.Fatal("an unknown stored channel is not stable")
	}
	if view := Channels(assistantwire.UILabs{}, r, false); view.FeatureChannel != "stable" {
		t.Fatalf("channel %q, want stable", view.FeatureChannel)
	}
}

// A feature that needs the Health module is not listed while the manager does not run it, so a switched-off module's
// settings stay out of the view; with the module, the owner's choice decides it.
func TestHealthFeaturesNeedTheModule(t *testing.T) {
	labs, r := settingsWith(t, "health_main_chat", "true")
	for _, d := range Channels(labs, r, false).Features {
		if slices.Contains([]string{"health_main_chat", "health_strength_atlas", "health_dashboard"}, d.Feature) {
			t.Errorf("without Health, Channels lists %s", d.Feature)
		}
	}
	if d := decision(t, Channels(labs, r, true), "health_main_chat"); !d.Effective || d.Source != "override" {
		t.Errorf("with Health %+v, want on by the owner's choice", d)
	}
	if !FromSettings(featurechannel.ChannelStable(), labs, r, featurechannel.ModuleHealth()).On(featurechannel.FeatureHealthMainChat()) ||
		FromSettings(featurechannel.ChannelStable(), labs, r).On(featurechannel.FeatureHealthMainChat()) {
		t.Error("health_main_chat does not follow the module")
	}
}

// Each listed feature says what turning it on costs: "model" exactly for the features the registry says make model
// calls, "none" for the rest, on every channel.
func TestChannelsSaysWhichFeaturesMakeModelCalls(t *testing.T) {
	view := Channels(assistantwire.UILabs{}, Record{}, true)
	if d := decision(t, view, "timeline_highlights"); d.Cost != "model" {
		t.Errorf("timeline_highlights costs %q, want model", d.Cost)
	}
	if d := decision(t, view, "review_report"); d.Cost != "none" {
		t.Errorf("review_report costs %q, want none", d.Cost)
	}
	r := Record{}
	for _, channel := range []string{"stable", "beta", "dev"} {
		r.FeatureChannel = channel
		for _, d := range Channels(assistantwire.UILabs{}, r, true).Features {
			want := "none"
			if slices.ContainsFunc(modelCallers(), func(f featurechannel.Feature) bool { return f.Wire() == d.Feature }) {
				want = "model"
			}
			if d.Cost != want {
				t.Errorf("on %s, %s costs %q, want %q", channel, d.Feature, d.Cost, want)
			}
		}
	}
}
