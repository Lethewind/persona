package larkgate

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// Rewrites that show the gate what a command runs where its splitter gives up (#8148): a program handed to an
// interpreter in a quoted here-document becomes the same program given inline, a subshell or group of one command
// becomes that command, and a command path assigned with ~ or $HOME resolves like an absolute one. They are for
// classification only; nothing is run.

// LarkInlineSyntax applies the first two rewrites to tree; true when it changed anything. stdinPrograms, when not
// nil, gets the text (as printed, trimmed) of each python program rewritten from a quoted here-document whose only
// expansions are plain quoted variables among the arguments after `-` (LarkStdinDataVars): only those words, and only
// in a segment with exactly that text, may vary for StaticSelfContainedSegment (#23867).
func LarkInlineSyntax(tree *syntax.File, gates []proto.CommandGate, stdinPrograms map[string]bool) bool {
	changed := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		stmt, ok := node.(*syntax.Stmt)
		if !ok {
			return true
		}
		if LarkInlineGroup(stmt, gates) {
			changed = true
		}
		if dataFrom, ok := LarkInlineStdinProgram(stmt); ok {
			changed = true
			if stdinPrograms != nil && LarkStdinDataVars(stmt, dataFrom) {
				var text bytes.Buffer
				if syntax.NewPrinter().Print(&text, stmt) == nil {
					stdinPrograms[strings.TrimSpace(text.String())] = true
				}
			}
		}
		return true
	})
	return changed
}

// LarkStdinDataVars: in a python program just rewritten from a quoted here-document, every word with a shell expansion
// is an argument after the program (index dataFrom on, what python reads as sys.argv) and one double-quoted string of
// literal text and plain variables (LarkQuotedPlainVars); and there is at least one.
func LarkStdinDataVars(stmt *syntax.Stmt, dataFrom int) bool {
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || dataFrom < 0 {
		return false
	}
	found := false
	for i, w := range call.Args {
		if !WordHasDynamicOrGlobOrBrace(w) {
			continue
		}
		if i < dataFrom || !LarkQuotedPlainVars(w) {
			return false
		}
		found = true
	}
	return found
}

