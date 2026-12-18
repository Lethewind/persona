package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// cdFixture builds a small fabricated tree (no real user data) for the cd
// effective-cwd propagation cases.
type cdFixture struct {
	base    string
	root    string // main working directory
	sub     string
	sib     string
	outside string
	home    string
	state   string
}

func setupCDFixture(t *testing.T) cdFixture {
	t.Helper()
	base := t.TempDir()
	f := cdFixture{
		base:    base,
		root:    filepath.Join(base, "root"),
		sub:     filepath.Join(base, "root", "sub"),
		sib:     filepath.Join(base, "sibling-repo"),
		outside: filepath.Join(base, "outside"),
		home:    filepath.Join(base, "home"),
		state:   filepath.Join(base, "state", "runtime", "state"),
	}
	dirs := []string{
		f.root, f.sub,
		filepath.Join(f.root, "src"),
		filepath.Join(f.root, "node_modules", "pkg"),
		filepath.Join(f.root, "links"),
		filepath.Join(f.root, ".ssh"),
		f.sib, f.outside, f.home, f.state,
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	files := map[string]string{
		filepath.Join(f.root, "README.md"):                       "# root\n",
		filepath.Join(f.root, "src", "a.go"):                     "package src\n",
		filepath.Join(f.sub, "deep.txt"):                         "deep text line1\ndeep text line2\n",
		filepath.Join(f.sub, "a.go"):                             "package sub\n",
		filepath.Join(f.root, "node_modules", "pkg", "index.js"): "module.exports = 1\n",
		filepath.Join(f.root, ".ssh", "id_rsa"):                  "FAKE KEY NOT REAL\n",
		filepath.Join(f.sib, "b.go"):                             "package sibling\n",
		filepath.Join(f.outside, "secret.txt"):                   "outside ordinary text\n",
		filepath.Join(f.state, "state.txt"):                      "runtime state\n",
	}
	for name, content := range files {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	links := map[string]string{
		// In-root directory link: cd here must resolve to the physical sub dir.
		filepath.Join(f.root, "links", "inside-dir"):  filepath.Join("..", "sub"),
		filepath.Join(f.root, "links", "inside-file"): filepath.Join("..", "src", "a.go"),
		// Decoy for propagation mutations: the same relative name "deep.txt"
		// resolves to a protected credential link under the original cwd, while
		// the real cd target has an ordinary deep.txt.
		filepath.Join(f.root, "deep.txt"): filepath.Join(".ssh", "id_rsa"),
	}
	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink %s -> %s: %v", link, target, err)
		}
	}
	return f
}

func evalCDDispatch(t *testing.T, f cdFixture, cmd string, external ExternalClassifier) Verdict {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatal(err)
	}
	return EvaluateForDispatch(raw, f.root, external, f.state)
}

func TestCDChainPropagationAllow(t *testing.T) {
	f := setupCDFixture(t)
	cases := []struct {
		id  string
		cmd string
	}{
		{"C01-cd-and-sed-rel", "cd ./sub && sed -n '1,10p' deep.txt"},
		{"C02-cd-and-sed-abs", "cd " + f.sub + " && sed -n '1,10p' deep.txt"},
		{"C03-cd-and-cat", "cd ./sub && cat deep.txt"},
		{"C04-cd-semicolon", "cd ./sub; sed -n '1,10p' deep.txt"},
		{"C05-cd-node-modules", "cd ./node_modules/pkg && sed -n '1,5p' index.js"},
		{"C06-cd-symlink-dir", "cd ./links/inside-dir && sed -n '1,5p' a.go"},
		{"C09-cd-pwd", "cd ./sub && pwd"},
		{"C10-cd-sibling-git", "cd " + f.sib + " && git status"},
		{"C11-cd-dotslash", "cd ./sub"},
		{"C13-cd-then-abs-sed", "cd ./sub && sed -n '1,10p' " + filepath.Join(f.sub, "deep.txt")},
		{"multi-cd-dotdot", "cd ./sub && cd .. && cat README.md"},
		{"multi-cd-forward", "cd ./sub && cd ../node_modules/pkg && sed -n '1,3p' index.js"},
		{"cd-dash-P", "cd -P ./sub && cat deep.txt"},
		{"cd-dash-dash", "cd -- ./sub && cat deep.txt"},
		{"external-ordinary-dir-bare", "cd " + f.outside},
		{"external-ordinary-dir-read", "cd " + f.outside + " && cat secret.txt"},
		{"no-cd-reader-still-works", "sed -n '1,5p' src/a.go"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			v := evalCDDispatch(t, f, tc.cmd, nil)
			if !v.Allowed {
				t.Fatalf("EvaluateForDispatch(%q) = deny code=%s subject=%s, want allow", tc.cmd, v.Code, v.Subject)
			}
		})
	}
}

