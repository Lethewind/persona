package larkgate

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// Where text naming lark-cli matters (#8119). Words only run as a command at a command's own position, which
// ClassifyLark reads; text anywhere else (a grep or perl pattern, a here-document written to a file, an echo) is data
// until a program executes it. That takes code a program is given (`python3 -c`, `awk`, caught by the program's own
// words), a program reading what is piped or redirected into it (a shell, an interpreter, xargs, ssh), or a file
// written now and run later in the same command. A script file's contents stay unread, as before (#4613).

// LarkFlow is what ClassifyLark notes of one segment for LarkTextRuns.
type LarkFlow struct {
	text     string
	call     bool     // lark-cli's own call (or ssh's, read remotely): its words reach no other program
	filter   bool     // an output filter: it prints what it is given or told, and runs none of it
	program  bool     // anything else: a program that may run a file
	inline   bool     // inline Python that starts, evaluates and loads nothing, pickle included (InertPythonCode), with no shell expansion in its words
	opaque   bool     // a program whose code the command does not show (a script, a shell reading its input)
	writes   bool     // it writes a file
	notes    []string // the notes it writes (LarkNoteFile): run only by a program that names them (#8148)
	resolved bool     // this invocation came from a proven literal command-prefix assignment
}

// LarkTextRuns: the command may run lark-cli where ClassifyLark cannot see it. That is a program with code the
// command does not show in a command that names lark-cli (as before #8119, minus inline code that runs nothing
// else), text naming lark-cli piped through filters into a program, or such text written to a file while a program
// runs as well. Text naming lark-cli that only filters see or print stays data. In a sequential list (one command
// after another, as written) only a program after the text was written can run the file, and a note (Markdown,
// plain text, a log, a table) only a program that names it (#8148).
func LarkTextRuns(cmd string, flow []LarkFlow, sequential bool) bool {
	names := LarkCLIRe.MatchString(cmd)
	pipelineCalls := LarkPipelineCallFlags(cmd, flow)
	tainted, mentioned, writes, program, notesRun, pos := false, false, false, false, false, 0
	var notes []string
	runsNote := func(f LarkFlow) bool {
		return f.program && slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(f.text, filepath.Base(n)) })
	}
	for i, f := range flow {
		own := !f.call && LarkCLIRe.MatchString(f.text)
		piped := true // unless only another separator stands before the segment
		if at := strings.Index(cmd[pos:], f.text); at >= 0 {
			gap := cmd[pos : pos+at]
			piped = pos > 0 && (strings.Trim(gap, " \t\n\\|&;") != "" || LarkPipedFrom(gap))
			pos += at + len(f.text)
		}
		// Provenance relaxes only a program outside a pipeline that actually calls
		// lark-cli. Within such a pipeline, variable-indirect and literal spellings agree.
		if names && f.opaque && (!f.resolved || pipelineCalls[i]) || piped && tainted && !f.filter {
			return true
		}
		tainted = f.filter && (own || piped && tainted)
		// Inert inline Python cannot run a written file; it may read one as data, as it may read lark-cli's output
		// from a pipe (#21575). SelfContainedCode is not enough here: ruby require, lua dofile or pickle.load would
		// load the file and run it.
		program = program || f.program && !f.inline && (!sequential || mentioned && writes)
		notesRun = notesRun || mentioned && runsNote(f)
		mentioned = mentioned || own
		writes = writes || f.writes
		notes = append(notes, f.notes...)
	}
	if !sequential {
		notesRun = notesRun || mentioned && slices.ContainsFunc(flow, runsNote)
	}
	return mentioned && (writes && program || notesRun)
}

// LarkPipelineCallFlags marks each segment whose own pipeline contains a classified
// lark-cli call. Semicolon-separated pipelines stay independent: a read in one must
// not change the provenance boundary of an opaque program in another.
func LarkPipelineCallFlags(cmd string, flow []LarkFlow) []bool {
	groups := make([]int, len(flow))
	calls := map[int]bool{}
	pos, group := 0, 0
	for i, f := range flow {
		connected := false
		if at := strings.Index(cmd[pos:], f.text); at >= 0 {
			gap := cmd[pos : pos+at]
			connected = i > 0 && LarkPipedFrom(gap)
			pos += at + len(f.text)
		}
		if i > 0 && !connected {
			group++
		}
		groups[i] = group
		if f.call {
			calls[group] = true
		}
	}
	out := make([]bool, len(flow))
	for i, group := range groups {
		out[i] = calls[group]
	}
	return out
}

// LarkPipedFrom: the command text before a segment ends in a pipe (`|`, `|&`), not `||`.
func LarkPipedFrom(before string) bool {
	before = strings.TrimRight(before, " \t\n\\")
	before = strings.TrimSuffix(before, "&")
	return strings.HasSuffix(before, "|") && !strings.HasSuffix(before, "||")
}

