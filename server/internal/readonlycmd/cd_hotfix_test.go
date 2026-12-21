package readonlycmd

// Hotfix regressions found in a post-merge re-verification (PR #34765 follow-up).
//
// Two bypass classes are pinned here through the real EvaluateForDispatch entry:
//   - a conditional `cd` (a non-cd command to its left in the same && list) that
//     is followed by a ';' / newline statement must be refused, because the left
//     side may fail and skip the cd while the follow-up still runs in the old cwd;
//   - a bare relative cd operand is CDPATH-dependent and must be refused unless it
//     is absolute, ".", "..", or starts with "./" / "../".
//
// All trees and the "credential" are fabricated; the fake key is plain text.

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCDHotfixConditionalSkip pins the conservative mixed-condition-chain rule.
// Every cd in the deny table uses a CDPATH-safe operand ("./" or absolute) so the
// only guard that can reject it is the conditional-skip guard; this makes the
// guard mutation kill these assertions.
func TestCDHotfixConditionalSkip(t *testing.T) {
	f := setupCDFixture(t)
	// Reverse-direction decoy: sub/deep2.txt is a protected link while root
	// deep2.txt is ordinary text, so a skipped `cd ..` would read the link.
	if err := os.Symlink(filepath.Join("..", ".ssh", "id_rsa"), filepath.Join(f.sub, "deep2.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "deep2.txt"), []byte("root ordinary deep2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deny := []struct {
		id  string
		cmd string
	}{
		// Even `true` is not special-cased: a non-cd predecessor plus a later
		// ';' statement is the conservative mixed-shape rule the checker refuses.
		{"C00-true-conditional-with-tail", "true && cd ./sub; cat deep.txt"},
		{"C01-false-semi", "false && cd ./sub; cat deep.txt"},
		{"C04-grep-nomatch-semi", "grep -q ZZZ README.md && cd ./sub; cat deep.txt"},
		{"C05-cat-missing-semi", "cat nope.txt && cd ./sub; cat deep.txt"},
		{"C06-ls-missing-semi", "ls nope && cd ./sub; cat deep.txt"},
		{"C07-unknown-command", "nosuchcmd_r4 && cd ./sub; cat deep.txt"},
		{"C08-grep-newline", "grep -q ZZZ README.md && cd ./sub\ncat deep.txt"},
		{"C10-cond-chain-tail-semi", "grep -q ZZZ README.md && cd ./sub && cat a.go; cat deep.txt"},
		{"C12-link-target", "grep -q ZZZ README.md && cd ./links/inside-dir; cat deep.txt"},
		{"C13-head-missing", "head -n1 nope && cd ./sub; head -n1 deep.txt"},
		{"C14-sed-missing", "sed -n 1p nope && cd ./sub; sed -n 1p deep.txt"},
		{"C15-wc-missing", "wc -l nope && cd ./sub; wc -c deep.txt; cat deep.txt"},
		{"C16-absolute-cd", "grep -q ZZZ README.md && cd " + f.sub + "; cat deep.txt"},
		{"C17-physical-option", "grep -q ZZZ README.md && cd -P ./sub; cat deep.txt"},
		{"C18-git-failing-revparse", "git rev-parse --verify nope-ref && cd ./sub; cat deep.txt"},
		{"C20-reverse-dotdot-semi", "cd ./sub && cat nope && cd ..; cat deep2.txt"},
		{"C21-reverse-dotdot-newline", "cd ./sub\ngrep -q ZZZ a.go && cd ..\ncat deep2.txt"},
		{"C22-reverse-absolute", "cd ./sub; ls nope && cd " + f.root + "; cat deep2.txt"},
		{"multi-conditional-groups", "false && cd ./sub; false && cd ./sub; cat deep.txt"},
		{"cd-after-reader-then-newline", "cat nope && cd ./sub\ncat deep.txt"},
	}
	for _, tc := range deny {
		t.Run("deny/"+tc.id, func(t *testing.T) {
			v := evalCDDispatch(t, f, tc.cmd, nil)
			if v.Allowed {
				t.Fatalf("%s %q = ALLOW, want deny_cd_chain", tc.id, tc.cmd)
			}
			if v.Code != "deny_cd_chain" {
				t.Fatalf("%s %q code=%s, want deny_cd_chain", tc.id, tc.cmd, v.Code)
			}
		})
	}

	// Safe shapes must keep working: cd-first chains are unconditional, and a
	// conditional cd in the LAST statement is provable because the skipped right
	// side of && never runs.
	allow := []struct {
		id  string
		cmd string
	}{
		{"cd-first-and-read", "cd ./sub && cat deep.txt"},
		{"cd-first-semicolon-read", "cd ./sub; cat deep.txt"},
		{"cd-first-then-false-semi", "cd ./sub && false; cat deep.txt"},
		{"false-cd-only-last-statement", "false && cd ./sub"},
		{"conditional-cd-in-last-and-chain", "grep -q ZZZ README.md && cd ./sub && cat deep.txt"},
		{"true-cd-in-last-and-chain", "true && cd ./sub && cat deep.txt"},
		{"reverse-dotdot-in-one-and-chain", "cd ./sub && grep -q ZZZ a.go && cd .. && cat README.md"},
		{"newline-cd-first", "cd ./sub\ncat deep.txt"},
	}
	for _, tc := range allow {
		t.Run("allow/"+tc.id, func(t *testing.T) {
			v := evalCDDispatch(t, f, tc.cmd, nil)
			if !v.Allowed {
				t.Fatalf("%s %q = deny code=%s subject=%s, want allow", tc.id, tc.cmd, v.Code, v.Subject)
			}
		})
	}
}

// TestCDHotfixCDPATHGuard verifies that ordinary relative cd operands work under
// read-only dispatch while protected paths and traversal escapes stay denied.
func TestCDHotfixCDPATHGuard(t *testing.T) {
	f := setupCDFixture(t)
	allow := []string{
		"cd sub",
		"cd sub && cat deep.txt",
		"cd sub; cat deep.txt",
		"cd sub\ncat deep.txt",
		"cd -- sub && cat deep.txt",
		"cd -P sub && cat deep.txt",
		"cd -L sub && cat deep.txt",
		"cd links/inside-dir && cat deep.txt",
		"cd node_modules/pkg && cat index.js",
		"cd node_modules && cd pkg && cat index.js",
		"cd sub/.. && cat README.md",
		"cd sub/../sub && cat deep.txt",
		"cd -P links/inside-dir && cat a.go",
		"cd . && cat README.md",
		"cd ./sub && cat deep.txt",
		"cd ./links/inside-dir && cat deep.txt",
		"cd ../root/sub && cat deep.txt",
		"cd ./sub && cd .. && cat README.md",
		"cd -P ./sub && cat deep.txt",
		"cd -- ./sub && cat deep.txt",
		"cd " + f.sub + " && cat deep.txt",
	}
	for _, cmd := range allow {
		cmd := cmd
		t.Run("allow/"+cmd, func(t *testing.T) {
			v := evalCDDispatch(t, f, cmd, nil)
			if !v.Allowed {
				t.Fatalf("%q = deny code=%s subject=%s, want allow", cmd, v.Code, v.Subject)
			}
		})
	}
	// Missing target directory still fails cleanly.
	if v := evalCDDispatch(t, f, "cd a/b/c && cat a.go", nil); v.Allowed {
		t.Fatalf("missing target dir unexpectedly allowed")
	}
}

// TestCDHotfixCDPATHRealBash verifies ordinary relative cd operands are allowed
// while direct credential reads remain blocked.
func TestCDHotfixCDPATHRealBash(t *testing.T) {
	f := setupCDFixture(t)
	for _, cmd := range []string{"cd sub && cat deep.txt", "cd sub; cat deep.txt", "cd ./sub && cat deep.txt"} {
		if v := evalCDDispatch(t, f, cmd, nil); !v.Allowed {
			t.Fatalf("EvaluateForDispatch(%q) denied code=%s, want allow", cmd, v.Code)
		}
	}
	if v := evalCDDispatch(t, f, "cd sub && cat ../.ssh/id_rsa", nil); v.Allowed {
		t.Fatalf("credential read after cd sub must remain denied")
	}
}
