package shellread

import (
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const maxAwkProgramBytes = 4096

// isSafeAwkProgram validates a read-only awk program: it allows everyday
// inspection patterns (/regex/, BEGIN/END, printf/print, variables, arrays,
// accumulation, arithmetic, comparisons, and control flow) while blocking
// shell execution (`system`), arbitrary file/command reads (`getline`),
// environment leakage (`ENVIRON`), gawk directives (`@load`/`@include`),
// pipe/coprocess calls (`close`, `|`, `|&`), and output redirection (`>`, `>>`).
func isSafeAwkProgram(prog string) bool {
	prog = strings.TrimSpace(prog)
	if prog == "" || len(prog) > maxAwkProgramBytes || !utf8.ValidString(prog) {
		return false
	}
	if strings.ContainsRune(prog, 0) {
		return false
	}
	var stack []byte
	inPrint := false
	printStackDepth := 0
	// lastContinuesPrint tracks operators that continue a print/printf statement across newlines.
	lastContinuesPrint := false
	// regexAllowed is true when `/` begins a regex literal rather than division.
	regexAllowed := true
	// expectControlParen marks that the next `(` opens an if/while/for header,
	// whose closing `)` begins a statement where `/` starts a regex literal.
	expectControlParen := false
	hasToken := false

	for i := 0; i < len(prog); {
		b := prog[i]
		if b == ' ' || b == '\t' || b == '\r' {
			i++
			continue
		}
		if b == '\\' {
			if i+1 < len(prog) && prog[i+1] == '\n' {
				i += 2
				continue
			}
			if i+2 < len(prog) && prog[i+1] == '\r' && prog[i+2] == '\n' {
				i += 3
				continue
			}
			return false
		}
		if b == '\n' {
			if inPrint && len(stack) == printStackDepth && !lastContinuesPrint {
				inPrint = false
			}
			regexAllowed = true
			i++
			continue
		}
		if b == '#' {
			for i < len(prog) && prog[i] != '\n' {
				i++
			}
			continue
		}
		if b < 0x20 || b == 0x7f {
			return false
		}
		hasToken = true
		switch {
		case b == '"':
			expectControlParen = false
			i++
			closed := false
			for i < len(prog) {
				if prog[i] == '\\' {
					if i+1 >= len(prog) {
						return false
					}
					i += 2
					continue
				}
				if prog[i] == '"' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return false
			}
			lastContinuesPrint = false
			regexAllowed = false
		case b == '/' && regexAllowed:
			expectControlParen = false
			i++
			closed := false
			for i < len(prog) {
				c := prog[i]
				if c == '\\' {
					if i+1 >= len(prog) || prog[i+1] == '\n' {
						return false
					}
					i += 2
					continue
				}
				if c == '[' {
					next, ok := scanAwkRegexBracket(prog, i)
					if !ok {
						return false
					}
					i = next
					continue
				}
				if c == '/' {
					i++
					closed = true
					break
				}
				if c == '\n' {
					return false
				}
				i++
			}
			if !closed {
				return false
			}
			lastContinuesPrint = false
			regexAllowed = false
		case b == '@' || b == '`':
			return false
		case b == '|':
			expectControlParen = false
			if i+1 < len(prog) && prog[i+1] == '|' {
				i += 2
				lastContinuesPrint = true
				regexAllowed = true
				continue
			}
			// Reject single `|` (pipe to command) and `|&` (coprocess).
			return false
		case b == '&' && i+1 < len(prog) && prog[i+1] == '&':
			expectControlParen = false
			i += 2
			lastContinuesPrint = true
			regexAllowed = true
			continue
		case b == ',' || b == '?' || b == ':':
			expectControlParen = false
			i++
			lastContinuesPrint = true
			regexAllowed = true
		case b == '>':
			expectControlParen = false
			if i+1 < len(prog) && prog[i+1] == '>' {
				return false // reject `>>` append redirection
			}
			if i+1 < len(prog) && prog[i+1] == '=' {
				i += 2
				lastContinuesPrint = true
				regexAllowed = true
				continue
			}
			// Inside a print/printf statement at its starting delimiter depth, `>` is output redirection.
			if inPrint && len(stack) == printStackDepth {
				return false
			}
			i++
			lastContinuesPrint = false
			regexAllowed = true
		case b == ';' || b == '}':
			expectControlParen = false
			if b == '}' {
				if len(stack) == 0 || stack[len(stack)-1] != '{' {
					return false
				}
				stack = stack[:len(stack)-1]
				if inPrint && len(stack) < printStackDepth {
					inPrint = false
				}
			} else if inPrint && len(stack) == printStackDepth {
				inPrint = false
			}
			i++
			lastContinuesPrint = false
			regexAllowed = true
		case b == '{':
			expectControlParen = false
			stack = append(stack, '{')
			i++
			lastContinuesPrint = false
			regexAllowed = true
		case b == '(':
			if expectControlParen {
				stack = append(stack, 'C')
				expectControlParen = false
			} else {
				stack = append(stack, '(')
			}
			i++
			lastContinuesPrint = false
			regexAllowed = true
		case b == ')':
			expectControlParen = false
			if len(stack) == 0 || (stack[len(stack)-1] != '(' && stack[len(stack)-1] != 'C') {
				return false
			}
			open := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			i++
			lastContinuesPrint = false
			regexAllowed = open == 'C'
		case b == '[':
			expectControlParen = false
			stack = append(stack, '[')
			i++
			lastContinuesPrint = false
			regexAllowed = true
		case b == ']':
			expectControlParen = false
			if len(stack) == 0 || stack[len(stack)-1] != '[' {
				return false
			}
			stack = stack[:len(stack)-1]
			i++
			lastContinuesPrint = false
			regexAllowed = false
		case isJqIdentStart(b):
			expectControlParen = false
			start := i
			for i < len(prog) && isJqIdentPart(prog[i]) {
				i++
			}
			ident := prog[start:i]
			lastContinuesPrint = false
			switch ident {
			case "system", "getline", "ENVIRON", "ARGV", "ARGC", "PROCINFO", "SYMTAB", "FUNCTAB", "close", "switch":
				return false
			case "print", "printf":
				inPrint = true
				printStackDepth = len(stack)
				regexAllowed = true
			case "in":
				lastContinuesPrint = true
				regexAllowed = true
			case "if", "while", "for":
				if inPrint && len(stack) == printStackDepth {
					inPrint = false
				}
				expectControlParen = true
				regexAllowed = true
			case "return", "else", "do", "delete", "exit", "next", "break", "continue":
				if inPrint && len(stack) == printStackDepth {
					inPrint = false
				}
				regexAllowed = true
			default:
				regexAllowed = false
			}
		case b >= '0' && b <= '9':
			expectControlParen = false
			for i < len(prog) && ((prog[i] >= '0' && prog[i] <= '9') || prog[i] == '.') {
				i++
			}
			lastContinuesPrint = false
			regexAllowed = false
		case b == '$':
			expectControlParen = false
			i++
			lastContinuesPrint = true
			regexAllowed = true
		default:
			expectControlParen = false
			if (b == '+' && i+1 < len(prog) && prog[i+1] == '+') || (b == '-' && i+1 < len(prog) && prog[i+1] == '-') {
				i += 2
				lastContinuesPrint = false
				regexAllowed = false
				continue
			}
			i++
			lastContinuesPrint = true
			regexAllowed = true
		}
	}
	return hasToken && len(stack) == 0
}

// scanAwkRegexBracket scans a POSIX ERE bracket expression `[...]` inside an
// awk regex literal, failing closed on sequences where BSD awk, gawk, and mawk
// disagree on class/regex termination (`\]`, `\/`, `\[`, unescaped `/`, `[.`, `[=`).
func scanAwkRegexBracket(s string, start int) (int, bool) {
	j := start + 1
	if j < len(s) && s[j] == '^' {
		j++
	}
	if j < len(s) && s[j] == ']' {
		j++
	}
	for j < len(s) {
		switch s[j] {
		case '\\':
			if j+1 >= len(s) || s[j+1] == ']' || s[j+1] == '/' || s[j+1] == '[' || s[j+1] == '\n' {
				return len(s), false
			}
			j += 2
		case '/', '\n':
			return len(s), false
		case '[':
			if j+1 < len(s) && (s[j+1] == ':' || s[j+1] == '.' || s[j+1] == '=') {
				if s[j+1] != ':' {
					return len(s), false
				}
				j += 2
				body := j
				closed := false
				for j+1 < len(s) {
					if s[j] == ':' && s[j+1] == ']' {
						switch s[body:j] {
						case "alnum", "alpha", "blank", "cntrl", "digit", "graph",
							"lower", "print", "punct", "space", "upper", "xdigit":
						default:
							return len(s), false
						}
						j += 2
						closed = true
						break
					}
					if s[j] < 'a' || s[j] > 'z' {
						return len(s), false
					}
					j++
				}
				if !closed {
					return len(s), false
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
	return len(s), false
}

// StreamFilter accepts only projections over stdin. No file operands, programs,
// module imports, environment lookups or options taking external inputs.
func StreamFilter(w []string) bool {
	if len(w) == 0 {
		return false
	}
	a := w[1:]
	switch w[0] {
	case "cat":
		return stdinCat(a)
	case "wc":
		return stdinWC(a)
	case "head":
		return stdinHeadTail(a, false, false)
	case "tail":
		return stdinHeadTail(a, true, true)
	case "grep", "egrep", "fgrep":
		return stdinGrep(a, false)
	case "rg":
		return stdinGrep(a, true)
	case "jq":
		return stdinJq(a, false)
	case "sed":
		return stdinSed(a)
	case "awk":
		return stdinAwk(a)
	case "column":
		return stdinColumn(a)
	}
	return false
}

func allShortIn(arg, allowed string) bool {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	for i := 1; i < len(arg); i++ {
		if strings.IndexByte(allowed, arg[i]) < 0 {
			return false
		}
	}
	return true
}

func stdinCat(args []string) bool {
	for _, a := range args {
		if allShortIn(a, "nbsvetETAu") {
			continue
		}
		switch a {
		case "--number", "--number-nonblank", "--squeeze-blank",
			"--show-ends", "--show-tabs", "--show-nonprinting", "--show-all":
		default:
			return false
		}
	}
	return true
}

func stdinColumn(args []string) bool {
	// Omit -n fail-closed: BSD column -n is boolean while util-linux column -n takes a table name.
	const (
		shortBool = "txeLJd"
		shortVal  = "socNORTWH"
	)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") {
			key, _, inline := strings.Cut(a, "=")
			switch key {
			case "--table", "--fillrows", "--json", "--table-noheadings", "--table-empty-lines", "--table-header-repeat":
				if inline {
					return false
				}
			case "--separator", "--output-separator", "--output-width", "--table-columns",
				"--table-order", "--table-right", "--table-truncate", "--table-hide", "--table-wrap":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				ch := a[j]
				if strings.IndexByte(shortVal, ch) >= 0 {
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(a)
				} else if strings.IndexByte(shortBool, ch) < 0 {
					return false
				}
			}
			continue
		}
		// Any positional argument is a file operand: rejected for stdin-only StreamFilter.
		return false
	}
	return true
}

func stdinWC(args []string) bool {
	for _, a := range args {
		if allShortIn(a, "clwmL") {
			continue
		}
		switch a {
		case "--bytes", "--lines", "--words", "--chars", "--max-line-length":
		default:
			return false
		}
	}
	return true
}

var headTailByteCountRe = lazyre.New(`^[0-9]+(?:[bBkKmMgGtTpPeEzZyY]|[kKmMgGtTpPeEzZyY][iI]?[bB])?$`)

func validHeadTailCount(v string, allowPlus bool) bool {
	if allowPlus && strings.HasPrefix(v, "+") {
		return digits(v[1:])
	}
	return digits(v)
}

func validHeadTailByteCount(v string, allowPlus bool) bool {
	if allowPlus && strings.HasPrefix(v, "+") {
		v = v[1:]
	}
	return headTailByteCountRe.MatchString(v)
}

// StdinHeadTailArgs permits only counts (including +N) and quiet/verbose/zero flags,
// with no file operands or follow mode. StreamFilter restricts head to
// unsigned counts, while gate projections accept +N for both commands.
func StdinHeadTailArgs(args []string) bool { return stdinHeadTail(args, true, false) }

func stdinHeadTail(args []string, allowPlus, allowReverse bool) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--quiet", "--silent", "--verbose", "--zero-terminated":
				if inline {
					return false
				}
			case "--lines":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !validHeadTailCount(val, allowPlus) {
					return false
				}
			case "--bytes":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if !validHeadTailByteCount(val, allowPlus) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !strings.HasPrefix(a, "-") || len(a) < 2 {
			return false
		}
		if digits(a[1:]) {
			continue
		}
		for j := 1; j < len(a); j++ {
			switch a[j] {
			case 'q', 'v', 'z':
			case 'r':
				if !allowReverse {
					return false
				}
			case 'n', 'c':
				val := a[j+1:]
				if val == "" {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if a[j] == 'n' {
					if !validHeadTailCount(val, allowPlus) {
						return false
					}
				} else if !validHeadTailByteCount(val, allowPlus) {
					return false
				}
				j = len(a)
			default:
				return false
			}
		}
	}
	return true
}

func stdinGrep(args []string, isRG bool) bool {
	shortBool := "iqvncFEwohxsLlHaPbGUIzT"
	if isRG {
		shortBool = "iqvncFwHoxsSNIPaUlbp0"
	}
	readVal := func(i int, val string, inline bool) (int, string, bool) {
		if inline {
			return i, val, val != ""
		}
		if i+1 >= len(args) {
			return i, "", false
		}
		return i + 1, args[i+1], args[i+1] != ""
	}
	afterEnd, patternSeen := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--ignore-case", "--invert-match", "--line-number", "--count",
				"--files-with-matches", "--files-without-match", "--quiet", "--no-messages",
				"--fixed-strings", "--word-regexp", "--line-regexp", "--only-matching",
				"--no-filename", "--with-filename", "--text", "--binary",
				"--line-buffered", "--byte-offset", "--null", "--null-data":
				if inline {
					return false
				}
			case "--silent", "--extended-regexp", "--perl-regexp", "--basic-regexp",
				"--no-group-separator", "--no-ignore-case", "--initial-tab":
				if isRG || inline {
					return false
				}
			case "--group-separator":
				if isRG {
					return false
				}
				var ok bool
				if i, _, ok = readVal(i, val, inline); !ok {
					return false
				}
			case "--binary-files":
				if isRG {
					return false
				}
				var ok bool
				if i, val, ok = readVal(i, val, inline); !ok || (val != "binary" && val != "without-match" && val != "text") {
					return false
				}
			case "--case-sensitive", "--smart-case", "--no-line-number", "--count-matches",
				"--heading", "--no-heading", "--trim", "--column", "--json", "--pcre2",
				"--multiline", "--multiline-dotall", "--block-buffered", "--no-context-separator",
				"--passthru", "--passthrough", "--crlf", "--no-crlf", "--no-unicode",
				"--no-column", "--stop-on-nonmatch", "--no-follow", "--stats", "--no-stats",
				"--vimgrep", "--include-zero", "--pretty", "--max-columns-preview", "--no-config":
				if !isRG || inline {
					return false
				}
			case "--max-columns":
				if !isRG {
					return false
				}
				var ok bool
				if i, val, ok = readVal(i, val, inline); !ok || !digits(val) {
					return false
				}
			case "--replace", "--context-separator", "--field-context-separator", "--field-match-separator":
				if !isRG {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			case "--color", "--colour":
				if isRG {
					if flag == "--colour" {
						return false
					}
					var ok bool
					if i, val, ok = readVal(i, val, inline); !ok {
						return false
					}
					if val != "never" && val != "auto" && val != "always" && val != "ansi" {
						return false
					}
				} else if inline && val != "never" && val != "auto" && val != "always" {
					return false
				}
			case "--regexp":
				var ok bool
				if i, _, ok = readVal(i, val, inline); !ok {
					return false
				}
				patternSeen = true
			case "--max-count", "--after-context", "--before-context", "--context":
				var ok bool
				if i, val, ok = readVal(i, val, inline); !ok || !digits(val) {
					return false
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			if !isRG && digits(a[1:]) {
				continue
			}
			for j := 1; j < len(a); j++ {
				ch := a[j]
				switch ch {
				case 'e', 'm', 'A', 'B', 'C':
					val := a[j+1:]
					var ok bool
					if i, val, ok = readVal(i, val, val != ""); !ok || (ch != 'e' && !digits(val)) {
						return false
					}
					if ch == 'e' {
						patternSeen = true
					}
					j = len(a)
				case 'M':
					if !isRG {
						return false
					}
					val := a[j+1:]
					var ok bool
					if i, val, ok = readVal(i, val, val != ""); !ok || !digits(val) {
						return false
					}
					j = len(a)
				case 'r':
					if !isRG {
						return false
					}
					if j+1 == len(a) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(a)
				default:
					if strings.IndexByte(shortBool, ch) < 0 {
						return false
					}
				}
			}
			continue
		}
		if patternSeen || a == "" {
			return false
		}
		patternSeen = true
	}
	return patternSeen
}

func stdinAwk(args []string) bool {
	files, sawPostProgDashDash, ok := parseAwkArgs(args)
	return ok && len(files) == 0 && !sawPostProgDashDash
}

// AwkReads reports whether awk args run a safe print-only program over stdin or file operands.
func AwkReads(args []string) bool {
	_, _, ok := parseAwkArgs(args)
	return ok
}

// AwkFiles returns the operands that require path validation for a safe awk invocation.
func AwkFiles(args []string) ([]string, bool) {
	files, sawPostProgDashDash, ok := parseAwkArgs(args)
	if !ok {
		return nil, false
	}
	if sawPostProgDashDash && len(files) > 0 {
		// BSD awk opens a post-program "--" as a literal filename.
		files = append([]string{"--"}, files...)
	}
	return files, true
}

func isValidAwkAssign(s string) bool {
	if strings.ContainsRune(s, 0) {
		return false
	}
	name, _, ok := strings.Cut(s, "=")
	if !ok || name == "" || !isJqIdentStart(name[0]) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if !isJqIdentPart(name[i]) {
			return false
		}
	}
	switch name {
	case "ENVIRON", "ARGV", "ARGC", "PROCINFO", "SYMTAB", "FUNCTAB":
		return false
	}
	return true
}

func parseAwkArgs(args []string) (files []string, sawPostProgDashDash bool, ok bool) {
	if len(args) == 0 {
		return nil, false, false
	}
	afterEnd := false
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case a == "--":
			afterEnd = true
			i++
		case a == "-F" || a == "--field-separator":
			if i+1 >= len(args) || args[i+1] == "" || strings.ContainsRune(args[i+1], 0) {
				return nil, false, false
			}
			i += 2
			continue
		case strings.HasPrefix(a, "-F") && len(a) > 2:
			if strings.ContainsRune(a[2:], 0) {
				return nil, false, false
			}
			i++
			continue
		case strings.HasPrefix(a, "--field-separator="):
			sep := strings.TrimPrefix(a, "--field-separator=")
			if sep == "" || strings.ContainsRune(sep, 0) {
				return nil, false, false
			}
			i++
			continue
		case a == "-v" || a == "--assign":
			if i+1 >= len(args) || !isValidAwkAssign(args[i+1]) {
				return nil, false, false
			}
			i += 2
			continue
		case strings.HasPrefix(a, "-v") && len(a) > 2:
			if !isValidAwkAssign(a[2:]) {
				return nil, false, false
			}
			i++
			continue
		case strings.HasPrefix(a, "--assign="):
			if !isValidAwkAssign(strings.TrimPrefix(a, "--assign=")) {
				return nil, false, false
			}
			i++
			continue
		}
		break
	}
	args = args[i:]
	if len(args) == 0 || (!afterEnd && strings.HasPrefix(args[0], "-")) || !isSafeAwkProgram(args[0]) {
		return nil, false, false
	}
	for _, f := range args[1:] {
		if !afterEnd && f == "--" {
			afterEnd = true
			sawPostProgDashDash = true
			continue
		}
		if !afterEnd && strings.HasPrefix(f, "-") && f != "-" {
			return nil, false, false
		}
		if f == "" || strings.Contains(f, "=") || strings.ContainsRune(f, 0) {
			return nil, false, false
		}
		if !afterEnd && f == "-" {
			continue // Explicit stdin.
		}
		files = append(files, f)
	}
	return files, sawPostProgDashDash, true
}

