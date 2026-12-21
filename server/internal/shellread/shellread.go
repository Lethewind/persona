// Package shellread proves that a shell command line only reads. Every simple command in its lists and pipelines
// (`|`, `;`, `&&`, `||`, newlines) must be a known inspection command with read-only arguments, and nothing in the line
// may substitute, evaluate, assign, write a file or run in the background. It parses with a full shell grammar
// (mvdan.cc/sh) and fails closed on anything it cannot read. The manager stamps the result on an Agent's permission
// card (proto.Interaction.ReadOnlyCommand) so every client titles the card as an inspection and allows it in one step;
// a command it cannot prove stays on the card's ordinary review path (docs/protocol/protocol.md, "Read-only commands").
//
//persona:layer library
package shellread

import (
	"bytes"
	"encoding/json"
	"path"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// maxCommandBytes bounds what is parsed: a longer line is left for review.
const maxCommandBytes = 16 << 10

// Command reports whether every simple command in line is a read-only inspection. Input redirection, `2>&1` and
// output sent to /dev/null are allowed; globs and `~` are allowed where their expansion cannot become an option.
func Command(line string) bool {
	if strings.TrimSpace(line) == "" || len(line) > maxCommandBytes || strings.ContainsRune(line, 0) {
		return false
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(line), "")
	if err != nil || len(file.Stmts) == 0 {
		return false
	}
	for _, st := range file.Stmts {
		if !stmtReads(st) {
			return false
		}
	}
	return true
}

// ToolInput reports whether a shell tool's input runs only read-only commands. The command is `command` or `cmd`
// (never both): a command line, an argv run without a shell, or an argv `sh|bash|zsh -c|-lc <line>`. An input that
// replaces the environment or the shell is never proven.
func ToolInput(raw json.RawMessage) bool {
	command, ok := InputCommand(raw, true)
	if !ok {
		return false
	}
	var line string
	if json.Unmarshal(command, &line) == nil {
		return Command(line)
	}
	var argv []string
	if json.Unmarshal(command, &argv) != nil || len(argv) == 0 {
		return false
	}
	if len(argv) == 3 && (argv[1] == "-c" || argv[1] == "-lc") {
		switch path.Base(argv[0]) {
		case "sh", "bash", "zsh":
			return Command(argv[2])
		}
	}
	// No shell reads these words: nothing in them expands.
	return programReads(argv[0], argv[1:])
}

func stmtReads(st *syntax.Stmt) bool {
	if st == nil || st.Background || st.Coprocess {
		return false
	}
	for _, r := range st.Redirs {
		if !redirectReads(r) {
			return false
		}
	}
	switch cmd := st.Cmd.(type) {
	case *syntax.ForClause:
		_, ok := fixedLoop(st, nil)
		return ok
	case *syntax.CallExpr:
		return callReads(cmd)
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.AndStmt, syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
			return stmtReads(cmd.X) && stmtReads(cmd.Y)
		}
	}
	// Subshells, groups, functions, loops, conditionals, declarations and a statement of redirections alone.
	return false
}

// redirectReads allows reading a file, duplicating or closing a descriptor, and discarding output.
func redirectReads(r *syntax.Redirect) bool {
	if r.N != nil && !digits(r.N.Value) {
		return false // {varname}> assigns a variable
	}
	target, pattern, ok := literal(r.Word)
	if !ok || pattern != noPattern {
		return false
	}
	switch r.Op {
	case syntax.RdrIn:
		// Bash opens a network connection for these names.
		return !strings.HasPrefix(target, "/dev/tcp/") && !strings.HasPrefix(target, "/dev/udp/")
	case syntax.DplIn, syntax.DplOut:
		return target == "-" || digits(target) // `>&file` would write the file
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		return target == "/dev/null"
	}
	// <> opens for writing; here-documents and here-strings carry their own expansions.
	return false
}

// readOnlyEnv are the assignments allowed before a command: they choose a locale or a time zone, never a program,
// a library or a search path.
var readOnlyEnv = map[string]bool{
	"LANG": true, "LANGUAGE": true, "LC_ALL": true, "LC_COLLATE": true, "LC_CTYPE": true, "LC_MESSAGES": true,
	"LC_NUMERIC": true, "LC_TIME": true, "TZ": true,
}

