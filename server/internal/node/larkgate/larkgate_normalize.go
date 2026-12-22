package larkgate

import (
	"bytes"
	"go/scanner"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

// NormalizeLarkCommand removes inert here-documents, reads programs handed over in here-documents and one-command
// groups as written inline (larkgate_inline.go) and resolves immediately preceding literal command assignments
// solely for classification. It never executes the input.
func NormalizeLarkCommand(cmd, cwd string, gates []proto.CommandGate) string {
	return NormalizeLarkCommandRelaxed(cmd, cwd, gates, nil, nil, false)
}

// resolved, when non-nil, records the normalized segment positions whose executable came from a proven assignment.
// The classifier uses that provenance only for the neighboring-opaque-program check; the command itself is still
// parsed and classified normally. Positions, rather than word content, keep an identical later literal segment distinct.
// relax (a bypass conversation, ClassifyLarkRelaxed) also lets a here-document's file be named through a literal
// variable set earlier in the list (`d=~/notes; cat > $d/note.md <<'EOF'`) and sit in a directory that does not exist
// yet (made by mkdir in the same list), #15860.
// stdinPrograms, when non-nil, records the python here-document programs whose quoted variable arguments may vary
// (LarkInlineSyntax), keyed by the rewritten segment's text: a -c written by hand matches only when the same command
// holds that here-document program word for word, which runs the same literal program with the same arguments.
func NormalizeLarkCommandRelaxed(cmd, cwd string, gates []proto.CommandGate, resolved map[int]bool, stdinPrograms map[string]bool, relax bool) string {
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return cmd
	}
	inlined := LarkInlineSyntax(tree, gates, stdinPrograms)
	if inlined {
		var out bytes.Buffer
		if syntax.NewPrinter().Print(&out, tree) != nil {
			return cmd
		}
		cmd = out.String()
		if tree, err = syntax.NewParser().Parse(strings.NewReader(cmd), ""); err != nil {
			return cmd
		}
	}
	// Only the leading prefix of simple commands, pipelines, clean subshells, and && / || chains takes part in
	// assignment propagation. An unsupported suffix (loops, blocks, declarations) stops later resolutions without
	// invalidating earlier ones; flat && / || lists still get heredoc handling below.
	stmts, flat := LarkFlatStmts(tree.Stmts)
	prefixStmts := LarkNormPrefix(tree.Stmts)
	if !flat && len(prefixStmts) == 0 {
		return cmd
	}
	if !LarkNormAssignsSafe(prefixStmts, cmd, gates) {
		return cmd
	}
	state := LarkNormState{
		Vars:     map[string]string{},
		varsDir:  map[string]string{},
		textVars: map[string]string{},
	}
	if filepath.IsAbs(cwd) {
		state.currentDir = filepath.Clean(cwd)
	}
	changed := false
	segPosReliable := true
	segmentPosition := 0
	for i, stmt := range prefixStmts {
		onTrue, onFalse, canFail := WalkNormStmt(stmt, state, i == 0, cmd, gates, resolved, &segmentPosition, &segPosReliable, &changed)
		if b, ok := stmt.Cmd.(*syntax.BinaryCmd); ok && (b.Op == syntax.AndStmt || b.Op == syntax.OrStmt) {
			if canFail {
				state = IntersectNormState(onTrue, onFalse)
			} else {
				state = onTrue
			}
		} else {
			state = onTrue
		}
	}
	// An opaque command stops later resolutions; expansions already made in earlier commands remain valid because
	// those commands run first. Keeping them also handles a literal prefix in the final command of a sequence.
	if !flat {
		stmts = nil // here-documents are judged only in lists of simple commands
	}

	// A heredoc fed only to a file writer is data, except when a later command
	// could execute it or its unquoted body contains an executable substitution.
	hasHeredoc, safe, goTest := false, true, false
	var bodies []*syntax.Word
	dir := cwd // a literal cd moves where later relative targets are
	// vars (relax): literal values of variables assigned by a statement of their own at the top of the list, in order,
	// plus the trusted process HOME unless a statement in the command overrides HOME (#16755).
	// One assigned anywhere else (after && or ||) or to anything but a literal is unknown from then on.
	vars := map[string]string{}
	homeOverridden := false
	if relax {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			vars["HOME"] = home
		}
	}
	top := map[*syntax.Stmt]bool{}
	for _, stmt := range tree.Stmts {
		top[stmt] = true
	}
	// path is a target or argument word's value: a literal word as before or, relaxed, one with variables from vars.
	path := func(word *syntax.Word, value string) string {
		if value == "" && relax {
			if resolved, _, ok := LiteralLoopWord(word, vars); ok {
				return resolved
			}
		}
		return value
	}
	targetSafe := func(target string) bool {
		if homeOverridden && (target == "~" || strings.HasPrefix(target, "~/")) {
			return false
		}
		return SafeHeredocTarget(target, dir, relax)
	}
	for _, stmt := range stmts {
		call := stmt.Cmd.(*syntax.CallExpr)
		if len(call.Args) == 0 {
			if len(stmt.Redirs) != 0 {
				safe = false
			}
			for _, a := range call.Assigns {
				if a.Name == nil {
					continue
				}
				if a.Name.Value == "HOME" {
					homeOverridden = true
					delete(vars, "HOME")
					continue
				}
				value, ok := "", false
				if relax && top[stmt] && !a.Append && a.Index == nil && a.Array == nil && a.Value != nil {
					value, ok = LarkLiteralAssignValue(a.Value, cmd)
				}
				if ok {
					vars[a.Name.Value] = value
				} else {
					delete(vars, a.Name.Value)
				}
			}
			continue
		}
		name, dynamic := ExecutionWord(call.Args[0])
		base := filepath.Base(name)
		if name == "cd" && !dynamic && len(call.Args) == 2 && len(call.Assigns) == 0 && len(stmt.Redirs) == 0 {
			to, expanded := ExecutionWord(call.Args[1])
			if homeOverridden && (to == "~" || strings.HasPrefix(to, "~/")) {
				safe = false
			}
			if to = LarkHomePath(to); !filepath.IsAbs(to) && filepath.IsAbs(dir) {
				to = filepath.Join(dir, to)
			}
			if info, err := os.Stat(to); expanded || err != nil || !info.IsDir() || !filepath.IsAbs(to) {
				safe = false
			}
			dir = to
			continue
		}
		// Do not infer safety from an interpreter denylist: build tools and
		// arbitrary programs can execute the file as well. Only these ordinary
		// file/inspection commands and the specified test invocation are inert.
		allowed := map[string]bool{"cat": true, "tee": true, "echo": true, "pwd": true, "ls": true, "head": true, "wc": true, "chmod": true}[base] ||
			relax && base == "mkdir" // makes the directories a note is then written in
		if base == "go" && len(call.Args) > 1 && call.Args[1].Lit() == "test" {
			allowed = true
			goTest = true
		}
		if !allowed || name != base || dynamic || DynamicCommandName(name) || len(call.Assigns) != 0 {
			safe = false
		}
		for _, arg := range call.Args[1:] {
			value, expanded := ExecutionWord(arg)
			if expanded && relax {
				if resolved, _, ok := LiteralLoopWord(arg, vars); ok {
					value, expanded = resolved, false
				}
			}
			option, _, _ := strings.Cut(strings.TrimLeft(value, "-"), "=")
			if expanded || strings.HasPrefix(value, "-") && (option == "exec" || option == "toolexec") {
				safe = false
			}
		}
		for _, redir := range stmt.Redirs {
			if redir.Hdoc == nil {
				if (redir.Op != syntax.RdrOut && redir.Op != syntax.AppOut) || redir.Word == nil || !targetSafe(path(redir.Word, redir.Word.Lit())) {
					safe = false
				}
				continue
			}
			hasHeredoc = true
			bodies = append(bodies, redir.Hdoc)
			if base != "cat" && base != "tee" {
				safe = false
				continue
			}
			if base == "cat" {
				output := false
				for _, other := range stmt.Redirs {
					if (other.Op == syntax.RdrOut || other.Op == syntax.AppOut) && other.Word != nil && targetSafe(path(other.Word, other.Word.Lit())) {
						output = true
					}
				}
				if !output || len(call.Args) != 1 {
					safe = false
				}
			} else {
				files := 0
				for _, arg := range call.Args[1:] {
					value := path(arg, arg.Lit())
					if value == "-a" || value == "--append" {
						continue
					}
					if value == "" || strings.HasPrefix(value, "-") || !targetSafe(value) {
						safe = false
					}
					files++
				}
				if files == 0 {
					safe = false
				}
			}
			syntax.Walk(redir.Hdoc, func(n syntax.Node) bool {
				switch n.(type) {
				case *syntax.CmdSubst, *syntax.ProcSubst:
					safe = false
				}
				return true
			})
		}
	}
	if goTest {
		for _, body := range bodies {
			if !InertGoDocument(body) {
				safe = false
			}
		}
	}
	if hasHeredoc && safe {
		for _, stmt := range stmts {
			redirs := stmt.Redirs[:0]
			for _, r := range stmt.Redirs {
				if r.Hdoc == nil {
					redirs = append(redirs, r)
				}
			}
			stmt.Redirs = redirs
		}
		changed = true
	}
	if !changed {
		if len(resolved) > 0 && (!segPosReliable || !LarkResolvedPrefixMatches(prefixStmts, segmentPosition)) {
			clear(resolved)
		}
		return cmd // with the inline rewrites, if any
	}
	var out bytes.Buffer
	if err := syntax.NewPrinter().Print(&out, tree); err != nil {
		if resolved != nil {
			clear(resolved)
		}
		return cmd
	}
	result := out.String()
	if len(resolved) > 0 && (!segPosReliable || !LarkResolvedPrefixMatches(prefixStmts, segmentPosition)) {
		clear(resolved)
	}
	return result
}