// LarkQuotedPlainVars: a word that is one double-quoted string of literal text and plain variables ("$d/a.output",
// "${name}"). The shell makes it exactly one argument and expands nothing else in it: no command substitution
// ($(…), `…`), no arithmetic, no glob or brace expansion, no variable with an operator (${x:-y}, ${!x}, ${#x}, ${x/a/b},
// ${x[0]}, ${x:1}), no positional or special parameter ($1, $@, $*).
func LarkQuotedPlainVars(word *syntax.Word) bool {
	if word == nil || len(word.Parts) != 1 {
		return false
	}
	q, ok := word.Parts[0].(*syntax.DblQuoted)
	if !ok || q.Dollar {
		return false
	}
	for _, part := range q.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
		case *syntax.ParamExp:
			if p.Param == nil || !LarkShellName(p.Param.Value) || p.Excl || p.Length || p.Width || p.Index != nil ||
				p.Slice != nil || p.Repl != nil || p.Exp != nil || p.Names != 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// LarkShellName: a shell variable name (a letter or _, then letters, digits or _).
func LarkShellName(s string) bool {
	for i, c := range s {
		if c != '_' && !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return s != ""
}

// LarkInlineGroup turns `( cmd )` or `{ cmd; }` holding one statement into that statement. Only when the statement
// assigns nothing and runs nothing that changes the shell (cd, export, read…): then what runs, and what each word
// names, is the same in or out of the group. The group's own redirections and flags stay a group, and so does one
// that names lark-cli or a gate: their calls are read one by one only outside groups.
func LarkInlineGroup(stmt *syntax.Stmt, gates []proto.CommandGate) bool {
	var inner []*syntax.Stmt
	switch c := stmt.Cmd.(type) {
	case *syntax.Subshell:
		inner = c.Stmts
	case *syntax.Block:
		inner = c.Stmts
	default:
		return false
	}
	if len(inner) != 1 || len(stmt.Redirs) != 0 || stmt.Background || stmt.Coprocess {
		return false
	}
	only := inner[0]
	if only.Background || only.Coprocess || !LarkStatelessStmt(only) {
		return false
	}
	var text bytes.Buffer
	if syntax.NewPrinter().Print(&text, only) != nil || LarkCLIRe.MatchString(text.String()) || GateNamed(gates, text.String()) {
		return false
	}
	stmt.Cmd, stmt.Redirs = only.Cmd, only.Redirs
	stmt.Negated = stmt.Negated != only.Negated
	return true
}

// LarkStatelessStmt: simple commands, alone or in pipes and lists, that assign nothing and are not builtins that
// change the shell running them.
func LarkStatelessStmt(stmt *syntax.Stmt) bool {
	switch c := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		if len(c.Assigns) != 0 || len(c.Args) == 0 {
			return false
		}
		words := make([]string, len(c.Args))
		for i, w := range c.Args {
			words[i], _ = ExecutionWord(w)
		}
		rest, ok := UnwrapCommand(words)
		if !ok || len(rest) == 0 || LarkShellState[words[0]] || LarkShellState[rest[0]] {
			return false
		}
		return rest[0] != "printf" || !slices.Contains(rest, "-v") // printf -v assigns
	case *syntax.BinaryCmd:
		return LarkStatelessStmt(c.X) && LarkStatelessStmt(c.Y)
	}
	return false
}

// LarkShellState: builtins that change the shell they run in (its variables, directory, options, traps, functions).
var LarkShellState = map[string]bool{"cd": true, "pushd": true, "popd": true, "export": true, "unset": true, "set": true,
	"shopt": true, "declare": true, "typeset": true, "local": true, "readonly": true, "read": true, "mapfile": true,
	"readarray": true, "getopts": true, "alias": true, "unalias": true, "eval": true, "source": true,
	".": true, "trap": true, "exec": true, "hash": true, "enable": true, "umask": true, "let": true, "builtin": true,
	"command": true, "exit": true, "return": true, "shift": true, "ulimit": true, "wait": true, "fg": true, "bg": true}

// LarkInlineStdinProgram turns `[wrappers] python3 [flags] - [args…] <<'EOF' … EOF` (or `node -`) into
// `python3 [flags] -c '…' [args…]`: the program is all in the command either way. Only a here-document whose
// delimiter is quoted, so the shell expands nothing in it, and only when nothing else feeds the interpreter's input.
// dataFrom is the index in the rewritten arguments of python's first program argument (after the code; python reads
// no option after `-`), -1 for node and for a python program with no `-`.
func LarkInlineStdinProgram(stmt *syntax.Stmt) (dataFrom int, ok bool) {
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return -1, false
	}
	doc := -1
	for i, r := range stmt.Redirs {
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			if doc >= 0 || r.N != nil && r.N.Value != "0" {
				return -1, false
			}
			doc = i
		case syntax.RdrIn, syntax.RdrInOut, syntax.WordHdoc, syntax.DplIn:
			if r.N == nil || r.N.Value == "0" {
				return -1, false
			}
		}
	}
	if doc < 0 {
		return -1, false
	}
	body, ok := LarkQuotedHeredoc(stmt.Redirs[doc])
	if !ok {
		return -1, false
	}
	words := make([]string, len(call.Args))
	for i, w := range call.Args {
		var dynamic bool
		if words[i], dynamic = ExecutionWord(w); dynamic {
			words[i] = "$" // a program argument may be anything; the interpreter and its flags may not
		}
	}
	rest, parsed := UnwrapCommand(words)
	if !parsed || len(rest) == 0 {
		return -1, false
	}
	at := len(words) - len(rest) // the interpreter
	base := filepath.Base(rest[0])
	flag, flags := "-c", LarkPythonStdinFlags
	switch {
	case strings.HasPrefix(base, "python") && LarkInterpreter.MatchString(base):
	case base == "node" || base == "nodejs":
		flag, flags = "-e", LarkNodeStdinFlags
	default:
		return -1, false
	}
	i := 1
	for i < len(rest) && rest[i] != "-" && flags != nil && flags.MatchString(rest[i]) {
		i++
	}
	switch {
	case i < len(rest) && rest[i] == "-": // the program from input, then its arguments
	case i == len(rest): // no script named: the program from input
	default:
		return -1, false // a script file, a module, inline code already, or a flag read differently
	}
	code, err := syntax.NewParser().Parse(strings.NewReader("x "+LarkSingleQuote(body)), "")
	if err != nil || len(code.Stmts) != 1 {
		return -1, false
	}
	codeCall, ok := code.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(codeCall.Args) != 2 {
		return -1, false
	}
	args := append([]*syntax.Word{}, call.Args[:at+i]...)
	args = append(args, &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: flag}}}, codeCall.Args[1])
	dataFrom = -1
	if i < len(rest) {
		args = append(args, call.Args[at+i+1:]...)
		if flag == "-c" {
			dataFrom = at + i + 2
		}
	}
	call.Args = args
	stmt.Redirs = append(stmt.Redirs[:doc:doc], stmt.Redirs[doc+1:]...)
	return dataFrom, true
}

// LarkPythonStdinFlags: python options before `-` that take no value and change neither where the program comes
// from nor that it ends when its code does (-i would read more input).
var LarkPythonStdinFlags = lazyre.New(`^-[IEsSBuOqbdvP]+$`)

// LarkNodeStdinFlags: node options before `-` or a quoted here-document that take no value, suppress warnings only,
// and match the flags LarkInterpreterScripts already accepts for inline node invocations.
var LarkNodeStdinFlags = lazyre.New(`^--no-(?:warnings|deprecation)$`)

// LarkQuotedHeredoc is a here-document's text when its delimiter is quoted: the shell expands nothing in it.
func LarkQuotedHeredoc(r *syntax.Redirect) (string, bool) {
	if r.Word == nil || r.Hdoc == nil {
		return "", false
	}
	quoted := false
	for _, p := range r.Word.Parts {
		switch p := p.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			quoted = true
		case *syntax.Lit:
			quoted = quoted || strings.Contains(p.Value, "\\")
		default:
			return "", false
		}
	}
	if !quoted {
		return "", false
	}
	var b strings.Builder
	for _, p := range r.Hdoc.Parts {
		lit, ok := p.(*syntax.Lit)
		if !ok {
			return "", false
		}
		b.WriteString(lit.Value)
	}
	return b.String(), true
}