func callReads(call *syntax.CallExpr) bool {
	if len(call.Args) == 0 {
		return false // a bare assignment changes what later commands run
	}
	for _, a := range call.Assigns {
		if a.Append || a.Naked || a.Index != nil || a.Array != nil || a.Name == nil || !readOnlyEnv[a.Name.Value] {
			return false
		}
		if a.Value != nil {
			if _, pattern, ok := literal(a.Value); !ok || pattern != noPattern {
				return false
			}
		}
	}
	words := make([]string, 0, len(call.Args))
	for i, w := range call.Args {
		value, pattern, ok := literal(w)
		if !ok {
			return false
		}
		// A pattern may expand to any name it matches. Only one that starts with a fixed character other than `-`
		// can never expand to an option (`~/dir/*` yes; `*`, `*.txt` and `-*` no), and the program is never one.
		if pattern != noPattern && (i == 0 || pattern == leadingPattern || strings.HasPrefix(value, "-")) {
			return false
		}
		words = append(words, value)
	}
	return programReads(words[0], words[1:])
}

// Where a word has an unquoted pattern character (`*`, `?`, `[`, and zsh's `^`, `#`, `~`): none, first, or later.
const (
	noPattern = iota
	leadingPattern
	innerPattern
)

// literal is w after quote removal and where it has an unquoted pattern character. It fails on anything the shell
// would expand or evaluate: parameters, command and process substitution, arithmetic, extended globs, brace expansion
// (unquoted `{` or `}`), and ANSI-C or locale quoting.
func literal(w *syntax.Word) (string, int, bool) { return wordLiteral(w, true) }

func wordLiteral(w *syntax.Word, allowHome bool) (value string, pattern int, ok bool) {
	if w == nil {
		return "", noPattern, false
	}
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			raw := p.Value
			for i := 0; i < len(raw); i++ {
				c := raw[i]
				switch c {
				case '\\':
					if i+1 < len(raw) {
						i++
						if raw[i] != '\n' { // a line continuation joins the word
							b.WriteByte(raw[i])
						}
					}
					continue
				case '*', '?', '[', '^', '#', '~':
					// zsh's EXTENDED_GLOB reads `^`, `#` and a `~` after the start as patterns too. A leading `~` is the
					// home directory and expands to an absolute path.
					switch {
					case c == '~' && b.Len() == 0:
						if !allowHome {
							return "", noPattern, false
						}
					case b.Len() == 0:
						pattern = leadingPattern
					case pattern == noPattern:
						pattern = innerPattern
					}
				case '{', '}':
					return "", noPattern, false
				}
				b.WriteByte(c)
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", noPattern, false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", noPattern, false
			}
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return "", noPattern, false
				}
				b.WriteString(doubleQuotedLit(lit.Value))
			}
		default:
			return "", noPattern, false
		}
	}
	return b.String(), pattern, true
}