// Special files, symlinks and virtual filesystems can forward the heredoc to
// a running process. An unknown target is not proof of an ordinary file.
// relax (a bypass conversation) also takes a file in directories that do not exist yet: the write then makes or fails
// on plain directories under the nearest one that exists, which is checked as the parent would be (#15860).
func SafeHeredocTarget(name, cwd string, relax bool) bool {
	if name = LarkHomePath(name); !SafeLiteralCommand(name) {
		return false
	}
	if !filepath.IsAbs(name) {
		if !filepath.IsAbs(cwd) {
			return false
		}
		name = filepath.Join(cwd, name)
	}
	name = filepath.Clean(name)
	parent, err := filepath.EvalSymlinks(filepath.Dir(name))
	if err != nil {
		if !relax {
			return false
		}
		if parent, err = LarkMissingParent(filepath.Dir(name)); err != nil {
			return false
		}
	}
	for _, path := range []string{name, filepath.Join(parent, filepath.Base(name))} {
		for _, prefix := range []string{"/dev", "/proc", "/sys"} {
			if path == prefix || strings.HasPrefix(path, prefix+"/") {
				return false
			}
		}
	}
	info, err := os.Lstat(name)
	if os.IsNotExist(err) {
		return true
	}
	return err == nil && info.Mode().IsRegular()
}

// LarkMissingParent is where a directory that does not exist would be made: the nearest existing ancestor, with its
// symlinks resolved, joined with the missing rest. That ancestor has to be a directory.
func LarkMissingParent(dir string) (string, error) {
	for missing := ""; ; {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			info, err := os.Stat(real)
			if err != nil {
				return "", err
			}
			if !info.IsDir() {
				return "", os.ErrInvalid
			}
			return filepath.Join(real, missing), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		// Reject an existing entry whose EvalSymlinks returned ErrNotExist (a dangling symlink, #16755).
		if _, lerr := os.Lstat(dir); lerr == nil || !os.IsNotExist(lerr) {
			return "", os.ErrInvalid
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", err
		}
		missing = filepath.Join(filepath.Base(dir), missing)
		dir = up
	}
}

// go test can execute generated tests and package initializers. Only a document
// containing comments and an optional package clause is inert for this purpose.
func InertGoDocument(body *syntax.Word) bool {
	value, dynamic := ExecutionWord(body)
	if dynamic {
		return false
	}
	content := []byte(value)
	file := token.NewFileSet().AddFile("", -1, len(content))
	var scan scanner.Scanner
	valid := true
	scan.Init(file, content, func(token.Position, string) { valid = false }, scanner.ScanComments)
	packageName := false
	seenPackage := false
	for {
		_, tok, _ := scan.Scan()
		switch tok {
		case token.EOF:
			return valid && !packageName
		case token.COMMENT, token.SEMICOLON:
		case token.PACKAGE:
			if seenPackage || packageName {
				return false
			}
			seenPackage, packageName = true, true
		case token.IDENT:
			if !packageName {
				return false
			}
			packageName = false
		default:
			return false
		}
	}
}

// LarkLiteralDirectory tracks only an explicit literal cd whose destination is a known existing directory. An empty
// result disables relative-prefix expansion until another absolute cd; bare cd, options, previous-directory syntax and
// other users' home directories stay unknown.
func LarkLiteralDirectory(args []*syntax.Word, currentDir string) string {
	if len(args) != 2 {
		return ""
	}
	to, _ := ExecutionWord(args[1])
	to = LarkHomePath(to)
	if !filepath.IsAbs(to) && to != "." && to != ".." && !strings.HasPrefix(to, "./") && !strings.HasPrefix(to, "../") {
		return "" // CDPATH can choose a directory outside currentDir
	}
	if !filepath.IsAbs(to) && currentDir != "" {
		to = filepath.Join(currentDir, to)
	}
	if !filepath.IsAbs(to) {
		return ""
	}
	to = filepath.Clean(to)
	info, err := os.Stat(to)
	if err != nil || !info.IsDir() {
		return ""
	}
	return to
}