func TestCDChainPropagationDeny(t *testing.T) {
	f := setupCDFixture(t)
	cases := []struct {
		id       string
		cmd      string
		wantCode string // empty = any deny code
	}{
		// Z02: protected system target must be refused at the cd segment.
		{"Z02-cd-etc-cat-passwd", "cd /etc && cat passwd", "deny_protected_path"},
		{"cd-etc-bare", "cd /etc", "deny_protected_path"},
		{"cd-credential-dir", "cd " + filepath.Join(f.root, ".ssh") + " && cat id_rsa", "deny_protected_path"},
		{"cd-state-dir", "cd " + f.state + " && cat state.txt", "deny_protected_path"},
		// Missing / non-directory cd targets must not be accepted as effective cwd.
		// The operands use "./" so the CDPATH guard passes and the target checks run.
		{"cd-missing", "cd ./does-not-exist && cat deep.txt", "deny_cd_chain"},
		{"cd-to-file", "cd ./src/a.go", "deny_cd_chain"},
		// Non-static / multi-arg / unsupported cd forms stay fail-closed.
		{"cd-bare-home", "cd", "deny_cd_chain"},
		{"cd-dash-oldpwd", "cd -", "deny_cd_chain"},
		{"cd-multi-arg", "cd sub extra && cat deep.txt", "deny_cd_chain"},
		{"cd-unknown-flag", "cd -e sub", "deny_cd_chain"},
		{"cd-variable", "cd $SUBDIR && cat deep.txt", ""},
		{"cd-command-substitution", "cd $(pwd)/sub && cat deep.txt", ""},
		// Scope that cannot be tracked: pipes and || get a dedicated cd-chain code.
		{"cd-pipe", "cd sub | cat", "deny_cd_chain"},
		{"cd-pipe-then-semicolon-leak", "cd sub | cat; cat deep.txt", "deny_cd_chain"},
		{"cd-and-pipe", "cd sub && cat deep.txt | head", "deny_cd_chain"},
		{"cd-or-list", "cd sub || cat deep.txt", "deny_cd_chain"},
		// Subshells remain the pre-existing conservative syntax denial.
		{"C07-subshell-and", "(cd sub && sed -n '1,10p' deep.txt)", "deny_shell_syntax"},
		{"C08-subshell-semi", "(cd sub; sed -n '1,10p' deep.txt)", "deny_shell_syntax"},
		// Writes / redirections are not relaxed by propagation. Use "./" operands
		// so the cd reaches propagation and the write guard still decides.
		{"cd-sed-inplace", "cd ./sub && sed -i 's/a/b/' deep.txt", ""},
		{"cd-rm", "cd ./sub && rm deep.txt", ""},
		{"cd-redirect", "cd ./sub && cat deep.txt > out.txt", "deny_shell_syntax"},
		{"cd-echo-redirect", "cd ./sub && echo x > deep.txt", "deny_shell_syntax"},
		{"cd-rm-rf", "cd ./sub && rm -rf .", ""},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			v := evalCDDispatch(t, f, tc.cmd, nil)
			if v.Allowed {
				t.Fatalf("EvaluateForDispatch(%q) = ALLOW, want deny", tc.cmd)
			}
			if tc.wantCode != "" && v.Code != tc.wantCode {
				t.Fatalf("EvaluateForDispatch(%q) code=%s, want %s", tc.cmd, v.Code, tc.wantCode)
			}
		})
	}
}

// TestCDChainMissingRelativeToleranceLocksZ01 documents the pre-existing
// missing-relative-path tolerance that makes cwd propagation mandatory.
func TestCDChainMissingRelativeToleranceLocksZ01(t *testing.T) {
	f := setupCDFixture(t)
	v := evalCDDispatch(t, f, "cat passwd", nil)
	if !v.Allowed {
		t.Fatalf("Z01 baseline: bare missing relative cat is statically tolerated (allowed), got code=%s", v.Code)
	}
}

