package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCommandGatePolicyWireOmitZeroAndRoundTrip(t *testing.T) {
	// Zero value and empty Rules slice must both marshal AssistantLark identically to "{}".
	for _, p := range []CommandGatePolicy{
		{},
		{Rules: []CommandGateRule{}},
	} {
		if !p.IsZero() {
			t.Fatalf("expected IsZero() == true for %+v", p)
		}
		raw, err := json.Marshal(AssistantLark{Policy: p})
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != "{}" {
			t.Fatalf("marshaled %s, want {}", raw)
		}
	}

	// Legacy flags alone marshal without a "rules" field.
	legacyOnly := AssistantLark{
		Policy: CommandGatePolicy{RelaxNonGatedBypassScripts: true},
	}
	raw, err := json.Marshal(legacyOnly)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"policy":{"relax_non_gated_bypass_scripts":true}}`; string(raw) != want {
		t.Fatalf("legacy flags marshaled as %s, want %s", raw, want)
	}

	// Policy with custom rules round-trips cleanly.
	withRules := AssistantLark{
		Policy: CommandGatePolicy{
			RelaxNonGatedBypassScripts: true,
			Rules: []CommandGateRule{
				{
					Name:       "deny-force-push",
					Executable: "git",
					Prefix:     []string{"git", "push", "--force"},
					Action:     CommandGateActionDeny,
					Reason:     "Force push is blocked.",
				},
				{
					Name:        "allow-workspace-cli",
					Executables: []string{"mycli", "/usr/local/bin/rg"},
					PathGlob:    "/workspace/*/repo/**",
					Regex:       `mycli(\.js)?\b`,
					Modes:       []string{ModeBypass},
					Action:      CommandGateActionAllow,
				},
			},
		},
	}
	if withRules.Policy.IsZero() {
		t.Fatal("expected IsZero() == false when rules are present")
	}
	raw, err = json.Marshal(withRules)
	if err != nil {
		t.Fatal(err)
	}
	var decoded AssistantLark
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Policy.Equal(withRules.Policy) {
		t.Fatalf("round-trip mismatch:\n got: %+v\nwant: %+v", decoded.Policy, withRules.Policy)
	}
}

func TestCommandGatePolicyCloneAndEqual(t *testing.T) {
	orig := CommandGatePolicy{
		RelaxNonGatedBypassScripts: true,
		Rules: []CommandGateRule{
			{
				Name:        "r1",
				Executables: []string{"rm", "dd"},
				Prefix:      []string{"git", "push", "--force"},
				Modes:       []string{ModeBypass},
				Action:      CommandGateActionDeny,
			},
		},
	}
	cloned := orig.Clone()
	if !orig.Equal(cloned) {
		t.Fatalf("cloned policy should equal original")
	}
	cloned.Rules[0].Executables[0] = "shred"
	cloned.Rules[0].Prefix[2] = "--force-with-lease"
	cloned.Rules[0].Modes[0] = ModeDefault
	if orig.Rules[0].Executables[0] != "rm" || orig.Rules[0].Prefix[2] != "--force" || orig.Rules[0].Modes[0] != ModeBypass {
		t.Fatalf("mutating clone affected original: %+v", orig)
	}
	if orig.Equal(cloned) {
		t.Fatalf("mutated clone should no longer equal original")
	}
	if !(CommandGatePolicy{}).Equal(CommandGatePolicy{Rules: []CommandGateRule{}}) {
		t.Fatalf("nil and empty Rules slice should compare equal")
	}
}

func TestCommandGatePolicyValidate(t *testing.T) {
	validCases := []struct {
		name   string
		policy CommandGatePolicy
	}{
		{name: "zero", policy: CommandGatePolicy{}},
		{
			name: "executable_deny",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{
					{Name: "block-rm", Executable: "rm", Action: CommandGateActionDeny, Reason: "Destructive command"},
				},
			},
		},
		{
			name: "executables_tool_lists_allow_and_deny",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{
					{Name: "block-destructive", Executables: []string{"rm", "/bin/dd", "mkfs", "shred"}, Action: CommandGateActionDeny},
					{Name: "allow-dev-tools", Executables: []string{"git", "go", "rg", "/usr/local/bin/mycli"}, Action: CommandGateActionAllow},
					{Name: "deny-lark-cli-in-list", Executables: []string{"lark-cli", "rm"}, Action: CommandGateActionDeny},
				},
			},
		},
		{
			name: "executable_path_confirm",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{
					{Executable: "/usr/local/bin/deploy-tool", Action: CommandGateActionConfirm},
				},
			},
		},
		{
			name: "prefix_confirm_with_modes",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{
					{Prefix: []string{"kubectl", "apply"}, Modes: []string{ModeBypass, ModeDefault}, Action: CommandGateActionConfirm},
				},
			},
		},
		{
			name: "path_glob_and_regex_allow",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{
					{
						Name:     "allow-tool-loop",
						PathGlob: "/workspace/*/tools/**",
						Regex:    `mycli(\.js)?\b`,
						Modes:    []string{ModeBypass, ModeDefault, "acceptEdits", "auto"},
						Action:   CommandGateActionAllow,
					},
				},
			},
		},
		{
			name: "confirm_in_plan_mode_allowed",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{
					{Executable: "curl", Modes: []string{ModePlan}, Action: CommandGateActionConfirm},
				},
			},
		},
		{
			name: "deny_lark_cli_tightening_allowed",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{
					{Executable: "lark-cli", Action: CommandGateActionDeny},
				},
			},
		},
		{
			name: "max_rules_boundary",
			policy: func() CommandGatePolicy {
				rules := make([]CommandGateRule, MaxCommandGateRules)
				for i := range rules {
					rules[i] = CommandGateRule{Executable: "tool", Action: CommandGateActionConfirm}
				}
				return CommandGatePolicy{Rules: rules}
			}(),
		},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if err := tc.policy.Validate(); err != nil {
				t.Fatalf("expected valid policy, got error: %v", err)
			}
		})
	}

	invalidCases := []struct {
		name    string
		policy  CommandGatePolicy
		wantSub string
	}{
		{
			name: "too_many_rules",
			policy: func() CommandGatePolicy {
				rules := make([]CommandGateRule, MaxCommandGateRules+1)
				for i := range rules {
					rules[i] = CommandGateRule{Executable: "tool", Action: CommandGateActionConfirm}
				}
				return CommandGatePolicy{Rules: rules}
			}(),
			wantSub: "exceeds maximum",
		},
		{
			name: "invalid_action",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "git", Action: "permit"}},
			},
			wantSub: "action",
		},
		{
			name: "empty_matchers",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Name: "catch-all", Action: CommandGateActionAllow}},
			},
			wantSub: "at least one of",
		},
		{
			name: "executable_with_whitespace",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "git push", Action: CommandGateActionDeny}},
			},
			wantSub: "executable",
		},
		{
			name: "executable_with_wildcard",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "git*", Action: CommandGateActionDeny}},
			},
			wantSub: "executable",
		},
		{
			name: "executable_with_dotdot",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "../bin/tool", Action: CommandGateActionAllow}},
			},
			wantSub: "executable",
		},
		{
			name: "allow_reserved_lark_cli_executable",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "/usr/local/bin/lark-cli", Action: CommandGateActionAllow}},
			},
			wantSub: "connector_gate",
		},
		{
			name: "allow_reserved_lark_cli_prefix",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Prefix: []string{"lark-cli", "im"}, Action: CommandGateActionAllow}},
			},
			wantSub: "connector_gate",
		},
		{
			name: "allow_reserved_lark_cli_in_executables",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executables: []string{"git", "/usr/local/bin/lark-cli"}, Action: CommandGateActionAllow}},
			},
			wantSub: "connector_gate",
		},
		{
			name: "executables_too_many",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{
					Executables: make([]string, MaxCommandGateRuleExecutables+1),
					Action:      CommandGateActionDeny,
				}},
			},
			wantSub: "executables count",
		},
		{
			name: "executables_empty_entry",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executables: []string{"rm", ""}, Action: CommandGateActionDeny}},
			},
			wantSub: "executables[1]",
		},
		{
			name: "executables_wildcard_entry",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executables: []string{"rm", "dd*"}, Action: CommandGateActionDeny}},
			},
			wantSub: "executables[1]",
		},
		{
			name: "prefix_too_long",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{
					Prefix: make([]string, MaxCommandGateRulePrefixWords+1),
					Action: CommandGateActionDeny,
				}},
			},
			wantSub: "prefix length",
		},
		{
			name: "prefix_empty_word",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Prefix: []string{"git", "   "}, Action: CommandGateActionDeny}},
			},
			wantSub: "prefix[1]",
		},
		{
			name: "invalid_path_glob_bracket",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{PathGlob: "/workspace/[unclosed", Action: CommandGateActionDeny}},
			},
			wantSub: "path_glob",
		},
		{
			name: "invalid_path_glob_embedded_doublestar",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{PathGlob: "/workspace/foo**bar/*", Action: CommandGateActionDeny}},
			},
			wantSub: "path_glob",
		},
		{
			name: "invalid_regex_syntax",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Regex: "[unclosed(", Action: CommandGateActionDeny}},
			},
			wantSub: "regex",
		},
		{
			name: "regex_too_long",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Regex: strings.Repeat("a", MaxCommandGateRuleRegexBytes+1), Action: CommandGateActionDeny}},
			},
			wantSub: "regex length",
		},
		{
			name: "unknown_mode",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "git", Modes: []string{"superAdmin"}, Action: CommandGateActionDeny}},
			},
			wantSub: "permission mode",
		},
		{
			name: "allow_in_plan_mode_forbidden",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "mycli", Modes: []string{ModePlan}, Action: CommandGateActionAllow}},
			},
			wantSub: "not permitted with action allow",
		},
		{
			name: "name_control_chars",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Name: "bad\nname", Executable: "git", Action: CommandGateActionDeny}},
			},
			wantSub: "name",
		},
		{
			name: "name_ansi_escape_control_char",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Name: "bad\x1b[31mname", Executable: "git", Action: CommandGateActionDeny}},
			},
			wantSub: "control characters",
		},
		{
			name: "reason_c1_control_char",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "git", Action: CommandGateActionDeny, Reason: "blocked\u0085reason"}},
			},
			wantSub: "control characters",
		},
		{
			name: "executable_unicode_nbsp_space",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "git\u00a0push", Action: CommandGateActionDeny}},
			},
			wantSub: "whitespace",
		},
		{
			name: "executable_ideographic_space",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Executable: "git\u3000status", Action: CommandGateActionAllow}},
			},
			wantSub: "whitespace",
		},
		{
			name: "prefix_del_control_char",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{Prefix: []string{"git", "push\x7f"}, Action: CommandGateActionDeny}},
			},
			wantSub: "control characters",
		},
		{
			name: "path_glob_esc_control_char",
			policy: CommandGatePolicy{
				Rules: []CommandGateRule{{PathGlob: "/prod/\x1b*", Action: CommandGateActionDeny}},
			},
			wantSub: "control characters",
		},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			err := tc.policy.Validate()
			if err == nil {
				t.Fatalf("expected validation error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestMatchCommandGatePathGlob(t *testing.T) {
	cases := []struct {
		pattern string
		target  string
		want    bool
	}{
		{"/workspace/*/repo/**", "/workspace/alice/repo/sub/dir", true},
		{"/workspace/*/repo/**", "/workspace/alice/repo", true},
		{"/workspace/*/repo/**", "/workspace/alice/other/dir", false},
		{"/workspace/**/deploy/*.sh", "/workspace/a/b/deploy/run.sh", true},
		{"/workspace/**/deploy/*.sh", "/workspace/deploy/run.sh", true},
		{"/workspace/**/deploy/*.sh", "/workspace/deploy/run.py", false},
		{"/opt/tools/mycli.js", "/opt/tools/mycli.js", true},
		{"/opt/tools/mycli.js", "/opt/tools/other.js", false},
		{"scripts/*.sh", "scripts/build.sh", true},
		{"scripts/*.sh", "/scripts/build.sh", false},
		{"/workspace/[bad", "/workspace/a", false},
	}
	for _, tc := range cases {
		if got := MatchCommandGatePathGlob(tc.pattern, tc.target); got != tc.want {
			t.Errorf("MatchCommandGatePathGlob(%q, %q) = %v, want %v", tc.pattern, tc.target, got, tc.want)
		}
	}
}

func TestApprovalInlinePreviewSettings(t *testing.T) {
	if !ValidApprovalInlinePreviewMaxChars(nil) || ApprovalInlinePreviewMaxChars(nil) != 8000 || NormalizeApprovalInlinePreviewMaxChars(nil) != nil {
		t.Fatal("omitted settings must retain the default")
	}
	for _, tc := range []struct {
		value int
		valid bool
		want  int
	}{
		{-1, false, 8000}, {0, true, 8000}, {199, false, 8000},
		{200, true, 200}, {16000, true, 16000}, {16001, false, 8000},
	} {
		if ValidApprovalInlinePreviewMaxChars(&tc.value) != tc.valid || ApprovalInlinePreviewMaxChars(&tc.value) != tc.want {
			t.Fatalf("unexpected validation or effective cap for %d", tc.value)
		}
		if tc.valid {
			copied := NormalizeApprovalInlinePreviewMaxChars(&tc.value)
			if tc.value == 0 {
				if copied != nil {
					t.Fatal("zero must reset the persisted override")
				}
			} else if copied == nil || copied == &tc.value || *copied != tc.value {
				t.Fatal("a saved override must be copied")
			}
		}
	}
}

func TestAssistantLarkWithApprovalSettingsOverridesExtension(t *testing.T) {
	disabled := false
	cfg := AssistantLark{ApprovalInlinePreview: ApprovalInlinePreviewOn, ApprovalInlinePreviewMaxChars: 16000}
	got := cfg.WithApprovalSettings(CommandGatePolicy{AllowLocalDownloadPaths: true}, OutboundVoiceGateMode("strict"), &disabled, nil)
	if got.ApprovalInlinePreview != ApprovalInlinePreviewOff || got.ApprovalInlinePreviewMaxChars != 8000 || !got.Policy.AllowLocalDownloadPaths || got.OutboundVoiceGate != "strict" {
		t.Fatal("manager settings must override extension settings and supply the default cap")
	}
	if unset := cfg.WithApprovalSettings(CommandGatePolicy{}, "", nil, nil); unset.ApprovalInlinePreview != "" {
		t.Fatalf("an owner who never set the switch must leave it unset, got %q", unset.ApprovalInlinePreview)
	}
}

func TestApprovalInlinePreviewClosedSet(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		saved *bool
		want  ApprovalInlinePreview
		valid bool
		shown bool
		wire  string
	}{
		{nil, "", false, true, `{}`},
		{&on, ApprovalInlinePreviewOn, true, true, `{"approval_inline_preview":"on"}`},
		{&off, ApprovalInlinePreviewOff, true, false, `{"approval_inline_preview":"off"}`},
	} {
		got := ApprovalInlinePreviewOf(tc.saved)
		if got != tc.want || got.Valid() != tc.valid || got.Shown() != tc.shown {
			t.Fatalf("ApprovalInlinePreviewOf = %q (valid %v, shown %v), want %q", got, got.Valid(), got.Shown(), tc.want)
		}
		data, err := json.Marshal(AssistantLark{ApprovalInlinePreview: got})
		if err != nil || string(data) != tc.wire {
			t.Fatalf("wire = %s, %v; want %s", data, err, tc.wire)
		}
		var back AssistantLark
		if err := json.Unmarshal(data, &back); err != nil || back.ApprovalInlinePreview != got {
			t.Fatalf("round trip = %q, %v; want %q", back.ApprovalInlinePreview, err, got)
		}
	}
	if unknown := ApprovalInlinePreview("later"); unknown.Valid() || !unknown.Shown() {
		t.Fatal("a value this side does not know must read as the default, shown")
	}
}

func TestCommandGatePolicyModeUnattendedAndTrustedCLIs(t *testing.T) {
	// Zero value still omits policy on the wire.
	zero := CommandGatePolicy{}
	if !zero.IsZero() {
		t.Fatal("empty CommandGatePolicy must be IsZero")
	}
	if err := zero.Validate(); err != nil {
		t.Fatalf("empty policy Validate() = %v", err)
	}
	if zero.TrustsCLI("lark-cli") {
		t.Fatal("empty policy must not trust lark-cli")
	}

	for _, mode := range []CommandGateMode{CommandGateModeDefault, CommandGateModeConnectorsOnly, CommandGateModeOff} {
		if !mode.Valid() {
			t.Fatalf("mode %q should be valid", mode)
		}
		p := CommandGatePolicy{Mode: mode}
		if p.IsZero() {
			t.Fatalf("policy with mode %q must not be IsZero", mode)
		}
		if err := p.Validate(); err != nil {
			t.Fatalf("policy with mode %q Validate() = %v", mode, err)
		}
	}
	if CommandGateMode("bogus").Valid() {
		t.Fatal("bogus mode must not be valid")
	}
	if err := (CommandGatePolicy{Mode: "bogus"}).Validate(); err == nil {
		t.Fatal("expected error for invalid mode")
	}

	p := CommandGatePolicy{
		Mode:                 CommandGateModeOff,
		UnattendedFullAccess: true,
		TrustedCLIs:          []string{"lark-cli", "/usr/local/bin/gh"},
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("valid unattended policy Validate() = %v", err)
	}
	if !p.TrustsCLI("lark-cli") || !p.TrustsCLI("/opt/bin/lark-cli") || !p.TrustsCLI("gh") || p.TrustsCLI("curl") {
		t.Fatal("TrustsCLI matching failed")
	}
	cloned := p.Clone()
	if !p.Equal(cloned) {
		t.Fatal("Clone() must Equal() original")
	}
	cloned.TrustedCLIs[0] = "changed"
	if p.Equal(cloned) {
		t.Fatal("Clone() must not alias TrustedCLIs slice")
	}
	raw, err := json.Marshal(AssistantLark{Policy: p})
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip AssistantLark
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if !p.Equal(roundTrip.Policy) {
		t.Fatalf("JSON round-trip mismatch: got %+v, want %+v", roundTrip.Policy, p)
	}

	// Invalid TrustedCLIs rejected fail-closed.
	if err := (CommandGatePolicy{TrustedCLIs: []string{"lark-cli*"}}).Validate(); err == nil {
		t.Fatal("wildcard in trusted_clis must fail Validate()")
	}
	if err := (CommandGatePolicy{TrustedCLIs: []string{"bad cli"}}).Validate(); err == nil {
		t.Fatal("whitespace in trusted_clis must fail Validate()")
	}
	if err := (CommandGatePolicy{TrustedCLIs: make([]string, MaxCommandGateTrustedCLIs+1)}).Validate(); err == nil {
		t.Fatal("oversized trusted_clis must fail Validate()")
	}
}