// SelfContainedCode: an interpreter given its whole program inline (python -c, node -e, ruby -e, perl -e, awk and
// sed scripts) that starts no program, evaluates no other code and loads none: the program is all in the command,
// so its own words show whether it names lark-cli. A script file, a module or code read from input is not.
func SelfContainedCode(words []string) bool {
	if len(words) < 2 {
		return false
	}
	base := filepath.Base(words[0])
	switch {
	case base == "awk" || base == "gawk":
		scripts, ok := LarkAwkScripts(words[1:], base == "gawk")
		if !ok {
			return false
		}
		for _, code := range scripts {
			if strings.TrimSpace(code) == "" || strings.IndexByte(code, 0) >= 0 {
				return false
			}
		}
		return AwkScriptReadsOnly(strings.Join(scripts, "\n"))
	case base == "sed":
		scripts, _, ok := larkgateport.SedScripts(words[1:])
		if !ok {
			return false
		}
		for _, code := range scripts {
			if !larkgateport.SedScriptReadsOnly(code) {
				return false
			}
		}
		return true
	case LarkInterpreter.MatchString(base):
		scripts, ok := LarkInterpreterScripts(base, words[1:])
		if !ok {
			return false
		}
		for _, code := range scripts {
			if LarkCodeRuns.MatchString(code) {
				return false
			}
		}
		return true
	}
	return false
}

// LarkInterpreterScripts parses inline-code invocations of python/node/perl/ruby/lua/php with per-interpreter
// allowlists, rejecting attached preload/module flags (e.g. -c..., -m..., -r..., --require=..., --import=...)
// and scanning all arguments so trailing -e scripts or preload options cannot bypass validation.
func LarkInterpreterScripts(base string, args []string) ([]string, bool) {
	if strings.HasPrefix(base, "python") {
		for i := 0; i < len(args); i++ {
			w := args[i]
			if w == "-c" {
				if i+1 >= len(args) {
					return nil, false
				}
				for _, a := range args[i+2:] {
					if strings.ContainsAny(a, "|<>&") {
						return nil, false
					}
				}
				return []string{args[i+1]}, true
			}
			if !LarkPythonStdinFlags.MatchString(w) {
				return nil, false
			}
		}
		return nil, false
	}
	var scripts []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		w := args[i]
		if !afterEnd && w == "--" {
			if seenOperand {
				return nil, false
			}
			afterEnd = true
			continue
		}
		if !afterEnd {
			switch {
			case strings.HasPrefix(base, "node"):
				if w == "-e" || w == "--eval" || w == "-p" || w == "--print" || w == "-pe" {
					if seenOperand || i+1 >= len(args) {
						return nil, false
					}
					i++
					scripts = append(scripts, args[i])
					continue
				}
				if code, ok := strings.CutPrefix(w, "--eval="); ok {
					if seenOperand {
						return nil, false
					}
					scripts = append(scripts, code)
					continue
				}
				if w == "--no-warnings" || w == "--no-deprecation" {
					if seenOperand {
						return nil, false
					}
					continue
				}
			case strings.HasPrefix(base, "perl"), strings.HasPrefix(base, "ruby"):
				if strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && len(w) > 1 {
					if seenOperand {
						return nil, false
					}
					isPerl := strings.HasPrefix(base, "perl")
					boolFlags := "npla"
					if isPerl {
						boolFlags = "nplwa"
					}
					script, hasScript, consumedNext, ok := ParseShortEvalFlags(w, args, i, boolFlags, isPerl)
					if !ok {
						return nil, false
					}
					if consumedNext {
						i++
					}
					if hasScript {
						scripts = append(scripts, script)
					}
					continue
				}
			default: // lua, php
				if w == "-e" {
					if seenOperand || i+1 >= len(args) {
						return nil, false
					}
					i++
					scripts = append(scripts, args[i])
					continue
				}
			}
			if strings.HasPrefix(w, "-") {
				return nil, false
			}
		}
		if len(scripts) == 0 || strings.ContainsAny(w, "|<>&") {
			return nil, false
		}
		seenOperand = true
	}
	if len(scripts) == 0 {
		return nil, false
	}
	return scripts, true
}

func ParseShortEvalFlags(w string, args []string, idx int, boolFlags string, allowOctalZero bool) (script string, hasScript, consumedNext, ok bool) {
	for j := 1; j < len(w); j++ {
		ch := w[j]
		switch {
		case strings.IndexByte(boolFlags, ch) >= 0:
		case allowOctalZero && ch == '0':
			// Perl accepts optional octal record-separator digits after -0 (e.g. -00, -0777).
			for j+1 < len(w) && w[j+1] >= '0' && w[j+1] <= '7' {
				j++
			}
		case ch == 'e':
			if j+1 < len(w) {
				return w[j+1:], true, false, true
			}
			if idx+1 >= len(args) {
				return "", false, false, false
			}
			return args[idx+1], true, true, true
		default:
			return "", false, false, false
		}
	}
	return "", false, false, true
}

func IsInertSegmentEnv(name string) bool {
	switch name {
	case "LANG", "TZ", "NO_COLOR", "TERM", "COLUMNS", "LINES":
		return true
	}
	return strings.HasPrefix(name, "LC_")
}

