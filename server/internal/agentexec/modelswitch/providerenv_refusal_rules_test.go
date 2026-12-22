package modelswitch

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// refusalFallbackOff is the variable that keeps Claude Code from moving a refused reply to a fallback model of its own.
const refusalFallbackOff = "CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK"

// lackingList is a model list without Claude Code's fallback models, servingList one with all of them (the gateway's
// own model besides).
var (
	lackingList = []proto.ProviderModel{{ID: "m1"}}
	servingList = []proto.ProviderModel{{ID: "m1"}, {ID: "claude-opus-4-8"}, {ID: "claude-opus-5"}, {ID: "claude-sonnet-5"}}
)

// The models Claude Code 2.1.322 was seen falling back to: a version that moves elsewhere changes refusalFallbackModels
// and this list together.
func TestRefusalFallbackModelsAsObserved(t *testing.T) {
	t.Parallel()
	want := []string{"claude-opus-4-8", "claude-opus-5", "claude-sonnet-5"}
	if got := strings.Fields(refusalFallbackModels); !slices.Equal(got, want) {
		t.Fatalf("refusalFallbackModels = %q, want %q", got, want)
	}
}

// Claude Code's automatic switch after a refusal replays the declined prompt on a fallback model of its own: any
// managed provider behind a custom gateway or relay turns refusal fallback off by default regardless of its declared
// model list. Direct official Anthropic API endpoints stay unset, and the launcher's own environment wins either way.
func TestProviderEnvTurnsRefusalFallbackOffForAnUnservedFallback(t *testing.T) {
	t.Parallel()
	const gw = "https://gw.example.com"
	gateway := proto.ManagedLauncher{Name: "gw", Kind: "api", BaseURL: gw, APIKey: "sk-test-1", Model: "m1", Models: lackingList}
	with := func(f func(*proto.ManagedLauncher)) proto.ManagedLauncher {
		l := gateway
		f(&l)
		return l
	}
	listing := func(ids ...string) func(*proto.ManagedLauncher) {
		return func(l *proto.ManagedLauncher) {
			l.Models = nil
			for _, id := range ids {
				l.Models = append(l.Models, proto.ProviderModel{ID: id})
			}
		}
	}
	for _, tc := range []struct {
		name  string
		l     proto.ManagedLauncher
		value string // "-" for unset
	}{
		{"a list lacking all three", gateway, "1"},
		{"a list lacking claude-opus-4-8", with(listing("m1", "claude-opus-5", "claude-sonnet-5")), "1"},
		{"a list lacking claude-opus-5", with(listing("m1", "claude-opus-4-8", "claude-sonnet-5")), "1"},
		{"a list lacking claude-sonnet-5", with(listing("m1", "claude-opus-4-8", "claude-opus-5")), "1"},
		{"a list naming them only with a vendor prefix or a date", with(listing("anthropic/claude-opus-4-8", "claude-opus-5-20260101", "claude-sonnet-5")), "1"},
		{"a list with all three", with(func(l *proto.ManagedLauncher) { l.Models = servingList }), "1"},
		{"a list of only the three", with(listing("claude-sonnet-5", "claude-opus-5", "claude-opus-4-8")), "1"},
		{"a list with all three marked [1m] and in other cases", with(listing("m1", "Claude-Opus-4-8[1m]", " claude-opus-5 ", "CLAUDE-SONNET-5[1M]")), "1"},
		{"no list", with(func(l *proto.ManagedLauncher) { l.Models = nil }), "1"},
		{"an empty list", with(func(l *proto.ManagedLauncher) { l.Models = []proto.ProviderModel{} }), "1"},
		{"a list of blank IDs", with(listing(" ", "")), "1"},
		{"a gateway with a path and /v1", with(func(l *proto.ManagedLauncher) { l.BaseURL = gw + "/prefix/v1/" }), "1"},
		{"a gateway shaped by its list, not the kind", proto.ManagedLauncher{Name: "gw", BaseURL: gw, Model: "m1", Models: lackingList}, "1"},
		{"a host that only starts like the official one", with(func(l *proto.ManagedLauncher) { l.BaseURL = "https://api.anthropic.com.gw.example.com" }), "1"},
		{"the official API", with(func(l *proto.ManagedLauncher) { l.BaseURL = "https://api.anthropic.com" }), "-"},
		{"the official API in capitals with /v1", with(func(l *proto.ManagedLauncher) { l.BaseURL = " https://API.Anthropic.com/v1/ " }), "-"},
		{"no base URL", with(func(l *proto.ManagedLauncher) { l.BaseURL = "" }), "-"},
		// A launcher from before #2455 behind a custom gateway also disables refusal fallback by default.
		{"a launcher from before #2455, which has no list", proto.ManagedLauncher{Name: "gw", BaseURL: gw, APIKey: "sk-test-1", Model: "m1"}, "1"},
		{"its own environment empties it", with(func(l *proto.ManagedLauncher) { l.Env = refusalFallbackOff + "=" }), ""},
		{"its own environment empties it in quotes", with(func(l *proto.ManagedLauncher) { l.Env = "export " + refusalFallbackOff + `=""` }), ""},
		{"its own environment sets it with all three listed", with(func(l *proto.ManagedLauncher) {
			l.Models, l.Env = servingList, refusalFallbackOff+"=1"
		}), "1"},
		{"its own environment sets it with no list", with(func(l *proto.ManagedLauncher) { l.Models, l.Env = nil, refusalFallbackOff+"=1" }), "1"},
		{"its own environment sets it on the official API", with(func(l *proto.ManagedLauncher) {
			l.BaseURL, l.Env = "https://api.anthropic.com", refusalFallbackOff+"=1"
		}), "1"},
	} {
		for _, main := range []bool{false, true} {
			got, set := providerEnv(tc.l, "", "", main)[refusalFallbackOff]
			if tc.value == "-" {
				if set {
					t.Errorf("%s (main %v): %s=%q, want unset", tc.name, main, refusalFallbackOff, got)
				}
				continue
			}
			if !set || got != tc.value {
				t.Errorf("%s (main %v): %s=%q (set %v), want %q", tc.name, main, refusalFallbackOff, got, set, tc.value)
			}
		}
	}
}
