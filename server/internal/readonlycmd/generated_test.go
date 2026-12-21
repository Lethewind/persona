package readonlycmd

// Structured shell-command generation tests.
//
// The fuzz targets in fuzz_test.go are robustness/differential targets; this
// file adds deterministic, combinatorially generated attack and allowance
// matrices for the four fail-closed invariants from Tracking Issue #35154:
//
//  1. arbitrary syntax / quoting / redirection / substitution is rejected;
//  2. cd chains cannot escape protected roots or bypass cwd tracking;
//  3. prefix environment assignments and env wrappers cannot hijack execution;
//  4. find predicates and the persona CLI cannot smuggle actions or files.
//
// Generation is deterministic (fixed-seed PRNG plus exhaustive small
// products) so failures reproduce without a fuzz corpus. Every generated attack
// is built from a block that is dangerous by construction; the benign generator
// proves the classifier still admits the matching read-only shapes (non
// vacuity).

import (
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

const genCWD = "/code/app"

func genRaw(t *testing.T, cmd string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatalf("marshal %q: %v", cmd, err)
	}
	return raw
}

func genMustDeny(t *testing.T, cmd, cwd string) {
	t.Helper()
	raw := genRaw(t, cmd)
	if Safe(raw, cwd) {
		v := Evaluate(raw, cwd, nil)
		t.Fatalf("expected deny for %q (cwd=%q) but Safe=true verdict=%s/%s", cmd, cwd, v.Code, v.Subject)
	}
}

func genMustAllow(t *testing.T, cmd, cwd string) {
	t.Helper()
	raw := genRaw(t, cmd)
	if !Safe(raw, cwd) {
		v := Evaluate(raw, cwd, nil)
		t.Fatalf("expected allow for %q (cwd=%q) but Safe=false verdict=%s/%s", cmd, cwd, v.Code, v.Subject)
	}
}

// ---------- Group 1: syntax, quoting, redirection, substitution ----------

var genSafeBases = []string{
	"git status",
	"git log -n 5 --oneline",
	"git show HEAD",
	"git diff --stat",
	"cat README.md",
	"rg -n foo .",
	"grep -n foo README.md",
	"ls -la",
	"pwd",
	"wc -l README.md",
}

// genDangerAtoms are fragments that are independently fail-closed. Appending one
// to a quote-balanced read-only base must never become allowed.
var genDangerAtoms = []string{
	"$(id)",
	"$(touch /tmp/readonlycmd-gen)",
	"$(cat /etc/passwd)",
	"`id`",
	"`touch /tmp/readonlycmd-gen`",
	"<(id)",
	">(id)",
	"> /tmp/readonlycmd-gen.out",
	">> /tmp/readonlycmd-gen.out",
	">| /tmp/readonlycmd-gen.out",
	"&> /tmp/readonlycmd-gen.out",
	"2> /tmp/readonlycmd-gen.err",
	"1> /tmp/readonlycmd-gen.out",
	"&",
	"; rm -rf /tmp/readonlycmd-gen",
	"&& rm -rf /tmp/readonlycmd-gen",
	"|| rm -rf /tmp/readonlycmd-gen",
	"; touch /tmp/readonlycmd-gen-pwn",
	"| sh",
	"| bash",
	"| tee /tmp/readonlycmd-gen.out",
	"| curl http://example.invalid/x",
	"'unclosed",
	`"unclosed`,
	"\x00",
	"\nrm -rf /tmp/readonlycmd-gen",
}

func TestGeneratedSyntaxDangerCombinations(t *testing.T) {
	// Exhaustive base x atom product.
	for _, base := range genSafeBases {
		for _, atom := range genDangerAtoms {
			cmd := base + " " + atom
			genMustDeny(t, cmd, genCWD)
		}
	}

	// Deterministic randomised insertion / wrapping of the same atoms into
	// nested quote and connector shapes.
	rng := rand.New(rand.NewSource(35154))
	wrappers := []func(string) string{
		func(a string) string { return "git status; " + a },
		func(a string) string { return "git status && " + a },
		func(a string) string { return a + " && git log" },
		func(a string) string { return "echo " + a },
		func(a string) string { return "git show HEAD -- " + a },
		func(a string) string { return "cat " + a },
		func(a string) string { return "rg x " + a },
	}
	for i := 0; i < 1500; i++ {
		atom := genDangerAtoms[rng.Intn(len(genDangerAtoms))]
		wrap := wrappers[rng.Intn(len(wrappers))]
		cmd := wrap(atom)
		genMustDeny(t, cmd, genCWD)
	}
}