func stdinSed(args []string) bool {
	files, sawPostPosDashDash, ok := parseSedArgs(args)
	return ok && len(files) == 0 && !sawPostPosDashDash
}

// SedReads reports whether sed args run safe read-only filter scripts over stdin or file operands.
func SedReads(args []string) bool {
	_, _, ok := parseSedArgs(args)
	return ok
}

// SedFiles returns the operands that require path validation for a safe sed invocation.
func SedFiles(args []string) ([]string, bool) {
	files, sawPostPosDashDash, ok := parseSedArgs(args)
	if !ok {
		return nil, false
	}
	if sawPostPosDashDash && len(files) > 0 {
		// BSD sed opens "--" after a positional script or file operand as a literal filename.
		files = append([]string{"--"}, files...)
	}
	return files, true
}

func parseSedArgs(args []string) (files []string, sawPostPosDashDash bool, ok bool) {
	var scripts []string
	hasE := false
	seenPos := false
	hasFile := false
	afterEnd := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterEnd && a == "--" {
			if seenPos || hasFile {
				// BSD sed can open a literal "--" after a positional script or file operand.
				sawPostPosDashDash = true
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			if seenPos || hasFile {
				return nil, false, false
			}
			flag, val, inline := strings.Cut(a, "=")
			switch flag {
			case "--quiet", "--silent", "--regexp-extended", "--unbuffered",
				"--null-data", "--posix", "--sandbox":
				if inline {
					return nil, false, false
				}
			case "--expression":
				if !inline {
					if i+1 >= len(args) {
						return nil, false, false
					}
					i++
					val = args[i]
				}
				hasE = true
				scripts = append(scripts, val)
			default:
				return nil, false, false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			if seenPos || hasFile {
				return nil, false, false
			}
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'n', 'E', 'r', 'u', 'z':
				case 'e':
					val := a[j+1:]
					if val == "" {
						if i+1 >= len(args) {
							return nil, false, false
						}
						i++
						val = args[i]
					}
					hasE = true
					scripts = append(scripts, val)
					j = len(a)
				default:
					return nil, false, false
				}
			}
			continue
		}
		if seenPos || hasE {
			if a == "" || strings.ContainsRune(a, 0) {
				return nil, false, false
			}
			hasFile = true
			files = append(files, a) // BSD sed treats "-" as a filename.
			continue
		}
		seenPos = true
		scripts = append(scripts, a)
	}
	if len(scripts) == 0 {
		return nil, false, false
	}
	for _, sc := range scripts {
		if !isSafeSedFilterScript(sc) {
			return nil, false, false
		}
	}
	return files, sawPostPosDashDash, true
}