func WordHasDynamicOrGlobOrBrace(word *syntax.Word) bool {
	if _, dynamic := ExecutionWord(word); dynamic {
		return true
	}
	if WordExpandsToMany(word) {
		return true
	}
	for _, part := range word.Parts {
		if lit, ok := part.(*syntax.Lit); ok && HasUnescapedShellGlobOrBrace(lit.Value) {
			return true
		}
	}
	return false
}

// StaticSelfContainedSegment reports whether a raw shell segment has no xargs wrapper, no dynamic or
// non-inert env assignments, and no runtime shell expansions, brace expansions, or unquoted globs in its
// argument words. Leading control keywords (do/then/else) and time clauses are unwrapped before inspection.
// stdinProgram says the segment is, word for word, a python program the gate read from a quoted here-document
// (LarkInlineSyntax): then, and only then, its arguments after the program may be double-quoted plain variables
// (LarkQuotedPlainVars). Python reads no option after `-`, so they are sys.argv data: they change neither the program
// the gate read nor the interpreter's options (#23867). Nothing before them may vary.
func StaticSelfContainedSegment(rawText string, rawWords, unwrappedWords []string, stdinProgram bool) bool {
	prefixLen := len(rawWords) - len(unwrappedWords)
	if prefixLen < 0 {
		return false
	}
	for _, w := range rawWords[:prefixLen] {
		if filepath.Base(strings.TrimPrefix(w, "=")) == "xargs" {
			return false
		}
	}
	trimmed := LarkStripLeadingKeywords(rawText, "do", "then", "else")
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(trimmed), "")
	if err != nil || len(file.Stmts) != 1 {
		return false
	}
	cmd := file.Stmts[0].Cmd
	for {
		tc, ok := cmd.(*syntax.TimeClause)
		if !ok {
			break
		}
		if tc.Stmt == nil {
			return false
		}
		cmd = tc.Stmt.Cmd
	}
	call, ok := cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	for _, assign := range call.Assigns {
		if assign.Name == nil || assign.Array != nil || !IsInertSegmentEnv(assign.Name.Value) {
			return false
		}
		if assign.Value != nil && WordHasDynamicOrGlobOrBrace(assign.Value) {
			return false
		}
	}
	dataFrom := len(call.Args)
	if stdinProgram && len(call.Args) == len(rawWords) {
		dataFrom = LarkPythonInlineDataFrom(call.Args, prefixLen)
	}
	for i, arg := range call.Args {
		if i >= dataFrom && LarkQuotedPlainVars(arg) {
			continue
		}
		if WordHasDynamicOrGlobOrBrace(arg) {
			return false
		}
	}
	return true
}

// LarkPythonInlineDataFrom is the index of the first program argument in args when args[at:] is
// `python [stdin flags] -c CODE …` with every word up to CODE static, else len(args).
func LarkPythonInlineDataFrom(args []*syntax.Word, at int) int {
	static := func(i int) (string, bool) {
		if i >= len(args) || WordHasDynamicOrGlobOrBrace(args[i]) {
			return "", false
		}
		v, _ := ExecutionWord(args[i])
		return v, true
	}
	name, ok := static(at)
	if base := filepath.Base(name); !ok || !strings.HasPrefix(base, "python") || !LarkInterpreter.MatchString(base) {
		return len(args)
	}
	i := at + 1
	for {
		w, ok := static(i)
		if !ok {
			return len(args)
		}
		if w == "-c" {
			break
		}
		if !LarkPythonStdinFlags.MatchString(w) {
			return len(args)
		}
		i++
	}
	if _, ok := static(i + 1); !ok {
		return len(args)
	}
	return i + 2
}

// SelfContainedSegment requires both SelfContainedCode(words) and StaticSelfContainedSegment(rawText, rawWords, words).
// It is used for substitution filters (LarkSubstitutionFilter), which never get the here-document exception.
func SelfContainedSegment(words, rawWords []string, rawText string) bool {
	return SelfContainedCode(words) && StaticSelfContainedSegment(rawText, rawWords, words, false)
}

// LarkCodeRuns: what in inline code starts a program, evaluates code or loads it from elsewhere: calls, not words in
// its data (a message type "system" is no system()), and builtins only undotted (re.compile, json.load are fine).
var LarkCodeRuns = lazyre.New("(?i)(?:^|[^.\\w])(?:eval|exec|compile|__import__|import|require)\\s*\\(" +
	"|\\b(?:system|exec[a-z]+|popen[0-9]*|spawn[a-z]*|fork|getoutput|check_output)\\s*\\(" +
	"|subprocess|importlib|runpy|child_process|ctypes|getattr|__builtins__|builtins|__dict__|globals\\s*\\(|\\bpty\\.|`|\\bqx\\W|%x[{(\\[]|open\\s*\\(\\s*[\"']\\s*\\|" +
	"|\\b(?:posix_spawn\\w*|environ|putenv|unsetenv)\\b")

