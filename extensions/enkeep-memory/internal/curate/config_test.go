package curate

import (
	"slices"
	"testing"
)

// The settings renamed in 0.2.0 (the hub's install preview took admit_all_below_tokens and private_keywords for
// secrets) still count when a hub kept a configuration saved under the old names; privacy keywords from both names
// are kept.
func TestConfigOldNames(t *testing.T) {
	c, err := ParseConfig([]byte(`{"admit_all_below_tokens": 5000, "private_keywords": ["体检", "工资"], "privacy_keywords": ["工资", "病历"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.AdmitAllBelowTokens != 5000 {
		t.Errorf("admit_all_below from the old name: %d", c.AdmitAllBelowTokens)
	}
	for _, k := range []string{"体检", "工资", "病历"} {
		if !slices.Contains(c.PrivateKeywords, k) {
			t.Errorf("privacy keyword %q lost: %v", k, c.PrivateKeywords)
		}
	}
	if len(c.PrivateKeywords) != 3 {
		t.Errorf("duplicates: %v", c.PrivateKeywords)
	}
	// A value set under the new name wins over the old one.
	c, _ = ParseConfig([]byte(`{"admit_all_below_tokens": 5000, "admit_all_below": 800}`))
	if c.AdmitAllBelowTokens != 800 {
		t.Errorf("the new name: %d", c.AdmitAllBelowTokens)
	}
	// Neither: the default.
	c, _ = ParseConfig([]byte(`{}`))
	if c.AdmitAllBelowTokens != Defaults().AdmitAllBelowTokens || len(c.PrivateKeywords) != 0 {
		t.Errorf("defaults: %+v", c)
	}
}

// The model route: defaults have no hardcoded model ids (Route() is nil until models are configured);
// "purpose" also turns the chain off; explicit model settings enable chain routing.
func TestConfigRoute(t *testing.T) {
	d := Defaults()
	if d.ModelLong != "" || d.ModelShort != "" || d.ModelLongAbove != 16000 {
		t.Fatalf("default model settings %+v", d)
	}
	if rt := d.Route(); rt != nil {
		t.Fatalf("default route with no configured models = %+v, want nil", rt)
	}
	c, err := ParseConfig([]byte(`{"model_route": "purpose", "model_long": "m-long", "model_short": "m-short"}`))
	if err != nil || c.Route() != nil {
		t.Fatalf("purpose: %+v %v", c.Route(), err)
	}
	c, err = ParseConfig([]byte(`{"model_long": "m-long", "model_short": "m-short"}`))
	if err != nil {
		t.Fatal(err)
	}
	if rt := c.Route(); rt == nil || rt.Long != "m-long" || rt.Short != "m-short" || rt.LongAbove != 16000 {
		t.Fatalf("explicit long/short: %+v", rt)
	}
	c, err = ParseConfig([]byte(`{"model_primary": ["m1", "m2"], "model_long_above": 8000}`))
	if err != nil || !slices.Equal(c.Route().Primary, []string{"m1", "m2"}) || c.Route().LongAbove != 8000 {
		t.Fatalf("set: %+v %v", c.Route(), err)
	}
	c, err = ParseConfig([]byte(`{"model_primary": [], "model_long": "", "model_short": ""}`))
	if err != nil || c.Route() != nil {
		t.Fatalf("no models: %+v %v", c.Route(), err)
	}
}

// Tier 1 person_card safe auto-writeback is enabled by default while explicit [] still opts out.
func TestConfigDefaultAutoApplyKinds(t *testing.T) {
	if got := Defaults().AutoApplyKinds; !slices.Equal(got, []string{"person_card"}) {
		t.Fatalf("Defaults().AutoApplyKinds = %v, want [person_card]", got)
	}
	c, err := ParseConfig([]byte(`{}`))
	if err != nil || !slices.Equal(c.AutoApplyKinds, []string{"person_card"}) {
		t.Fatalf("omitted auto_apply_kinds: %v %v", c.AutoApplyKinds, err)
	}
	c, err = ParseConfig([]byte(`{"auto_apply_kinds": []}`))
	if err != nil || len(c.AutoApplyKinds) != 0 {
		t.Fatalf("explicit empty opt-out should disable auto_apply_kinds, got %v %v", c.AutoApplyKinds, err)
	}
}

// Focus Roster defaults to Top 25 and dual-channel people portrait export is enabled by default.
func TestConfigV05PeopleDefaults(t *testing.T) {
	d := Defaults()
	if d.FocusPeopleLimit != 25 || d.FocusLimit() != 25 {
		t.Fatalf("default FocusPeopleLimit = %d (FocusLimit=%d), want 25", d.FocusPeopleLimit, d.FocusLimit())
	}
	if !d.PeoplePortraitDualChannel {
		t.Fatalf("default PeoplePortraitDualChannel = false, want true")
	}
	c, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.FocusLimit() != 25 || !c.PeoplePortraitDualChannel {
		t.Fatalf("omitted v0.5 people config = %+v", c)
	}
	c, err = ParseConfig([]byte(`{"focus_people_limit": 40, "people_portrait_dual_channel": false}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.FocusLimit() != 40 || c.PeoplePortraitDualChannel {
		t.Fatalf("explicit v0.5 people config = %+v", c)
	}
	c, err = ParseConfig([]byte(`{"focus_people_limit": 2}`))
	if err != nil || c.FocusLimit() != 5 {
		t.Fatalf("clamped min FocusLimit = %d, err=%v, want 5", c.FocusLimit(), err)
	}
}

func TestMainPipelineMaxTokens(t *testing.T) {
	if dailyMaxTokens != 16384 {
		t.Errorf("dailyMaxTokens = %d, want 16384", dailyMaxTokens)
	}
	if consolidateMaxTokens != 16384 {
		t.Errorf("consolidateMaxTokens = %d, want 16384", consolidateMaxTokens)
	}
	if abstractMaxTokens != 12000 {
		t.Errorf("abstractMaxTokens = %d, want 12000", abstractMaxTokens)
	}
	if mergeMaxTokens != 12000 {
		t.Errorf("mergeMaxTokens = %d, want 12000", mergeMaxTokens)
	}
	if cardMaxTokens != 12000 {
		t.Errorf("cardMaxTokens = %d, want 12000", cardMaxTokens)
	}
}

func TestConfigModelEffort(t *testing.T) {
	if got := Defaults().ModelEffort; got != "" {
		t.Fatalf("Defaults().ModelEffort = %q, want empty", got)
	}
	c, err := ParseConfig([]byte(`{"model_long":"synth-long","model_short":"synth-short"}`))
	if err != nil {
		t.Fatalf("ParseConfig default model_effort: %v", err)
	}
	if c.ModelEffort != "" {
		t.Fatalf("omitted model_effort = %q, want empty", c.ModelEffort)
	}
	if rt := c.Route(); rt == nil || rt.Effort != "" {
		t.Fatalf("Route().Effort = %+v, want empty", rt)
	}

	for _, tc := range []struct {
		raw  string
		want string
	}{
		{raw: "", want: ""},
		{raw: "off", want: "off"},
		{raw: "low", want: "low"},
		{raw: " MEDIUM ", want: "medium"},
		{raw: "High", want: "high"},
		{raw: "xhigh", want: "xhigh"},
		{raw: "max", want: "max"},
	} {
		parsed, err := ParseConfig([]byte(`{"model_long":"synth-long","model_effort":"` + tc.raw + `"}`))
		if err != nil {
			t.Fatalf("ParseConfig(model_effort=%q): %v", tc.raw, err)
		}
		if parsed.ModelEffort != tc.want {
			t.Errorf("ModelEffort(%q) = %q, want %q", tc.raw, parsed.ModelEffort, tc.want)
		}
		if rt := parsed.Route(); rt == nil || rt.Effort != tc.want {
			t.Errorf("Route(%q).Effort = %+v, want %q", tc.raw, rt, tc.want)
		}
	}

	for _, bad := range []string{"minimal", "ultra", "invalid"} {
		if _, err := ParseConfig([]byte(`{"model_effort":"` + bad + `"}`)); err == nil {
			t.Errorf("ParseConfig(model_effort=%q) succeeded, want error", bad)
		}
		if got := NormalizeModelEffort(bad); got != "" {
			t.Errorf("NormalizeModelEffort(%q) = %q, want empty", bad, got)
		}
	}
}