// LarkSingleQuote quotes s as one shell word that the gate's splitter reads back as s.
func LarkSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// LarkHomeWord is a literal path written from the shell's home (`~/…`, `$HOME/…`, `${HOME}/…`) with the home put in,
// for a command that does not set HOME itself; ok is false for anything else.
func LarkHomeWord(word *syntax.Word, cmd string) (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || strings.Contains(cmd, "HOME=") || len(word.Parts) == 0 {
		return "", false
	}
	parts, quoted := word.Parts, false
	if q, ok := parts[0].(*syntax.DblQuoted); ok && len(parts) == 1 {
		parts, quoted = q.Parts, true // "$HOME/…": no ~ expansion in quotes
	}
	var b strings.Builder
	for i, p := range parts {
		switch p := p.(type) {
		case *syntax.Lit:
			v := p.Value
			if i == 0 && !quoted && (v == "~" || strings.HasPrefix(v, "~/")) {
				v = home + v[1:]
			}
			if strings.ContainsAny(v, "\\~") {
				return "", false
			}
			b.WriteString(v)
		case *syntax.ParamExp:
			if i != 0 || p.Param == nil || p.Param.Value != "HOME" || p.Excl || p.Length || p.Width || p.Index != nil ||
				p.Slice != nil || p.Repl != nil || p.Exp != nil || p.Names != 0 {
				return "", false
			}
			b.WriteString(home)
		default:
			return "", false
		}
	}
	v := b.String()
	if v == home || !strings.HasPrefix(v, home+"/") {
		return "", false
	}
	return v, true
}

// InertPythonCode: inline Python (python -c, or a here-document program rewritten so) that can start no program,
// run no other code and reach no module that does: every import is one of LarkPythonPure, and outside its string
// literals and comments it names nothing that reaches a process, the interpreter's internals or dynamic lookup.
// Text such code holds, lark-cli and backticks included, is data (#8148).
func InertPythonCode(words []string) bool {
	if len(words) < 3 || !strings.HasPrefix(filepath.Base(words[0]), "python") || !LarkInterpreter.MatchString(filepath.Base(words[0])) {
		return false
	}
	code := ""
	for i := 1; i < len(words) && code == ""; i++ {
		switch w := words[i]; {
		case w == "-c" && i+1 < len(words):
			code = words[i+1]
			for _, a := range words[i+2:] {
				if strings.ContainsAny(a, "|<>&") {
					return false // as SelfContainedCode
				}
			}
		case !LarkPythonStdinFlags.MatchString(w):
			return false // a program file, stdin, a module, or an option read differently
		}
	}
	bare, ok := PythonWithoutStrings(code)
	if !ok {
		return false
	}
	bare, ok = PythonOnlySafeOSPath(bare)
	if code == "" || !ok || LarkCodeRuns.MatchString(bare) || LarkPythonReach.MatchString(bare) || LarkCLIRe.MatchString(bare) ||
		strings.Contains(bare, "*") && regexp.MustCompile(`\bimport\s+\*`).MatchString(bare) {
		return false
	}
	// Every function it calls by name is a builtin that runs nothing, or defined or imported (from LarkPythonPure) in
	// the code itself: a name from nowhere (`run([…])`) may stand for something that runs a program.
	known := map[string]bool{}
	for _, m := range LarkPythonDefined.FindAllStringSubmatch(bare, -1) {
		known[m[1]+m[2]] = true
	}
	for _, m := range LarkPythonFromImport.FindAllStringSubmatch(bare, -1) {
		for _, name := range strings.Split(strings.Trim(m[1], "() \t"), ",") {
			if f := strings.Fields(name); len(f) > 0 {
				known[f[len(f)-1]] = true // `x as y` names y
			}
		}
	}
	for _, m := range LarkPythonCall.FindAllStringSubmatch(bare, -1) {
		if !known[m[1]] && !LarkPythonBuiltins[m[1]] {
			return false
		}
	}
	for _, m := range LarkPythonImport.FindAllStringSubmatch(bare, -1) {
		mods := m[2]
		if m[3] == "from" {
			mods = m[4]
		}
		for _, mod := range strings.Split(mods, ",") {
			mod = strings.TrimSpace(mod)
			if f := strings.Fields(mod); len(f) > 0 {
				mod = f[0] // `import x as y`
			}
			top, _, _ := strings.Cut(mod, ".")
			if !LarkPythonPure[top] {
				return false
			}
		}
	}
	// Any other use of the word import (a bare `import`, an import inside a string we could not see) is not proof.
	return strings.Count(bare, "import") == len(LarkPythonImport.FindAllString(bare, -1))
}

