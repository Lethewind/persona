package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
)

func TestAppOverviewPrincipleV2ConfigAndHotReload(t *testing.T) {
	t.Setenv(curate.OverviewPrincipleV2Env, "")

	if got := curate.Defaults().OverviewPrincipleV2; got != curate.OverviewPrincipleV2Off {
		t.Fatalf("default overview_principle_v2 = %q, want off", got)
	}

	// Valid off and shadow values parse cleanly with no error.
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{raw: `{}`, want: curate.OverviewPrincipleV2Off},
		{raw: `{"overview_principle_v2":"off"}`, want: curate.OverviewPrincipleV2Off},
		{raw: `{"overview_principle_v2":"shadow"}`, want: curate.OverviewPrincipleV2Shadow},
	} {
		cfg, err := parseAppConfig(json.RawMessage(tc.raw))
		if err != nil {
			t.Fatalf("parseAppConfig(%s): %v", tc.raw, err)
		}
		if cfg.OverviewPrincipleV2 != tc.want || cfg.OverviewPrincipleV2Error != "" {
			t.Fatalf("parseAppConfig(%s): mode=%q err=%q, want %q and empty error", tc.raw, cfg.OverviewPrincipleV2, cfg.OverviewPrincipleV2Error, tc.want)
		}
	}

	// Invalid values (including "on") are config errors that fall back to "off" (never folded to "shadow").
	for _, bad := range []string{"on", "ON", "bogus"} {
		raw := json.RawMessage(`{"overview_principle_v2":"` + bad + `"}`)
		cfg, err := parseAppConfig(raw)
		if err != nil {
			t.Fatalf("parseAppConfig(%q) returned fatal err: %v", bad, err)
		}
		if cfg.OverviewPrincipleV2 != curate.OverviewPrincipleV2Off {
			t.Fatalf("invalid %q: mode=%q, want off", bad, cfg.OverviewPrincipleV2)
		}
		if !strings.Contains(cfg.OverviewPrincipleV2Error, "want off or shadow") {
			t.Fatalf("invalid %q: expected reported config error, got %q", bad, cfg.OverviewPrincipleV2Error)
		}
		mode, source, rerr := cfg.ResolveOverviewPrincipleV2()
		if mode != curate.OverviewPrincipleV2Off || source != "config" || rerr == nil {
			t.Fatalf("ResolveOverviewPrincipleV2(%q): mode=%q source=%q err=%v", bad, mode, source, rerr)
		}
	}

	// Hot-reload via UpdateConfig propagates to overviewRunner().
	a := &app{c: &curate.Curator{Cfg: curate.Defaults(), Loc: time.UTC}}
	if got := a.overviewRunner().OverviewPrincipleV2; got != curate.OverviewPrincipleV2Off {
		t.Fatalf("initial runner mode = %q, want off", got)
	}
	if err := a.UpdateConfig(json.RawMessage(`{"overview_principle_v2":"shadow"}`)); err != nil {
		t.Fatalf("UpdateConfig(shadow): %v", err)
	}
	if got := a.overviewRunner().OverviewPrincipleV2; got != curate.OverviewPrincipleV2Shadow {
		t.Fatalf("after UpdateConfig(shadow): runner mode = %q, want shadow", got)
	}
	if err := a.UpdateConfig(json.RawMessage(`{"overview_principle_v2":"on"}`)); err != nil {
		t.Fatalf("UpdateConfig(on): %v", err)
	}
	if got := a.overviewRunner().OverviewPrincipleV2; got != curate.OverviewPrincipleV2Off {
		t.Fatalf("after UpdateConfig(on): runner mode = %q, want off (not shadow)", got)
	}

	// Environment override: shadow works, on falls back to off with error.
	t.Setenv(curate.OverviewPrincipleV2Env, "shadow")
	if got := a.overviewPrincipleV2Mode(); got != curate.OverviewPrincipleV2Shadow {
		t.Fatalf("env=shadow: got %q, want shadow", got)
	}
	t.Setenv(curate.OverviewPrincipleV2Env, "on")
	if got := a.overviewPrincipleV2Mode(); got != curate.OverviewPrincipleV2Off {
		t.Fatalf("env=on: got %q, want off", got)
	}
	mode, source, rerr := a.cfg().ResolveOverviewPrincipleV2()
	if mode != curate.OverviewPrincipleV2Off || source != "env" || rerr == nil {
		t.Fatalf("env=on ResolveOverviewPrincipleV2: mode=%q source=%q err=%v", mode, source, rerr)
	}
}

func TestManifestOverviewPrincipleV2EnumOnlyOffAndShadow(t *testing.T) {
	var m struct {
		Configuration struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	raw, ok := m.Configuration.Properties["overview_principle_v2"]
	if !ok {
		t.Fatal("manifest missing configuration.properties.overview_principle_v2")
	}
	var prop struct {
		Type    string   `json:"type"`
		Default string   `json:"default"`
		Enum    []string `json:"enum"`
	}
	if err := json.Unmarshal(raw, &prop); err != nil {
		t.Fatalf("unmarshal overview_principle_v2 property: %v", err)
	}
	if prop.Type != "string" || prop.Default != "off" || !slices.Equal(prop.Enum, []string{"off", "shadow"}) {
		t.Fatalf("manifest overview_principle_v2 = %+v, want type=string default=off enum=[off shadow]", prop)
	}
}
