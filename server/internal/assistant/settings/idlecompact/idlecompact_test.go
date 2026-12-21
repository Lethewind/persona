package idlecompact

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func TestAutoEnabledAndMainLeadsOnly(t *testing.T) {
	if !AutoEnabled(nil) || !AutoEnabled(boolPtr(true)) {
		t.Fatal("idle auto compact must default on and honor true")
	}
	if AutoEnabled(boolPtr(false)) {
		t.Fatal("explicit false must disable")
	}
	if MainLeadsOnly(nil) || MainLeadsOnly(boolPtr(false)) {
		t.Fatal("main/leads-only must default off")
	}
	if !MainLeadsOnly(boolPtr(true)) {
		t.Fatal("explicit true must enable main/leads-only")
	}
}

func TestAssistantThresholdsDefaultsAndBounds(t *testing.T) {
	if got := Minutes(nil); got != assistantwire.DefaultAssistantIdleAutoCompactMinutes || DefaultMinutes != assistantwire.DefaultAssistantIdleAutoCompactMinutes {
		t.Fatalf("minutes default = %d", got)
	}
	if got := Minutes(intPtr(45)); got != 45 {
		t.Fatalf("minutes = %d want 45", got)
	}
	for _, bad := range []*int{intPtr(0), intPtr(1441), nil} {
		if bad != nil && Minutes(bad) != DefaultMinutes {
			t.Fatalf("out-of-range minutes %v must fall back to default", *bad)
		}
	}
	if got := Tokens(nil); got != assistantwire.DefaultAssistantIdleAutoCompactTokens || DefaultTokens != assistantwire.DefaultAssistantIdleAutoCompactTokens {
		t.Fatalf("tokens default = %d", got)
	}
	if got := Tokens(intPtr(400_000)); got != 400_000 {
		t.Fatalf("tokens = %d want 400000", got)
	}
	for _, bad := range []*int{intPtr(9999), intPtr(10_000_001)} {
		if Tokens(bad) != DefaultTokens {
			t.Fatalf("out-of-range tokens %v must fall back to default", *bad)
		}
	}
}

func TestReleaseMinutesAndTokens(t *testing.T) {
	if got := ReleaseMinutes(nil); got != DefaultReleaseMinutes {
		t.Fatalf("release minutes default = %d", got)
	}
	if got := ReleaseMinutes(intPtr(45)); got != 45 {
		t.Fatalf("release minutes = %d", got)
	}
	if got := ReleaseMinutes(intPtr(4)); got != DefaultReleaseMinutes {
		t.Fatal("below min release minutes must default")
	}
	if tokens, ok := ReleaseTokens(intPtr(200_000)); !ok || tokens != 200_000 {
		t.Fatalf("release tokens = %d,%v", tokens, ok)
	}
	if _, ok := ReleaseTokens(intPtr(9999)); ok {
		t.Fatal("sub-min token threshold must be rejected")
	}
	if _, ok := ReleaseTokens(nil); ok {
		t.Fatal("unset token threshold must not be a release override")
	}
}

func TestAgyThresholds(t *testing.T) {
	if !AgyEnabled(nil) || !AgyEnabled(boolPtr(true)) || AgyEnabled(boolPtr(false)) {
		t.Fatal("agy enabled semantics wrong")
	}
	if got := AgyMinutes(nil); got != assistantwire.DefaultAgyIdleAutoCompactMinutes {
		t.Fatalf("agy minutes default = %d", got)
	}
	if got := AgyMinutes(intPtr(15)); got != 15 {
		t.Fatalf("agy minutes = %d", got)
	}
	if got := AgyMinutes(intPtr(0)); got != assistantwire.DefaultAgyIdleAutoCompactMinutes {
		t.Fatal("invalid agy minutes must default")
	}
	if got := AgyTokens(nil); got != assistantwire.DefaultAgyIdleAutoCompactTokens {
		t.Fatalf("agy tokens default = %d", got)
	}
	if got := AgyTokens(intPtr(250_000)); got != 250_000 {
		t.Fatalf("agy tokens = %d", got)
	}
	if got := AgyTokens(intPtr(1)); got != assistantwire.DefaultAgyIdleAutoCompactTokens {
		t.Fatal("invalid agy tokens must default")
	}
}
