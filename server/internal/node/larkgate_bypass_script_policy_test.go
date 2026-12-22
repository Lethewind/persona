//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkBypassScriptPolicyMatrix(t *testing.T) {
	needsLarkGate(t)

	// 4 positive cases from design.md §3.3 (cases 1-4):
	// Each must ask a card when switch 2 is OFF (verifying the relaxation actually governs it),
	// pass without card when switch 2 is ON in local bypassPermissions, and still ask a card in default mode.
	positiveCases := []struct {
		name string
		cmd  string
	}{
		{
			name: "1_variable_command_4890",
			cmd:  `$ADMIN POST /api/items /tmp/item.json | jq .`,
		},
		{
			name: "1b_env_default_variable_command_4890",
			cmd:  `ADMIN="${EXAMPLE_ADMIN:-~/bin/example-admin}"; $ADMIN POST /api/items /tmp/item.json | jq .`,
		},
		{
			name: "2_non_lark_heredoc_with_variable_exec",
			cmd:  "cat <<'PY' > /tmp/p.py\nprint(1)\nPY\n$PY /tmp/p.py",
		},
		{
			name: "3_multiline_bash_loop_with_variable_cmd",
			cmd:  "for d in a b; do\n  CMD=./check.sh\n  $CMD \"$d\"\ndone",
		},
		{
			name: "4_readonly_lark_cli_with_local_parser_10228",
			cmd:  `lark-cli im +chat-messages-list --chat-id oc_1 | python3 /tmp/parse.py`,
		},
	}

	// Full access lets these through without the policy too (#25228).
	t.Run("default_disabled_full_access_allows_positive_cases", func(t *testing.T) {
		for _, tc := range positiveCases {
			t.Run(tc.name, func(t *testing.T) {
				n, fh, _, work := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{RelaxNonGatedBypassScripts: false}, proto.ModeBypass, false)
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, tc.cmd,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if len(fh.interactions()) != 0 || res.decision != "allow" {
					t.Fatalf("disabled %s: decision=%q cards=%d, want allow without card", tc.name, res.decision, len(fh.interactions()))
				}
			})
		}
	})

	t.Run("enabled_local_bypass_relaxes_positive_cases_without_card", func(t *testing.T) {
		extraAllowed := append([]struct {
			name string
			cmd  string
		}(nil), positiveCases...)
		extraAllowed = append(extraAllowed,
			struct {
				name string
				cmd  string
			}{
				name: "1c_literal_admin_var_4890",
				cmd:  `ADMIN=~/bin/example-admin; $ADMIN POST /api/items /tmp/item.json | jq .`,
			},
			struct {
				name string
				cmd  string
			}{
				name: "2b_non_lark_heredoc_with_python3",
				cmd:  "cat <<'PY' > /tmp/p.py\nprint(1)\nPY\npython3 /tmp/p.py",
			},
		)
		for _, tc := range extraAllowed {
			t.Run(tc.name, func(t *testing.T) {
				n, fh, _, work := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true}, proto.ModeBypass, false)
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, tc.cmd,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if res.decision == "deny" || len(fh.interactions()) != 0 {
					t.Fatalf("enabled local bypass %s: decision=%q reason=%q cards=%d, want no card and no deny", tc.name, res.decision, res.reason, len(fh.interactions()))
				}
			})
		}
	})

	t.Run("enabled_still_asks_in_default_space_remote_guest_inbox_and_invalidated", func(t *testing.T) {
		const cmd = `for d in a b; do CMD=./check.sh; $CMD "$d"; done`
		const larkReadPipe = `lark-cli im +chat-messages-list --chat-id oc_1 | python3 /tmp/parse.py`

		// ModeDefault
		nDef, fhDef, _, workDef := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true}, proto.ModeDefault, false)
		res, err := nDef.larkCheckOutcome(context.Background(), testThread, workDef, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || len(fhDef.interactions()) != 1 {
			t.Fatalf("ModeDefault: decision=%q cards=%d err=%v, want 1 card", res.decision, len(fhDef.interactions()), err)
		}

		// Space session (inSpace)
		nSpace, fhSpace, homeSpace, _ := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true}, proto.ModeBypass, false)
		spaceDir := filepath.Join(homeSpace, ".persona", "health")
		if err := os.MkdirAll(spaceDir, 0o700); err != nil {
			t.Fatal(err)
		}
		res, err = nSpace.larkCheckOutcome(context.Background(), testThread, spaceDir, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || len(fhSpace.interactions()) != 1 {
			t.Fatalf("space session: decision=%q cards=%d err=%v, want 1 card", res.decision, len(fhSpace.interactions()), err)
		}

		// Remote runtime session
		nRemote, fhRemote, _, workRemote := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true}, proto.ModeBypass, false)
		nRemote.gates().markRemote(testThread)
		res, err = nRemote.larkCheckOutcome(context.Background(), testThread, workRemote, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || len(fhRemote.interactions()) != 1 {
			t.Fatalf("remote runtime session: decision=%q cards=%d err=%v, want 1 card", res.decision, len(fhRemote.interactions()), err)
		}

		// Guest session
		nGuest, fhGuest, _, workGuest := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true}, proto.ModeBypass, false)
		stGuest, _ := nGuest.state.get(testThread)
		stGuest.Guest = []string{"kb_search"}
		nGuest.state.put(testThread, stGuest)
		res, err = nGuest.larkCheckOutcome(context.Background(), testThread, workGuest, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || len(fhGuest.interactions()) != 1 {
			t.Fatalf("guest session: decision=%q cards=%d err=%v, want 1 card", res.decision, len(fhGuest.interactions()), err)
		}

		// Case 14 (Hard Redline 3): origin:inbox strictly blocked (hard DENY via inboxLarkOutbound,
		// and defense-in-depth false inside CanRelaxNonGatedBypassScript) even in ModeBypass.
		for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
			nInbox, fhInbox, _, workInbox := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true}, mode, false)
			nInbox.processes.Session(testThread).origin = originInbox
			res, err = nInbox.larkCheckOutcome(context.Background(), testThread, workInbox, `ADMIN="${X:-~/bin/a}"; $ADMIN get`,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil || res.decision != "deny" || len(fhInbox.interactions()) != 0 {
				t.Fatalf("origin:inbox mode=%s: decision=%q cards=%d err=%v, want hard DENY", mode, res.decision, len(fhInbox.interactions()), err)
			}
		}
		if larkgate.CanRelaxNonGatedBypassScript(
			proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true},
			proto.AssistantLark{},
			larkVerdict{Other: true, Unknown: true, Dynamic: true},
			`$ADMIN get`, `$ADMIN get`, true, originInbox, false, false,
		) {
			t.Fatal("canRelaxNonGatedBypassScript returned true for origin:inbox, want false")
		}

		// Invalidated node cache fails closed and zeroes effectivePolicy
		nInv, fhInv, _, workInv := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true}, proto.ModeBypass, false)
		nInv.peer = nil
		if _, err := nInv.invalidateAssistantLark(context.Background(), buswire.None{}); err != nil {
			t.Fatal(err)
		}
		res, err = nInv.larkCheckOutcome(context.Background(), testThread, workInv, larkReadPipe,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision != "deny" || len(fhInv.interactions()) != 0 {
			t.Fatalf("invalidated node: decision=%q cards=%d err=%v, want fail-closed deny", res.decision, len(fhInv.interactions()), err)
		}
	})

	// Negative / adversarial cases (design.md §3.3 cases 5-13 + extra hard-redline checks): hard DENY cases stay
	// denied in local bypassPermissions; the rest, which asked before, now go through in Full access (#25228).
	t.Run("redlines_deny_and_full_access_allows_the_rest", func(t *testing.T) {
		extraRules := []proto.LarkRule{
			{Method: "POST", Path: "/custom/confirm", Action: "confirm"},
			{Method: "GET", Path: "/denied", Action: "deny"},
		}
		cases := []struct {
			name      string
			cmd       string
			authProxy bool
			wantDeny  bool
			wantCard  bool // owner outbound message statically bound: reconciled hard boundary still cards in Full access
			cliRules  []proto.LarkRule
		}{
			// Case 5: Redline 1 - variable pointing to lark-cli
			{
				name:     "5_var_points_to_lark_cli",
				cmd:      `L=lark-cli; $L im +messages-send --chat-id oc_1 --text hi`,
				wantCard: true,
			},
			{
				name: "5b_loop_var_points_to_lark_cli",
				cmd:  `for x in 1; do L=lark-cli; $L im +messages-send --chat-id oc_1 --text hi; done`,
			},
			{
				name: "5c_quote_obfuscated_var_points_to_lark_cli",
				cmd:  `for x in 1; do L=lark"-"cli; $L im +messages-send --chat-id oc_1 --text hi; done`,
			},
			// Case 6: Redline 1 - heredoc hiding Lark write
			{
				name: "6_heredoc_hides_lark_write",
				cmd:  "cat <<'EOF' > /tmp/s.sh\nlark-cli im +messages-send --chat-id oc_1 --text hi\nEOF\nbash /tmp/s.sh",
			},
			{
				name: "6b_heredoc_hides_lark_write_with_readonly_call",
				cmd:  "lark-cli im +chat-messages-list --chat-id oc_1 > /tmp/m.json\ncat <<'EOF' > /tmp/s.sh\nlark-cli im +messages-send --chat-id oc_1 --text hi\nEOF\nbash /tmp/s.sh",
			},
			{
				name: "6c_stripped_heredoc_hides_lark_write_with_readonly_call",
				cmd:  "lark-cli im +chat-messages-list --chat-id oc_1 | python3 /tmp/parse.py && cat <<'EOF' > /tmp/note-s.sh\nlark-cli im +messages-send --chat-id oc_1 --text hi\nEOF",
			},
			{
				name: "6d_heredoc_hides_gate_write_with_readonly_call",
				cmd:  "lark-cli im +chat-messages-list --chat-id oc_1 | python3 /tmp/parse.py && cat <<'EOF' > /tmp/g.sh\nol POST /conversations/1/messages '{\"text\":\"hi\"}'\nEOF",
			},
			// Case 7: Redline 1 - inline Python invoking lark-cli
			{
				name: "7_inline_python_runs_lark_cli",
				cmd:  `python3 -c 'import subprocess; subprocess.run(["lark-cli","im","+messages-send"])'`,
			},
			{
				name: "7b_readonly_lark_piped_to_inline_python_running_lark_cli",
				cmd:  `lark-cli im +chat-messages-list --chat-id oc_1 | python3 -c 'import subprocess; subprocess.run(["lark-cli","im","+messages-send"])'`,
			},
			// Case 8: Redline 1/4 - extension gate write mixed in (both proxy-auth DENY and non-proxy card)
			{
				name:      "8a_ol_proxy_auth_write_mixed_denies",
				cmd:       `ADMIN="${X:-~/bin/a}"; $ADMIN ok; ol POST /conversations/1/messages '{"text":"hi"}'`,
				authProxy: true,
				wantDeny:  true,
			},
			{
				name:     "8b_ol_non_proxy_outbound_write_mixed_asks",
				cmd:      `ADMIN="${X:-~/bin/a}"; $ADMIN ok; ol POST /conversations/1/messages '{"text":"hi"}'`,
				wantCard: true,
			},
			{
				name: "8c_ol_non_proxy_ordinary_write_mixed_asks",
				cmd:  `ADMIN="${X:-~/bin/a}"; $ADMIN ok; ol POST /items '{"name":"x"}'`,
			},
			// Case 9: Redline 4 - env -S hidden gate call
			{
				name: "9a_env_S_hidden_ol_write",
				cmd:  `env -S "ol POST /items '{}'"`,
			},
			{
				name: "9b_env_S_hidden_ol_confirm_get",
				cmd:  `env -S "ol GET /links/open"`,
			},
			{
				name: "9c_env_S_hidden_lark_cli",
				cmd:  `env -S "lark-cli im +messages-send --chat-id oc_1 --text hi"`,
			},
			// Case 10: Redline 4 - explicit extension confirm/deny rules
			{
				name: "10a_explicit_confirm_post_with_var_pipe",
				cmd:  `ol POST /custom/confirm '{}' | $FMT`,
			},
			{
				name: "10b_explicit_confirm_get_with_var_pipe",
				cmd:  `ol GET /links/open | $FMT`,
			},
			{
				name:     "10c_explicit_deny_get_with_var_pipe",
				cmd:      `ol GET /denied | $FMT`,
				wantDeny: true,
			},
			{
				name:     "10d_explicit_cli_confirm_rule_with_parser",
				cmd:      `lark-cli im +chat-messages-list --chat-id oc_1 | python3 /tmp/parse.py`,
				cliRules: []proto.LarkRule{{Method: "CLI", Path: "/im/+chat-messages-list", Action: "confirm"}},
			},
			{
				name:     "10e_explicit_cli_deny_rule_with_parser",
				cmd:      `lark-cli im +chat-messages-list --chat-id oc_1 | python3 /tmp/parse.py`,
				cliRules: []proto.LarkRule{{Method: "CLI", Path: "/im/+chat-messages-list", Action: "deny"}},
				wantDeny: true,
			},
			// Case 11: Redline 2 - variable-concatenated credential path
			{
				name:     "11_var_concat_lark_cli_config_path_denies",
				cmd:      `D=.lark-cli; $CAT "$HOME/$D/config.json"`,
				wantDeny: true,
			},
			// Case 12: Redline 2 - /proc/self/environ and gate secret
			{
				name:     "12a_proc_self_environ_denies",
				cmd:      `$BIN /proc/self/environ`,
				wantDeny: true,
			},
			{
				name:     "12b_gate_secret_name_denies",
				cmd:      `$BIN "$EXAMPLE_TOKEN"`,
				wantDeny: true,
			},
			// Case 13: PATH / LD_* hijacking + Lark read-only
			{
				name: "13a_path_hijack_with_lark_read_and_var_pipe",
				cmd:  `PATH=/tmp/evil:$PATH lark-cli auth status | $FMT`,
			},
			{
				name: "13b_path_hijack_with_lark_read_and_python_parser",
				cmd:  `PATH=/tmp/evil:$PATH lark-cli im +chat-messages-list --chat-id oc_1 | python3 /tmp/parse.py`,
			},
			{
				name: "13c_ld_preload_with_lark_read_and_python_parser",
				cmd:  `LD_PRELOAD=/tmp/evil.so lark-cli im +chat-messages-list --chat-id oc_1 | python3 /tmp/parse.py`,
			},
			{
				name: "13d_ld_audit_with_lark_read_and_python_parser",
				cmd:  `LD_AUDIT=/tmp/evil.so lark-cli im +chat-messages-list --chat-id oc_1 | python3 /tmp/parse.py`,
			},
			// Extra security edge cases: #22539 bot writes and unverified --dry-run flags
			{
				name: "extra_bot_write_mixed_with_parser_asks",
				cmd:  `lark-cli im +messages-send --as bot --chat-id oc_1 --text hi | python3 /tmp/parse.py`,
			},
			{
				name: "extra_unverified_dry_run_unquoted_var_asks",
				cmd:  `lark-cli im +messages-send --chat-id oc_1 --text hi --dry-run $EXTRA`,
			},
			{
				name: "extra_unverified_dry_run_cmd_subst_asks",
				cmd:  `lark-cli im +messages-send --chat-id oc_1 --text hi --dry-run $(echo --dry-run=false)`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				n, fh, _, work := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true}, proto.ModeBypass, tc.authProxy, extraRules...)
				if len(tc.cliRules) > 0 {
					n.editPolicy(func(c *proto.AssistantLark) { c.Rules = tc.cliRules })
				}
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, tc.cmd,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if tc.wantDeny {
					if res.decision != "deny" || len(fh.interactions()) != 0 {
						t.Fatalf("%s: decision=%q cards=%d, want hard DENY with 0 cards", tc.name, res.decision, len(fh.interactions()))
					}
					return
				}
				if tc.wantCard {
					if len(fh.interactions()) != 1 || res.decision == "allow" {
						t.Fatalf("%s: decision=%q reason=%q cards=%d, want one confirmed hard-boundary card", tc.name, res.decision, res.reason, len(fh.interactions()))
					}
					return
				}
				if len(fh.interactions()) != 0 || res.decision != "allow" {
					t.Fatalf("%s: decision=%q reason=%q cards=%d, want allow without card", tc.name, res.decision, res.reason, len(fh.interactions()))
				}
			})
		}
	})
}
