package ownercard

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestP0D1ScreenForTrustedStartupDialogsAndRedlines(t *testing.T) {
	startupDialogs := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "trust folder",
			ix: proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Quick safety check: Is this a project you trust?",
					Options: []screen.Option{
						{Key: "1", Label: "Yes, I trust this folder"},
						{Key: "2", Label: "No, exit"},
					},
				},
			},
		},
		{
			name: "external imports",
			ix: proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Allow external CLAUDE.md file imports?",
					Options: []screen.Option{
						{Key: "1", Label: " Yes, allow external imports "},
						{Key: "2", Label: "No, continue without external imports"},
					},
				},
			},
		},
		{
			name: "bypass permissions mode",
			ix: proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "WARNING: Claude Code running in Bypass Permissions mode",
					Options: []screen.Option{
						{Key: "1", Label: "No, exit"},
						{Key: "2", Label: "Yes, I accept"},
					},
				},
			},
		},
	}

	for _, tc := range startupDialogs {
		t.Run("startup/"+tc.name, func(t *testing.T) {
			// Default / untrusted: stays strictly owner-only (DecisionInPerson).
			if why := Screen(tc.ix); why == "" {
				t.Fatalf("untrusted Screen(%s) = empty, want owner reason", tc.name)
			}
			if cls := ScreenClass(tc.ix); cls != proto.DecisionInPerson {
				t.Fatalf("untrusted ScreenClass(%s) = %q, want %q", tc.name, cls, proto.DecisionInPerson)
			}
			if ScreenForTrusted(tc.ix, false) != Screen(tc.ix) || ScreenClassForTrusted(tc.ix, false) != ScreenClass(tc.ix) {
				t.Fatalf("untrusted ScreenForTrusted diverged from Screen")
			}

			// Trusted startup (tasks.trust or bypassPermissions): supervisor-handleable and aligned.
			if why := ScreenForTrusted(tc.ix, true); why != "" {
				t.Fatalf("trusted ScreenForTrusted(%s) = %q, want empty", tc.name, why)
			}
			if cls := ScreenClassForTrusted(tc.ix, true); cls != "" {
				t.Fatalf("trusted ScreenClassForTrusted(%s) = %q, want empty", tc.name, cls)
			}
		})
	}

	// Redlines MUST remain strictly owner-only even when trustedStartup is true.
	redlines := []struct {
		name      string
		ix        proto.Interaction
		wantClass proto.DecisionClass
		wantWhy   bool
	}{
		{
			name:      "unparsed raw screen",
			ix:        proto.Interaction{Kind: proto.IxScreen, Screen: "raw terminal prompt"},
			wantClass: proto.DecisionInPerson,
			wantWhy:   true,
		},
		{
			name: "private screen",
			ix: proto.Interaction{
				Kind:    proto.IxScreen,
				Private: true,
				Dialog: &screen.Dialog{
					Question: "Proceed?",
					Options:  []screen.Option{{Key: "1", Label: "Yes"}},
				},
			},
			wantClass: proto.DecisionInPerson,
			wantWhy:   false, // caught by !SupervisedScreen
		},
		{
			name: "free-text only screen",
			ix: proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Enter confirmation text",
					Options:  []screen.Option{{Key: "1", Label: "Type", Kind: screen.KindTypeSomething}},
				},
			},
			wantClass: proto.DecisionInPerson,
			wantWhy:   false, // caught by !SupervisedScreen
		},
		{
			name: "rate limit picker",
			ix: proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Approaching rate limits",
					Options:  []screen.Option{{Key: "1", Label: "Keep current model"}},
				},
			},
			wantClass: proto.DecisionInPerson,
			wantWhy:   true,
		},
		{
			name: "delete risk",
			ix: proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Confirm command?",
					Warning:  "Dangerous rm -rf",
					Risk:     screen.RiskDelete,
					Options:  []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}},
				},
			},
			wantClass: proto.DecisionIrreversible,
			wantWhy:   true,
		},
		{
			name: "money prompt",
			ix: proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "确认购买此套餐吗？", // i18n-ignore: testing risk word redline
					Options:  []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}},
				},
			},
			wantClass: proto.DecisionMoney,
			wantWhy:   true,
		},
		{
			name: "outward comment command",
			ix: proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Proceed?",
					Command:  "gh pr comment 12 --body done",
					Options:  []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}},
				},
			},
			wantClass: proto.DecisionOutward,
			wantWhy:   true,
		},
	}

	for _, tc := range redlines {
		t.Run("redline/"+tc.name, func(t *testing.T) {
			if got := ScreenClassForTrusted(tc.ix, true); got != tc.wantClass {
				t.Fatalf("ScreenClassForTrusted(%s, true) = %q, want %q", tc.name, got, tc.wantClass)
			}
			if tc.wantWhy {
				if why := ScreenForTrusted(tc.ix, true); why == "" {
					t.Fatalf("ScreenForTrusted(%s, true) = empty, want owner-only reason", tc.name)
				}
			} else if SupervisedScreen(tc.ix) {
				t.Fatalf("SupervisedScreen(%s) = true, want false", tc.name)
			}
		})
	}
}

func TestStartupFolderTrustedPermissionMode(t *testing.T) {
	readOnlyTrust := func(readonly bool) bool { return readonly }
	writeTrust := func(readonly bool) bool { return !readonly }

	if StartupFolderTrusted(false, proto.ModePlan, readOnlyTrust) {
		t.Fatal("read-only folder trust matched a missing session")
	}
	if StartupFolderTrusted(true, proto.ModePlan, nil) {
		t.Fatal("nil trust checker must return false")
	}
	for _, mode := range []string{"", proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass, proto.ModePlan} {
		want := mode == proto.ModePlan
		if got := StartupFolderTrusted(true, mode, readOnlyTrust); got != want {
			t.Errorf("read-only trust with mode %q: got %v, want %v", mode, got, want)
		}
	}
	if !StartupFolderTrusted(true, proto.ModeDefault, writeTrust) {
		t.Fatal("writable folder trust did not cover a writable session")
	}
	if !StartupFolderTrusted(false, "", writeTrust) {
		t.Fatal("writable folder trust did not cover a session when metadata is absent")
	}
}