var (
	// LarkPythonImport: `import a, b.c as d` (2) and `from a.b import c` (3).
	LarkPythonImport = lazyre.New(`(?m)(?:^|;)[ \t]*(?:(import)[ \t]+([\w., \t]+)|(from)[ \t]+([\w.]+)[ \t]+import\b)`)
	// LarkPythonReach: names that reach a process, other code or the interpreter's internals, as words of the code.
	LarkPythonReach = lazyre.New(`\b(?:os|posix|nt|modules|subprocess|system|popen\w*|spawn\w*|exec\w*|fork\w*|eval|` +
		`compile|getattr|setattr|delattr|attrgetter|itemgetter|methodcaller|vars|globals|locals|breakpoint|help|pty|ctypes|importlib|runpy|pickle|marshal|` +
		`Formatter|get_field|get_value|posix_spawn\w*|environ|putenv|unsetenv|get_type_hints|ForwardRef|_eval_type)\b|(?:^|[^\w])_+[A-Za-z]`)
	// LarkPythonCall: a call by bare name (not a method), and what code defines: `def f`, `class C`, `f = lambda`.
	LarkPythonCall       = lazyre.New(`(?:^|[^.\w])([A-Za-z_]\w*)\s*\(`)
	LarkPythonDefined    = lazyre.New(`(?m)(?:^|;)[ \t]*(?:(?:def|class)[ \t]+(\w+)|(\w+)[ \t]*=[ \t]*lambda\b)`)
	LarkPythonFromImport = lazyre.New(`(?m)(?:^|;)[ \t]*from[ \t]+[\w.]+[ \t]+import[ \t]+(\([^)]*\)|[^;\n]+)`)
	// LarkPythonBuiltins: keywords that take parentheses and builtins that start nothing, run no code and load none.
	LarkPythonBuiltins = map[string]bool{"if": true, "elif": true, "while": true, "for": true, "in": true, "not": true,
		"and": true, "or": true, "return": true, "yield": true, "assert": true, "del": true, "with": true, "as": true,
		"is": true, "lambda": true, "else": true, "print": true, "open": true, "len": true, "range": true, "sorted": true,
		"reversed": true, "enumerate": true, "zip": true, "map": true, "filter": true, "min": true, "max": true,
		"sum": true, "any": true, "all": true, "abs": true, "round": true, "divmod": true, "pow": true, "str": true,
		"int": true, "float": true, "bool": true, "bytes": true, "bytearray": true, "list": true, "dict": true,
		"set": true, "frozenset": true, "tuple": true, "repr": true, "format": true, "chr": true, "ord": true,
		"hex": true, "oct": true, "bin": true, "isinstance": true, "issubclass": true, "hasattr": true, "iter": true,
		"next": true, "hash": true, "id": true, "slice": true, "type": true, "super": true, "object": true,
		"Exception": true, "ValueError": true, "KeyError": true, "TypeError": true, "RuntimeError": true,
		"SystemExit": true, "AssertionError": true, "IndexError": true, "OSError": true, "StopIteration": true}
	// LarkPythonPure: standard modules that start no program and load no code by name.
	LarkPythonPure = map[string]bool{"__future__": true, "json": true, "re": true, "sys": true, "time": true,
		"datetime": true, "collections": true, "itertools": true, "functools": true, "math": true, "statistics": true,
		"textwrap": true, "unicodedata": true, "difflib": true, "pathlib": true, "csv": true,
		"hashlib": true, "base64": true, "glob": true, "fnmatch": true, "operator": true, "dataclasses": true,
		"enum": true, "heapq": true, "bisect": true, "copy": true, "pprint": true, "decimal": true,
		"fractions": true, "random": true, "html": true, "io": true, "struct": true, "calendar": true}
)

var (
	PythonOSWord     = lazyre.New(`\bos\b`)
	PythonOSPathCall = lazyre.New(`^os\.path\.(?:join|exists|isfile|isdir|basename|dirname|splitext|abspath|normpath)[ \t]*\(`)
)

// PythonOnlySafeOSPath proves that every os identifier is either a plain import os entry or a direct call to one
// closed set of read-only os.path functions. It then substitutes sys solely for the existing analysis: sys is already
// in the pure-import set, while path and the allowed method names are not process capabilities. Aliases, from-imports,
// dynamic attributes/subscripts and every other os use are rejected before any replacement occurs.
func PythonOnlySafeOSPath(bare string) (string, bool) {
	words := PythonOSWord.FindAllStringIndex(bare, -1)
	if len(words) == 0 {
		return bare, true
	}
	imports := LarkPythonImport.FindAllStringSubmatchIndex(bare, -1)
	for _, m := range imports {
		statement := bare[m[0]:m[1]]
		if !PythonOSWord.MatchString(statement) {
			continue
		}
		if m[6] >= 0 { // from os import ..., or from another module import os
			return "", false
		}
		end := m[1]
		for end < len(bare) && (bare[end] == ' ' || bare[end] == '\t') {
			end++
		}
		if end < len(bare) && bare[end] != '\n' && bare[end] != ';' {
			return "", false // the import regex must cover the whole statement, not a safe-looking prefix
		}
		for _, entry := range strings.Split(bare[m[4]:m[5]], ",") {
			fields := strings.Fields(entry)
			if len(fields) == 0 {
				continue
			}
			for i := 0; i+1 < len(fields); i++ {
				if fields[i] == "as" && fields[i+1] == "os" {
					return "", false
				}
			}
			top, _, _ := strings.Cut(fields[0], ".")
			if top == "os" && (len(fields) != 1 || fields[0] != "os") {
				return "", false
			}
		}
	}
	var b strings.Builder
	last := 0
	for _, word := range words {
		at := word[0]
		allowed := PythonOSPathCall.MatchString(bare[at:])
		if !allowed {
			for _, m := range imports {
				if at >= m[0] && at < m[1] {
					allowed = true
					break
				}
			}
		}
		if !allowed {
			return "", false
		}
		b.WriteString(bare[last:at])
		b.WriteString("sys")
		last = word[1]
	}
	b.WriteString(bare[last:])
	return b.String(), true
}

// PythonFStringWithoutText empties the literal portions of one complete f-string while retaining expressions whose
// code the safety checks must still read. Malformed or unsupported input is returned unchanged. The scanner used by
// PythonWithoutStrings additionally rejects the whole analysis instead of risking a quote-boundary misread.
func PythonFStringWithoutText(src string) string {
	if len(src) < 2 {
		return src
	}
	quote := src[:1]
	if strings.HasPrefix(src, strings.Repeat(quote, 3)) {
		quote = strings.Repeat(quote, 3)
	}
	if len(src) < 2*len(quote) || !strings.HasSuffix(src, quote) {
		return src
	}
	bare, next, ok := ScanPythonFString(src, 0)
	if !ok || next != len(src) {
		return src
	}
	return bare
}