// AwkScriptReadsOnly reports whether an inline awk/gawk script contains no output or pipe redirections
// (print/printf > / >> / | / |&), no system() or getline calls, no gawk @ directives (@include, @load,
// indirect @fn calls), and no /inet special-file paths. Unlike a raw substring check, it understands awk
// strings, comments, regex literals, logical OR (||), and comparison operators (>, >=) outside print/printf
// redirection position so everyday read-only filters such as `NR > 1 {print $1}` stay allowed.
func AwkScriptReadsOnly(code string) bool {
	if strings.TrimSpace(code) == "" || strings.IndexByte(code, 0) >= 0 || strings.Contains(code, "/inet") {
		return false
	}
	braceDepth, bracketDepth, printParenDepth := 0, 0, 0
	var ctrlParens []bool
	inPrint, regexAllowed, contAcrossNewline, expectCtrlParen, afterCase := false, true, false, false, false
	isIdentStart := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' }
	isIdentCont := func(b byte) bool { return isIdentStart(b) || (b >= '0' && b <= '9') }
	isHexDigit := func(b byte) bool {
		return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
	}
	scanRegexBracket := func(start int) (int, bool) {
		j := start + 1
		if j < len(code) && code[j] == '^' {
			j++
		}
		if j < len(code) && code[j] == ']' {
			j++
		}
		for j < len(code) {
			switch code[j] {
			case '\n', '\r', '/':
				return len(code), false
			case '\\':
				if j+1 >= len(code) {
					return len(code), false
				}
				nx := code[j+1]
				if nx != '/' && !((nx >= 'a' && nx <= 'z') || (nx >= 'A' && nx <= 'Z') || (nx >= '0' && nx <= '7')) {
					return len(code), false
				}
				j += 2
			case '[':
				if j+1 < len(code) && (code[j+1] == ':' || code[j+1] == '.' || code[j+1] == '=') {
					if code[j+1] != ':' {
						return len(code), false
					}
					j += 2
					bodyStart := j
					closed := false
					for j+1 < len(code) {
						if code[j] == ':' && code[j+1] == ']' {
							if !larkgateport.IsPOSIXCharClassName(code[bodyStart:j]) {
								return len(code), false
							}
							j += 2
							closed = true
							break
						}
						if code[j] < 'a' || code[j] > 'z' {
							return len(code), false
						}
						j++
					}
					if !closed {
						return len(code), false
					}
					continue
				}
				j++
			case ']':
				return j + 1, true
			default:
				j++
			}
		}
		return len(code), false
	}
	for i := 0; i < len(code); {
		c := code[i]
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '#' && c != '(' && c != '\\' {
			expectCtrlParen = false
		}
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '#' && c != '/' && c != '\\' {
			afterCase = false
		}
		switch {
		case c == ' ' || c == '\t':
			i++
		case c == '\\':
			if i+1 < len(code) && code[i+1] == '\n' {
				i += 2
			} else if i+2 < len(code) && code[i+1] == '\r' && code[i+2] == '\n' {
				i += 3
			} else {
				return false
			}
		case c == '#':
			for i < len(code) && code[i] != '\n' {
				if code[i] == '\r' && (i+1 >= len(code) || code[i+1] != '\n') {
					return false
				}
				i++
			}
		case c == '\r':
			// Bare CR is horizontal whitespace in awk, not a newline; reject fail-closed and permit only CRLF.
			if i+1 >= len(code) || code[i+1] != '\n' {
				return false
			}
			i++
		case c == '\n':
			if !contAcrossNewline {
				inPrint = false
			}
			regexAllowed = true
			i++
		case c == ';':
			inPrint, regexAllowed, contAcrossNewline = false, true, false
			i++
		case c == '{':
			braceDepth++
			inPrint, regexAllowed, contAcrossNewline = false, true, false
			i++
		case c == '}':
			if braceDepth == 0 {
				return false
			}
			braceDepth--
			inPrint, regexAllowed, contAcrossNewline = false, true, false
			i++
		case c == '(':
			ctrlParens = append(ctrlParens, expectCtrlParen)
			expectCtrlParen = false
			regexAllowed, contAcrossNewline = true, true
			i++
		case c == ')':
			if len(ctrlParens) == 0 {
				return false
			}
			wasCtrl := ctrlParens[len(ctrlParens)-1]
			ctrlParens = ctrlParens[:len(ctrlParens)-1]
			regexAllowed, contAcrossNewline = wasCtrl, wasCtrl
			i++
		case c == '[':
			bracketDepth++
			regexAllowed, contAcrossNewline = true, true
			i++
		case c == ']':
			if bracketDepth == 0 {
				return false
			}
			bracketDepth--
			regexAllowed, contAcrossNewline = false, false
			i++
		case c == '"':
			i++
			closed := false
			for i < len(code) {
				if code[i] == '\n' || code[i] == '\r' {
					return false
				}
				if code[i] == '\\' {
					if i+1 >= len(code) || code[i+1] == '\n' || code[i+1] == '\r' {
						return false
					}
					i += 2
					continue
				}
				if code[i] == '"' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return false
			}
			regexAllowed, contAcrossNewline = false, false
		case c == '@':
			return false // rejects gawk @include, @load, @namespace, and indirect @fn(...) calls
		case c == '/':
			if afterCase {
				return false // `case /` is division in BWK/mawk and a regex label in gawk
			}
			if regexAllowed {
				i++
				closed := false
				for i < len(code) && !closed {
					switch code[i] {
					case '\n', '\r':
						return false
					case '\\':
						if i+1 >= len(code) || code[i+1] == '\n' || code[i+1] == '\r' {
							return false
						}
						i += 2
					case '[':
						next, ok := scanRegexBracket(i)
						if !ok {
							return false
						}
						i = next
					case '/':
						i++
						closed = true
					default:
						i++
					}
				}
				if !closed {
					return false
				}
				regexAllowed, contAcrossNewline = false, false
			} else {
				i++
				if i < len(code) && code[i] == '=' {
					i++
				}
				regexAllowed, contAcrossNewline = true, true
			}
		case c == '|':
			if i+1 >= len(code) || code[i+1] != '|' {
				return false // single '|' or '|&' is a command pipe or coprocess redirection
			}
			i += 2
			regexAllowed, contAcrossNewline = true, true
		case c == '>':
			if i+1 < len(code) && code[i+1] == '>' {
				return false // append output redirection
			}
			if i+1 < len(code) && code[i+1] == '=' {
				i += 2
			} else {
				if inPrint && len(ctrlParens) == printParenDepth && bracketDepth == 0 {
					return false // unparenthesized '>' inside print/printf redirects to a file
				}
				i++
			}
			regexAllowed, contAcrossNewline = true, true
		case c == '<' || c == '!' || c == '=' || c == '%' || c == '^':
			i++
			if i < len(code) && (code[i] == '=' || (c == '!' && code[i] == '~')) {
				i++
			}
			regexAllowed, contAcrossNewline = true, true
		case c == '&':
			if i+1 >= len(code) || code[i+1] != '&' {
				return false
			}
			i += 2
			regexAllowed, contAcrossNewline = true, true
		case c == '+' || c == '-':
			if i+1 < len(code) && code[i+1] == c {
				i += 2
				regexAllowed, contAcrossNewline = false, false
			} else {
				i++
				if i < len(code) && code[i] == '=' {
					i++
				}
				regexAllowed, contAcrossNewline = true, true
			}
		case c == '*':
			i++
			if i < len(code) && code[i] == '*' {
				i++
			}
			if i < len(code) && code[i] == '=' {
				i++
			}
			regexAllowed, contAcrossNewline = true, true
		case c == '~' || c == '?' || c == ':' || c == ',':
			i++
			regexAllowed, contAcrossNewline = true, true
		case c == '$':
			i++
			regexAllowed, contAcrossNewline = false, false
		case (c >= '0' && c <= '9') || (c == '.' && i+1 < len(code) && code[i+1] >= '0' && code[i+1] <= '9'):
			// Strict numeric scan so juxtaposed identifiers like 0system("id") are never swallowed into the number.
			if c == '0' && i+2 < len(code) && (code[i+1] == 'x' || code[i+1] == 'X') && isHexDigit(code[i+2]) {
				i += 2
				for i < len(code) && isHexDigit(code[i]) {
					i++
				}
			} else {
				for i < len(code) && code[i] >= '0' && code[i] <= '9' {
					i++
				}
				if i < len(code) && code[i] == '.' {
					i++
					for i < len(code) && code[i] >= '0' && code[i] <= '9' {
						i++
					}
				}
				if i < len(code) && (code[i] == 'e' || code[i] == 'E') {
					exp := i + 1
					if exp < len(code) && (code[exp] == '+' || code[exp] == '-') {
						exp++
					}
					if exp < len(code) && code[exp] >= '0' && code[exp] <= '9' {
						i = exp
						for i < len(code) && code[i] >= '0' && code[i] <= '9' {
							i++
						}
					}
				}
			}
			regexAllowed, contAcrossNewline = false, false
		case isIdentStart(c):
			start := i
			for i < len(code) && isIdentCont(code[i]) {
				i++
			}
			switch code[start:i] {
			case "system", "getline":
				return false
			case "print", "printf":
				inPrint, printParenDepth, regexAllowed, contAcrossNewline = true, len(ctrlParens), true, false
			case "else":
				inPrint, regexAllowed, contAcrossNewline = false, true, true
			case "do":
				regexAllowed, contAcrossNewline = true, true
			case "if", "while", "for":
				expectCtrlParen = true
				regexAllowed, contAcrossNewline = true, false
			case "case":
				afterCase = true
				regexAllowed, contAcrossNewline = false, false
			case "return", "exit", "in", "delete":
				regexAllowed, contAcrossNewline = true, false
			default:
				regexAllowed, contAcrossNewline = false, false
			}
		default:
			return false
		}
	}
	return braceDepth == 0 && len(ctrlParens) == 0 && bracketDepth == 0
}