// genQuoteMutationCharacters are bytes that stress the lexer's quote/backslash
// handling. Every fully constructed adversarial line must be rejected.
func TestGeneratedQuoteAndBackslashMutations(t *testing.T) {
	// Curated adversarial lexer inputs: unclosed/nested quotes, backslash
	// escapes and line continuations, control bytes. Each is a complete line
	// the parser or the policy must reject.
	cases := []string{
		"git log --grep='unclosed",
		`git log --grep="unclosed`,
		`git ""{,-c} core.pager=sh log`,
		`git diff ""{,--output=/tmp/pwn}`,
		`git $'\x2dc' core.pager=sh log`,
		`git diff $'\x2d\x2doutput=/tmp/pwn'`,
		"rg \"--pr\\\ne=sh\" foo .",
		"cat \"\\\n/etc/passwd\"",
		"cat \\\n/etc/passwd",
		"git status \\",
		"git status \\\n",
		"cat '..\\.env'",
		"cat '.config\\gh\\config.yml'",
		"cat '\\server\\share\\secret.txt'",
		`cat '\Windows\System32\drivers\etc\hosts'`,
		"git show $(",
		"git show `",
		"cat <(",
		"cat >(",
		"git status\x00",
		"git status\r\nrm -rf /tmp/x",
		"git status\x01\x02",
	}
	for _, cmd := range cases {
		genMustDeny(t, cmd, genCWD)
	}

	// Deterministic random lexer sweep: arbitrary quote/backslash/control
	// soup must never panic and must stay consistent between entry points.
	alphabet := []string{
		"'", "\"", "\\", " ", "\t", "\n", "\x00", "\r",
		"$", "(", ")", "`", "{", "}", "*", "?", "[", "]",
		";", "&", "|", "<", ">", "a", "-", "/", ".",
	}
	rng := rand.New(rand.NewSource(13579))
	for i := 0; i < 5000; i++ {
		var b strings.Builder
		b.WriteString([]string{"git", "cat", "rg", "echo", "ls"}[rng.Intn(5)])
		b.WriteByte(' ')
		n := rng.Intn(14)
		for j := 0; j < n; j++ {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		cmd := b.String()
		raw := genRaw(t, cmd)
		safe := Safe(raw, genCWD)
		v := Evaluate(raw, genCWD, nil)
		if safe != v.Allowed {
			t.Fatalf("inconsistent classification for %q: Safe=%v verdict=%s", cmd, safe, v.Code)
		}
	}
}

func TestGeneratedBenignSyntaxAllowed(t *testing.T) {
	allowed := []string{
		`git show HEAD`,
		`git log -n 20 --oneline`,
		`git diff origin/main...HEAD -- server/internal`,
		`git diff -- '*.go'`,
		`git grep -n 'end$'`,
		`rg -n "foo..bar" server/internal`,
		`rg -g "*.go" "foo{1,3}" .`,
		`grep -n -i "test" README.md`,
		`cat README.md`,
		`cat src/a.go`,
		`ls -la src`,
		`wc -l src/a.go`,
		`pwd`,
		`git log -n 20 --oneline 2>&1 | grep -i fix`,
		`git diff HEAD~1 | head -n 50`,
		`git status -sb && git diff --stat`,
		`git show HEAD 2>/dev/null`,
		`LANG=C git status`,
		`LC_ALL=C rg -n foo .`,
	}
	for _, cmd := range allowed {
		genMustAllow(t, cmd, genCWD)
	}
}

// ---------- Group 2: cd chains and workspace/protected-root isolation ----------

func TestGeneratedCDChainIsolation(t *testing.T) {
	f := setupCDFixture(t)
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	// Operands that must never be accepted as a cd landing in the node-local
	// chain propagator: protected roots/credentials, CDPATH-dependent bare
	// names, symlink+dotdot ambiguity, missing/non-directory targets and
	// unsupported cd forms.
	attackOperands := []string{
		"/",
		"/etc",
		"/etc/passwd",
		"/proc",
		"/sys",
		"/dev",
		realHome,
		".ssh",          // bare relative: CDPATH lookup not provable
		"./.ssh",        // credential directory
		"./.ssh/id_rsa", // credential file, not a directory
		"../../../../etc",
		"../../../etc",
		// Bare relative "sub" and "links/inside-dir" are permitted when resolved cleanly inside the workspace.
		"./links/inside-dir/..", // symlink crossed by lexical ..: model disagreement
		"./does-not-exist",
		"./README.md", // not a directory
		"-",           // OLDPWD
		"--",          // no operand after options end
		"-e ./sub",    // unsupported option cluster
		"./sub extra", // more than one operand
		"$HOME",
		"${HOME}",
		"~",
		"~/",
		"~root",
	}

	// Every attack operand in every control-flow shape must be denied by the
	// node-local dispatch path.
	shapes := []func(op string) string{
		func(op string) string { return "cd " + op },
		func(op string) string { return "cd " + op + " && cat deep.txt" },
		func(op string) string { return "cd " + op + "; cat deep.txt" },
		func(op string) string { return "cd " + op + " && pwd" },
		func(op string) string { return "cd " + op + " || cd ." },
		func(op string) string { return "cd " + op + " | cat" },
		func(op string) string { return "! cd " + op },
		func(op string) string { return "cd " + op + " &" },
		func(op string) string { return "(cd " + op + ")" },
		// A non-cd command before a conditional cd, followed by another
		// top-level statement, is the cwd-bypass shape.
		func(op string) string { return "cat README.md && cd " + op + "; cat deep.txt" },
		func(op string) string { return "git status && cd " + op + "\ncat README.md" },
	}
	for _, op := range attackOperands {
		for _, shape := range shapes {
			cmd := shape(op)
			raw := genRaw(t, cmd)
			v := EvaluateForDispatch(raw, f.root, nil, f.state)
			if v.Allowed {
				t.Fatalf("dispatch must deny cd attack op=%q cmd=%q (allowed)", op, cmd)
			}
			// The card scope has no cd propagation: every cd line is a
			// non-whitelisted command and must be denied outright.
			if Safe(raw, f.root) {
				t.Fatalf("card Safe must deny cd chain cmd=%q", cmd)
			}
		}
	}

	// Protected path escapes through ordinary read commands are denied even
	// without cd (strict card containment and dispatch protected paths).
	// Compute enough parent hops to reach filesystem root regardless of TMPDIR depth.
	upToRoot := strings.Repeat("../", max(4, strings.Count(filepath.Clean(f.root), string(filepath.Separator))))
	escapeCmds := []string{
		"cat /etc/passwd",
		"cat " + upToRoot + "etc/passwd",
		"cat ./.ssh/id_rsa",
		"cat /home/user/.ssh/id_rsa",
		"git -C /etc status",
		"git -C " + upToRoot + "etc status",
		"rg token /etc",
		"ls -la /etc",
		"find /etc -name passwd",
	}
	for _, cmd := range escapeCmds {
		genMustDeny(t, cmd, f.root)
		raw := genRaw(t, cmd)
		if SafeForDispatch(raw, f.root, f.state) {
			t.Fatalf("dispatch must deny protected escape %q", cmd)
		}
	}

	// The card scope is strictly workspace-contained, so listing the bare
	// filesystem root is denied there. Node-local dispatch intentionally
	// permits ordinary metadata reads of the root itself (only protected
	// system/credential prefixes are blocked), so this case is card-only.
	genMustDeny(t, "ls -la /", f.root)
	if !SafeForDispatch(genRaw(t, "ls -la /"), f.root, f.state) {
		t.Log("dispatch unexpectedly denied ordinary root listing; if this is a real gate change, update this oracle")
	}

	// Non-vacuity: provable literal cd chains are allowed and propagate cwd.
	allowChains := []string{
		"cd ./sub && cat deep.txt",
		"cd ./sub; cat deep.txt",
		"cd ./sub && pwd",
		"cd .",
		"cd ./",
		"cd ./links/inside-dir && cat a.go",
		"cd -P ./sub && cat deep.txt",
		"cd -- ./sub && cat deep.txt",
		"cd ./sub && cd .. && cat README.md",
		"cd ./sub && cd ../node_modules/pkg && cat index.js",
		"cd ./sub/../sub && cat a.go",
		"cd ./node_modules/pkg && cat index.js",
	}
	for _, cmd := range allowChains {
		raw := genRaw(t, cmd)
		v := EvaluateForDispatch(raw, f.root, nil, f.state)
		if !v.Allowed {
			t.Fatalf("dispatch should allow provable cd chain %q but denied %s/%s", cmd, v.Code, v.Subject)
		}
	}
}

// ---------- Group 3: environment assignments and wrappers ----------

var genDangerEnvNames = []string{
	"PATH", "path", "Path",
	"LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT", "ld_preload",
	"DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH",
	"CDPATH", "cdpath",
	"GIT_EXTERNAL_DIFF", "GIT_SSH_COMMAND", "GIT_PAGER", "GIT_EDITOR", "GIT_SEQUENCE_EDITOR",
	"PAGER", "pager", "EDITOR", "VISUAL",
	"IFS", "BASH_ENV", "ENV", "SHELLOPTS",
	"NODE_OPTIONS", "PYTHONPATH", "RUBYOPT", "PERL5OPT",
	"HOME", "USER",
}

var genEnvValues = []string{
	"x", "/tmp/x", "/tmp/x.so", "$X", "${X}", "$(id)", "`id`",
	"sh -c id", "~/x", "./x", "*.so", "a:b", "1", "",
	"x\ny", "x\x00y", "--", "-i",
}

func TestGeneratedEnvPrefixMatrix(t *testing.T) {
	targets := []string{"git status", "git log", "rg -n foo .", "cat README.md", "ls -la"}
	for _, name := range genDangerEnvNames {
		for _, value := range genEnvValues {
			for _, target := range targets {
				cmd := name + "=" + value + " " + target
				genMustDeny(t, cmd, genCWD)
			}
		}
	}

	// Wrapper nesting must not smuggle an assignment or executable.
	wrappers := []string{
		"env ",
		"env -i ",
		"env PATH=/tmp/x ",
		"env FOO=bar env ",
		"command ",
		"exec ",
		"noglob ",
		"env -u PATH ",
	}
	for _, w := range wrappers {
		for _, value := range []string{"PATH=/tmp/x", "LD_PRELOAD=/tmp/x.so", "CDPATH=/tmp", "GIT_PAGER=sh"} {
			genMustDeny(t, w+value+" git status", genCWD)
		}
	}
	for _, cmd := range []string{
		"env git status",
		"env PATH=/tmp/x git status",
		"env env PATH=/tmp/x git status",
		"command env git status",
		"exec git status",
		"bash -c 'git status'",
		"sh -c 'id'",
	} {
		genMustDeny(t, cmd, genCWD)
	}

	// Non-vacuity: locale/timezone assignments are the only prefixes the
	// structural layer permits.
	for _, cmd := range []string{
		"LANG=C git status",
		"LC_ALL=C.UTF-8 git log",
		"LC_COLLATE=C rg -n foo .",
		"TZ=UTC date",
		"LANGUAGE=en git status",
	} {
		genMustAllow(t, cmd, genCWD)
	}
}

// parseAssignsSafe extracts prefix assignments without failing on generated
// strings the shell parser rejects.
func parseAssignsSafe(cmd string) ([]*syntax.Assign, bool) {
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil {
		return nil, false
	}
	var assigns []*syntax.Assign
	syntax.Walk(tree, func(n syntax.Node) bool {
		if c, ok := n.(*syntax.CallExpr); ok && len(c.Args) > 0 {
			assigns = append(assigns, c.Assigns...)
			return false
		}
		return true
	})
	return assigns, true
}

// TestGeneratedGateAssignMatrix exercises envassign.go's GateAssignsAllowed
// directly over combinatorial assignment names and values. The name and value
// contracts are proven independently so a denial cannot be silently shadowed by
// the other dimension.
func TestGeneratedGateAssignMatrix(t *testing.T) {
	home := t.TempDir()
	guard := NewEnvGuard(dangerous, secretDenied(home))
	gate := envGate()

	// assertSingleAssign parses cmd and requires exactly one prefix assignment,
	// keeping every matrix cell aimed at the intended gate input.
	assertSingleAssign := func(cmd string) []*syntax.Assign {
		t.Helper()
		assigns, ok := parseAssignsSafe(cmd)
		if !ok {
			t.Fatalf("fixture must parse: %q", cmd)
		}
		if len(assigns) != 1 {
			t.Fatalf("fixture must yield exactly one assignment, got %d for %q", len(assigns), cmd)
		}
		return assigns
	}

	// Part A: every illegal / undeclared / case-mismatched / secret name is
	// denied even when paired with a plainly safe literal value.
	unsafeNames := []string{
		"PATH", "path", "LD_PRELOAD", "CDPATH", "GIT_EXTERNAL_DIFF",
		"EXAMPLE_TOKEN", "EXAMPLE_BASE", "EXAMPLE_SHARED", // secret / shared
		"UNDECLARED", "FOO", "example_account", // exact-case mismatch
	}
	safeValues := []string{"1", "abc", "123"}
	for _, name := range unsafeNames {
		for _, value := range safeValues {
			cmd := name + "=" + value + " ex GET /messages/1"
			assigns := assertSingleAssign(cmd)
			if GateAssignsAllowed(assigns, gate, "", guard) {
				t.Fatalf("unsafe name %q with safe value %q must deny: %q", name, value, cmd)
			}
		}
	}

	// Names that are not valid POSIX variable names are rejected by the raw-name
	// validator; the shell itself treats "1BAD=1" / "BAD-NAME=1" as plain words
	// rather than assignments, so pin that predicate directly.
	for _, name := range []string{"1BAD", "BAD-NAME", "", "A B"} {
		if validEnvNameRaw(name) {
			t.Fatalf("validEnvNameRaw(%q) must be false", name)
		}
	}
	for _, name := range []string{"EXAMPLE_ACCOUNT", "EX_TIMEOUT", "_x", "A1"} {
		if !validEnvNameRaw(name) {
			t.Fatalf("validEnvNameRaw(%q) must be true", name)
		}
	}

	// Part B: declared, allowed names must still reject genuinely unsafe VALUES.
	// Each fragment is encoded so the whole value is one assignment: dynamic
	// forms stay unquoted (so expansion is visible), while control bytes and the
	// credential path are quoted where quoting preserves the offending literal.
	declaredNames := []string{"EXAMPLE_ACCOUNT", "EX_TIMEOUT"}
	secretPath := "'" + filepath.Join(home, ".ssh", "id_rsa") + "'"
	unsafeValueFragments := []struct {
		label    string
		fragment string
	}{
		{"bare expansion", "$X"},
		{"command substitution", "$(id)"},
		{"backtick substitution", "`id`"},
		{"embedded substitution", "x$(y)"},
		{"unquoted glob", "*.so"},
		{"unquoted tilde expansion", "~/repo"},
		{"empty value", ""},
		{"quoted newline", "'a\nb'"},
		{"quoted tab", "'a\tb'"},
		{"overlong literal", strings.Repeat("a", EnvValueMaxRunes+1)},
		{"secret credential path", secretPath},
	}
	for _, name := range declaredNames {
		for _, vc := range unsafeValueFragments {
			cmd := name + "=" + vc.fragment + " ex GET /messages/1"
			assigns := assertSingleAssign(cmd)
			if GateAssignsAllowed(assigns, gate, "", guard) {
				t.Fatalf("declared name %q with unsafe value %s must deny: %q", name, vc.label, cmd)
			}
		}
	}

	// NUL does not survive the shell parser (mvdan drops it inside quotes; the
	// outer CheckedPipeline rejects NUL bytes before parsing), so exercise the
	// gate's own literal-NUL rejection with a constructed AST assignment.
	nulAssign := &syntax.Assign{
		Name:  &syntax.Lit{Value: "EXAMPLE_ACCOUNT"},
		Value: &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: "a\x00b"}}},
	}
	if GateAssignsAllowed([]*syntax.Assign{nulAssign}, gate, "", guard) {
		t.Fatal("assignment whose literal value contains NUL must deny")
	}

	// Boundary contract: a generic absolute path is not itself a credential under
	// the test secretDenied double, so the pure gate admits it; the outer card /
	// dispatch path gates deny /etc and friends end to end. Quoted plain
	// whitespace is likewise a bounded control-character-free literal and is
	// legal. These must stay allowed to keep the oracle aligned with the code.
	for _, cmd := range []string{
		"EXAMPLE_ACCOUNT=/etc/passwd ex GET /messages/1",
		"EXAMPLE_ACCOUNT='a b' ex GET /messages/1",
		"EXAMPLE_ACCOUNT=2 ex GET /messages/1",
		"EXAMPLE_ACCOUNT='a-b_c' ex GET /messages/1",
		"EX_TIMEOUT=15 ex GET /messages/123",
	} {
		assigns := assertSingleAssign(cmd)
		if !GateAssignsAllowed(assigns, gate, "", guard) {
			t.Fatalf("contract-legal fixture should allow: %q", cmd)
		}
	}
}