// ScanPythonFString scans one f-string starting at its opening quote. Literal text is discarded, simple expressions
// are retained, and the returned index is immediately after the closing quote. It never evaluates Python.
func ScanPythonFString(code string, start int) (string, int, bool) {
	if start >= len(code) || code[start] != '\'' && code[start] != '"' {
		return "", 0, false
	}
	quote := code[start : start+1]
	if strings.HasPrefix(code[start:], strings.Repeat(quote, 3)) {
		quote = strings.Repeat(quote, 3)
	}
	if len(code)-start < 2*len(quote) {
		return "", 0, false
	}
	var b strings.Builder
	b.WriteString(`""`)
	for i := start + len(quote); i < len(code); {
		if strings.HasPrefix(code[i:], quote) {
			return b.String(), i + len(quote), true
		}
		switch code[i] {
		case '\\':
			if i+1 >= len(code) {
				return "", 0, false
			}
			if code[i+1] == '{' || code[i+1] == '}' {
				return "", 0, false // backslash never escapes a replacement-field brace in Python
			}
			i += 2 // a backslash quotes the following byte for string-boundary purposes, including in raw strings
		case '\n', '\r':
			if len(quote) == 1 {
				return "", 0, false
			}
			i++
		case '{':
			if i+1 < len(code) && code[i+1] == '{' {
				i += 2 // an escaped literal brace
				continue
			}
			expression, end, ok := ScanPythonFStringExpression(code, i+1, quote[0])
			if !ok {
				return "", 0, false
			}
			b.WriteByte(' ')
			b.WriteString(expression)
			b.WriteByte(' ')
			i = end + 1
		case '}':
			if i+1 < len(code) && code[i+1] == '}' {
				i += 2 // an escaped literal brace
				continue
			}
			return "", 0, false
		default:
			i++
		}
	}
	return "", 0, false
}

// PythonSimpleFStringExpression validates the closed token subset shared by legacy and extended replacement fields.
// Newlines and carriage returns cannot inject line-oriented definitions/imports, := cannot rebind a variable, and a
// colon is accepted only inside a slice. Quotes have already become numeric data placeholders by the time this runs.
func PythonSimpleFStringExpression(expression string) bool {
	if strings.TrimSpace(expression) == "" {
		return false
	}
	parentheses, brackets := 0, 0
	for i := 0; i < len(expression); i++ {
		c := expression[i]
		if c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			continue
		}
		switch c {
		case '(', '[', '.', ',', ' ', '\t', '+', '-', '*', '/', '%', '<', '>', '=', '|', '&', '^', '~', '@':
			if c == '(' {
				parentheses++
			}
			if c == '[' {
				brackets++
			}
		case ')', ']':
			if c == ')' {
				parentheses--
				if parentheses < 0 {
					return false
				}
			} else {
				brackets--
				if brackets < 0 {
					return false
				}
			}
		case ':':
			if i+1 < len(expression) && expression[i+1] == '=' || brackets == 0 {
				return false
			}
		default:
			return false
		}
	}
	return parentheses == 0 && brackets == 0
}

// ScanPythonFStringExpression scans up to one replacement field's closing brace. Different-quote string literals are
// reduced to 0; same-quote nesting is rejected rather than risking PEP 701 boundary confusion. A conversion is accepted
// only at the end of this extended, string-containing subset. Format specifications, nested fields, comments,
// backslashes, non-ASCII identifiers and unbalanced delimiters all fail closed.
func ScanPythonFStringExpression(code string, start int, outerQuote byte) (string, int, bool) {
	var b strings.Builder
	parentheses, brackets := 0, 0
	hasQuote := false
	for i := start; i < len(code); {
		c := code[i]
		if c == '}' && parentheses == 0 && brackets == 0 {
			expression := b.String()
			if !PythonSimpleFStringExpression(expression) {
				return "", 0, false
			}
			return expression, i, true
		}
		if c >= 0x80 {
			return "", 0, false
		}
		switch c {
		case '\n', '\r', '\\', '#', '{', '}':
			return "", 0, false
		case '(':
			parentheses++
			b.WriteByte(c)
			i++
		case ')':
			parentheses--
			if parentheses < 0 {
				return "", 0, false
			}
			b.WriteByte(c)
			i++
		case '[':
			brackets++
			b.WriteByte(c)
			i++
		case ']':
			brackets--
			if brackets < 0 {
				return "", 0, false
			}
			b.WriteByte(c)
			i++
		case '\'', '"':
			if strings.HasPrefix(code[i:], strings.Repeat(string(c), 3)) {
				return "", 0, false // triple-quoted strings have different delimiter parity; this subset does not need them
			}
			if c == outerQuote {
				return "", 0, false
			}
			hasQuote = true
			b.WriteByte('0')
			i++
			closed := false
			for i < len(code) {
				d := code[i]
				if d == c {
					closed = true
					i++
					break
				}
				if d == '\\' || d == '\n' || d == '\r' || d == '{' || d == '}' {
					return "", 0, false
				}
				i++
			}
			if !closed {
				return "", 0, false
			}
		case '!':
			if !hasQuote || parentheses != 0 || brackets != 0 || i+1 >= len(code) || code[i+1] != 'r' && code[i+1] != 's' {
				return "", 0, false
			}
			j := i + 2
			for j < len(code) && (code[j] == ' ' || code[j] == '\t') {
				j++
			}
			if j >= len(code) || code[j] != '}' {
				return "", 0, false
			}
			expression := b.String()
			if !PythonSimpleFStringExpression(expression) {
				return "", 0, false
			}
			return expression, j, true
		default:
			b.WriteByte(c)
			i++
		}
	}
	return "", 0, false
}

