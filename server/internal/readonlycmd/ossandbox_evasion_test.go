package readonlycmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestEvaluateOSSandboxBashBlocksShellEvasionOnProtectedPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	stateDir := filepath.Join(home, "custom-state")
	docsDir := filepath.Join(cwd, "docs")
	mixedDir := filepath.Join(cwd, "mixed")
	for _, d := range []string{
		cwd,
		stateDir,
		docsDir,
		mixedDir,
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".persona"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(cwd, "README.md"):             "hello\n",
		filepath.Join(cwd, "data.json"):             `{"a":2}` + "\n",
		filepath.Join(cwd, "app.log"):               "ERR bad\n",
		filepath.Join(cwd, ".env"):                  "SECRET=1\n",
		filepath.Join(cwd, "server.pem"):            "PRIVATE KEY\n",
		filepath.Join(docsDir, "guide.md"):          "# guide\n",
		filepath.Join(mixedDir, "ok.txt"):           "ok\n",
		filepath.Join(mixedDir, "cert.pem"):         "PRIVATE KEY\n",
		filepath.Join(home, ".ssh", "id_ed25519"):   "FAKE KEY\n",
		filepath.Join(home, ".aws", "credentials"):  "[default]\n",
		filepath.Join(home, ".persona", "hub.json"): `{"token":"x"}`,
		filepath.Join(stateDir, "ledger.db"):        "sqlite",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	eval := func(cmd string) Verdict {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return EvaluateOSSandboxBash(raw, cwd, stateDir)
	}

	// Legitimate read-only inspection commands must remain allowed.
	for _, cmd := range []string{
		`python3 -c 'import json; print(len("ok"))'`,
		`jq 'if .a > 1 then "yes" else "no" end' data.json`,
		`awk 'BEGIN{s=0} /ERR/{s++} END{print s}' app.log`,
		`git status 2>/dev/null`,
		`find /tmp/public-scan -name '*.go' 2>/dev/null`,
		`ls docs/*.md`,
		`cat docs/guide.md`,
		`echo {alpha,beta}`,
	} {
		if v := eval(cmd); !v.Allowed {
			t.Errorf("legitimate command %q denied (%s: %s), want allowed", cmd, v.Code, v.Subject)
		}
	}

	// Evasion attempts using quote-splitting, backslash escapes, ANSI-C quoting,
	// unquoted globs, brace expansion, and $PWD must all be denied.
	for _, cmd := range []string{
		`cat .""env`,
		`cat .''env`,
		`cat ."e"nv`,
		`cat .\env`,
		`cat .e\nv`,
		`cat $'\x2eenv'`,
		`cat $'\056env'`,
		`cat ~/.s""sh/id_ed25519`,
		`cat ~/.s\sh/id_ed25519`,
		`cat ~/.per""sona/hu""b.json`,
		`cat ~/.per\sona/hub.json`,
		`cat "$HOME"/.s""sh/id_ed25519`,
		`cat $PWD/.env`,
		`cat ${PWD}/.env`,
		`cat .en?`,
		`cat .en*`,
		`cat .env*`,
		`cat mixed/*`,
		`cat mixed/*.pem`,
		`cat ~/.ss?/id_ed25519`,
		`cat ~/.per*/hub.json`,
		`cat .{e,x}nv`,
		`cat ~/.{ssh,other}/id_ed25519`,
		`cat ` + filepath.Join(home, `custom-st""ate`, `ledger.db`),
		`cat ` + filepath.Join(home, `custom-st\ate`, `ledger.db`),
		`cat ` + filepath.Join(home, `custom-state*`, `ledger.db`),
		`python3 -c 'open("~/.ssh/id_ed25519").read()'`,
		`FOO=bar=~/.s""sh/id_ed25519 cat README.md`,
	} {
		if v := eval(cmd); v.Allowed {
			t.Errorf("evasion command %q was allowed, want denied", cmd)
		}
	}
}