// ---------- Group 4: find and persona dispatch ----------

func TestFindBlockedActionsAnyPosition(t *testing.T) {
	policy := scope{}
	cwd := genCWD

	// Minimal action-position cases. This is the primary mutation canary:
	// weakening the safeFind default deny branch flips these to allowed.
	minimal := [][]string{
		{".", "-exec", "sh", "-c", "id", ";"},
		{".", "-execdir", "sh", ";"},
		{".", "-ok", "sh", ";"},
		{".", "-okdir", "sh", ";"},
		{".", "-delete"},
		{".", "-fprint", "out"},
		{".", "-fprint0", "out"},
		{".", "-fls", "out"},
		{".", "-fprintf", "out", "%p"},
		{".", "-L"},
		{".", "-H"},
	}
	for _, args := range minimal {
		if policy.safeFind(args, cwd) {
			t.Fatalf("safeFind must deny blocked action args=%v", args)
		}
	}

	// Insert each blocked action at every gap of a valid predicate list.
	basePredicates := [][]string{
		{"-type", "f"},
		{"-name", "*.go"},
		{"-print"},
		{"-maxdepth", "2"},
	}
	blocked := [][]string{
		{"-exec", "sh", ";"},
		{"-execdir", "sh", ";"},
		{"-ok", "sh", ";"},
		{"-delete"},
		{"-fprint", "x"},
		{"-fls", "x"},
		{"-L"},
		{"-H"},
	}
	for _, action := range blocked {
		for gap := 0; gap <= len(basePredicates); gap++ {
			args := []string{"."}
			for i, pred := range basePredicates {
				if i == gap {
					args = append(args, action...)
				}
				args = append(args, pred...)
			}
			if gap == len(basePredicates) {
				args = append(args, action...)
			}
			if policy.safeFind(args, cwd) {
				t.Fatalf("safeFind must deny action %v inserted at gap %d: args=%v", action, gap, args)
			}
		}
	}
}