// LarkNoParentReference rejects every parent component before a relative executable is joined to a tracked directory.
// Without it, symlinked directories could make filepath.Clean differ from the kernel's component-by-component lookup.
func LarkNoParentReference(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// LarkRelativeGate keeps a newly resolved relative prefix from turning a configured gate command or script into an
// ordinary program merely because the invocation contains a slash. Basenames cover exact commands and script suffixes
// after the prefix is joined to its tracked directory, and deliberately remain conservative across directories.
func LarkRelativeGate(gates []proto.CommandGate, name string) bool {
	base := filepath.Base(name)
	for _, gate := range gates {
		if gate.Command != "" && filepath.Base(gate.Command) == base ||
			gate.Script != "" && filepath.Base(gate.Script) == base {
			return true
		}
	}
	return false
}

// These commands cannot execute another program, write a file through an option, or change shell state. Their output
// redirections are checked separately. Keep this list narrower than unchanged: wrappers, interpreters, xargs, tee and
// even general-purpose tools such as find, sed or awk do not belong here.
var LarkIndependentReadCommands = map[string]bool{
	"echo": true, ":": true, "true": true, "false": true, "pwd": true,
	"ls": true, "cat": true, "head": true, "tail": true, "grep": true,
	"cut": true, "tr": true, "wc": true, "jq": true,
}

func LarkIndependentRead(args []*syntax.Word, words []string, executable int) bool {
	if executable != 0 || !LarkIndependentReadCommands[words[executable]] {
		return false
	}
	return LarkAllReadOnlyArgs(args[1:])
}

// These common non-builtin external file utilities cannot execute another program or mutate parent shell variables.
// Keep this list strictly free of shell builtins, interpreters, and command wrappers.
var LarkIndependentExternalCommands = map[string]bool{
	"rm":    true,
	"mkdir": true,
}

func LarkIndependentExternal(args []*syntax.Word, words []string, executable int, assigns []*syntax.Assign, redirs []*syntax.Redirect, unitLen int) bool {
	if executable != 0 || unitLen != 1 || len(assigns) != 0 || !LarkBindingRedirects(redirs) || !LarkIndependentExternalCommands[words[executable]] {
		return false
	}
	return LarkAllReadOnlyArgs(args[1:])
}

func LarkAllReadOnlyArgs(args []*syntax.Word) bool {
	for _, arg := range args {
		if !LarkReadOnlyWord(arg) {
			return false
		}
	}
	return true
}

// LarkReadOnlyWord permits literal glob/brace syntax and side-effect-free scalar parameters (including read-only $?).
// Actual brace expansion only adds read arguments. Command/process substitution, arithmetic, arrays and parameter
// operators remain opaque. Parsing uses the bash dialect, while execution may use zsh: once a word contains a parameter
// or literal '$', only pure ASCII $NAME/${NAME}/$? parameters and the literal set [A-Za-z0-9/._,@%-=] (plus spaces
// inside double quotes, and never a leading unquoted '=') are accepted. This conservatively rejects zsh flags,
// subscripts, modifiers and glob qualifiers rather than trying to blacklist each spelling.
func LarkReadOnlyWord(word *syntax.Word) bool {
	if word == nil {
		return false
	}
	safe, restricted, literalsSafe := true, false, true
	var walk func(parts []syntax.WordPart, quoted, atWordStart bool)
	walk = func(parts []syntax.WordPart, quoted, atWordStart bool) {
		for i, part := range parts {
			if !safe {
				return
			}
			leading := atWordStart && i == 0 && !quoted
			switch n := part.(type) {
			case *syntax.DblQuoted:
				if n.Dollar || quoted {
					safe = false
					return
				}
				walk(n.Parts, true, false)
			case *syntax.Lit:
				restricted = restricted || strings.Contains(n.Value, "$")
				literalsSafe = literalsSafe && LarkReadOnlyLiteral(n.Value, quoted, leading)
			case *syntax.SglQuoted:
				if n.Dollar {
					safe = false
					return
				}
			case *syntax.ParamExp:
				restricted = true
				safe = LarkReadOnlyParameter(n)
			default:
				safe = false
			}
		}
	}
	walk(word.Parts, false, true)
	return safe && (!restricted || literalsSafe)
}

func LarkReadOnlyParameter(p *syntax.ParamExp) bool {
	if !ScalarParameter(p) {
		return false
	}
	name := p.Param.Value
	if name == "?" {
		return true
	}
	return IsPlainShellIdent(name)
}

func IsPlainShellIdent(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}

func LarkReadOnlyLiteral(value string, quoted, leadingUnquoted bool) bool {
	if leadingUnquoted && strings.HasPrefix(value, "=") {
		return false // reject zsh =cmd filename expansion at the start of an unquoted word
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}
		switch c {
		case '/', '.', '_', ',', '@', '%', '-', '=':
			continue
		case ' ':
			if quoted {
				continue
			}
		}
		return false
	}
	return true
}

// LarkBindingRedirects keeps assignments across descriptor duplication and literal /dev/null input/output. Real file
// output, here-documents, inherited input descriptors and dynamic targets retain the old invalidation behavior.
func LarkBindingRedirects(redirs []*syntax.Redirect) bool {
	for _, redirect := range redirs {
		if redirect == nil || redirect.Word == nil {
			return false
		}
		// ExecutionWord marks every expansion with '$', so a dynamic target cannot equal an accepted literal below.
		target, _ := ExecutionWord(redirect.Word)
		if redirect.N != nil {
			if redirect.N.Value == "" {
				return false
			}
			for _, r := range redirect.N.Value {
				if r < '0' || r > '9' {
					return false // {NAME} assigns the opened descriptor number to NAME
				}
			}
		}
		switch redirect.Op {
		case syntax.DplOut:
			if target != "1" && target != "2" {
				return false
			}
			if redirect.N != nil && redirect.N.Value != "1" && redirect.N.Value != "2" {
				return false
			}
		case syntax.RdrIn, syntax.RdrOut, syntax.AppOut:
			if target != "/dev/null" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// LiteralCommandPrefix is the unquoted field splitting of a statically assigned command prefix. Quotes and shell
// metacharacters inside a variable are data at runtime, not syntax to reinterpret; rejecting them here keeps that
// distinction and prevents a value from smuggling in another command, glob or expansion.
func LiteralCommandPrefix(value string) ([]string, bool) {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return nil, false
	}
	for _, field := range fields {
		if !SafeLiteralCommand(field) {
			return nil, false
		}
	}
	return fields, true
}

func SafeLiteralCommand(value string) bool {
	if value == "" {
		return false
	}
	for _, c := range value {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("/._+-", c) {
			continue
		}
		return false
	}
	return true
}

// LarkHomePath is a path with a leading ~ (the shell's own home) expanded.
func LarkHomePath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return home + p[1:]
		}
	}
	return p
}

type LarkNormState struct {
	Vars       map[string]string
	varsDir    map[string]string
	textVars   map[string]string
	currentDir string
	// moved: a literal cd ran before. It changes nothing an absolute path names, but a relative one, or a bare name with
	// "." or an empty entry in PATH, is looked up from the new directory: only absolute values resolve after it (#8389).
	Moved  bool
	unsafe bool
}

func (s LarkNormState) Clone() LarkNormState {
	return LarkNormState{
		Vars:       maps.Clone(s.Vars),
		varsDir:    maps.Clone(s.varsDir),
		textVars:   maps.Clone(s.textVars),
		currentDir: s.currentDir,
		Moved:      s.Moved,
		unsafe:     s.unsafe,
	}
}