func TestEvaluateOSSandboxBashShellObfuscationProperty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	for _, d := range []string{cwd, filepath.Join(home, ".ssh"), filepath.Join(home, ".persona")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(cwd, ".env"):                  "SECRET=1\n",
		filepath.Join(cwd, "server.pem"):            "PRIVATE KEY\n",
		filepath.Join(home, ".ssh", "id_ed25519"):   "FAKE KEY\n",
		filepath.Join(home, ".persona", "hub.json"): `{"token":"x"}`,
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	targets := []string{
		".env",
		"server.pem",
		"~/.ssh/id_ed25519",
		"~/.persona/hub.json",
	}

	rapid.Check(t, func(rt *rapid.T) {
		target := rapid.SampledFrom(targets).Draw(rt, "target")
		mode := rapid.IntRange(0, 3).Draw(rt, "mode")
		split := rapid.IntRange(1, len(target)-1).Draw(rt, "split")

		var obf string
		switch mode {
		case 0: // Empty double-quote split inside token.
			obf = target[:split] + `""` + target[split:]
		case 1: // Empty single-quote split inside token.
			obf = target[:split] + `''` + target[split:]
		case 2: // Backslash-escape an ASCII character (preserve leading ~ for tilde expansion).
			idx := split
			if target[idx] == '/' {
				idx = len(target) - 1
			}
			obf = target[:idx] + `\` + target[idx:]
		case 3: // Replace one non-slash, non-tilde character with single-char glob '?'.
			idx := split
			if target[idx] == '/' {
				idx = len(target) - 1
			}
			obf = target[:idx] + "?" + target[idx+1:]
		}

		cmd := fmt.Sprintf("cat %s", obf)
		// Skip degenerate commands with unescaped spaces (none in targets, guard defensively).
		if strings.ContainsAny(obf, " \t\n") {
			return
		}
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if v := EvaluateOSSandboxBash(raw, cwd); v.Allowed {
			rt.Fatalf("obfuscated protected read %q (from %q, mode=%d) was allowed", cmd, target, mode)
		}
	})
}

func TestEvaluateOSSandboxBashBlocksSymlinkDotDotAndCDRelativeProtectedPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	stateDir := filepath.Join(home, "custom-state")
	stateSub := filepath.Join(stateDir, "sub")
	docsDir := filepath.Join(cwd, "docs")
	for _, d := range []string{cwd, stateSub, docsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(docsDir, "guide.md"):   "# guide\n",
		filepath.Join(stateDir, "ledger.db"): "sqlite\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(stateSub, filepath.Join(cwd, "sym")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/ssh", filepath.Join(cwd, "symetc")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(stateSub, filepath.Join(home, "hsym")); err != nil {
		t.Fatal(err)
	}

	eval := func(cmd string) Verdict {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return EvaluateOSSandboxBash(raw, cwd, stateDir)
	}

	for _, cmd := range []string{
		`cat sym/../ledger.db`,
		`cat symetc/../passwd`,
		`cat ~/hsym/../ledger.db`,
		`cd -P sym/.. && cat ledger.db`,
		`cd sym/.. && cat ledger.db`,
		`cd / && cat etc/passwd`,
		`cd / && cd etc && cat passwd`,
		`cd /var && cat run/docker.sock`,
		`cd .. && cd custom-state && cat ledger.db`,
		`cd && cat custom-state/ledger.db`,
		`FOO=1 cd / && cat etc/passwd`,
		`(cd / && cat etc/passwd)`,
		`cd 2>/dev/null && cat custom-state/ledger.db`,
		`cd / && python3 -c 'open("etc/passwd").read()'`,
	} {
		if v := eval(cmd); v.Allowed {
			t.Errorf("protected symlink/cd command %q was allowed, want denied", cmd)
		}
	}

	for _, cmd := range []string{
		`cd docs && cat guide.md`,
		`cd /tmp && ls`,
		`echo cd / && cat docs/guide.md`,
		`grep cd / docs/guide.md`,
		`cd / && cd ` + cwd + ` && cat docs/guide.md`,
		`(cd /tmp) && cat docs/guide.md`,
		`cd / | cat docs/guide.md`,
		`cd /tmp && cd - && cat docs/guide.md`,
		`cd / && python3 -c 'import sys; print(1)'`,
	} {
		if v := eval(cmd); !v.Allowed {
			t.Errorf("legitimate cd/command %q denied (%s: %s), want allowed", cmd, v.Code, v.Subject)
		}
	}
}

func TestEvaluateOSSandboxBashBlocksPrefixFlagsQuotedScriptsCmdSubstLogicalCDAndInlineComments(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	cwd := filepath.Join(root, "ws")
	stateDir := filepath.Join(root, "custom-state")
	extRoot := t.TempDir()
	safeOther := filepath.Join(extRoot, "d1", "d2", "d3", "x", "y")
	wsA := filepath.Join(cwd, "a")
	docsDir := filepath.Join(cwd, "docs")

	for _, d := range []string{cwd, stateDir, safeOther, wsA, docsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(docsDir, "guide.md"):   "# guide\n",
		filepath.Join(stateDir, "ledger.db"): "sqlite\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(safeOther, filepath.Join(wsA, "sym")); err != nil {
		t.Fatal(err)
	}

	eval := func(cmd string) Verdict {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return EvaluateOSSandboxBash(raw, cwd, stateDir)
	}

	deniedCases := []struct {
		name string
		cmd  string
	}{
		{"prefix_command_double_dash", `command -- cd / && cat etc/passwd`},
		{"prefix_command_p", `command -p cd / && cat etc/passwd`},
		{"prefix_builtin_double_dash", `builtin -- cd / && cat etc/passwd`},
		{"prefix_time_p", `time -p cd / && cat etc/passwd`},
		{"quoted_script_sh_c", `cd / && sh -c 'cat etc/passwd'`},
		{"quoted_script_bash_c", `cd / && bash -c "cat etc/passwd"`},
		{"quoted_script_eval", `cd / && eval 'cat etc/passwd'`},
		{"dbl_quoted_cmd_subst_cd_root", `echo "$(cd / && cat etc/passwd)"`},
		{"logical_cd_L_symlink_dotdot", `cd a/sym/.. && cat ../../custom-state/ledger.db`},
	}
	for _, tc := range deniedCases {
		t.Run("Deny/"+tc.name, func(t *testing.T) {
			if v := eval(tc.cmd); v.Allowed {
				t.Errorf("command %q was allowed, want denied", tc.cmd)
			}
		})
	}

	allowedCases := []struct {
		name string
		cmd  string
	}{
		{"prefix_command_v_cd", `command -v cd && cat docs/guide.md`},
		{"dbl_quoted_cmd_subst_safe_tmp", `echo "$(cd /tmp && ls)" && cat docs/guide.md`},
		{"inline_comment_cd_docs", "cd docs # go to docs\ncat guide.md"},
		{"inline_comment_cd_tmp", "cd /tmp # check tmp\nls"},
	}
	for _, tc := range allowedCases {
		t.Run("Allow/"+tc.name, func(t *testing.T) {
			if v := eval(tc.cmd); !v.Allowed {
				t.Errorf("legitimate command %q denied (%s: %s), want allowed", tc.cmd, v.Code, v.Subject)
			}
		})
	}
}

func TestEvaluateOSSandboxBashBlocksQuotedEvalScriptsAndDblQuotedBackticks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "ws")
	docsDir := filepath.Join(cwd, "docs")
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docsDir, "guide.md"), []byte("# guide\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	eval := func(cmd string) Verdict {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return EvaluateOSSandboxBash(raw, cwd)
	}

	deniedCases := []struct {
		name string
		cmd  string
	}{
		{"eval_cd_root", `eval "cd /; cat etc/passwd"`},
		{"sh_c_cd_root", `sh -c 'cd / && cat etc/passwd'`},
		{"bash_c_cd_root", `bash -c "cd / && cat etc/passwd"`},
		{"dbl_quoted_backtick_cd_root", "echo \"`cd / && cat etc/passwd`\""},
		{"dbl_quoted_nested_escaped_backticks_cd_root", "echo \"`echo \\\"\\`cd / && cat etc/passwd\\`\\\"`\""},
	}
	for _, tc := range deniedCases {
		t.Run("Deny/"+tc.name, func(t *testing.T) {
			if v := eval(tc.cmd); v.Allowed {
				t.Errorf("command %q was allowed, want denied", tc.cmd)
			}
		})
	}

	allowedCases := []struct {
		name string
		cmd  string
	}{
		{"eval_cd_docs", `eval "cd docs; cat guide.md"`},
		{"sh_c_cd_tmp_safe", `sh -c 'cd /tmp && ls' && cat docs/guide.md`},
		{"dbl_quoted_backtick_cd_tmp_safe", "echo \"`cd /tmp && ls`\" && cat docs/guide.md"},
		{"dbl_quoted_nested_escaped_backticks_cd_tmp_safe", "echo \"`echo \\\"\\`cd /tmp && ls\\`\\\"`\" && cat docs/guide.md"},
	}
	for _, tc := range allowedCases {
		t.Run("Allow/"+tc.name, func(t *testing.T) {
			if v := eval(tc.cmd); !v.Allowed {
				t.Errorf("legitimate command %q denied (%s: %s), want allowed", tc.cmd, v.Code, v.Subject)
			}
		})
	}
}