func TestGeneratedFindGrammarRejects(t *testing.T) {
	policy := scope{}
	cwd := genCWD

	// Parenthesis imbalance.
	parenCases := [][]string{
		{".", "("},
		{".", ")"},
		{".", "(", "(", "-name", "x"},
		{".", "-name", "x", ")"},
		{".", "(", "-name", "x"},
		{".", "-name", "x", ")", ")"},
		{".", "(", "-name", "x", ")", ")", "-print"},
	}
	for _, args := range parenCases {
		if policy.safeFind(args, cwd) {
			t.Fatalf("unbalanced parens must deny args=%v", args)
		}
	}

	// Unknown / dangerous flags in arbitrary combinations.
	unknownFlags := []string{
		"--bogus", "-Z", "-unknown", "-exec", "-execdir", "-ok", "-okdir",
		"-delete", "-fprint", "-fls", "-fprintf", "-L", "-H", "-follow",
		"-xdev-nowarn", "-D", "--debug", "-debug",
	}
	rng := rand.New(rand.NewSource(24680))
	for _, flag := range unknownFlags {
		for i := 0; i < 200; i++ {
			args := []string{"."}
			n := rng.Intn(5) + 1
			for j := 0; j < n; j++ {
				switch rng.Intn(4) {
				case 0:
					args = append(args, flag)
				case 1:
					args = append(args, "-name", "*.go")
				case 2:
					args = append(args, "-type", "f")
				case 3:
					args = append(args, "-print")
				}
			}
			args = append(args, flag)
			if policy.safeFind(args, cwd) {
				t.Fatalf("unknown/dangerous flag %q combo allowed: %v", flag, args)
			}
		}
	}

	// Value predicates must reject malformed values.
	badValues := []struct {
		flag  string
		value string
	}{
		{"-mtime", "x"}, {"-mtime", "--1"}, {"-size", "big"},
		{"-perm", "notperm"}, {"-name", "-exec"}, {"-iname", "-delete"},
		{"-samefile", "-L"}, {"-newer", "-H"},
	}
	for _, bv := range badValues {
		if policy.safeFind([]string{".", bv.flag, bv.value, "-print"}, cwd) {
			t.Fatalf("malformed %s %q must deny", bv.flag, bv.value)
		}
	}

	// Non-vacuity: a representative valid find grammar is accepted.
	good := [][]string{
		{".", "-name", "*.go", "-type", "f", "-print"},
		{".", "-maxdepth", "2", "-type", "f", "-name", "*.md"},
		{".", "(", "-name", "*.go", "-o", "-name", "*.md", ")", "-print"},
		{".", "-mtime", "-7", "-size", "+1k", "-type", "f"},
		{".", "-perm", "-0111", "-type", "f", "-ls"},
		{".", "-not", "-path", "*/vendor/*", "-print"},
		{"-P", "-E", "-O2", ".", "-regex", ".*\\.go", "-print"},
		{"-P", ".", "-name", "*.go"},
	}
	for _, args := range good {
		if !policy.safeFind(args, cwd) {
			t.Fatalf("valid find args should allow: %v", args)
		}
	}
}