func isSafeSedFilterScript(s string) bool {
	if strings.ContainsAny(s, "\r\x00") {
		return false
	}
	skipWS := func(i int) int {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		return i
	}
	scanBracket := func(start int, delim byte) (int, bool) {
		j := start + 1
		if j < len(s) && s[j] == '^' {
			j++
		}
		if j < len(s) && s[j] == ']' {
			j++
		}
		for j < len(s) {
			switch s[j] {
			case '\\':
				if j+1 >= len(s) || s[j+1] == ']' || s[j+1] == delim || s[j+1] == '\n' {
					return len(s), false
				}
				j += 2
			case '\n':
				return len(s), false
			case '[':
				if j+1 < len(s) && (s[j+1] == ':' || s[j+1] == '.' || s[j+1] == '=') {
					if s[j+1] != ':' {
						return len(s), false
					}
					j += 2
					body := j
					closed := false
					for j+1 < len(s) {
						if s[j] == ':' && s[j+1] == ']' {
							switch s[body:j] {
							case "alnum", "alpha", "blank", "cntrl", "digit", "graph",
								"lower", "print", "punct", "space", "upper", "xdigit":
							default:
								return len(s), false
							}
							j += 2
							closed = true
							break
						}
						if s[j] < 'a' || s[j] > 'z' {
							return len(s), false
						}
						j++
					}
					if !closed {
						return len(s), false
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
		return len(s), false
	}
	scanSection := func(start int, delim byte, regex bool) (int, bool) {
		for i := start; i < len(s); i++ {
			switch s[i] {
			case '\\':
				if i+1 >= len(s) || s[i+1] == '\n' {
					return len(s), false
				}
				i++
			case '\n':
				return len(s), false
			case '[':
				if regex {
					next, ok := scanBracket(i, delim)
					if !ok {
						return len(s), false
					}
					i = next - 1
				} else if s[i] == delim {
					return i + 1, true
				}
			default:
				if s[i] == delim {
					return i + 1, true
				}
			}
		}
		return len(s), false
	}
	scanAddr := func(i int) (int, bool) {
		if i >= len(s) {
			return i, false
		}
		switch {
		case s[i] >= '0' && s[i] <= '9':
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			if i < len(s) && s[i] == '~' {
				i++
				if i >= len(s) || s[i] < '0' || s[i] > '9' {
					return i, false
				}
				for i < len(s) && s[i] >= '0' && s[i] <= '9' {
					i++
				}
			}
			return i, true
		case s[i] == '$':
			return i + 1, true
		case s[i] == '/':
			next, ok := scanSection(i+1, '/', true)
			if !ok {
				return len(s), false
			}
			for next < len(s) && (s[next] == 'I' || s[next] == 'M') {
				next++
			}
			return next, true
		case s[i] == '\\':
			if i+1 >= len(s) || strings.IndexByte("|#@:,%!~^=", s[i+1]) < 0 {
				return len(s), false
			}
			next, ok := scanSection(i+2, s[i+1], true)
			if !ok {
				return len(s), false
			}
			for next < len(s) && (s[next] == 'I' || s[next] == 'M') {
				next++
			}
			return next, true
		default:
			return i, false
		}
	}

	depth, cmdCount := 0, 0
	lineStart := true
	for i := 0; i < len(s); {
		for i < len(s) {
			switch s[i] {
			case ' ', '\t':
				i++
				continue
			case '\n':
				lineStart = true
				i++
				continue
			case ';':
				lineStart = false
				i++
				continue
			case '#':
				if !lineStart {
					return false
				}
				for i < len(s) && s[i] != '\n' {
					i++
				}
				continue
			}
			break
		}
		if i >= len(s) {
			break
		}
		if s[i] == '}' {
			if depth == 0 {
				return false
			}
			depth--
			lineStart = false
			i++
			continue
		}
		lineStart = false
		hasAddr := false
		if next, ok := scanAddr(i); ok {
			hasAddr = true
			i = skipWS(next)
			if i < len(s) && s[i] == ',' {
				i = skipWS(i + 1)
				if i < len(s) && (s[i] == '+' || s[i] == '~') {
					i++
					if i >= len(s) || s[i] < '0' || s[i] > '9' {
						return false
					}
					for i < len(s) && s[i] >= '0' && s[i] <= '9' {
						i++
					}
				} else if next2, ok := scanAddr(i); ok {
					i = next2
				} else {
					return false
				}
			}
		} else if s[i] == '/' || s[i] == '\\' {
			return false
		}
		i = skipWS(i)
		if i < len(s) && s[i] == '!' {
			if !hasAddr {
				return false
			}
			i = skipWS(i + 1)
		}
		if i >= len(s) {
			return false
		}
		switch s[i] {
		case '{':
			depth++
			i++
		case 'p', 'P', 'd', 'D', '=', 'n', 'N', 'h', 'H', 'g', 'G', 'x', 'z':
			cmdCount++
			i = skipWS(i + 1)
			if i < len(s) && s[i] != ';' && s[i] != '}' && s[i] != '\n' {
				return false
			}
		case 'q', 'Q':
			cmdCount++
			i = skipWS(i + 1)
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			i = skipWS(i)
			if i < len(s) && s[i] != ';' && s[i] != '}' && s[i] != '\n' {
				return false
			}
		case 's':
			if i+1 >= len(s) || strings.IndexByte("/|#@:,%!~^=", s[i+1]) < 0 {
				return false
			}
			delim := s[i+1]
			next, ok := scanSection(i+2, delim, true)
			if !ok {
				return false
			}
			next, ok = scanSection(next, delim, false)
			if !ok {
				return false
			}
			i = next
			for i < len(s) {
				c := s[i]
				if c == 'g' || c == 'i' || c == 'I' || c == 'm' || c == 'M' || c == 'p' || (c >= '0' && c <= '9') {
					i++
					continue
				}
				break
			}
			cmdCount++
			i = skipWS(i)
			if i < len(s) && s[i] != ';' && s[i] != '}' && s[i] != '\n' {
				return false
			}
		case 'y':
			if i+1 >= len(s) || strings.IndexByte("/|#@:,%!~^=", s[i+1]) < 0 {
				return false
			}
			delim := s[i+1]
			next, ok := scanSection(i+2, delim, false)
			if !ok {
				return false
			}
			next, ok = scanSection(next, delim, false)
			if !ok {
				return false
			}
			cmdCount++
			i = skipWS(next)
			if i < len(s) && s[i] != ';' && s[i] != '}' && s[i] != '\n' {
				return false
			}
		default:
			return false
		}
	}
	return depth == 0 && cmdCount > 0
}