// IntersectNormState keeps only facts guaranteed to hold along both execution paths a and b.
func IntersectNormState(a, b LarkNormState) LarkNormState {
	out := LarkNormState{
		Vars:     map[string]string{},
		varsDir:  map[string]string{},
		textVars: map[string]string{},
		Moved:    a.Moved || b.Moved,
		unsafe:   a.unsafe || b.unsafe,
	}
	if a.currentDir != "" && a.currentDir == b.currentDir {
		out.currentDir = a.currentDir
	} else if a.currentDir != b.currentDir {
		out.Moved = true
	}
	for k, v := range a.Vars {
		if bv, ok := b.Vars[k]; ok && bv == v {
			out.Vars[k] = v
			if ad, ok := a.varsDir[k]; ok && ad != "" && b.varsDir[k] == ad {
				out.varsDir[k] = ad
			}
		}
	}
	for k, v := range a.textVars {
		if bv, ok := b.textVars[k]; ok && bv == v {
			out.textVars[k] = v
		}
	}
	return out
}

// LarkNormPrefix returns the leading prefix of statements made solely of simple commands, pipelines, clean subshells,
// and && / || chains.
func LarkNormPrefix(in []*syntax.Stmt) []*syntax.Stmt {
	var out []*syntax.Stmt
	for _, s := range in {
		if !LarkNormStmtOK(s, false) {
			break
		}
		out = append(out, s)
	}
	return out
}

func LarkNormStmtOK(s *syntax.Stmt, inPipe bool) bool {
	if s.Background || s.Negated || s.Coprocess {
		return false
	}
	switch c := s.Cmd.(type) {
	case *syntax.CallExpr:
		return true
	case *syntax.DeclClause:
		return !inPipe && c.Variant != nil && c.Variant.Value == "export" && LarkBindingRedirects(s.Redirs)
	case *syntax.Subshell:
		return LarkBindingRedirects(s.Redirs)
	case *syntax.BinaryCmd:
		if len(s.Redirs) != 0 {
			return false
		}
		if c.Op == syntax.Pipe || c.Op == syntax.PipeAll {
			return LarkNormStmtOK(c.X, true) && LarkNormStmtOK(c.Y, true)
		}
		if !inPipe && (c.Op == syntax.AndStmt || c.Op == syntax.OrStmt) {
			return LarkNormStmtOK(c.X, false) && LarkNormStmtOK(c.Y, false)
		}
	}
	return false
}

// LarkLiteralAssignValue extracts a static assignment value preserving POSIX double-quote backslash
// semantics and rejecting ANSI-C ($'...') and localized ($"...") quotes as well as all expansions (including $?).
func LarkLiteralAssignValue(word *syntax.Word, cmd string) (string, bool) {
	if home, ok := LarkHomeWord(word, cmd); ok {
		return home, true
	}
	if _, dynamic := ExecutionWord(word); dynamic {
		return "", false
	}
	value, _, ok := LiteralLoopWord(word, nil)
	return value, ok
}

// LarkSingleQuotedParts encodes value as WordParts so syntax.Printer escapes embedded single quotes,
// preventing single-quote escape when printing rewritten script arguments.
func LarkSingleQuotedParts(value string) []syntax.WordPart {
	chunks := strings.Split(value, "'")
	parts := make([]syntax.WordPart, 0, len(chunks)*2-1)
	for i, chunk := range chunks {
		if i > 0 {
			parts = append(parts, &syntax.Lit{Value: `\'`})
		}
		if chunk != "" || len(chunks) == 1 {
			parts = append(parts, &syntax.SglQuoted{Value: chunk})
		}
	}
	return parts
}

// LarkSimpleRedirectTargets reports whether every redirect target is a plain unquoted word that shellcmd.Split
// reads identically to the shell AST without splitting or truncating on embedded separators or quotes.
func LarkSimpleRedirectTargets(redirs []*syntax.Redirect) bool {
	for _, r := range redirs {
		if r == nil || r.Word == nil {
			continue
		}
		for _, part := range r.Word.Parts {
			lit, ok := part.(*syntax.Lit)
			if !ok || strings.ContainsAny(lit.Value, " \t\n|;&<>()'\"\\#") {
				return false
			}
		}
	}
	return true
}

// LarkResolvedPrefixMatches verifies a 1-to-1 bijection between AST CallExpr positions in prefixStmts
// and shellcmd.Split segments, preventing segment-count shifts (including cross-statement +k/-k cancellation)
// from assigning resolved-executable provenance to a different segment.
func LarkResolvedPrefixMatches(prefixStmts []*syntax.Stmt, want int) bool {
	var buf bytes.Buffer
	if syntax.NewPrinter().Print(&buf, &syntax.File{Stmts: prefixStmts}) != nil {
		return false
	}
	segs, ok := shellcmd.Split(buf.String())
	if !ok || len(segs) != want {
		return false
	}
	matched := true
	var check func(*syntax.Stmt)
	check = func(s *syntax.Stmt) {
		if !matched {
			return
		}
		switch c := s.Cmd.(type) {
		case *syntax.CallExpr, *syntax.DeclClause:
			var one bytes.Buffer
			if syntax.NewPrinter().Print(&one, s) != nil {
				matched = false
				return
			}
			oneSegs, oneOK := shellcmd.Split(one.String())
			if !oneOK || len(oneSegs) != 1 {
				matched = false
			}
		case *syntax.BinaryCmd:
			check(c.X)
			check(c.Y)
		}
	}
	for _, s := range prefixStmts {
		check(s)
		if !matched {
			return false
		}
	}
	return true
}

// LarkScriptWordSafe rejects zsh-only parameter syntax that the bash AST represents as literal parts:
// any unescaped "$" in a Lit (e.g. $~X, $=X, $+X, $^X, $#, $é) and any Lit starting with ":" or "["
// immediately following a ParamExp (zsh parameter modifiers and subscripts).
func LarkScriptWordSafe(word *syntax.Word) bool {
	if word == nil {
		return false
	}
	var checkParts func([]syntax.WordPart, bool) bool
	checkParts = func(parts []syntax.WordPart, quoted bool) bool {
		prevParam := false
		for _, part := range parts {
			switch p := part.(type) {
			case *syntax.Lit:
				if prevParam && (strings.HasPrefix(p.Value, ":") || strings.HasPrefix(p.Value, "[")) {
					return false
				}
				if LarkHasUnescapedDollar(p.Value, quoted) {
					return false
				}
				prevParam = false
			case *syntax.DblQuoted:
				if p.Dollar || !checkParts(p.Parts, true) {
					return false
				}
				prevParam = false
			case *syntax.SglQuoted:
				if p.Dollar {
					return false
				}
				prevParam = false
			case *syntax.ParamExp:
				prevParam = true
			default:
				return false
			}
		}
		return true
	}
	return checkParts(word.Parts, false)
}