// PythonWithoutStrings is Python code with string literals and comments removed. Supported f-string expressions stay
// visible with their own string data reduced to placeholders. Ambiguous interpolation, PEP 750 templates and non-ASCII
// source identifiers return false: hiding them would be less safe than declining the whole inline-Python exemption.
func PythonWithoutStrings(code string) (string, bool) {
	code = strings.ReplaceAll(code, "\r\n", "\n")
	if strings.ContainsRune(code, '\r') {
		return "", false // a bare CR is a Python line boundary; never let it hide a suffix in a comment or literal
	}
	var b strings.Builder
	for i := 0; i < len(code); {
		c := code[i]
		switch {
		case c == '#':
			for i < len(code) && code[i] != '\n' && code[i] != '\r' {
				i++
			}
		case c == '\\' || c == '\f' || c == '\v':
			return "", false // outside strings/comments, backslash continuations and control whitespace stay ambiguous
		case c >= 0x80:
			return "", false
		case c == '\'' || c == '"':
			j := i - 1
			for j >= 0 && strings.IndexByte("rRbBuUfFtT", code[j]) >= 0 {
				j--
			}
			prefix := code[j+1 : i]
			if j >= 0 && (code[j] == '_' || code[j] >= '0' && code[j] <= '9' || code[j] >= 'a' && code[j] <= 'z' || code[j] >= 'A' && code[j] <= 'Z') {
				prefix = "" // the letters end a name, not a prefix
			}
			if strings.ContainsAny(prefix, "tT") {
				return "", false
			}
			if strings.ContainsAny(prefix, "fF") {
				bare, next, ok := ScanPythonFString(code, i)
				if !ok {
					return "", false
				}
				b.WriteString(bare)
				i = next
				continue
			}
			quote := code[i : i+1]
			if strings.HasPrefix(code[i:], strings.Repeat(quote, 3)) {
				quote = strings.Repeat(quote, 3)
			}
			end := i + len(quote)
			for {
				if end >= len(code) {
					return "", false
				}
				if code[end] == '\\' {
					end += 2
					continue
				}
				if strings.HasPrefix(code[end:], quote) {
					break
				}
				if len(quote) == 1 && (code[end] == '\n' || code[end] == '\r') {
					return "", false
				}
				end++
			}
			b.WriteString(`""`)
			i = end + len(quote)
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), true
}

// pythonMaskStrings strips comments and replaces string literals using the same lexical rules as PythonWithoutStrings,
// returning a map of placeholder tokens ("$S0$", ...) for plain single-line unprefixed literals without escape sequences.
// Unmasked code has no comments, no string bodies, and no raw '$' characters, so downstream lexical checks cannot be
// spoofed by comments or string contents.
func pythonMaskStrings(code string) (string, map[string]string, bool) {
	code = strings.ReplaceAll(code, "\r\n", "\n")
	if strings.ContainsRune(code, '\r') {
		return "", nil, false
	}
	literals := map[string]string{}
	var b strings.Builder
	for i := 0; i < len(code); {
		c := code[i]
		switch {
		case c == '#':
			for i < len(code) && code[i] != '\n' && code[i] != '\r' {
				i++
			}
		case c == '\\' || c == '\f' || c == '\v' || c == '$':
			return "", nil, false
		case c >= 0x80:
			return "", nil, false
		case c == '\'' || c == '"':
			j := i - 1
			for j >= 0 && strings.IndexByte("rRbBuUfFtT", code[j]) >= 0 {
				j--
			}
			prefix := code[j+1 : i]
			if j >= 0 && (code[j] == '_' || code[j] >= '0' && code[j] <= '9' || code[j] >= 'a' && code[j] <= 'z' || code[j] >= 'A' && code[j] <= 'Z') {
				prefix = ""
			}
			if strings.ContainsAny(prefix, "tT") {
				return "", nil, false
			}
			if strings.ContainsAny(prefix, "fF") {
				bare, next, ok := ScanPythonFString(code, i)
				if !ok {
					return "", nil, false
				}
				b.WriteString(bare)
				i = next
				continue
			}
			quote := code[i : i+1]
			if strings.HasPrefix(code[i:], strings.Repeat(quote, 3)) {
				quote = strings.Repeat(quote, 3)
			}
			end := i + len(quote)
			hasEscape := false
			for {
				if end >= len(code) {
					return "", nil, false
				}
				if code[end] == '\\' {
					hasEscape = true
					end += 2
					continue
				}
				if strings.HasPrefix(code[end:], quote) {
					break
				}
				if len(quote) == 1 && (code[end] == '\n' || code[end] == '\r') {
					return "", nil, false
				}
				end++
			}
			if prefix == "" && len(quote) == 1 && !hasEscape {
				tok := "$S" + strconv.Itoa(len(literals)) + "$"
				literals[tok] = code[i+1 : end]
				b.WriteString(tok)
			} else {
				b.WriteString(`""`)
			}
			i = end + len(quote)
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), literals, true
}

// splitPythonStatements splits masked Python code into logical statements at top-level newlines and semicolons,
// joining lines inside parentheses/brackets/braces and failing closed on unbalanced delimiters.
func splitPythonStatements(masked string) ([]string, bool) {
	var stmts []string
	var cur strings.Builder
	depth := 0
	flush := func() {
		if cur.Len() > 0 {
			stmts = append(stmts, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(masked); i++ {
		c := masked[i]
		switch c {
		case '(', '[', '{':
			depth++
			cur.WriteByte(c)
		case ')', ']', '}':
			depth--
			if depth < 0 {
				return nil, false
			}
			cur.WriteByte(c)
		case '\n':
			if depth == 0 {
				flush()
			} else {
				cur.WriteByte(' ')
			}
		case ';':
			if depth == 0 {
				flush()
			} else {
				return nil, false
			}
		default:
			cur.WriteByte(c)
		}
	}
	if depth != 0 {
		return nil, false
	}
	flush()
	return stmts, true
}

// pythonLiteralVarValues returns the literal string values assigned to name when every binding of name in masked
// is a standalone simple literal assignment ("name = $Sk$"), rejecting any unpacking, annotated, chained, walrus,
// definition, parameter, loop-target, or alias rebinding/shadowing.
func pythonLiteralVarValues(masked string, literals map[string]string, name string) ([]string, bool) {
	stmts, ok := splitPythonStatements(masked)
	if !ok {
		return nil, false
	}
	wordRe := regexp.MustCompile(`\b` + name + `\b`)
	simpleAssignRe := regexp.MustCompile(`^[ \t]*` + name + `[ \t]*=[ \t]*(\$S[0-9]+\$)[ \t]*$`)
	walrusRe := regexp.MustCompile(`\b` + name + `\b[ \t]*:=`)
	defNameRe := regexp.MustCompile(`\b(?:def|class)[ \t]+` + name + `\b`)
	defKwRe := regexp.MustCompile(`\bdef[ \t]+\w+`)
	classKwRe := regexp.MustCompile(`\bclass[ \t]+\w+`)
	lambdaRe := regexp.MustCompile(`\blambda\b`)
	forRe := regexp.MustCompile(`\bfor\b`)
	asRe := regexp.MustCompile(`\bas\b`)
	bindStmtRe := regexp.MustCompile(`\b(?:case|del|import|from|global|nonlocal)\b`)

	var names []string
	for _, stmt := range stmts {
		if !wordRe.MatchString(stmt) {
			continue
		}
		if m := simpleAssignRe.FindStringSubmatch(stmt); m != nil {
			val, exists := literals[m[1]]
			if !exists {
				return nil, false
			}
			names = append(names, val)
			continue
		}
		if walrusRe.MatchString(stmt) || bindStmtRe.MatchString(stmt) || defNameRe.MatchString(stmt) {
			return nil, false
		}
		// Reject any depth-0 assignment (plain, unpacking, annotated, augmented, chained) whose LHS names the variable.
		depth := 0
		segStart := 0
		for i := 0; i < len(stmt); i++ {
			switch stmt[i] {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				depth--
			case '=':
				if depth != 0 {
					continue
				}
				prev := byte(0)
				if i > 0 {
					prev = stmt[i-1]
				}
				next := byte(0)
				if i+1 < len(stmt) {
					next = stmt[i+1]
				}
				if next == '=' || prev == '=' || prev == '!' || prev == '<' || prev == '>' || prev == ':' {
					continue
				}
				if wordRe.MatchString(stmt[segStart:i]) {
					return nil, false
				}
				segStart = i + 1
			}
		}
		// Reject def parameter and Python 3.12+ generic type-parameter shadowing:
		// def fn(... name ...):, async def fn(... name ...):, def fn[T, ...](... name ...):
		for _, loc := range defKwRe.FindAllStringIndex(stmt, -1) {
			pos := loc[1]
			for pos < len(stmt) && (stmt[pos] == ' ' || stmt[pos] == '\t') {
				pos++
			}
			if pos < len(stmt) && stmt[pos] == '[' {
				end, balanced := scanPythonBalanced(stmt, pos, '[', ']')
				if !balanced || wordRe.MatchString(stmt[pos+1:end-1]) {
					return nil, false
				}
				pos = end
				for pos < len(stmt) && (stmt[pos] == ' ' || stmt[pos] == '\t') {
					pos++
				}
			}
			if pos >= len(stmt) || stmt[pos] != '(' {
				return nil, false
			}
			end, balanced := scanPythonBalanced(stmt, pos, '(', ')')
			if !balanced || wordRe.MatchString(stmt[pos+1:end-1]) {
				return nil, false
			}
		}
		// Reject Python 3.12+ generic class type-parameter shadowing: class C[name]:
		for _, loc := range classKwRe.FindAllStringIndex(stmt, -1) {
			pos := loc[1]
			for pos < len(stmt) && (stmt[pos] == ' ' || stmt[pos] == '\t') {
				pos++
			}
			if pos < len(stmt) && stmt[pos] == '[' {
				end, balanced := scanPythonBalanced(stmt, pos, '[', ']')
				if !balanced || wordRe.MatchString(stmt[pos+1:end-1]) {
					return nil, false
				}
			}
		}
		// Reject lambda parameter shadowing: lambda ... name ...:
		for _, loc := range lambdaRe.FindAllStringIndex(stmt, -1) {
			d := 0
			end := loc[1]
			for end < len(stmt) {
				if stmt[end] == '(' || stmt[end] == '[' || stmt[end] == '{' {
					d++
				} else if stmt[end] == ')' || stmt[end] == ']' || stmt[end] == '}' {
					d--
				} else if stmt[end] == ':' && d == 0 {
					break
				}
				end++
			}
			if wordRe.MatchString(stmt[loc[1]:end]) {
				return nil, false
			}
		}
		// Reject for-loop / comprehension target binding (including tuple/list unpacking like `for (p,) in ...`).
		for _, loc := range forRe.FindAllStringIndex(stmt, -1) {
			d := 0
			end := loc[1]
			foundIn := false
			for end < len(stmt) {
				if stmt[end] == '(' || stmt[end] == '[' || stmt[end] == '{' {
					d++
				} else if stmt[end] == ')' || stmt[end] == ']' || stmt[end] == '}' {
					if d == 0 {
						break
					}
					d--
				} else if d == 0 && strings.HasPrefix(stmt[end:], "in") {
					beforeOK := end == loc[1] || !isPythonIdentChar(stmt[end-1])
					afterOK := end+2 >= len(stmt) || !isPythonIdentChar(stmt[end+2])
					if beforeOK && afterOK {
						foundIn = true
						break
					}
				}
				end++
			}
			if !foundIn || wordRe.MatchString(stmt[loc[1]:end]) {
				return nil, false
			}
		}
		// Reject `as` target binding (`with ... as (p,):`, `except E as p:`, `import x as p`).
		for _, loc := range asRe.FindAllStringIndex(stmt, -1) {
			d := 0
			end := loc[1]
			for end < len(stmt) {
				if stmt[end] == '(' || stmt[end] == '[' || stmt[end] == '{' {
					d++
				} else if stmt[end] == ')' || stmt[end] == ']' || stmt[end] == '}' {
					if d == 0 {
						break
					}
					d--
				} else if d == 0 && (stmt[end] == ':' || stmt[end] == ',') {
					break
				}
				end++
			}
			if wordRe.MatchString(stmt[loc[1]:end]) {
				return nil, false
			}
		}
	}
	if len(names) == 0 {
		return nil, false
	}
	return names, true
}

func scanPythonBalanced(s string, openIdx int, openCh, closeCh byte) (int, bool) {
	if openIdx < 0 || openIdx >= len(s) || s[openIdx] != openCh {
		return 0, false
	}
	depth := 1
	for i := openIdx + 1; i < len(s); i++ {
		switch s[i] {
		case openCh:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

func isPythonIdentChar(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// PythonWrites lists the notes inert Python code (InertPythonCode) may write: every file it opens is a note
// (LarkNoteFile) named by a literal, or by a name assigned only literals. false when it may write anything else.
func PythonWrites(words []string) ([]string, bool) {
	code := ""
	for i, w := range words {
		if w == "-c" && i+1 < len(words) {
			code = words[i+1]
			break
		}
	}
	masked, literals, ok := pythonMaskStrings(code)
	if !ok || LarkPythonFileAPI.MatchString(masked) {
		return nil, false
	}
	calls := larkPythonMaskedOpen.FindAllStringSubmatch(masked, -1)
	if len(calls) != strings.Count(masked, "open") {
		return nil, false // an open( the pattern does not read, or open named otherwise
	}
	var files []string
	for _, c := range calls {
		var names []string
		if c[1] != "" {
			var resolved bool
			names, resolved = pythonLiteralVarValues(masked, literals, c[1])
			if !resolved {
				return nil, false
			}
		} else {
			lit, exists := literals[c[2]]
			if !exists {
				return nil, false
			}
			names = []string{lit}
		}
		for _, n := range names {
			if !LarkNoteFile.MatchString(n) {
				return nil, false
			}
			files = append(files, n)
		}
	}
	return files, true
}

// InertPythonReadOnlyCode is the stronger contract needed for shell-binding propagation: the code must be inert and
// must not open files or use file APIs at all. Reading pipeline input and formatting it is fine; creating a later script
// or any other file is not. PythonWrites rejects unreadable open calls and every known file API; a nonempty result means
// an open call was present even when its mode was read-only.
func InertPythonReadOnlyCode(words []string) bool {
	if !InertPythonCode(words) {
		return false
	}
	files, ok := PythonWrites(words)
	return ok && len(files) == 0
}

var (
	// LarkPythonOpen: open(NAME, …), open('literal', …) or open("literal", …).
	LarkPythonOpen = lazyre.New(`(?:^|[^.\w])open\s*\(\s*(?:([A-Za-z_]\w*)|'([^'"\\\n]*)'|"([^'"\\\n]*)")\s*[,)]`)
	// larkPythonMaskedOpen matches open(NAME, ...) or open($Sk$, ...) on comment/string-masked Python code.
	larkPythonMaskedOpen = lazyre.New(`(?:^|[^.\w])open\s*\(\s*(?:([A-Za-z_]\w*)|(\$S[0-9]+\$))\s*[,)]`)
	// LarkPythonFileAPI: other ways inert code could write a file.
	LarkPythonFileAPI = lazyre.New(`\b(?:pathlib|Path|io|write_text|write_bytes|touch|rename|symlink\w*|\w*link\w*|mkdir|makedirs)\b`)
)

// LarkArithmetic: a substitution the splitter read as `$(…)` (nested, without the outer parentheses) that the shell
// reads as arithmetic, `$((…))`; inner are the commands of the substitutions inside it.
func LarkArithmetic(nested string) (inner []string, ok bool) {
	if !strings.HasPrefix(nested, "(") || !strings.HasSuffix(nested, ")") {
		return nil, false
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader("x=$("+nested+")"), "")
	if err != nil || len(tree.Stmts) != 1 {
		return nil, false
	}
	call, isCall := tree.Stmts[0].Cmd.(*syntax.CallExpr)
	if !isCall || len(call.Args) != 0 || len(call.Assigns) != 1 || call.Assigns[0].Value == nil {
		return nil, false
	}
	parts := call.Assigns[0].Value.Parts
	if len(parts) != 1 {
		return nil, false
	}
	arith, isArith := parts[0].(*syntax.ArithmExp)
	if !isArith {
		return nil, false
	}
	failed := false
	syntax.Walk(arith, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.CmdSubst:
			var out bytes.Buffer
			if syntax.NewPrinter().Print(&out, &syntax.File{Stmts: n.Stmts}) != nil {
				failed = true
			}
			inner = append(inner, out.String())
			return false
		case *syntax.ProcSubst:
			failed = true
		}
		return true
	})
	return inner, !failed
}
