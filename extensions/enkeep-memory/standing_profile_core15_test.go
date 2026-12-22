package main

// standing_profile switch wiring tests. The manifest declares the switch
// (default legacy, enum legacy|core15); curate.Config carries the saved value
// and app.UpdateConfig hot-applies it; the resolver precedence is
// ENKEEP_STANDING_PROFILE env > a.c.Cfg.StandingProfile > legacy, nil-safe.
// All values here are synthetic.

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

func TestStandingProfileResolver(t *testing.T) {
	a := &app{}

	t.Setenv(memsrc.StandingProfileEnv, "")
	if got := a.standingProfile(); got != memsrc.StandingProfileLegacy {
		t.Fatalf("empty env/profile = %q, want legacy", got)
	}
	if got := a.standingAllocMode(); got != "" {
		t.Fatalf("legacy alloc mode = %q, want empty (default v06 path)", got)
	}

	t.Setenv(memsrc.StandingProfileEnv, "core15")
	if got := a.standingProfile(); got != memsrc.StandingProfileCore15 {
		t.Fatalf("env core15 profile = %q, want core15", got)
	}
	if got := a.standingAllocMode(); got != memsrc.StandingProfileCore15 {
		t.Fatalf("core15 alloc mode = %q, want %q", got, memsrc.StandingProfileCore15)
	}

	t.Setenv(memsrc.StandingProfileEnv, "CORE15")
	if got := a.standingProfile(); got != memsrc.StandingProfileCore15 {
		t.Fatalf("case-insensitive env profile = %q, want core15", got)
	}

	t.Setenv(memsrc.StandingProfileEnv, "bogus")
	if got := a.standingProfile(); got != memsrc.StandingProfileLegacy {
		t.Fatalf("unknown env profile = %q, want legacy", got)
	}
}

// TestStandingProfileConfigPrecedence proves the Persona settings value alone (no env) drives
// the resolver without requiring an environment override.
func TestStandingProfileConfigPrecedence(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, "")

	// Nil Curator is safe and falls back to legacy.
	if got := (&app{}).standingProfile(); got != memsrc.StandingProfileLegacy {
		t.Fatalf("bare app profile = %q, want legacy", got)
	}

	// Saved configuration standing_profile=core15 takes effect with no environment override.
	cfgApp := &app{c: &curate.Curator{Cfg: curate.Config{StandingProfile: memsrc.StandingProfileCore15}}}
	if got := cfgApp.standingProfile(); got != memsrc.StandingProfileCore15 {
		t.Fatalf("config core15 profile = %q, want core15", got)
	}
	if got := cfgApp.standingAllocMode(); got != memsrc.StandingProfileCore15 {
		t.Fatalf("config core15 alloc mode = %q", got)
	}

	// Unknown config value normalizes to legacy.
	badApp := &app{c: &curate.Curator{Cfg: curate.Config{StandingProfile: "not-a-profile"}}}
	if got := badApp.standingProfile(); got != memsrc.StandingProfileLegacy {
		t.Fatalf("unknown config profile = %q, want legacy", got)
	}

	// Explicit env overrides the saved configuration.
	t.Setenv(memsrc.StandingProfileEnv, memsrc.StandingProfileLegacy)
	if got := cfgApp.standingProfile(); got != memsrc.StandingProfileLegacy {
		t.Fatalf("env must override config: got %q, want legacy", got)
	}
}

// TestUpdateConfigAppliesStandingProfile exercises the config.changed hot-apply path used by
// the Persona settings page: the parsed standing_profile is copied onto the live Curator config and
// the resolver immediately reports the new profile.
func TestUpdateConfigAppliesStandingProfile(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, "")
	a := &app{c: &curate.Curator{}}

	if err := a.UpdateConfig(json.RawMessage(`{"standing_profile":"core15"}`)); err != nil {
		t.Fatalf("UpdateConfig(core15): %v", err)
	}
	if a.c.Cfg.StandingProfile != memsrc.StandingProfileCore15 {
		t.Fatalf("live Cfg.StandingProfile = %q, want core15", a.c.Cfg.StandingProfile)
	}
	if got := a.standingProfile(); got != memsrc.StandingProfileCore15 {
		t.Fatalf("resolver after config update = %q, want core15", got)
	}
	if got := a.standingAllocMode(); got != memsrc.StandingProfileCore15 {
		t.Fatalf("alloc mode after config update = %q", got)
	}

	// Switching back to legacy hot-applies as well (rollback via the settings switch).
	if err := a.UpdateConfig(json.RawMessage(`{"standing_profile":"legacy"}`)); err != nil {
		t.Fatalf("UpdateConfig(legacy): %v", err)
	}
	if a.c.Cfg.StandingProfile != memsrc.StandingProfileLegacy {
		t.Fatalf("live Cfg.StandingProfile = %q, want legacy", a.c.Cfg.StandingProfile)
	}
	if got := a.standingProfile(); got != memsrc.StandingProfileLegacy {
		t.Fatalf("resolver after rollback = %q, want legacy", got)
	}
}

func TestManifestStandingProfileSwitch(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatalf("parse embedded manifest: %v", err)
	}
	cfg, ok := m["configuration"].(map[string]any)
	if !ok {
		t.Fatal("manifest missing configuration object")
	}
	props, ok := cfg["properties"].(map[string]any)
	if !ok {
		t.Fatal("configuration missing properties")
	}
	sp, ok := props["standing_profile"].(map[string]any)
	if !ok {
		t.Fatal("configuration.properties.standing_profile missing")
	}
	if sp["default"] != memsrc.StandingProfileLegacy {
		t.Fatalf("standing_profile default = %v, want %q", sp["default"], memsrc.StandingProfileLegacy)
	}
	enumRaw, ok := sp["enum"].([]any)
	if !ok || len(enumRaw) != 4 {
		t.Fatalf("standing_profile enum = %#v, want [legacy core15 applicability nucleus4k]", sp["enum"])
	}
	got := map[string]bool{}
	for _, v := range enumRaw {
		if s, ok := v.(string); ok {
			got[s] = true
		}
	}
	if !got[memsrc.StandingProfileLegacy] || !got[memsrc.StandingProfileCore15] || !got[memsrc.StandingProfileApplicability] || !got[memsrc.StandingProfileNucleus4K] {
		t.Fatalf("standing_profile enum %v must contain legacy, core15, applicability, and nucleus4k", enumRaw)
	}
	if sp["type"] != "string" {
		t.Fatalf("standing_profile type = %v, want string", sp["type"])
	}
}