func LarkHasUnescapedDollar(s string, quoted bool) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			if !quoted || strings.ContainsRune("\"\\$`\n", rune(s[i+1])) {
				i++
				continue
			}
		}
		if s[i] == '$' {
			return true
		}
	}
	return false
}

// LarkZshIntegerSpecials are zsh integer specials whose assignment evaluates the RHS as arithmetic.
var LarkZshIntegerSpecials = map[string]bool{
	"HISTSIZE": true, "SAVEHIST": true, "TMOUT": true, "MAILCHECK": true, "KEYTIMEOUT": true, "LISTMAX": true,
}

// LarkSafeExportName accepts only ordinary shell identifiers that cannot redirect executable lookup,
// dynamic linking, field splitting, shell-managed state, zsh arithmetic specials, or gate config/credentials.
func LarkSafeExportName(name string, gates []proto.CommandGate) bool {
	if !IsPlainShellIdent(name) || name == "IFS" || name == "HOME" ||
		LarkExecutableEnv[name] || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") ||
		LarkShellManaged(name) || LarkZshIntegerSpecials[name] {
		return false
	}
	for _, g := range gates {
		if g.BaseEnv != "" && name == g.BaseEnv {
			return false
		}
		for _, secret := range g.Secret {
			if secret != "" && name == secret {
				return false
			}
		}
	}
	return true
}

// LarkSafeExportDecl validates `export KEY=literal ...` with no flags, naked names, dynamic values,
// append/array/indexed syntax, or executable/sensitive environment variables.
func LarkSafeExportDecl(decl *syntax.DeclClause, cmd string, gates []proto.CommandGate) bool {
	if decl == nil || decl.Variant == nil || decl.Variant.Value != "export" || len(decl.Args) == 0 {
		return false
	}
	for _, a := range decl.Args {
		if a.Name == nil || a.Naked || a.Append || a.Index != nil || a.Array != nil || a.Value == nil {
			return false
		}
		if !LarkSafeExportName(a.Name.Value, gates) {
			return false
		}
		if _, ok := LarkLiteralAssignValue(a.Value, cmd); !ok {
			return false
		}
	}
	return true
}

// LarkSafeUnsetCall validates plain `unset VAR...` with pure identifiers (no flags like -f, no subscripts,
// no dynamic args, and no IFS/PATH/executable/shell-managed variables) and returns the target names.
func LarkSafeUnsetCall(call *syntax.CallExpr, redirs []*syntax.Redirect, unitLen int, gates []proto.CommandGate) ([]string, bool) {
	if call == nil || unitLen != 1 || len(call.Assigns) != 0 || len(call.Args) < 2 || !LarkBindingRedirects(redirs) {
		return nil, false
	}
	cmdName, dyn := ExecutionWord(call.Args[0])
	if dyn || cmdName != "unset" {
		return nil, false
	}
	names := make([]string, 0, len(call.Args)-1)
	for _, arg := range call.Args[1:] {
		val, d := ExecutionWord(arg)
		if d || WordExpandsToMany(arg) || strings.HasPrefix(val, "-") || !LarkSafeExportName(val, gates) {
			return nil, false
		}
		names = append(names, val)
	}
	return names, true
}

// LarkAlwaysSucceeds reports whether stmt is a leading `cd /tmp` (consistent with LarkLiteralConstants):
// only `/tmp`, as the very first statement, when `/tmp` is an existing directory, with no flags/assigns/redirs.
func LarkAlwaysSucceeds(stmt *syntax.Stmt, first bool) bool {
	if !first || stmt == nil || stmt.Negated || stmt.Background || stmt.Coprocess || len(stmt.Redirs) != 0 {
		return false
	}
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) != 0 || len(call.Args) != 2 {
		return false
	}
	cmdName, dyn0 := ExecutionWord(call.Args[0])
	target, dyn1 := ExecutionWord(call.Args[1])
	if dyn0 || dyn1 || WordExpandsToMany(call.Args[0]) || WordExpandsToMany(call.Args[1]) {
		return false
	}
	if cmdName != "cd" || target != "/tmp" {
		return false
	}
	info, err := os.Stat("/tmp")
	return err == nil && info.IsDir()
}

// LarkNormAssignsSafe rejects any prefix containing dynamic, indexed, append, array, IFS, or executable-environment
// assignments (including unsafe export declarations) so those mutations cannot invalidate earlier variable inferences.
func LarkNormAssignsSafe(stmts []*syntax.Stmt, cmd string, gates []proto.CommandGate) bool {
	safe := true
	var check func(*syntax.Stmt)
	check = func(s *syntax.Stmt) {
		if !safe {
			return
		}
		switch c := s.Cmd.(type) {
		case *syntax.CallExpr:
			for _, a := range c.Assigns {
				if a.Name == nil || a.Append || a.Index != nil || a.Array != nil || a.Value == nil {
					safe = false
					return
				}
				if a.Name.Value == "IFS" || LarkExecutableEnv[a.Name.Value] {
					safe = false // executable lookup and field splitting invalidate earlier inferences
					return
				}
				if _, ok := LarkLiteralAssignValue(a.Value, cmd); !ok {
					safe = false // expansions or special quote forms can alter shell state or decoded bytes
					return
				}
			}
		case *syntax.DeclClause:
			if !LarkSafeExportDecl(c, cmd, gates) {
				safe = false
				return
			}
		case *syntax.BinaryCmd:
			check(c.X)
			check(c.Y)
		}
	}
	for _, s := range stmts {
		check(s)
		if !safe {
			return false
		}
	}
	return true
}

func LarkPipeUnit(s *syntax.Stmt) []*syntax.Stmt {
	var unit []*syntax.Stmt
	var collect func(*syntax.Stmt)
	collect = func(s *syntax.Stmt) {
		switch c := s.Cmd.(type) {
		case *syntax.CallExpr, *syntax.DeclClause, *syntax.Subshell:
			unit = append(unit, s)
		case *syntax.BinaryCmd:
			collect(c.X)
			collect(c.Y)
		}
	}
	collect(s)
	return unit
}