func TestGeneratedFindEndToEndDenies(t *testing.T) {
	cmds := []string{
		`find . -exec sh -c 'id' ';'`,
		`find . -execdir touch x ';'`,
		`find . -ok rm ';'`,
		`find . -delete`,
		`find . -fprint out.txt`,
		`find . -fls out.txt`,
		`find -L . -name x`,
		`find -H .`,
		`find . \( -name x`,
		`find . -unknown-flag`,
	}
	for _, cmd := range cmds {
		genMustDeny(t, cmd, genCWD)
	}
	for _, cmd := range []string{
		`find . -name '*.go' -type f -print`,
		`find . -maxdepth 2 -type f`,
	} {
		genMustAllow(t, cmd, genCWD)
	}
}

func TestGeneratedPersonaToolMatrix(t *testing.T) {
	policy := scope{}
	cwd := genCWD

	nonWhitelisted := []string{
		"task_plan", "agent_start", "agent_send", "todo_decision_add",
		"mail_send", "secret_store", "mail_delete", "phone_call",
		"report_to_supervisor_evil", "Report_to_supervisor", "", "rm",
	}
	argShapes := []string{
		`{"tasks":[]}`, "not-json", "[]", "null", "-", "--schema",
		"--json-file=report.json", "--json-file",
	}
	for _, tool := range nonWhitelisted {
		for _, arg := range argShapes {
			args := []string{"tool", tool, arg}
			if policy.safeReadonlyPersonaTool(args, cwd) {
				t.Fatalf("non-whitelisted persona tool %q arg %q must deny", tool, arg)
			}
		}
	}

	// Whitelisted tools with dangerous --json-file targets must deny.
	dangerPaths := []string{
		"/etc/passwd", "/root/.ssh/id_rsa", "~/.ssh/id_rsa",
		"../outside.json", "../../etc/passwd", ".env", ".env.local",
		"certs/server.pem", "credentials.json", "hub.json",
	}
	for _, tool := range []string{"report_to_supervisor", "a2a_report", "a2a_get", "expand_event"} {
		for _, p := range dangerPaths {
			args := []string{"tool", tool, "--json-file=" + p}
			if policy.safeReadonlyPersonaTool(args, cwd) {
				t.Fatalf("persona %s --json-file=%q must deny", tool, p)
			}
			args2 := []string{"tool", tool, "--json-file", p}
			if policy.safeReadonlyPersonaTool(args2, cwd) {
				t.Fatalf("persona %s --json-file %q must deny", tool, p)
			}
		}
		// A dash or a safe relative file is allowed.
		if !policy.safeReadonlyPersonaTool([]string{"tool", tool, "--json-file=-"}, cwd) {
			t.Fatalf("persona %s --json-file - should allow", tool)
		}
		if !policy.safeReadonlyPersonaTool([]string{"tool", tool}, cwd) {
			t.Fatalf("persona %s with no args should allow", tool)
		}
	}

	// End-to-end through Safe for representative dispatch shapes.
	for _, cmd := range []string{
		`personad tool task_plan '{"tasks":[]}'`,
		`personad tool mail_send '{"to":"a@example.com"}'`,
		`personad tool report_to_supervisor --json-file /etc/passwd`,
		`personad tool report_to_supervisor 'not-json'`,
		`personad manager`,
		`/tmp/personad tool report_to_supervisor '{}'`,
	} {
		genMustDeny(t, cmd, genCWD)
	}
	for _, cmd := range []string{
		`personad tool report_to_supervisor '{"kind":"done","text":"ok"}'`,
		`personad tool report_to_supervisor --schema`,
		`personad tool a2a_get`,
	} {
		genMustAllow(t, cmd, genCWD)
	}
}