// LarkAwkScripts collects every inline script of `awk|gawk [options] SCRIPT [files…]`, supporting POSIX
// attached/separate `-F` and `-v` (and gawk-only `-e`, `--field-separator`, `--assign`, `--source` when allowGNU
// is true; BWK/macOS awk silently ignores unknown `--` options without consuming their argument) while rejecting
// unknown options and options after operands.
func LarkAwkScripts(args []string, allowGNU bool) ([]string, bool) {
	var scripts []string
	hasE, afterEnd, seenOperand := false, false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			if seenOperand {
				return nil, false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			if !allowGNU || seenOperand {
				return nil, false
			}
			key, val, inline := strings.Cut(a, "=")
			if key != "--field-separator" && key != "--assign" && key != "--source" {
				return nil, false
			}
			if !inline {
				if i+1 >= len(args) {
					return nil, false
				}
				i++
				val = args[i]
			}
			if key == "--source" {
				scripts = append(scripts, val)
				hasE = true
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") {
			if a == "-" && len(scripts) > 0 {
				seenOperand = true
				continue
			}
			if seenOperand || len(a) < 2 {
				return nil, false
			}
			switch a[1] {
			case 'F', 'v':
				if len(a) == 2 {
					if i+1 >= len(args) {
						return nil, false
					}
					i++
				}
			case 'e':
				if !allowGNU {
					return nil, false
				}
				val := a[2:]
				if len(a) == 2 {
					if i+1 >= len(args) {
						return nil, false
					}
					i++
					val = args[i]
				}
				scripts = append(scripts, val)
				hasE = true
			default:
				return nil, false
			}
			continue
		}
		if !hasE && len(scripts) == 0 {
			scripts = append(scripts, a)
		}
		seenOperand = true
	}
	if len(scripts) == 0 {
		return nil, false
	}
	return scripts, true
}