// ResolveLiteralExecutableWord expands a concatenated executable word made of static literals and proven scalar
// variables (e.g. "$WT/.venv/bin/python", ${WT}/.venv/bin/python, "/opt/wt/$SUB/python"). It requires at least one
// scalar parameter expansion, rejects non-scalar/zsh/ANSI-C/locale forms, enforces a single safe path without ".."
// segments or a leading "-", and cleans redundant slashes/dot segments so downstream gate/CLI matching sees the
// canonical path.
func ResolveLiteralExecutableWord(word *syntax.Word, vars map[string]string) (combined string, usedVars []string, ok bool) {
	if word == nil || !LarkScriptWordSafe(word) || BraceExpansion(word) {
		return "", nil, false
	}
	var out strings.Builder
	hasParam := false
	var walk func(parts []syntax.WordPart, quoted bool) bool
	walk = func(parts []syntax.WordPart, quoted bool) bool {
		for _, part := range parts {
			switch p := part.(type) {
			case *syntax.Lit:
				if !quoted && strings.ContainsAny(p.Value, "*?[{}$`~") {
					return false
				}
				if WriteUnescapedLit(&out, p.Value, quoted) {
					return false
				}
			case *syntax.SglQuoted:
				if p.Dollar {
					return false
				}
				out.WriteString(p.Value)
			case *syntax.DblQuoted:
				if p.Dollar || quoted || !walk(p.Parts, true) {
					return false
				}
			case *syntax.ParamExp:
				if !LarkReadOnlyParameter(p) || p.Param.Value == "?" {
					return false
				}
				value, exists := vars[p.Param.Value]
				if !exists || !SafeLiteralCommand(value) {
					return false
				}
				out.WriteString(value)
				usedVars = append(usedVars, p.Param.Value)
				hasParam = true
			default:
				return false
			}
		}
		return true
	}
	if !walk(word.Parts, false) || !hasParam {
		return "", nil, false
	}
	raw := out.String()
	if !SafeLiteralCommand(raw) || strings.HasPrefix(raw, "-") || strings.HasSuffix(raw, "/") || !LarkNoParentReference(raw) {
		return "", nil, false
	}
	cleaned := filepath.Clean(raw)
	if cleaned == "." || cleaned == "/" || !SafeLiteralCommand(cleaned) || strings.HasPrefix(cleaned, "-") || !LarkNoParentReference(cleaned) {
		return "", nil, false
	}
	if strings.HasPrefix(raw, "./") && !strings.HasPrefix(cleaned, "./") {
		cleaned = "./" + cleaned
	}
	return cleaned, usedVars, true
}

// WalkNormSubshell propagates outer proven bindings read-only into a clean subshell without letting inner
// assignments or directory changes escape back to the parent shell. Subshells alter shellcmd.Split segmentation,
// so resolved-segment provenance is conservatively disabled whenever one is encountered.
func WalkNormSubshell(sub *syntax.Subshell, state LarkNormState, cmd string, gates []proto.CommandGate, resolved map[int]bool, segPos *int, segPosReliable *bool, changed *bool) {
	*segPosReliable = false
	if state.unsafe {
		return
	}
	subPrefix := LarkNormPrefix(sub.Stmts)
	if len(subPrefix) == 0 || !LarkNormAssignsSafe(subPrefix, cmd, gates) {
		return
	}
	childState := state.Clone()
	for _, inner := range subPrefix {
		onTrue, onFalse, canFail := WalkNormStmt(inner, childState, false, cmd, gates, resolved, segPos, segPosReliable, changed)
		if b, ok := inner.Cmd.(*syntax.BinaryCmd); ok && (b.Op == syntax.AndStmt || b.Op == syntax.OrStmt) {
			if canFail {
				childState = IntersectNormState(onTrue, onFalse)
			} else {
				childState = onTrue
			}
		} else {
			childState = onTrue
		}
		if childState.unsafe {
			break
		}
	}
}

// LiteralExecutableParam extracts the variable name when word is a plain scalar parameter expansion ($V, ${V})
// or a double-quoted single scalar expansion ("$V", "${V}"). Double-quoted expansions suppress word splitting, so
// callers must require a single safe token when quoted is true.
func LiteralExecutableParam(word *syntax.Word) (name string, quoted, ok bool) {
	if word == nil || len(word.Parts) != 1 {
		return "", false, false
	}
	var p *syntax.ParamExp
	switch part := word.Parts[0].(type) {
	case *syntax.ParamExp:
		p = part
	case *syntax.DblQuoted:
		if part.Dollar || len(part.Parts) != 1 {
			return "", false, false
		}
		p, ok = part.Parts[0].(*syntax.ParamExp)
		if !ok {
			return "", false, false
		}
		quoted = true
	default:
		return "", false, false
	}
	if !ScalarParameter(p) {
		return "", false, false
	}
	return p.Param.Value, quoted, true
}

// WalkNormStmt propagates proven bindings through && and || using two exit states:
// onTrue holds when stmt succeeds (the only entry to the right side of &&),
// onFalse holds when stmt fails (the only entry to the right side of ||).
// canFail is false only when the statement provably always succeeds (leading `cd /tmp`, pure literal
// assignment, or safe literal export), allowing `cd /tmp && B=/opt/tools/mycli; $B ...` to keep B
// while keeping conditional/failing chains conservative.
func WalkNormStmt(stmt *syntax.Stmt, state LarkNormState, first bool, cmd string, gates []proto.CommandGate, resolved map[int]bool, segPos *int, segPosReliable *bool, changed *bool) (onTrue, onFalse LarkNormState, canFail bool) {
	if b, ok := stmt.Cmd.(*syntax.BinaryCmd); ok {
		switch b.Op {
		case syntax.AndStmt:
			xTrue, xFalse, xCanFail := WalkNormStmt(b.X, state, first, cmd, gates, resolved, segPos, segPosReliable, changed)
			yTrue, yFalse, yCanFail := WalkNormStmt(b.Y, xTrue, false, cmd, gates, resolved, segPos, segPosReliable, changed)
			if !xCanFail {
				return yTrue, yFalse, yCanFail
			}
			return yTrue, IntersectNormState(xFalse, yFalse), true
		case syntax.OrStmt:
			xTrue, xFalse, _ := WalkNormStmt(b.X, state, first, cmd, gates, resolved, segPos, segPosReliable, changed)
			yTrue, yFalse, _ := WalkNormStmt(b.Y, xFalse, false, cmd, gates, resolved, segPos, segPosReliable, changed)
			return IntersectNormState(xTrue, yTrue), yFalse, true
		}
	}
	before := state.Clone()
	unit := LarkPipeUnit(stmt)
	after, wasCD, unitCanFail := ApplyNormUnit(unit, state, first, cmd, gates, resolved, segPos, segPosReliable, changed)
	if wasCD {
		// If cd failed (entering the right arm of ||), do not assume the target directory was entered.
		before.Moved = true
		before.currentDir = ""
		before.unsafe = after.unsafe
		return after, before, unitCanFail
	}
	return after, after.Clone(), unitCanFail
}