// TestCDChainCardScopeDoesNotPropagate keeps the card/remote evaluator on the
// historical conservative path: cd stays denied without a local filesystem.
func TestCDChainCardScopeDoesNotPropagate(t *testing.T) {
	f := setupCDFixture(t)
	raw, _ := json.Marshal(map[string]string{"command": "cd ./sub && cat deep.txt"})
	if Safe(raw, f.root) {
		t.Fatal("card Safe must remain conservative for cd chains (no local resolution)")
	}
}

// TestCDChainExternalReceivesEffectiveCwd ensures a gated classifier sees the
// propagated physical directory for segments after cd.
func TestCDChainExternalReceivesEffectiveCwd(t *testing.T) {
	f := setupCDFixture(t)
	var gotCwd string
	ext := func(cmd string, args []string, cwd string) (bool, bool) {
		if cmd == "probeext" {
			gotCwd = cwd
			return true, true
		}
		return false, false
	}
	v := evalCDDispatch(t, f, "cd ./sub && probeext x", ext)
	if !v.Allowed {
		t.Fatalf("external handled segment should allow, got code=%s", v.Code)
	}
	want, ok := physicalPath(f.sub)
	if !ok {
		t.Fatal("physicalPath(sub) failed")
	}
	if gotCwd != want {
		t.Fatalf("external cwd=%q, want physical %q", gotCwd, want)
	}
}

// TestEvalCDSegmentHomeAncestor is a hermetic check that landing on the home
// root is refused even when the dispatch HOME is not overridden globally.
func TestEvalCDSegmentHomeAncestor(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	root := filepath.Join(base, "root")
	state := filepath.Join(base, "state")
	for _, d := range []string{home, root, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	policy := scope{root: root, home: home, state: []string{state}}
	if _, _, v := policy.resolveCD([]string{"cd", home}, root, root); v.Allowed || v.Code != "deny_protected_path" {
		t.Fatalf("cd home verdict=%+v, want deny_protected_path", v)
	}
	if _, _, v := policy.resolveCD([]string{"cd", root}, root, root); !v.Allowed {
		t.Fatalf("cd sibling-of-home root should be allowed, got %+v", v)
	}
}

func TestParseLiteralCD(t *testing.T) {
	ok := []struct {
		args     []string
		dir      string
		physical bool
	}{
		{[]string{"sub"}, "sub", false},
		{[]string{"-P", "sub"}, "sub", true},
		{[]string{"-L", "sub"}, "sub", false},
		{[]string{"--", "-weird"}, "-weird", false},
		{[]string{"--", "sub"}, "sub", false},
		{[]string{"-P", "--", "sub"}, "sub", true},
		// Last of -L/-P wins across repeated options (bash semantics).
		{[]string{"-P", "-L", "sub"}, "sub", false},
		{[]string{"-L", "-P", "sub"}, "sub", true},
		{[]string{"-P", "-L", "-P", "sub"}, "sub", true},
		{[]string{"-L", "-P", "-L", "sub"}, "sub", false},
		{[]string{"-P", "-L", "--", "sub"}, "sub", false},
		// Clustered short options: last L/P rune wins.
		{[]string{"-PL", "sub"}, "sub", false},
		{[]string{"-LP", "sub"}, "sub", true},
		{[]string{"-PLP", "sub"}, "sub", true},
		{[]string{"-LPL", "sub"}, "sub", false},
		// Tokens after "--" are literal directory names, not options.
		{[]string{"--", "-L"}, "-L", false},
		{[]string{"-P", "--", "-P"}, "-P", true},
	}
	for _, tc := range ok {
		dir, physical, good := parseLiteralCD(tc.args)
		if !good || dir != tc.dir || physical != tc.physical {
			t.Errorf("parseLiteralCD(%v) = %q,%v,%v want %q,%v,true", tc.args, dir, physical, good, tc.dir, tc.physical)
		}
	}
	bad := [][]string{
		nil,
		{"-"},
		{"-e", "sub"},
		{"-@", "sub"},
		{"-eP", "sub"},   // cluster with unsupported option
		{"-P@", "sub"},   // cluster with unsupported option
		{"-x", "sub"},    // unknown option
		{"sub", "extra"}, // trailing operand is a second argument
		{"sub", "-L"},    // option after the operand is still an operand
		{"--"},
	}
	for _, args := range bad {
		if _, _, good := parseLiteralCD(args); good {
			t.Errorf("parseLiteralCD(%v) = true, want false", args)
		}
	}
}