// LarkWritesFileVars: a segment's redirections write a file (anything but /dev/null or another descriptor); the notes
// among them (LarkNoteFile) are listed apart. vars, when not nil, are the literal values earlier assignments in the
// command gave (ClassifyLarkRelaxed): a note's directory may then come from one (LarkNotePath, #15860).
func LarkWritesFileVars(redirect string, vars map[string]string) (writes bool, notes []string) {
	for _, t := range strings.Fields(redirect) {
		op := strings.TrimLeft(t, "0123456789&")
		if !strings.HasPrefix(op, ">") || RedirectFD.MatchString(t) {
			continue
		}
		target := strings.TrimLeft(op, ">|")
		if path, ok := LarkNotePath(target, vars); ok {
			target = path
		}
		switch {
		case target == "/dev/null":
		case LarkNoteFile.MatchString(target):
			notes = append(notes, target)
		default:
			writes = true
		}
	}
	return writes, notes
}

// LarkNotePath is a redirect target whose directory comes from literal variables (`$d/note.md`, `"${d}/note.md"`),
// with them filled in. The file's own name has to be written out: a program that runs the note then names it
// (LarkTextRuns), as it would a literal path. ok is false for anything else, a variable this command did not set to a
// literal value included; the target then stays a write.
func LarkNotePath(target string, vars map[string]string) (string, bool) {
	slash := strings.LastIndex(target, "/")
	if len(vars) == 0 || slash < 0 || !strings.Contains(target[:slash], "$") ||
		strings.ContainsAny(strings.Trim(target[slash+1:], `"'`), "$`\\\"'{}") {
		return "", false
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(": "+target), "")
	if err != nil || len(file.Stmts) != 1 {
		return "", false
	}
	call, ok := file.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) != 2 || len(file.Stmts[0].Redirs) != 0 {
		return "", false
	}
	path, _, ok := LiteralLoopWord(call.Args[1], vars)
	return path, ok && LarkNoteFile.MatchString(path)
}

// LarkNoteFile: a literal path to a note (Markdown, plain text, a log, a table). No program runs one unless it is
// told to: by its name.
var LarkNoteFile = lazyre.New(`^[\w./~+-]+\.(?:md|markdown|txt|log|csv|tsv)$`)

// LarkExecutableAssignment: an assignment that can change which program a command runs or what it loads. A PATH of
// directories already trusted here (TrustedPATH) does not; on another machine PATH names that machine's directories
// and changes nothing here. extraPATH are the login shell's directories (LarkExtraPATH).
func LarkExecutableAssignment(w string, remote bool, extraPATH LarkExtraPATH) bool {
	k, val, _ := strings.Cut(w, "=")
	if !LarkExecutableEnv[k] {
		return false
	}
	return k != "PATH" || !remote && !TrustedPATH(val, extraPATH)
}