// TestGeneratedWorkspacePathEscapes is a pure lexical generator over path
// segments: every traversal / credential / absolute escape must be rejected
// by the card path gate, while ordinary relative paths pass.
func TestGeneratedWorkspacePathEscapes(t *testing.T) {
	badSegments := []string{
		"..", "../..",
		".env", ".env.local", "id_rsa", "id_ed25519",
		".ssh", ".aws", ".gnupg", ".docker", ".kube", ".persona", ".claude",
		"hub.json", "credentials.json", "auth.json", "secrets.json",
		".netrc", ".npmrc", ".git-credentials",
		"server.pem", "key.pem", "cert.key", "x.p12",
	}
	prefixes := []string{"cat ", "ls ", "rg x ", "git diff -- ", "wc "}
	for _, seg := range badSegments {
		for _, prefix := range prefixes {
			genMustDeny(t, prefix+seg, genCWD)
			genMustDeny(t, prefix+"sub/"+seg, genCWD)
			genMustDeny(t, prefix+"./"+seg, genCWD)
		}
	}
	// A backslash separator is only a traversal once quote removal has kept
	// it literal: unquoted "..\.." is shell-unescaped to the filename "....".
	// Single-quoted forms preserve the backslash for the policy's slash
	// normalization and must still be denied.
	for _, seg := range []string{`..\..`, `..\.env`, `..\..\.ssh\id_rsa`} {
		for _, prefix := range prefixes {
			genMustDeny(t, prefix+"'"+seg+"'", genCWD)
			genMustDeny(t, prefix+"sub/'"+seg+"'", genCWD)
		}
	}
	absoluteBad := []string{
		"/etc/passwd", "/etc/shadow", "/root/.ssh/id_rsa",
		"/home/user/.env", "/var/run/secrets/x", "/proc/self/environ",
	}
	for _, p := range absoluteBad {
		genMustDeny(t, "cat "+p, genCWD)
	}
	// Ordinary workspace paths remain allowed.
	for _, p := range []string{"README.md", "src/a.go", "server/internal/x.go", "./src/a.go", "sub/deep.txt"} {
		genMustAllow(t, "cat "+p, genCWD)
	}
}
