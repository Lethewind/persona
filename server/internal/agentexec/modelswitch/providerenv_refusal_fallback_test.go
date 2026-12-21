package modelswitch

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestProviderEnvRefusalFallbackGuardForManagedGateways(t *testing.T) {
	const gw = "https://gw.example.com"
	completeFallbackModels := []proto.ProviderModel{
		{ID: "primary-model"},
		{ID: "claude-opus-4-8"},
		{ID: "claude-opus-5"},
		{ID: "claude-sonnet-5"},
	}

	cases := []struct {
		name  string
		l     proto.ManagedLauncher
		want  string // "-" means unset
		clear bool   // whether envClearFor explicitly clears CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK
	}{
		{
			name: "gateway with complete fallback model list still disables refusal fallback",
			l: proto.ManagedLauncher{
				Name: "gw-full", Kind: "api", BaseURL: gw, APIKey: "sk-test-1",
				Model: "primary-model", Models: completeFallbackModels,
			},
			want: "1",
		},
		{
			name: "gateway with uppercase and [1m] fallback models still disables refusal fallback",
			l: proto.ManagedLauncher{
				Name: "gw-marked", Kind: "api", BaseURL: gw, APIKey: "sk-test-1", Model: "primary-model",
				Models: []proto.ProviderModel{
					{ID: "Claude-Opus-4-8[1m]"},
					{ID: " claude-opus-5 "},
					{ID: "CLAUDE-SONNET-5[1M]"},
				},
			},
			want: "1",
		},
		{
			name: "gateway with no declared model list disables refusal fallback",
			l: proto.ManagedLauncher{
				Name: "gw-nolist", Kind: "api", BaseURL: gw, APIKey: "sk-test-1", Model: "primary-model",
			},
			want: "1",
		},
		{
			name: "legacy gateway launcher without provider fields disables refusal fallback",
			l: proto.ManagedLauncher{
				Name: "gw-legacy", BaseURL: gw, APIKey: "sk-test-1", Model: "primary-model",
			},
			want: "1",
		},
		{
			name: "gateway configured only via launcher env ANTHROPIC_BASE_URL disables refusal fallback",
			l: proto.ManagedLauncher{
				Name: "gw-env-url", Kind: "api", APIKey: "sk-test-1", Model: "primary-model",
				Models: completeFallbackModels,
				Env:    "ANTHROPIC_BASE_URL=" + gw,
			},
			want: "1",
		},
		{
			name: "gateway env override over official base URL disables refusal fallback",
			l: proto.ManagedLauncher{
				Name: "gw-override-official", Kind: "api", BaseURL: "https://api.anthropic.com",
				APIKey: "sk-test-1", Model: "primary-model", Models: completeFallbackModels,
				Env: "ANTHROPIC_BASE_URL=" + gw,
			},
			want: "1",
		},
		{
			name: "gateway explicit env override to 0 wins",
			l: proto.ManagedLauncher{
				Name: "gw-optout-zero", Kind: "api", BaseURL: gw, APIKey: "sk-test-1",
				Model: "primary-model", Models: completeFallbackModels,
				Env: refusalFallbackEnv + "=0",
			},
			want:  "0",
			clear: true,
		},
		{
			name: "gateway explicit env override to empty string wins",
			l: proto.ManagedLauncher{
				Name: "gw-optout-empty", Kind: "api", BaseURL: gw, APIKey: "sk-test-1",
				Model: "primary-model", Models: completeFallbackModels,
				Env: refusalFallbackEnv + "=",
			},
			want:  "",
			clear: true,
		},
		{
			name: "official direct Anthropic API leaves refusal fallback unset by default",
			l: proto.ManagedLauncher{
				Name: "official", Kind: "api", BaseURL: "https://api.anthropic.com",
				APIKey: "sk-test-1", Model: "claude-sonnet-5-5",
			},
			want: "-",
		},
		{
			name: "empty base URL leaves refusal fallback unset by default",
			l: proto.ManagedLauncher{
				Name: "direct-default", Kind: "api", APIKey: "sk-test-1", Model: "claude-sonnet-5-5",
			},
			want: "-",
		},
		{
			name: "gateway overridden back to official API in env leaves refusal fallback unset",
			l: proto.ManagedLauncher{
				Name: "gw-to-official", Kind: "api", BaseURL: gw, APIKey: "sk-test-1",
				Model: "claude-sonnet-5-5", Models: completeFallbackModels,
				Env: "ANTHROPIC_BASE_URL=https://api.anthropic.com/v1",
			},
			want: "-",
		},
		{
			name: "gateway overridden back to empty ANTHROPIC_BASE_URL leaves refusal fallback unset",
			l: proto.ManagedLauncher{
				Name: "gw-to-empty", Kind: "api", BaseURL: gw, APIKey: "sk-test-1",
				Model: "claude-sonnet-5-5", Models: completeFallbackModels,
				Env: "ANTHROPIC_BASE_URL=",
			},
			want: "-",
		},
		{
			name: "official API with explicit env opt-in sets refusal fallback off",
			l: proto.ManagedLauncher{
				Name: "official-optin", Kind: "api", BaseURL: "https://api.anthropic.com",
				APIKey: "sk-test-1", Model: "claude-sonnet-5-5",
				Env: refusalFallbackEnv + "=1",
			},
			want:  "1",
			clear: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mainConversation := range []bool{false, true} {
				env := providerEnv(tc.l, "", "", mainConversation)
				got, set := env[refusalFallbackEnv]
				if tc.want == "-" {
					if set {
						t.Errorf("main=%v: %s=%q, want unset", mainConversation, refusalFallbackEnv, got)
					}
				} else if !set || got != tc.want {
					t.Errorf("main=%v: %s=%q (set=%v), want %q", mainConversation, refusalFallbackEnv, got, set, tc.want)
				}
			}
			clear := envClearFor(tc.l)
			hasClear := false
			for _, k := range clear {
				if k == refusalFallbackEnv {
					hasClear = true
					break
				}
			}
			if hasClear != tc.clear {
				t.Errorf("envClearFor contains %s = %v, want %v (clear=%v)", refusalFallbackEnv, hasClear, tc.clear, clear)
			}
		})
	}
}