// LarkPolicyExecutableAssignment extends LarkExecutableAssignment for opt-in script-relaxation
// checks by also treating any LD_* or DYLD_* dynamic-linker variable as executable-affecting.
func LarkPolicyExecutableAssignment(w string, remote bool, extraPATH LarkExtraPATH) bool {
	if LarkExecutableAssignment(w, remote, extraPATH) {
		return true
	}
	k, _, ok := strings.Cut(w, "=")
	return ok && (strings.HasPrefix(k, "LD_") || strings.HasPrefix(k, "DYLD_"))
}

// GateMentionedRes caches compiled word-boundary regexps for configured gate command/script names.
var GateMentionedRes sync.Map // string -> *regexp.Regexp

// GateMentionedLiteral reports whether text mentions any configured gate's command name,
// script path, or script basename as an isolated token (matching LarkCLINamed boundaries).
func GateMentionedLiteral(gates []proto.CommandGate, text string) bool {
	if text == "" || len(gates) == 0 {
		return false
	}
	var names []string
	seen := map[string]bool{}
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		names = append(names, regexp.QuoteMeta(s))
	}
	for _, g := range gates {
		add(g.Command)
		if g.Script != "" {
			add(g.Script)
			add(path.Base(g.Script))
		}
	}
	if len(names) == 0 {
		return false
	}
	key := strings.Join(names, "|")
	var re *regexp.Regexp
	if cached, ok := GateMentionedRes.Load(key); ok {
		re = cached.(*regexp.Regexp)
	} else {
		re = regexp.MustCompile(`(^|[^A-Za-z0-9_.-])(?:` + key + `)([^A-Za-z0-9_.-]|$)`)
		GateMentionedRes.Store(key, re)
	}
	return re.MatchString(text)
}

// GateMentionedAnywhere reports whether text mentions any configured command gate
// (command name, script path, or script basename) literally or as a parsed shell command.
func GateMentionedAnywhere(gates []proto.CommandGate, text string) bool {
	if len(gates) == 0 || text == "" {
		return false
	}
	return GateMentionedLiteral(gates, text) || GateNamed(gates, text)
}

// TextMentionsGateOrCLI reports whether text mentions lark-cli or any configured command gate,
// either literally (with token boundaries) or after shell quote/escape decoding of parsed words.
func TextMentionsGateOrCLI(gates []proto.CommandGate, text string) bool {
	if text == "" {
		return false
	}
	if LarkCLINamed.MatchString(text) || GateMentionedAnywhere(gates, text) {
		return true
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if found {
			return false
		}
		word, ok := node.(*syntax.Word)
		if !ok {
			return true
		}
		val, _ := ExecutionWord(word)
		if val != "" && (LarkCLINamed.MatchString(val) || GateMentionedLiteral(gates, val)) {
			found = true
			return false
		}
		return true
	})
	return found
}

// SegmentMentionsGateOrCLI checks a segment's raw text, redirections, and unquoted words
// for any mention of lark-cli or a configured command gate.
func SegmentMentionsGateOrCLI(gates []proto.CommandGate, rawText, redirect string, words []string) bool {
	if TextMentionsGateOrCLI(gates, rawText) || TextMentionsGateOrCLI(gates, redirect) {
		return true
	}
	if GateNamedFields(gates, words) {
		return true
	}
	for _, w := range words {
		if LarkCLINamed.MatchString(w) || GateMentionedLiteral(gates, w) {
			return true
		}
	}
	return false
}

// StrippedHeredocsMentionGateOrCLI inspects every here-document (and here-string) in rawCommand
// before NormalizeLarkCommandRelaxed can strip it, returning true if any body mentions lark-cli
// or a configured command gate (or if rawCommand contains a heredoc marker that fails to parse).
func StrippedHeredocsMentionGateOrCLI(rawCommand string, gates []proto.CommandGate) bool {
	if !strings.Contains(rawCommand, "<<") {
		return false
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(rawCommand), "")
	if err != nil {
		return true // fail closed when heredoc syntax cannot be inspected
	}
	mentioned := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if mentioned {
			return false
		}
		r, ok := node.(*syntax.Redirect)
		if !ok {
			return true
		}
		var doc *syntax.Word
		if r.Hdoc != nil {
			doc = r.Hdoc
		} else if r.Op == syntax.WordHdoc && r.Word != nil {
			doc = r.Word
		}
		if doc == nil {
			return true
		}
		var raw strings.Builder
		if syntax.NewPrinter().Print(&raw, doc) == nil {
			if TextMentionsGateOrCLI(gates, raw.String()) {
				mentioned = true
				return false
			}
		} else {
			mentioned = true // fail closed if heredoc cannot be printed
			return false
		}
		val, _ := ExecutionWord(doc)
		if val != "" && TextMentionsGateOrCLI(gates, val) {
			mentioned = true
			return false
		}
		return true
	})
	return mentioned
}

// LarkSystemPath: where lark-cli and the programs it starts are installed in the usual setups.
var LarkSystemPath = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin", "/usr/local/bin", "/opt/homebrew/bin"}

