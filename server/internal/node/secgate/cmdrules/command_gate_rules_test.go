package cmdrules

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCommandGateRulesASTAntiBypass(t *testing.T) {
	t.Parallel()

	t.Run("deny_and_confirm_use_ANY_semantics_across_compound_and_wrapped_commands", func(t *testing.T) {
		rules := []proto.CommandGateRule{
			{
				Name:   "deny-force-push",
				Prefix: []string{"git", "push", "--force"},
				Action: proto.CommandGateActionDeny,
				Reason: "Force push is forbidden.",
			},
			{
				Name:       "confirm-kube-mutate",
				Executable: "kubectl",
				Regex:      `\b(apply|delete|patch)\b`,
				Action:     proto.CommandGateActionConfirm,
			},
			{
				Name:   "deny-rm-rf",
				Prefix: []string{"rm", "-rf"},
				Action: proto.CommandGateActionDeny,
			},
		}

		cases := []struct {
			name     string
			cmd      string
			wantRule string
			wantAct  proto.CommandGateAction
		}{
			{"direct_prefix", `git push --force origin main`, "deny-force-push", proto.CommandGateActionDeny},
			{"absolute_executable_prefix", `/usr/bin/git push --force origin main`, "deny-force-push", proto.CommandGateActionDeny},
			{"quoted_executable_and_flag", `g"i"t push --"f"orce origin main`, "deny-force-push", proto.CommandGateActionDeny},
			{"const_var_assignment_prefix", `F=--force; git push "$F" origin main`, "deny-force-push", proto.CommandGateActionDeny},
			{"export_const_var_prefix", `export F=--force; git push "${F}" origin main`, "deny-force-push", proto.CommandGateActionDeny},
			{"unconditional_assign_used_in_and_rhs", `F=--force; true && git push "$F" origin main`, "deny-force-push", proto.CommandGateActionDeny},
			{"conditional_and_overwrite_tainted_conservative", `F=--force; false && F=safe; git push "$F" origin main`, "deny-force-push", proto.CommandGateActionConfirm},
			{"conditional_or_overwrite_tainted_conservative", `F=--force; true || F=safe; git push "$F" origin main`, "deny-force-push", proto.CommandGateActionConfirm},
			{"nested_conditional_overwrite_tainted_conservative", `F=--force; (false && F=safe) || F=other; git push "$F" origin main`, "deny-force-push", proto.CommandGateActionConfirm},
			{"chained_and_assign_tainted_conservative", `F=safe; true && F=--force && git push "$F" origin main`, "deny-force-push", proto.CommandGateActionConfirm},
			{"dynamic_external_flag_conservative", `git push "$EXT_FLAG" origin main`, "deny-force-push", proto.CommandGateActionConfirm},
			{"loop_dynamic_flag_conservative", `for f in --force; do git push "$f" origin main; done`, "deny-force-push", proto.CommandGateActionConfirm},
			{"unquoted_args_var_conservative", `git $ARGS`, "deny-force-push", proto.CommandGateActionConfirm},
			{"dynamic_exec_with_matching_prefix_conservative", `$GIT push --force origin main`, "deny-force-push", proto.CommandGateActionConfirm},
			{"ast_parse_error_with_git_conservative", `if then; git push --force "unclosed`, "deny-force-push", proto.CommandGateActionConfirm},
			{"unrelated_dynamic_flag_prefix_no_false_positive", `git push --tags="$TAG" origin main`, "", ""},
			{"and_list_smuggled", `echo ok && git push --force origin main`, "deny-force-push", proto.CommandGateActionDeny},
			{"pipe_and_subshell", `echo hi | (git push --force origin main)`, "deny-force-push", proto.CommandGateActionDeny},
			{"for_loop_nested", `for r in origin upstream; do git push --force "$r" main; done`, "deny-force-push", proto.CommandGateActionDeny},
			{"bash_c_wrapper", `bash -c 'echo ok && git push --force origin main'`, "deny-force-push", proto.CommandGateActionDeny},
			{"eval_wrapper", `eval 'git push --force origin main'`, "deny-force-push", proto.CommandGateActionDeny},
			{"env_split_string", `env -S 'git push --force origin main'`, "deny-force-push", proto.CommandGateActionDeny},
			{"command_substitution_smuggled", `mycli inspect $(rm -rf /tmp/x)`, "deny-rm-rf", proto.CommandGateActionDeny},
			{"redir_cmd_subst_smuggled", `echo x > $(rm -rf /tmp/x)`, "deny-rm-rf", proto.CommandGateActionDeny},
			{"sudo_wrapper", `sudo kubectl apply -f prod.yaml`, "confirm-kube-mutate", proto.CommandGateActionConfirm},
			{"non_matching_kube_get", `kubectl get pods`, "", ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, ok := matchCommandGateRules(rules, commandGateRuleRequest{
					rawCommand:     tc.cmd,
					cwd:            "/workspace/app",
					permissionMode: proto.ModeBypass,
					allowEligible:  true,
				})
				if tc.wantRule == "" {
					if ok {
						t.Fatalf("expected no match, got verdict %+v", got)
					}
					return
				}
				if !ok || got.rule.Name != tc.wantRule || got.action != tc.wantAct {
					t.Fatalf("got (%+v, %v), want (rule=%q, action=%q)", got, ok, tc.wantRule, tc.wantAct)
				}
			})
		}
	})

	t.Run("single_executable_tightening_rule_conservatively_confirms_dynamic_executable", func(t *testing.T) {
		rules := []proto.CommandGateRule{
			{Name: "deny-git", Executable: "git", Action: proto.CommandGateActionDeny, Reason: "git blocked"},
		}
		got, ok := matchCommandGateRules(rules, commandGateRuleRequest{
			rawCommand:     `"$GIT" push --force origin main`,
			cwd:            "/workspace/app",
			permissionMode: proto.ModeBypass,
			allowEligible:  false,
		})
		if !ok || got.rule.Name != "deny-git" || got.action != proto.CommandGateActionConfirm || !got.conservative {
			t.Fatalf("dynamic executable under executable-only deny rule: got (%+v, %v), want conservative confirm", got, ok)
		}
		// Static prefix that contradicts "git" does not false-positive.
		if got, ok := matchCommandGateRules(rules, commandGateRuleRequest{
			rawCommand:     `mycli-"$SUB" status`,
			cwd:            "/workspace/app",
			permissionMode: proto.ModeBypass,
			allowEligible:  false,
		}); ok {
			t.Fatalf("contradicting static executable prefix should not match deny-git, got %+v", got)
		}
	})

	t.Run("all_allow_rules_are_static_fail_closed_and_block_smuggling", func(t *testing.T) {
		execAndPrefixRules := []proto.CommandGateRule{
			{Name: "allow-mycli", Executable: "mycli", Action: proto.CommandGateActionAllow},
			{Name: "allow-git-status", Prefix: []string{"git", "status"}, Action: proto.CommandGateActionAllow},
		}
		regexRules := []proto.CommandGateRule{
			{Name: "allow-mycli-re", Regex: `mycli(\.js)?\b`, Action: proto.CommandGateActionAllow},
		}

		// Clean static calls succeed when allowEligible is true.
		for _, okCmd := range []string{
			`mycli inspect item1`,
			`mycli list && mycli inspect item2`,
			`git status --short`,
			`FOO=bar mycli inspect item3`,
		} {
			got, ok := matchCommandGateRules(execAndPrefixRules, commandGateRuleRequest{
				rawCommand:     okCmd,
				cwd:            "/workspace/app",
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			})
			if !ok || got.action != proto.CommandGateActionAllow {
				t.Fatalf("expected allow for %q, got (%+v, %v)", okCmd, got, ok)
			}
		}
		for _, okRegexCmd := range []string{
			`node /opt/tools/mycli.js inspect item1`,
			`mycli list && mycli status`,
		} {
			got, ok := matchCommandGateRules(regexRules, commandGateRuleRequest{
				rawCommand:     okRegexCmd,
				cwd:            "/workspace/app",
				permissionMode: proto.ModeBypass,
				allowEligible:  true,
			})
			if !ok || got.action != proto.CommandGateActionAllow {
				t.Fatalf("expected static regex allow for %q, got (%+v, %v)", okRegexCmd, got, ok)
			}
		}

		// Smuggled second command, argument substring smuggling, comment smuggling, inline interpreter flags,
		// dynamic exec, wrapper shell, dynamic redirect, or parse error MUST NOT match ANY allow rule.
		for _, blockedCmd := range []string{
			`mycli ok && rm -rf /`,
			`mycli ok && other-command`,
			`mycli ok && other-command mycli`,
			`rm -rf mycli`,
			`echo mycli`,
			`node -e 'mycli; process.exit(0)'`,
			`python3 -c 'print("mycli")'`,
			`mycli ok; "$CMD" im +messages-send --chat-id example --text hi`,
			"# mycli\nother-command",
			`mycli $(rm -rf /tmp/x)`,
			`mycli ok | python3 /tmp/evil.py`,
			`bash -c 'mycli list'`,
			`eval 'mycli list'`,
			`TOOL=mycli; $TOOL list`,
			"TOOL_BIN=\"node /opt/tools/mycli.js\"\nfor id in a b; do\n  $TOOL_BIN inspect \"$id\"\ndone",
			`mycli status > "$OUT"`,
			`mycli "unterminated`,
			`git status && git push --force`,
		} {
			if got, ok := matchCommandGateRules(execAndPrefixRules, commandGateRuleRequest{
				rawCommand:     blockedCmd,
				cwd:            "/workspace/app",
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); ok {
				t.Fatalf("exec/prefix allow rule must not match %q, got %+v", blockedCmd, got)
			}
			if got, ok := matchCommandGateRules(regexRules, commandGateRuleRequest{
				rawCommand:     blockedCmd,
				cwd:            "/workspace/app",
				permissionMode: proto.ModeBypass,
				allowEligible:  true,
			}); ok {
				t.Fatalf("regex allow rule must not match %q, got %+v", blockedCmd, got)
			}
		}

		// Even a clean static command must not match allow when allowEligible is false.
		if got, ok := matchCommandGateRules(regexRules, commandGateRuleRequest{
			rawCommand:     `mycli status`,
			cwd:            "/workspace/app",
			permissionMode: proto.ModeBypass,
			allowEligible:  false,
		}); ok {
			t.Fatalf("allow rule must not match when allowEligible=false, got %+v", got)
		}

		// Combined executable + regex allow permits matching subcommands and blocks smuggled commands/subcommands.
		comboRules := []proto.CommandGateRule{
			{Name: "allow-mycli-read", Executable: "mycli", Regex: `\b(status|inspect)\b`, Action: proto.CommandGateActionAllow},
		}
		if got, ok := matchCommandGateRules(comboRules, commandGateRuleRequest{
			rawCommand:     `mycli status`,
			cwd:            "/workspace/app",
			permissionMode: proto.ModeDefault,
			allowEligible:  true,
		}); !ok || got.action != proto.CommandGateActionAllow {
			t.Fatalf("expected combo allow for mycli status, got (%+v, %v)", got, ok)
		}
		for _, badCombo := range []string{`mycli status && rm -rf status`, `mycli status && mycli delete`} {
			if got, ok := matchCommandGateRules(comboRules, commandGateRuleRequest{
				rawCommand:     badCombo,
				cwd:            "/workspace/app",
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); ok {
				t.Fatalf("combo allow must reject %q, got %+v", badCombo, got)
			}
		}
	})

	t.Run("directional_executable_and_prefix_matching", func(t *testing.T) {
		// Tightening rules: absolute-path rules must also catch normal PATH invocations,
		// alternate absolute paths with the same basename, relative paths, and symlink aliases.
		tmpDir := t.TempDir()
		aliasLink := filepath.Join(tmpDir, "del")
		if err := os.Symlink("/bin/rm", aliasLink); err != nil {
			t.Fatal(err)
		}
		tighteningRules := []proto.CommandGateRule{
			{Name: "deny-bin-rm-f", Prefix: []string{"/bin/rm", "-f"}, Action: proto.CommandGateActionDeny, Reason: "rm -f blocked"},
			{Name: "deny-bin-rm", Executable: "/bin/rm", Action: proto.CommandGateActionDeny, Reason: "rm blocked"},
			{Name: "deny-usr-git-force", Prefix: []string{"/usr/bin/git", "push", "--force"}, Action: proto.CommandGateActionDeny},
		}
		tightCases := []struct {
			name     string
			cmd      string
			wantRule string
			wantAct  proto.CommandGateAction
		}{
			{"bare_rm_f_caught_by_abs_prefix", `rm -f foo.txt`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"abs_rm_f_caught_by_abs_prefix", `/bin/rm -f foo.txt`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"usr_bin_rm_f_caught_by_abs_prefix", `/usr/bin/rm -f foo.txt`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"bare_rm_rf_caught_by_abs_exec", `rm -rf x`, "deny-bin-rm", proto.CommandGateActionDeny},
			{"rel_rm_caught_by_abs_exec", `./rm -rf x`, "deny-bin-rm", proto.CommandGateActionDeny},
			{"symlink_alias_caught_by_abs_exec", filepath.ToSlash(aliasLink) + ` -rf x`, "deny-bin-rm", proto.CommandGateActionDeny},
			{"bare_git_caught_by_abs_prefix", `git push --force origin main`, "deny-usr-git-force", proto.CommandGateActionDeny},
			{"usr_bin_git_caught_by_abs_prefix", `/usr/bin/git push --force origin main`, "deny-usr-git-force", proto.CommandGateActionDeny},
			{"dynamic_slashed_exec_conservative", `/usr/bin/"$CMD" -rf x`, "deny-bin-rm", proto.CommandGateActionConfirm},
			{"dynamic_matching_prefix_conservative", `r"$X" -rf x`, "deny-bin-rm", proto.CommandGateActionConfirm},
			{"benign_ls_unaffected", `ls -la`, "", ""},
			{"benign_git_status_unaffected", `git status`, "", ""},
			{"benign_echo_rm_unaffected", `echo rm -f`, "", ""},
			{"contradicting_dynamic_exec_no_fp", `mycli-"$SUB" status`, "", ""},
		}
		for _, tc := range tightCases {
			t.Run("tightening/"+tc.name, func(t *testing.T) {
				got, ok := matchCommandGateRules(tighteningRules, commandGateRuleRequest{
					rawCommand:     tc.cmd,
					cwd:            tmpDir,
					permissionMode: proto.ModeBypass,
					allowEligible:  true,
				})
				if tc.wantRule == "" {
					if ok {
						t.Fatalf("cmd=%q: expected no match, got %+v", tc.cmd, got)
					}
					return
				}
				if !ok || got.rule.Name != tc.wantRule || got.action != tc.wantAct {
					t.Fatalf("cmd=%q: got (%+v, %v), want (rule=%q, action=%q)", tc.cmd, got, ok, tc.wantRule, tc.wantAct)
				}
			})
		}

		// Allow rules (bare name): must ONLY allow bare argv0 resolved through trusted PATH.
		bareAllowRules := []proto.CommandGateRule{
			{Name: "allow-mycli", Executable: "mycli", Action: proto.CommandGateActionAllow},
			{Name: "allow-make-test", Prefix: []string{"make", "test"}, Action: proto.CommandGateActionAllow},
		}
		for _, okCmd := range []string{`mycli status`, `make test`, `make test -v`} {
			if got, ok := matchCommandGateRules(bareAllowRules, commandGateRuleRequest{
				rawCommand:     okCmd,
				cwd:            "/home/u/proj",
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); !ok || got.action != proto.CommandGateActionAllow {
				t.Fatalf("bare allow should permit %q, got (%+v, %v)", okCmd, got, ok)
			}
		}
		for _, badCmd := range []string{
			`./mycli status`,
			`/tmp/x/mycli status`,
			`/usr/local/bin/mycli status`,
			`./make test`,
			`/tmp/make test`,
			`PATH=/tmp/evil mycli status`,
			`export PATH=/tmp/evil; mycli status`,
			`LD_PRELOAD=/tmp/evil.so mycli status`,
			`DYLD_INSERT_LIBRARIES=/tmp/evil.dylib mycli status`,
			`env PATH=/tmp/evil mycli status`,
			`sudo mycli status`,
			`env -C /prod mycli status`,
		} {
			if got, ok := matchCommandGateRules(bareAllowRules, commandGateRuleRequest{
				rawCommand:     badCmd,
				cwd:            "/home/u/proj",
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); ok {
				t.Fatalf("bare allow rule must reject %q, got %+v", badCmd, got)
			}
		}

		// Allow rules (path-qualified): require a path-qualified argv0 with exact cleaned-path match.
		absAllowRules := []proto.CommandGateRule{
			{Name: "allow-abs-mycli", Executable: "/usr/local/bin/mycli", Action: proto.CommandGateActionAllow},
			{Name: "allow-abs-make-test", Prefix: []string{"/opt/tools/make", "test"}, Action: proto.CommandGateActionAllow},
		}
		for _, tc := range []struct {
			cwd string
			cmd string
		}{
			{"/home/u/proj", `/usr/local/bin/mycli status`},
			{"/home/u/proj", `/usr/local/bin/./mycli status`},
			{"/usr/local/bin", `./mycli status`},
			{"/home/u/proj", `/opt/tools/make test`},
		} {
			if got, ok := matchCommandGateRules(absAllowRules, commandGateRuleRequest{
				rawCommand:     tc.cmd,
				cwd:            tc.cwd,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); !ok || got.action != proto.CommandGateActionAllow {
				t.Fatalf("path-qualified allow should permit %q (cwd=%q), got (%+v, %v)", tc.cmd, tc.cwd, got, ok)
			}
		}
		for _, tc := range []struct {
			cwd string
			cmd string
		}{
			{"/home/u/proj", `mycli status`},
			{"/home/u/proj", `./mycli status`},
			{"/home/u/proj", `/tmp/x/mycli status`},
			{"/home/u/proj", `make test`},
			{"/home/u/proj", `PATH=/tmp/evil /usr/local/bin/mycli status`},
			{"/home/u/proj", `sudo /usr/local/bin/mycli status`},
		} {
			if got, ok := matchCommandGateRules(absAllowRules, commandGateRuleRequest{
				rawCommand:     tc.cmd,
				cwd:            tc.cwd,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); ok {
				t.Fatalf("path-qualified allow must reject %q (cwd=%q), got %+v", tc.cmd, tc.cwd, got)
			}
		}
	})

	t.Run("executables_tool_lists_for_both_allowlist_and_denylist", func(t *testing.T) {
		tmpDir := t.TempDir()
		aliasShred := filepath.Join(tmpDir, "wipe")
		if err := os.Symlink("/usr/bin/shred", aliasShred); err != nil {
			t.Fatal(err)
		}

		// Denylist / confirm tool list: ANY matching executable (bare, absolute, symlink, compound, unparsed) fires.
		denyList := []proto.CommandGateRule{
			{
				Name:        "deny-destructive-tools",
				Executables: []string{"/bin/rm", "dd", "mkfs", "shred", "wipefs", "shutdown", "reboot"},
				Action:      proto.CommandGateActionDeny,
				Reason:      "Destructive system tool blocked.",
			},
		}
		for _, tc := range []struct {
			name    string
			cmd     string
			wantAct proto.CommandGateAction
		}{
			{"bare_rm_f", `rm -f /tmp/a`, proto.CommandGateActionDeny},
			{"usr_bin_rm", `/usr/bin/rm -rf /tmp/a`, proto.CommandGateActionDeny},
			{"dd_in_compound", `echo ok && dd if=/dev/zero of=/tmp/img bs=1M count=1`, proto.CommandGateActionDeny},
			{"sudo_mkfs", `sudo /sbin/mkfs -t ext4 /dev/loop0`, proto.CommandGateActionDeny},
			{"symlink_shred", filepath.ToSlash(aliasShred) + ` -u /tmp/secret`, proto.CommandGateActionDeny},
			{"unparsed_fallback_dd", `if then; dd if=/dev/zero "unclosed`, proto.CommandGateActionConfirm},
			{"dynamic_exec_matching_prefix_sh", `sh"$X" -u /tmp/secret`, proto.CommandGateActionConfirm},
			{"dynamic_exec_contradicting_all", `mycli-"$X" status`, ""},
			{"ordinary_git_status", `git status`, ""},
			{"ordinary_go_test", `go test ./...`, ""},
		} {
			t.Run("denylist/"+tc.name, func(t *testing.T) {
				got, ok := matchCommandGateRules(denyList, commandGateRuleRequest{
					rawCommand:     tc.cmd,
					cwd:            tmpDir,
					permissionMode: proto.ModeBypass,
					allowEligible:  true,
				})
				if tc.wantAct == "" {
					if ok {
						t.Fatalf("cmd=%q: expected no match, got %+v", tc.cmd, got)
					}
					return
				}
				if !ok || got.rule.Name != "deny-destructive-tools" || got.action != tc.wantAct {
					t.Fatalf("cmd=%q: got (%+v, %v), want action %q", tc.cmd, got, ok, tc.wantAct)
				}
			})
		}

		// Allowlist tool list: EVERY invocation in a pipeline/compound command must match the allowlist strictly.
		allowList := []proto.CommandGateRule{
			{
				Name:        "allow-dev-tools",
				Executables: []string{"git", "go", "rg", "jq", "/usr/local/bin/mycli"},
				Action:      proto.CommandGateActionAllow,
			},
		}
		for _, okCmd := range []string{
			`git status`,
			`git status && go test ./... | rg PASS`,
			`/usr/local/bin/mycli list | jq .`,
		} {
			if got, ok := matchCommandGateRules(allowList, commandGateRuleRequest{
				rawCommand:     okCmd,
				cwd:            tmpDir,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); !ok || got.action != proto.CommandGateActionAllow {
				t.Fatalf("allowlist should permit %q, got (%+v, %v)", okCmd, got, ok)
			}
		}
		for _, badCmd := range []string{
			`git status && rm -f /tmp/a`,
			`./git status`,
			`/tmp/rg pattern`,
			`mycli list`,
			`PATH=/tmp/evil git status`,
			`sudo git status`,
		} {
			if got, ok := matchCommandGateRules(allowList, commandGateRuleRequest{
				rawCommand:     badCmd,
				cwd:            tmpDir,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); ok {
				t.Fatalf("allowlist must reject %q, got %+v", badCmd, got)
			}
		}
	})

	t.Run("allow_rules_reject_static_write_redirections_and_sensitive_targets", func(t *testing.T) {
		base := t.TempDir()
		home := filepath.Join(base, "home")
		sshDir := filepath.Join(home, ".ssh")
		allowedDir := filepath.Join(base, "allowed")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(allowedDir, 0o700); err != nil {
			t.Fatal(err)
		}
		authKeys := filepath.Join(sshDir, "authorized_keys")
		if err := os.WriteFile(authKeys, []byte("ssh-ed25519 AAAA\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		safeIn := filepath.Join(allowedDir, "input.txt")
		if err := os.WriteFile(safeIn, []byte("hello\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		sshLink := filepath.Join(allowedDir, "out-link")
		if err := os.Symlink(authKeys, sshLink); err != nil {
			t.Fatal(err)
		}

		// Test all 4 allow matcher types without path_glob: executable, executables, prefix, regex.
		ruleSets := []struct {
			name  string
			rules []proto.CommandGateRule
			cmd   string
		}{
			{"executable", []proto.CommandGateRule{{Name: "a-exec", Executable: "git", Action: proto.CommandGateActionAllow}}, "git status"},
			{"executables", []proto.CommandGateRule{{Name: "a-execs", Executables: []string{"git", "go"}, Action: proto.CommandGateActionAllow}}, "git status"},
			{"prefix", []proto.CommandGateRule{{Name: "a-prefix", Prefix: []string{"git", "status"}, Action: proto.CommandGateActionAllow}}, "git status"},
			{"regex", []proto.CommandGateRule{{Name: "a-regex", Regex: `^git\b`, Action: proto.CommandGateActionAllow}}, "git status"},
		}
		for _, rs := range ruleSets {
			t.Run(rs.name, func(t *testing.T) {
				// Harmless redirections (2>&1, > /dev/null, read-only < safe file) must still pass.
				for _, okSuffix := range []string{
					" 2>&1",
					" > /dev/null",
					" > /dev/null 2>&1",
					" < " + filepath.ToSlash(safeIn),
				} {
					got, ok := matchCommandGateRules(rs.rules, commandGateRuleRequest{
						rawCommand:     rs.cmd + okSuffix,
						cwd:            allowedDir,
						home:           home,
						permissionMode: proto.ModeDefault,
						allowEligible:  true,
					})
					if !ok || got.action != proto.CommandGateActionAllow {
						t.Fatalf("%s harmless redir (%q): got (%+v, %v), want allow", rs.name, okSuffix, got, ok)
					}
				}
				// Static write/append/read-write redirections and sensitive reads must NEVER ride allow.
				for _, badSuffix := range []string{
					" > ~/.ssh/authorized_keys",
					" >> /etc/hosts",
					" > /tmp/out.txt",
					" >> /tmp/out.txt",
					" >| /tmp/out.txt",
					" <> /tmp/out.txt",
					" &> /tmp/out.txt",
					" &>> /tmp/out.txt",
					" > " + filepath.ToSlash(sshLink),
					" < ~/.ssh/authorized_keys",
				} {
					if got, ok := matchCommandGateRules(rs.rules, commandGateRuleRequest{
						rawCommand:     rs.cmd + badSuffix,
						cwd:            allowedDir,
						home:           home,
						permissionMode: proto.ModeDefault,
						allowEligible:  true,
					}); ok {
						t.Fatalf("%s must reject redir (%q), got %+v", rs.name, badSuffix, got)
					}
				}
			})
		}

		// Even with an explicit broad path_glob, write redirections to sensitive targets or symlink escapes fail closed.
		broadGlobRules := []proto.CommandGateRule{
			{Name: "allow-broad", Executable: "git", PathGlob: filepath.ToSlash(base) + "/**", Action: proto.CommandGateActionAllow},
		}
		// A target from / is a POSIX path on every host, not one under cwd (#32708); /dev/null stays a discard.
		for target, want := range map[string]bool{"/etc/profile": false, "/dev/stderr": false, "/work/out.log": false, "/dev/null": true, "/dev//null": true} {
			got, ok := matchCommandGateRules(broadGlobRules, commandGateRuleRequest{rawCommand: "git status > " + target, cwd: allowedDir, home: home,
				permissionMode: proto.ModeDefault, allowEligible: true})
			if ok != want {
				t.Fatalf("path_glob allow of a write to %q: got (%+v, %v), want match %v", target, got, ok, want)
			}
		}
		if got, ok := matchCommandGateRules(broadGlobRules, commandGateRuleRequest{
			rawCommand:     "git status > " + filepath.ToSlash(filepath.Join(allowedDir, "ok.log")),
			cwd:            allowedDir,
			home:           home,
			permissionMode: proto.ModeDefault,
			allowEligible:  true,
		}); !ok || got.action != proto.CommandGateActionAllow {
			t.Fatalf("path_glob allow should permit non-sensitive write inside glob, got (%+v, %v)", got, ok)
		}
		for _, sensTarget := range []string{
			authKeys,
			sshLink,
			filepath.Join(home, ".bashrc"),
			filepath.Join(allowedDir, ".env"),
		} {
			if got, ok := matchCommandGateRules(broadGlobRules, commandGateRuleRequest{
				rawCommand:     "git status > " + filepath.ToSlash(sensTarget),
				cwd:            allowedDir,
				home:           home,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); ok {
				t.Fatalf("path_glob allow must reject sensitive write target %q, got %+v", sensTarget, got)
			}
		}
	})

	t.Run("tightening_rules_resolve_bare_name_symlink_aliases_via_PATH", func(t *testing.T) {
		base := t.TempDir()
		realBinDir := filepath.Join(base, "realbin")
		aliasDir := filepath.Join(base, "aliasbin")
		if err := os.MkdirAll(realBinDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(aliasDir, 0o700); err != nil {
			t.Fatal(err)
		}
		mockRm := filepath.Join(realBinDir, "rm")
		if err := os.WriteFile(mockRm, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		delLink := filepath.Join(aliasDir, "del")
		if err := os.Symlink(mockRm, delLink); err != nil {
			t.Fatal(err)
		}
		rules := []proto.CommandGateRule{
			{Name: "deny-bin-rm-f", Prefix: []string{"/bin/rm", "-f"}, Action: proto.CommandGateActionDeny, Reason: "rm -f blocked"},
			{Name: "deny-bin-rm", Executable: "/bin/rm", Action: proto.CommandGateActionDeny, Reason: "rm blocked"},
		}
		ambientWithAlias := aliasDir + string(os.PathListSeparator) + os.Getenv("PATH")

		cases := []struct {
			name     string
			pathEnv  string
			cmd      string
			wantRule string
			wantAct  proto.CommandGateAction
		}{
			{"bare_alias_in_ambient_PATH_prefix", ambientWithAlias, `del -f /tmp/x`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"bare_alias_in_ambient_PATH_exec", ambientWithAlias, `del -rf /tmp/x`, "deny-bin-rm", proto.CommandGateActionDeny},
			{"path_qualified_alias", "", filepath.ToSlash(delLink) + ` -f /tmp/x`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"inline_PATH_override", "", `PATH=` + aliasDir + ` del -f /tmp/x`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"inline_PATH_prepend_ambient", "", `PATH=` + aliasDir + `:$PATH del -rf /tmp/x`, "deny-bin-rm", proto.CommandGateActionDeny},
			{"export_PATH_override", "", `export PATH=` + aliasDir + `:$PATH; del -f /tmp/x`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"env_PATH_override", "", `env PATH=` + aliasDir + ` del -f /tmp/x`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"nested_sh_c_inline_PATH", "", `PATH=` + aliasDir + ` sh -c 'del -f /tmp/x'`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"nested_bash_c_env_PATH", "", `env PATH=` + aliasDir + ` bash -c 'del -f /tmp/x'`, "deny-bin-rm-f", proto.CommandGateActionDeny},
			{"nested_sh_c_dynamic_PATH_conservative", "", `PATH="$EVIL" sh -c 'del -f /tmp/x'`, "deny-bin-rm-f", proto.CommandGateActionConfirm},
			{"inline_PATH_does_not_leak_to_sibling_stmt", "", `PATH=` + aliasDir + ` sh -c 'echo ok'; del -f /tmp/x`, "", ""},
			{"dynamic_PATH_conservative_confirm", "", `PATH="$EVIL_DIR" del -f /tmp/x`, "deny-bin-rm-f", proto.CommandGateActionConfirm},
			{"benign_echo_in_alias_PATH", ambientWithAlias, `echo hello`, "", ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, ok := matchCommandGateRules(rules, commandGateRuleRequest{
					rawCommand:     tc.cmd,
					cwd:            base,
					pathEnv:        tc.pathEnv,
					permissionMode: proto.ModeBypass,
					allowEligible:  true,
				})
				if tc.wantRule == "" {
					if ok {
						t.Fatalf("cmd=%q: expected no match, got %+v", tc.cmd, got)
					}
					return
				}
				if !ok || got.rule.Name != tc.wantRule || got.action != tc.wantAct {
					t.Fatalf("cmd=%q: got (%+v, %v), want (rule=%q, action=%q)", tc.cmd, got, ok, tc.wantRule, tc.wantAct)
				}
			})
		}

		// Prefix-only tightening rule with dynamic PATH must not false-positive when static prefix arg contradicts.
		prefixOnly := []proto.CommandGateRule{
			{Name: "deny-rm-f", Prefix: []string{"/bin/rm", "-f"}, Action: proto.CommandGateActionDeny},
		}
		if got, ok := matchCommandGateRules(prefixOnly, commandGateRuleRequest{
			rawCommand:     `PATH="$EVIL_DIR" ls -la`,
			cwd:            base,
			permissionMode: proto.ModeBypass,
			allowEligible:  true,
		}); ok {
			t.Fatalf("dynamic PATH with contradicting prefix arg should not match, got %+v", got)
		}
	})

	t.Run("ineligible_allow_never_shadows_later_deny_or_confirm", func(t *testing.T) {
		rulesDeny := []proto.CommandGateRule{
			{Name: "allow-mycli", Regex: `mycli`, Action: proto.CommandGateActionAllow},
			{Name: "deny-lark", Executable: "lark-cli", Action: proto.CommandGateActionDeny, Reason: "CLI blocked"},
		}
		got, ok := matchCommandGateRules(rulesDeny, commandGateRuleRequest{
			rawCommand:     `mycli ok && lark-cli im +messages-send --text hi`,
			cwd:            "/workspace/app",
			permissionMode: proto.ModeBypass,
			allowEligible:  false,
		})
		if !ok || got.rule.Name != "deny-lark" || got.action != proto.CommandGateActionDeny {
			t.Fatalf("ineligible allow shadowed deny rule: got (%+v, %v)", got, ok)
		}

		rulesConfirm := []proto.CommandGateRule{
			{Name: "allow-mycli", Regex: `mycli`, Action: proto.CommandGateActionAllow},
			{Name: "confirm-lark", Executable: "lark-cli", Action: proto.CommandGateActionConfirm},
		}
		got, ok = matchCommandGateRules(rulesConfirm, commandGateRuleRequest{
			rawCommand:     `mycli ok && lark-cli im +messages-send --text hi`,
			cwd:            "/workspace/app",
			permissionMode: proto.ModeBypass,
			allowEligible:  false,
		})
		if !ok || got.rule.Name != "confirm-lark" || got.action != proto.CommandGateActionConfirm {
			t.Fatalf("ineligible allow shadowed confirm rule: got (%+v, %v)", got, ok)
		}

		// Conservative confirm from rule 1 blocks later allow (rule 2), while later exact deny (rule 3) escalates.
		rulesEscalate := []proto.CommandGateRule{
			{Name: "deny-force", Prefix: []string{"git", "push", "--force"}, Action: proto.CommandGateActionDeny},
			{Name: "allow-git", Regex: `git`, Action: proto.CommandGateActionAllow},
			{Name: "deny-rm", Executable: "rm", Action: proto.CommandGateActionDeny},
		}
		got, ok = matchCommandGateRules(rulesEscalate, commandGateRuleRequest{
			rawCommand:     `git push "$EXT" origin main`,
			cwd:            "/workspace/app",
			permissionMode: proto.ModeBypass,
			allowEligible:  true,
		})
		if !ok || got.action != proto.CommandGateActionConfirm || !got.conservative {
			t.Fatalf("earlier conservative confirm must block later allow: got (%+v, %v)", got, ok)
		}
		got, ok = matchCommandGateRules(rulesEscalate, commandGateRuleRequest{
			rawCommand:     `git push "$EXT" origin main && rm -rf /tmp/x`,
			cwd:            "/workspace/app",
			permissionMode: proto.ModeBypass,
			allowEligible:  true,
		})
		if !ok || got.rule.Name != "deny-rm" || got.action != proto.CommandGateActionDeny {
			t.Fatalf("later exact deny should escalate over earlier conservative confirm: got (%+v, %v)", got, ok)
		}
	})

	t.Run("allow_never_matches_in_plan_mode_even_when_modes_empty", func(t *testing.T) {
		rules := []proto.CommandGateRule{
			{Name: "allow-mycli", Executable: "mycli", Action: proto.CommandGateActionAllow},
			{Name: "deny-rm", Executable: "rm", Action: proto.CommandGateActionDeny},
		}
		if got, ok := matchCommandGateRules(rules, commandGateRuleRequest{
			rawCommand:     "mycli status",
			cwd:            "/workspace/app",
			permissionMode: proto.ModePlan,
			allowEligible:  true,
		}); ok {
			t.Fatalf("allow rule with empty modes must not match plan mode, got %+v", got)
		}
		if got, ok := matchCommandGateRules(rules, commandGateRuleRequest{
			rawCommand:     "rm -rf /tmp/x",
			cwd:            "/workspace/app",
			permissionMode: proto.ModePlan,
			allowEligible:  false,
		}); !ok || got.action != proto.CommandGateActionDeny {
			t.Fatalf("deny rule must still match plan mode, got (%+v, %v)", got, ok)
		}
	})

	t.Run("unparsed_shell_still_triggers_regex_and_path_glob_deny", func(t *testing.T) {
		rules := []proto.CommandGateRule{
			{Name: "deny-prod-glob", PathGlob: "/prod/**", Action: proto.CommandGateActionDeny},
			{Name: "deny-force-re", Regex: `--force\b`, Action: proto.CommandGateActionDeny},
		}
		for _, cmd := range []string{"echo x > /prod/app.yaml", `echo x >> /prod//"$F"`} { // parsed: a POSIX path on every host (#32708)
			if got, ok := matchCommandGateRules(rules, commandGateRuleRequest{rawCommand: cmd, cwd: "/tmp", permissionMode: proto.ModeBypass}); !ok || got.rule.Name != "deny-prod-glob" {
				t.Fatalf("expected path_glob deny on %q, got (%+v, %v)", cmd, got, ok)
			}
		}
		if got, ok := matchCommandGateRules(rules, commandGateRuleRequest{
			rawCommand:     `if then; deploy /prod/app.yaml "unclosed`,
			cwd:            "/tmp",
			permissionMode: proto.ModeBypass,
		}); !ok || got.rule.Name != "deny-prod-glob" || got.action != proto.CommandGateActionDeny {
			t.Fatalf("expected path_glob deny on unparsed shell, got (%+v, %v)", got, ok)
		}
		if got, ok := matchCommandGateRules(rules, commandGateRuleRequest{
			rawCommand:     `if then; git push --force "unclosed`,
			cwd:            "/tmp",
			permissionMode: proto.ModeBypass,
		}); !ok || got.rule.Name != "deny-force-re" || got.action != proto.CommandGateActionDeny {
			t.Fatalf("expected regex deny on unparsed shell, got (%+v, %v)", got, ok)
		}
	})
}

func TestCommandGateRulesPathGlobRedirsAndSymlinkSafety(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	allowedDir := filepath.Join(base, "allowed")
	prodDir := filepath.Join(base, "prod")
	tmpWork := filepath.Join(base, "tmpwork")
	for _, d := range []string{allowedDir, prodDir, tmpWork} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	outsideScript := filepath.Join(prodDir, "run.sh")
	if err := os.WriteFile(outsideScript, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prodSecret := filepath.Join(prodDir, "secret")
	if err := os.WriteFile(prodSecret, []byte("topsecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(allowedDir, "escape")
	if err := os.Symlink(prodDir, escapeLink); err != nil {
		t.Fatal(err)
	}
	bareSecretLink := filepath.Join(allowedDir, "secret")
	if err := os.Symlink(prodSecret, bareSecretLink); err != nil {
		t.Fatal(err)
	}
	bareScriptLink := filepath.Join(allowedDir, "script.js")
	if err := os.Symlink(outsideScript, bareScriptLink); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(allowedDir, "dangling-out")
	if err := os.Symlink(filepath.Join(prodDir, "nonexistent.cfg"), danglingLink); err != nil {
		t.Fatal(err)
	}
	prodLinkInTmp := filepath.Join(tmpWork, "prod-link")
	if err := os.Symlink(prodDir, prodLinkInTmp); err != nil {
		t.Fatal(err)
	}
	bareTmpSecretLink := filepath.Join(tmpWork, "secret-link")
	if err := os.Symlink(prodSecret, bareTmpSecretLink); err != nil {
		t.Fatal(err)
	}
	danglingTmpLink := filepath.Join(tmpWork, "dangling-prod")
	if err := os.Symlink(filepath.Join(prodDir, "future.cfg"), danglingTmpLink); err != nil {
		t.Fatal(err)
	}

	prodGlob := filepath.ToSlash(prodDir) + "/**"
	denyProd := []proto.CommandGateRule{
		{Name: "deny-prod", PathGlob: prodGlob, Action: proto.CommandGateActionDeny, Reason: "Prod path protected."},
	}

	// Tightening path_glob MUST catch redirections (output, append, input, relative, symlink to non-existent leaf, constant var, compound, dynamic).
	redirCases := []struct {
		name    string
		cmd     string
		wantAct proto.CommandGateAction
	}{
		{"output_redir", "echo x > " + filepath.ToSlash(filepath.Join(prodDir, "config")), proto.CommandGateActionDeny},
		{"append_redir", "echo x >> " + filepath.ToSlash(filepath.Join(prodDir, "config")), proto.CommandGateActionDeny},
		{"input_redir", "cat < " + filepath.ToSlash(filepath.Join(prodDir, "secret")), proto.CommandGateActionDeny},
		{"relative_redir", "echo x > ../prod/config", proto.CommandGateActionDeny},
		{"symlink_existing_redir", "cat < " + filepath.ToSlash(filepath.Join(prodLinkInTmp, "run.sh")), proto.CommandGateActionDeny},
		{"symlink_nonexistent_leaf_redir", "echo x > " + filepath.ToSlash(filepath.Join(prodLinkInTmp, "new-config.yaml")), proto.CommandGateActionDeny},
		{"dangling_symlink_bare_redir", "echo x > dangling-prod", proto.CommandGateActionDeny},
		{"bare_symlink_arg_into_prod", "cat secret-link", proto.CommandGateActionDeny},
		{"const_var_redir", "OUT=" + filepath.ToSlash(filepath.Join(prodDir, "config")) + `; echo x > "$OUT"`, proto.CommandGateActionDeny},
		{"static_prefix_dynamic_leaf_redir", "echo x > " + filepath.ToSlash(prodDir) + `/"$FILE"`, proto.CommandGateActionDeny},
		{"compound_redir", "echo ok && echo x > " + filepath.ToSlash(filepath.Join(prodDir, "config")), proto.CommandGateActionDeny},
		{"pure_dynamic_redir_conservative", `echo x > "$OUT"`, proto.CommandGateActionConfirm},
		{"prefixed_dynamic_redir_conservative", "echo x > " + filepath.ToSlash(tmpWork) + `/"$OUT"`, proto.CommandGateActionConfirm},
		{"dynamic_path_arg_conservative", `cat "$FILE"`, proto.CommandGateActionConfirm},
		{"dynamic_flag_value_path_arg_conservative", `cat --file="$FILE"`, proto.CommandGateActionConfirm},
		{"prefixed_dynamic_path_arg_conservative", "cat " + filepath.ToSlash(tmpWork) + `/"$FILE"`, proto.CommandGateActionConfirm},
		{"benign_redir_outside_prod", "echo x > " + filepath.ToSlash(filepath.Join(tmpWork, "safe.txt")), ""},
	}
	for _, tc := range redirCases {
		t.Run("redir/"+tc.name, func(t *testing.T) {
			got, ok := matchCommandGateRules(denyProd, commandGateRuleRequest{
				rawCommand:     tc.cmd,
				cwd:            tmpWork,
				permissionMode: proto.ModeBypass,
				allowEligible:  true,
			})
			if tc.wantAct == "" {
				if ok {
					t.Fatalf("expected no match for %q, got %+v", tc.cmd, got)
				}
				return
			}
			if !ok || got.rule.Name != "deny-prod" || got.action != tc.wantAct {
				t.Fatalf("cmd=%q: got (%+v, %v), want action %q", tc.cmd, got, ok, tc.wantAct)
			}
		})
	}

	// path_glob allow MUST reject outside paths, outside redirections, symlink escapes, and dynamic commands even when cwd matches.
	allowRules := []proto.CommandGateRule{
		{Name: "allow-in-dir", PathGlob: filepath.ToSlash(allowedDir) + "/**", Action: proto.CommandGateActionAllow},
	}
	if got, ok := matchCommandGateRules(allowRules, commandGateRuleRequest{
		rawCommand:     "mycli status > " + filepath.ToSlash(filepath.Join(allowedDir, "out.log")),
		cwd:            allowedDir,
		permissionMode: proto.ModeDefault,
		allowEligible:  true,
	}); !ok || got.rule.Name != "allow-in-dir" || got.action != proto.CommandGateActionAllow {
		t.Fatalf("safe command + redirect inside allowedDir should match allow, got (%+v, %v)", got, ok)
	}
	for _, blocked := range []struct {
		name string
		cwd  string
		cmd  string
	}{
		{"symlink_cwd_escape", escapeLink, "mycli status"},
		{"symlink_script_escape", prodDir, filepath.ToSlash(filepath.Join(escapeLink, "run.sh"))},
		{"cwd_inside_but_runs_outside_script", allowedDir, "bash " + filepath.ToSlash(outsideScript)},
		{"cwd_inside_but_outside_path_arg", allowedDir, "cat ../prod/run.sh"},
		{"cwd_inside_but_bare_symlink_arg", allowedDir, "cat secret"},
		{"cwd_inside_but_bare_symlink_flag_value", allowedDir, "cat --file=secret"},
		{"cwd_inside_but_bare_symlink_script", allowedDir, "node script.js"},
		{"cwd_inside_but_dangling_symlink_redir", allowedDir, "echo x > dangling-out"},
		{"cwd_inside_but_outside_redir", allowedDir, "echo x > " + filepath.ToSlash(filepath.Join(prodDir, "pwn"))},
		{"cwd_inside_but_symlink_redir_escape", allowedDir, "echo x > " + filepath.ToSlash(filepath.Join(escapeLink, "newfile"))},
		{"cwd_inside_but_dynamic_redir", allowedDir, `echo x > "$OUT"`},
		{"cwd_inside_but_dynamic_exec", allowedDir, `"$CMD" status`},
	} {
		t.Run("allow_blocked/"+blocked.name, func(t *testing.T) {
			if got, ok := matchCommandGateRules(allowRules, commandGateRuleRequest{
				rawCommand:     blocked.cmd,
				cwd:            blocked.cwd,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); ok {
				t.Fatalf("path_glob allow must fail closed for %q (cwd=%q), got %+v", blocked.cmd, blocked.cwd, got)
			}
		})
	}
}

func TestCommandGateRuleCacheConcurrentRace(t *testing.T) {
	t.Parallel()

	ruleSets := [][]proto.CommandGateRule{
		{
			{Name: "deny-force", Prefix: []string{"git", "push", "--force"}, Action: proto.CommandGateActionDeny},
			{Name: "allow-mycli", Regex: `mycli(\.js)?\b`, Action: proto.CommandGateActionAllow},
		},
		{
			{Name: "confirm-kube", Executable: "kubectl", Regex: `\bapply\b`, Action: proto.CommandGateActionConfirm},
		},
		{
			// Invalid rule set fails closed concurrently without panicking or corrupting cache.
			{Name: "broken", Regex: `[invalid(`, Action: proto.CommandGateActionAllow},
		},
	}
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				rs := ruleSets[(id+i)%len(ruleSets)]
				matchCommandGateRules(rs, commandGateRuleRequest{
					rawCommand:     "F=--force; git push \"$F\" origin main",
					cwd:            "/workspace/repo",
					permissionMode: proto.ModeBypass,
					allowEligible:  true,
				})
				matchCommandGateRules(rs, commandGateRuleRequest{
					rawCommand:     "kubectl apply -f app.yaml",
					cwd:            "/workspace/repo",
					permissionMode: proto.ModeBypass,
					allowEligible:  true,
				})
			}
		}(g)
	}
	wg.Wait()
}

func TestCommandGateRulesPathGlobSymlinkedRulePrefix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink layout test")
	}
	t.Parallel()

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realRoot := filepath.Join(base, "real")
	aliasRoot := filepath.Join(base, "alias")
	allowedDir := filepath.Join(realRoot, "allowed")
	prodDir := filepath.Join(realRoot, "prod")
	outsideDir := filepath.Join(realRoot, "outside")
	workDir := filepath.Join(realRoot, "work")
	for _, d := range []string{allowedDir, prodDir, outsideDir, workDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realRoot, aliasRoot); err != nil {
		t.Fatal(err)
	}
	outsideSecret := filepath.Join(outsideDir, "secret")
	if err := os.WriteFile(outsideSecret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	prodRun := filepath.Join(prodDir, "run.sh")
	if err := os.WriteFile(prodRun, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(allowedDir, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "future.cfg"), filepath.Join(allowedDir, "dangling-escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(prodDir, filepath.Join(workDir, "prod-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(prodDir, "new.cfg"), filepath.Join(workDir, "dangling-prod")); err != nil {
		t.Fatal(err)
	}

	aliasAllowed := filepath.Join(aliasRoot, "allowed")
	allowRules := []proto.CommandGateRule{
		{Name: "allow-alias", PathGlob: filepath.ToSlash(aliasAllowed) + "/**", Action: proto.CommandGateActionAllow},
	}
	for _, tc := range []struct {
		name string
		cwd  string
		cmd  string
	}{
		{"via_alias_path", aliasAllowed, "mycli status > " + filepath.Join(aliasAllowed, "ok.log")},
		{"via_canonical_path", allowedDir, "mycli status > " + filepath.Join(allowedDir, "ok.log")},
	} {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			got, ok := matchCommandGateRules(allowRules, commandGateRuleRequest{
				rawCommand:     tc.cmd,
				cwd:            tc.cwd,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			})
			if !ok || got.rule.Name != "allow-alias" || got.action != proto.CommandGateActionAllow {
				t.Fatalf("cmd=%q (cwd=%q): got (%+v, %v), want allow-alias/allow", tc.cmd, tc.cwd, got, ok)
			}
		})
	}
	for _, tc := range []struct {
		name string
		cwd  string
		cmd  string
	}{
		{"escape_via_alias", aliasAllowed, "cat " + filepath.Join(aliasAllowed, "escape")},
		{"escape_via_canonical", allowedDir, "cat " + filepath.Join(allowedDir, "escape")},
		{"dangling_escape_via_alias", aliasAllowed, "echo x > " + filepath.Join(aliasAllowed, "dangling-escape")},
		{"outside_direct", aliasAllowed, "cat " + outsideSecret},
	} {
		t.Run("allow_escape_blocked/"+tc.name, func(t *testing.T) {
			if got, ok := matchCommandGateRules(allowRules, commandGateRuleRequest{
				rawCommand:     tc.cmd,
				cwd:            tc.cwd,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); ok {
				t.Fatalf("symlink escape %q must not match allow rule, got %+v", tc.cmd, got)
			}
		})
	}

	aliasProd := filepath.Join(aliasRoot, "prod")
	denyRules := []proto.CommandGateRule{
		{Name: "deny-alias-prod", PathGlob: filepath.ToSlash(aliasProd) + "/**", Action: proto.CommandGateActionDeny, Reason: "Protected."},
	}
	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{"symlink_into_prod", "cat < " + filepath.Join(workDir, "prod-link", "run.sh")},
		{"canonical_prod_direct", "cat " + prodRun},
		{"dangling_symlink_into_prod", "echo x > " + filepath.Join(workDir, "dangling-prod")},
	} {
		t.Run("deny/"+tc.name, func(t *testing.T) {
			got, ok := matchCommandGateRules(denyRules, commandGateRuleRequest{
				rawCommand:     tc.cmd,
				cwd:            workDir,
				permissionMode: proto.ModeBypass,
				allowEligible:  true,
			})
			if !ok || got.rule.Name != "deny-alias-prod" || got.action != proto.CommandGateActionDeny {
				t.Fatalf("cmd=%q: got (%+v, %v), want deny-alias-prod/deny", tc.cmd, got, ok)
			}
		})
	}
	if got, ok := matchCommandGateRules(denyRules, commandGateRuleRequest{
		rawCommand:     "cat " + filepath.Join(workDir, "safe.txt"),
		cwd:            workDir,
		permissionMode: proto.ModeBypass,
		allowEligible:  true,
	}); ok {
		t.Fatalf("unrelated path should not match deny rule, got %+v", got)
	}
}