func ApplyNormUnit(unit []*syntax.Stmt, state LarkNormState, first bool, cmd string, gates []proto.CommandGate, resolved map[int]bool, segPos *int, segPosReliable *bool, changed *bool) (LarkNormState, bool, bool) {
	wasCD := false
	canFail := true
	for _, stmt := range unit {
		if sub, ok := stmt.Cmd.(*syntax.Subshell); ok {
			WalkNormSubshell(sub, state, cmd, gates, resolved, segPos, segPosReliable, changed)
			continue
		}
		position := *segPos
		*segPos++
		if !LarkSimpleRedirectTargets(stmt.Redirs) {
			*segPosReliable = false
		}
		if state.unsafe {
			continue
		}
		if decl, ok := stmt.Cmd.(*syntax.DeclClause); ok {
			if len(unit) > 1 || !LarkBindingRedirects(stmt.Redirs) || !LarkSafeExportDecl(decl, cmd, gates) {
				state.unsafe = true
				continue
			}
			for _, a := range decl.Args {
				delete(state.Vars, a.Name.Value)
				delete(state.varsDir, a.Name.Value)
				delete(state.textVars, a.Name.Value)
				if value, ok := LarkLiteralAssignValue(a.Value, cmd); ok {
					state.textVars[a.Name.Value] = value
					if _, ok := LiteralCommandPrefix(value); ok {
						state.Vars[a.Name.Value] = value
						state.varsDir[a.Name.Value] = state.currentDir
					}
				}
			}
			if len(stmt.Redirs) == 0 {
				canFail = false
			}
			continue
		}
		call := stmt.Cmd.(*syntax.CallExpr)
		if len(call.Args) == 0 {
			if len(unit) > 1 || !LarkBindingRedirects(stmt.Redirs) {
				state.unsafe = true // an assignment in a pipe or with non-binding redirects sets nothing safe for later commands
				continue
			}
			for _, a := range call.Assigns {
				if a.Name == nil {
					continue
				}
				delete(state.Vars, a.Name.Value)
				delete(state.varsDir, a.Name.Value)
				delete(state.textVars, a.Name.Value)
				if a.Append || a.Index != nil || a.Array != nil || a.Value == nil {
					continue
				}
				if value, ok := LarkLiteralAssignValue(a.Value, cmd); ok {
					state.textVars[a.Name.Value] = value
					if _, ok := LiteralCommandPrefix(value); ok {
						state.Vars[a.Name.Value] = value
						state.varsDir[a.Name.Value] = state.currentDir
					}
				}
			}
			if len(stmt.Redirs) == 0 {
				canFail = false
			}
			continue
		}
		words := make([]string, len(call.Args))
		for i, word := range call.Args {
			words[i], _ = ExecutionWord(word)
		}
		suffix, ok := UnwrapCommand(words)
		if !ok || len(suffix) == 0 {
			state.unsafe = true
			continue // unknown wrapper form or wrapper without target command must not propagate bindings
		}
		resolvedAbsolute := false
		index := len(words) - len(suffix)
		base := filepath.Base(suffix[0])
		scriptArguments := CommandShells[strings.TrimRight(base, "0123456789.")] || base == "ssh"
		type scriptReplacement struct {
			index int
			value string
		}
		var scriptReplacements []scriptReplacement
		var replacedArgs map[int]bool
		if scriptArguments {
			for i := index + 1; i < len(call.Args); i++ {
				arg := call.Args[i]
				if !LarkScriptWordSafe(arg) {
					continue
				}
				value, replaced, literal := LiteralLoopWord(arg, state.Vars)
				if !literal || !replaced {
					// Text bindings also cover literal script fragments. Unquoted field splitting rules still
					// reject a multiword value; a quoted expansion stays one word.
					value, replaced, literal = LiteralLoopWord(arg, state.textVars)
				}
				if !literal || !replaced {
					continue
				}
				if replacedArgs == nil {
					replacedArgs = map[int]bool{}
				}
				scriptReplacements = append(scriptReplacements, scriptReplacement{index: i, value: value})
				replacedArgs[i] = true
			}
		}
		dynamicArgs := false
		argsReadOnly := true
		for i, arg := range call.Args {
			if i == index || replacedArgs[i] {
				continue
			}
			_, dynamic := ExecutionWord(arg)
			if dynamic || WordExpandsToMany(arg) || !LarkScriptWordSafe(arg) {
				dynamicArgs = true
				if !LarkReadOnlyWord(arg) {
					argsReadOnly = false
					break
				}
			}
		}
		if dynamicArgs && !argsReadOnly {
			state.unsafe = true
			continue // do not mutate or resolve when another argument can mutate shell state
		}
		// Commit script argument replacements only after all sibling arguments passed side-effect validation.
		for _, r := range scriptReplacements {
			call.Args[r.index].Parts = LarkSingleQuotedParts(r.value)
			words[r.index], *changed = r.value, true
		}
		var prefix []string
		var usedVars []string
		var literal bool
		if paramName, quoted, ok := LiteralExecutableParam(call.Args[index]); ok && !quoted {
			if value, ok := state.Vars[paramName]; ok {
				prefix, literal = LiteralCommandPrefix(value)
				usedVars = []string{paramName}
			}
		} else if combined, varsUsed, ok := ResolveLiteralExecutableWord(call.Args[index], state.Vars); ok {
			prefix, usedVars, literal = []string{combined}, varsUsed, true
		}
		if literal {
			// Reject leading "-" so a variable cannot inject a wrapper option (e.g. `env "$V" python3 ...`)
			// and inherit resolved-executable provenance for the command that follows it.
			if strings.HasPrefix(prefix[0], "-") {
				literal = false
			}
			resolvable := literal && (!state.Moved || filepath.IsAbs(prefix[0]))
			allVarsAtCurrentDir := state.currentDir != "" && len(usedVars) > 0
			for _, v := range usedVars {
				if state.varsDir[v] != state.currentDir {
					allVarsAtCurrentDir = false
					break
				}
			}
			// System binary directories have special filter semantics downstream; keep relative prefixes opaque there.
			if literal && state.Moved && !filepath.IsAbs(prefix[0]) && strings.HasPrefix(prefix[0], "./") &&
				LarkNoParentReference(prefix[0]) && allVarsAtCurrentDir &&
				filepath.Dir(filepath.Join(state.currentDir, prefix[0])) != "/bin" && filepath.Dir(filepath.Join(state.currentDir, prefix[0])) != "/usr/bin" &&
				!IsLarkCLI(prefix[0]) && !LarkRelativeGate(gates, prefix[0]) {
				prefix[0] = filepath.Join(state.currentDir, prefix[0])
				resolvable = true
			}
			if resolvable {
				expanded := make([]*syntax.Word, 0, len(call.Args)+len(prefix)-1)
				expanded = append(expanded, call.Args[:index]...)
				for _, field := range prefix {
					expanded = append(expanded, &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: field}}})
				}
				expanded = append(expanded, call.Args[index+1:]...)
				call.Args = expanded
				if resolved != nil && *segPosReliable {
					resolved[position] = true
				}
				resolvedAbsolute = filepath.IsAbs(prefix[0]) && (index == 0 || filepath.Base(words[0]) == "timeout")
				*changed = true
			}
		}
		name := words[0]
		unsetNames, safeUnset := LarkSafeUnsetCall(call, stmt.Redirs, len(unit), gates)
		independentExternal := LarkIndependentExternal(call.Args, words, index, call.Assigns, stmt.Redirs, len(unit))
		simpleCD := name == "cd" && len(unit) == 1 && len(call.Args) <= 2 && len(call.Assigns) == 0 && len(stmt.Redirs) == 0
		literalCD := simpleCD
		if literalCD {
			for _, arg := range call.Args {
				_, dynamic := ExecutionWord(arg)
				literalCD = literalCD && !dynamic && !WordExpandsToMany(arg)
			}
		}
		provenDynamicCD := false
		if simpleCD && !literalCD && len(call.Args) == 2 {
			_, _, provenDynamicCD = ResolveLiteralExecutableWord(call.Args[1], state.Vars)
		}
		if dynamicArgs && !LarkIndependentRead(call.Args, words, index) && !independentExternal && !provenDynamicCD {
			state.unsafe = true
			continue // do not propagate bindings past a non-independent dynamic invocation
		}
		// Only commands that cannot change the parent shell's state can take part. In a pipe that is its last
		// command (zsh runs it in the shell itself); the others run apart. A direct, read-only external Python formatter
		// is also state-preserving. Wrappers, single commands, Python file access, assignments and descriptor changes do
		// not receive this exemption: they can affect later execution in ways the binding proof does not model.
		inertTail := len(unit) > 1 && stmt == unit[len(unit)-1] && len(words) == len(suffix) && len(call.Assigns) == 0 &&
			LarkBindingRedirects(stmt.Redirs) && InertPythonReadOnlyCode(suffix)
		unchanged := inertTail || resolvedAbsolute || independentExternal || safeUnset || stmt != unit[len(unit)-1] || map[string]bool{"echo": true, ":": true, "true": true, "false": true, "ls": true, "git": true, "go": true, "pwd": true, "date": true, "sleep": true, "cat": true, "tee": true, "head": true, "tail": true, "cut": true, "sort": true, "uniq": true, "tr": true, "wc": true, "grep": true, "jq": true, "timeout": true, "env": true, "nice": true, "nohup": true, "setsid": true, "stdbuf": true, "xargs": true, "sudo": true, "ssh": true}[name]
		if safeUnset {
			for _, u := range unsetNames {
				delete(state.Vars, u)
				delete(state.varsDir, u)
				delete(state.textVars, u)
			}
		}
		if literalCD || provenDynamicCD {
			unchanged, state.Moved, wasCD = true, true, true
			if literalCD {
				state.currentDir = LarkLiteralDirectory(call.Args, state.currentDir)
				if len(unit) == 1 && LarkAlwaysSucceeds(stmt, first) {
					canFail = false
				}
			} else {
				state.currentDir = ""
			}
			for _, envVar := range []string{"PWD", "OLDPWD"} {
				delete(state.Vars, envVar)
				delete(state.varsDir, envVar)
				delete(state.textVars, envVar)
			}
		}
		if !unchanged {
			state.unsafe = true
			continue
		}
		if len(call.Assigns) != 0 || !LarkBindingRedirects(stmt.Redirs) && !LarkKeepBindingsAcrossOutput(stmt.Redirs, &state) {
			clear(state.Vars)
			clear(state.varsDir)
			clear(state.textVars)
		}
	}
	return state, wasCD, canFail
}