// doubleQuotedLit removes the escapes a double-quoted string honors: `\$`, "\`", `\"`, `\\` and a line continuation.
func doubleQuotedLit(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) && strings.IndexByte("$`\"\\\n", raw[i+1]) >= 0 {
			i++
			if raw[i] != '\n' {
				b.WriteByte(raw[i])
			}
			continue
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// InputCommand rejects ambiguous objects before either the card label or the
// permission policy interprets the command. Only the label accepts cmd aliases.
func InputCommand(raw json.RawMessage, allowCmd bool) (json.RawMessage, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	var command json.RawMessage
	for d.More() {
		k, err := d.Token()
		name, ok := k.(string)
		if err != nil || !ok {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		switch strings.ToLower(name) {
		case "env", "shell":
			return nil, false
		case "command", "cmd":
			if command != nil || name != "command" && (!allowCmd || name != "cmd") {
				return nil, false
			}
			command = value
		}
	}
	return command, command != nil
}

// Static requires literal arguments throughout the complete command list.
func Static(line string) bool { _, ok := SplitStatic(line); return ok }

func SplitStatic(line string) ([][]string, bool) { return SplitPipeline(line, StreamFilter) }

// SingleCommandName identifies a literal, bare command in an otherwise denied
// invocation. It leaves compound or unparseable syntax unattributed.
func SingleCommandName(line string) string {
	if len(line) > maxCommandBytes {
		return ""
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil || len(file.Stmts) != 1 {
		return ""
	}
	call, ok := file.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return ""
	}
	if name, pattern, ok := wordLiteral(call.Args[0], false); ok && pattern == noPattern && BareName(name) {
		return name
	}
	return ""
}

// SplitPipeline applies the caller's stdin policy to each downstream stage.
func SplitPipeline(line string, filter func([]string) bool) ([][]string, bool) {
	return CheckedPipeline(line, filter, nil)
}

// CheckedPipeline also validates every fixed loop operand in the caller's workspace.
func CheckedPipeline(line string, filter func([]string) bool, check func(string) bool) ([][]string, bool) {
	return CheckedPipelineWithOptions(line, filter, check, nil, false)
}

// CheckedPipelineWithOptions extends CheckedPipeline with an optional validator for `< file`
// input redirections and optional allowance for non-leading `*` path globs (e.g. `src/*.go`).
func CheckedPipelineWithOptions(line string, filter func([]string) bool, check func(string) bool, inputCheck func(string) bool, allowInnerGlob bool) ([][]string, bool) {
	if len(line) > maxCommandBytes || strings.ContainsAny(line, "\x00\r") || strings.Contains(line, "\\\n") {
		return nil, false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil {
		return nil, false
	}
	if len(file.Stmts) == 1 {
		if _, ok := file.Stmts[0].Cmd.(*syntax.ForClause); ok {
			return fixedLoop(file.Stmts[0], check)
		}
	}
	return splitStatements(file.Stmts, filter, inputCheck, allowInnerGlob)
}
func splitStatements(stmts []*syntax.Stmt, filter func([]string) bool, inputCheck func(string) bool, allowInnerGlob bool) ([][]string, bool) {
	var out [][]string
	var visit func(*syntax.Stmt) bool
	visit = func(st *syntax.Stmt) bool {
		if st.Background || st.Coprocess {
			return false
		}
		for _, r := range st.Redirs {
			if !redirectReads(r) {
				return false
			}
			fd := ""
			if r.N != nil {
				fd = r.N.Value
			}
			switch r.Op {
			case syntax.RdrIn:
				if inputCheck == nil || (fd != "" && fd != "0") {
					return false
				}
				target, p, ok := wordLiteral(r.Word, false)
				if !ok || p != noPattern || !inputCheck(target) {
					return false
				}
			case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
				if fd != "" && fd != "1" && fd != "2" {
					return false
				}
			case syntax.DplOut:
				target, _, _ := literal(r.Word)
				if !(fd == "2" && target == "1" || (fd == "" || fd == "1") && target == "2") {
					return false
				}
			default:
				return false
			}
		}
		switch c := st.Cmd.(type) {
		case *syntax.BinaryCmd:
			switch c.Op {
			case syntax.AndStmt, syntax.OrStmt:
				return visit(c.X) && visit(c.Y)
			case syntax.Pipe, syntax.PipeAll:
				if !visit(c.X) {
					return false
				}
				start := len(out)
				return visit(c.Y) && filter(out[start])
			}
		case *syntax.CallExpr:
			for _, a := range c.Assigns {
				if a.Name == nil || a.Append || a.Index != nil || a.Array != nil || a.Naked {
					return false
				}
				k := a.Name.Value
				if !readOnlyEnv[k] && !strings.HasPrefix(k, "LC_") && k != "NO_COLOR" && k != "CLICOLOR" {
					return false
				}
				if a.Value != nil {
					v, p, ok := wordLiteral(a.Value, false)
					if !ok || p != noPattern || strings.ContainsAny(v, "/~") {
						return false
					}
				}
			}
			var words []string
			for _, w := range c.Args {
				v, p, ok := wordLiteral(w, false)
				if !ok {
					return false
				}
				if p != noPattern {
					// Git ancestry notation (`HEAD~1`) is literal in Bash.
					isGitAncestry := len(words) > 0 && words[0] == "git" && p == innerPattern && strings.Contains(v, "~") && !strings.ContainsAny(v, "*?[#^")
					// Safe non-leading `*` glob (e.g. `src/*.go`) when caller validates expanded paths.
					isSafeInnerGlob := allowInnerGlob && len(words) > 0 && p == innerPattern && !strings.HasPrefix(v, "-") && !strings.ContainsAny(v, "?[#^~")
					if !isGitAncestry && !isSafeInnerGlob {
						return false
					}
				}
				words = append(words, v)
			}
			if len(words) == 0 || !BareName(words[0]) {
				return false
			}
			out = append(out, words)
			return true
		}
		return false
	}
	for _, st := range stmts {
		if !visit(st) {
			return nil, false
		}
	}
	return out, len(out) > 0
}