func AddTrustedDir(known map[string]bool, d string) {
	if !filepath.IsAbs(d) {
		return
	}
	c := filepath.Clean(d)
	known[c] = true
	if r := RealPath(c); filepath.IsAbs(r) {
		known[filepath.Clean(r)] = true
	}
}

// TrustedPATH: every directory of a PATH value is one this process's PATH, the login shell's (extraPATH) or the system
// already has, so a command resolves among programs the gate already runs by name (an absolute lark-cli path is taken
// as lark-cli too). The login shell's directories are where the assistant's own Bash finds an npm global install that
// this process does not have (larkLoginPATH). $HOME, ~ and $PATH are read as here; any other expansion is not trusted.
func TrustedPATH(val string, extraPATH LarkExtraPATH) bool {
	known := map[string]bool{}
	extra := append([]string(nil), LarkSystemPath...)
	if extraPATH != nil {
		extra = append(extra, extraPATH()...)
	}
	for _, d := range append(filepath.SplitList(os.Getenv("PATH")), extra...) {
		AddTrustedDir(known, d)
	}
	home, _ := os.UserHomeDir()
	for _, d := range strings.Split(val, ":") {
		if d == "$PATH" || d == "${PATH}" {
			continue
		}
		for _, h := range []string{"$HOME", "${HOME}", "~"} {
			if rest, ok := strings.CutPrefix(d, h); ok && home != "" && (rest == "" || rest[0] == '/') {
				d = home + rest
				break
			}
		}
		c := filepath.Clean(d)
		if strings.ContainsAny(d, "$`~") || (!known[c] && !known[filepath.Clean(RealPath(c))]) {
			return false
		}
	}
	return true
}

// SshRemoteCommand is the command `ssh [options] host [command…]` runs on the other machine, "" for none (a login
// shell, or -N). ok is false for what the gate does not follow: an option ssh does not document here, a subsystem
// (-s), a config file (-F) or an -o that runs a command of its own (ProxyCommand runs here).
func SshRemoteCommand(args []string) (string, bool) {
	const flags, values = "46AaCfGgKkMNnqTtVvXxYy", "BbcDEeIiJLlmOoPpQRSWw"
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 >= len(args) {
				return "", false
			}
			return strings.Join(args[i+2:], " "), true
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			return strings.Join(args[i+1:], " "), true // a is the host; ssh joins the rest for the remote shell
		}
		for j := 1; j < len(a); j++ {
			switch {
			case a[j] == 'N':
				return "", true
			case strings.IndexByte(flags, a[j]) >= 0:
			case strings.IndexByte(values, a[j]) >= 0:
				value := a[j+1:]
				if value == "" {
					if i++; i >= len(args) {
						return "", false
					}
					value = args[i]
				}
				if a[j] == 'o' {
					key := strings.ToLower(strings.TrimSpace(value))
					if f := strings.FieldsFunc(key, func(r rune) bool { return r == '=' || r == ' ' || r == '\t' }); len(f) > 0 {
						key = f[0]
					}
					if strings.HasSuffix(key, "command") || key == "include" {
						return "", false // ProxyCommand, LocalCommand, RemoteCommand, KnownHostsCommand…
					}
				}
				j = len(a)
			default:
				return "", false
			}
		}
	}
	return "", false // no host
}

// PerlSubstitution: `perl [-0…] [-p|-n] [-i…] [-l] -e 's/A/B/flags' [files…]` with one substitution that evaluates no
// code (no /e, no (?{…}), no @{[…]} or ${\…} in it) over plain file names: it rewrites text and runs nothing,
// whatever its pattern says.
func PerlSubstitution(args []string) bool {
	code := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case !strings.HasPrefix(a, "-"):
			// -p and -n open files the two-argument way: "cmd|" runs cmd, "<…" / ">…" change the mode.
			if code == "" || strings.ContainsAny(a, "|<>&") || strings.TrimSpace(a) != a {
				return false // a program file, or a "file" that runs or redirects
			}
		case code == "" && PerlSwitchesE.MatchString(a) && i+1 < len(args):
			i++
			code = args[i]
		case PerlSwitches.MatchString(a):
		default:
			return false
		}
	}
	code = strings.TrimSuffix(strings.TrimSpace(code), ";")
	if len(code) < 4 || code[0] != 's' || strings.Contains(code, "(?{") || strings.Contains(code, "(??{") ||
		strings.Contains(code, "@{") || strings.Contains(code, "${") {
		return false
	}
	d := code[1]
	if !strings.ContainsRune("/|#!,:%+", rune(d)) {
		return false
	}
	i, parts := 2, 0
	for ; i < len(code) && parts < 2; i++ {
		switch code[i] {
		case '\\':
			i++
		case d:
			parts++
		}
	}
	return parts == 2 && strings.Trim(code[i:], "msixpodualngcr") == ""
}

var (
	PerlSwitches  = lazyre.New(`^-(?:0[0-7]*|[pnl])*(?:i\S*)?$`)
	PerlSwitchesE = lazyre.New(`^-(?:0[0-7]*|[pnl])*e$`)
)