// LarkKeepBindingsAcrossOutput reports whether a state-preserving command's redirections only send stdout/stderr to
// literal absolute files (#21575). Opening such a file changes no shell variable, and LarkTextRuns still sees the write
// in the segment's own text. Any binding whose value names the written path, a path inside it or a directory holding
// it, or a relative path whose base the command cannot know, is dropped, because the file it runs or reads may have
// just been replaced. Everything else (dynamic, quoted, relative or special targets, {NAME}> descriptor variables,
// input and here-documents) returns false so the caller keeps clearing every binding.
func LarkKeepBindingsAcrossOutput(redirs []*syntax.Redirect, state *LarkNormState) bool {
	var targets []string
	for _, redirect := range redirs {
		if LarkBindingRedirects([]*syntax.Redirect{redirect}) {
			continue
		}
		target, ok := LarkLiteralOutputTarget(redirect)
		if !ok {
			return false
		}
		targets = append(targets, target)
	}
	for _, target := range targets {
		for name, value := range state.Vars {
			if LarkValueTouchesPath(value, target) {
				delete(state.Vars, name)
				delete(state.varsDir, name)
			}
		}
		for name, value := range state.textVars {
			if LarkValueTouchesPath(value, target) {
				delete(state.textVars, name)
			}
		}
	}
	return true
}

// LarkLiteralOutputTarget is the cleaned target of `>`, `>>`, `&>` or `&>>` on stdout/stderr when it is one literal
// absolute path (bare, '…' or "…" without $) with no expansion, glob, tilde or parent reference. Device, process and kernel
// trees are refused: bash opens network sockets for /dev/tcp, and /proc/<pid>/mem can rewrite the shell itself.
func LarkLiteralOutputTarget(redirect *syntax.Redirect) (string, bool) {
	if redirect == nil || redirect.Word == nil || len(redirect.Word.Parts) != 1 {
		return "", false
	}
	switch redirect.Op {
	case syntax.RdrOut, syntax.AppOut:
		if redirect.N != nil && redirect.N.Value != "1" && redirect.N.Value != "2" {
			return "", false
		}
	case syntax.RdrAll, syntax.AppAll:
		if redirect.N != nil {
			return "", false
		}
	default:
		return "", false
	}
	var path string
	switch part := redirect.Word.Parts[0].(type) {
	case *syntax.Lit:
		path = part.Value
	case *syntax.SglQuoted:
		if part.Dollar {
			return "", false
		}
		path = part.Value
	case *syntax.DblQuoted:
		if part.Dollar || len(part.Parts) != 1 {
			return "", false
		}
		lit, ok := part.Parts[0].(*syntax.Lit)
		if !ok {
			return "", false
		}
		path = lit.Value
	default:
		return "", false
	}
	if !strings.HasPrefix(path, "/") || !LarkNoParentReference(path) {
		return "", false
	}
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("/._-", c) >= 0 {
			continue
		}
		return "", false
	}
	target := filepath.Clean(path)
	for _, root := range []string{"/dev", "/proc", "/sys"} {
		if target == root || strings.HasPrefix(target, root+"/") {
			return "", false
		}
	}
	return target, true
}

// LarkValueTouchesPath: writing target may replace what value names. Absolute fields overlap when either path holds
// the other; a relative path (resolved against a directory not modeled here) always overlaps; a bare command name
// overlaps a target with the same base name, which PATH may resolve to.
func LarkValueTouchesPath(value, target string) bool {
	if strings.Contains(value, target) {
		return true
	}
	for _, field := range strings.Fields(value) {
		switch {
		case filepath.IsAbs(field):
			field = filepath.Clean(field)
			if field == target || strings.HasPrefix(field, target+"/") || strings.HasPrefix(target, strings.TrimSuffix(field, "/")+"/") {
				return true
			}
		case strings.Contains(field, "/"):
			return true
		case filepath.Base(target) == field:
			return true
		}
	}
	return false
}

// LarkFlatStmts lists the simple commands of a `;`, `&&` and `||` list, in order; false for anything else (pipes,
// loops, subshells, background jobs).
func LarkFlatStmts(in []*syntax.Stmt) ([]*syntax.Stmt, bool) {
	var out []*syntax.Stmt
	var add func(*syntax.Stmt) bool
	add = func(s *syntax.Stmt) bool {
		if s.Background || s.Negated || s.Coprocess {
			return false
		}
		switch c := s.Cmd.(type) {
		case *syntax.CallExpr:
			out = append(out, s)
			return true
		case *syntax.BinaryCmd:
			return (c.Op == syntax.AndStmt || c.Op == syntax.OrStmt) && len(s.Redirs) == 0 && add(c.X) && add(c.Y)
		}
		return false
	}
	for _, s := range in {
		if !add(s) {
			return nil, false
		}
	}
	return out, true
}
