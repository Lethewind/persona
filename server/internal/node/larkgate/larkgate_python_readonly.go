package larkgate

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	pySubprocessCallRe     = lazyre.New(`\bsubprocess\.(?:run|check_output|check_call|call|Popen)\s*\(`)
	pySubprocessWordRe     = lazyre.New(`\bsubprocess\b`)
	pySubprocessSafeAttrRe = lazyre.New(`^subprocess\.(?:PIPE|DEVNULL|STDOUT|CalledProcessError|TimeoutExpired|SubprocessError)\b`)
	pyImportWordRe         = lazyre.New(`\bimport\b`)
	pyShellArgRe           = lazyre.New(`\bshell\s*=\s*(?:False\b)`)
	pyAnyShellArgRe        = lazyre.New(`\bshell\s*=`)
	pyReadOnlyReachRe      = lazyre.New(`\b(?:os|posix|nt|modules|system|popen\w*|spawn\w*|exec\w*|fork\w*|eval|` +
		`compile|getattr|setattr|delattr|attrgetter|itemgetter|methodcaller|vars|globals|locals|breakpoint|help|pty|ctypes|importlib|runpy|pickle|marshal|` +
		`Formatter|get_field|get_value|posix_spawn\w*|environ|putenv|unsetenv|get_type_hints|ForwardRef|_eval_type|create_subprocess_shell)\b|(?:^|[^\w])_+[A-Za-z]`)
	pyAssignListRe = lazyre.New(`(?m)^([A-Za-z_][A-Za-z0-9_]*)[ \t]*=[ \t]*\[`)
	pyNameRe       = lazyre.New(`\b[A-Za-z_]\w*\b`)
	pyIdentRe      = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// pyReadOnlySafeSubprocessKwargs lists keyword arguments that may accompany a verified read-only
// subprocess.(run|check_output|check_call|call|Popen) argv list. Execution-altering options such as
// env, cwd, executable, preexec_fn, user, group, extra_groups, umask, pass_fds, and **kwargs are
// excluded so they always fail closed.
var pyReadOnlySafeSubprocessKwargs = map[string]bool{
	"capture_output":     true,
	"text":               true,
	"universal_newlines": true,
	"check":              true,
	"shell":              true,
	"encoding":           true,
	"errors":             true,
	"timeout":            true,
	"stdout":             true,
	"stderr":             true,
	"stdin":              true,
	"input":              true,
	"bufsize":            true,
	"close_fds":          true,
}

// pyReadOnlySafeValueFlags lists non-sensitive value flags whose argument in a static read-only lark-cli
// argv list inside an inline Python script may be a Python expression (such as a loop variable or f-string)
// without changing the command's route, actor (--as), profile (--profile), output path (-o/--output), or body.
var pyReadOnlySafeValueFlags = map[string]bool{
	"--spreadsheet-token":       true,
	"--token":                   true,
	"--range":                   true,
	"--ranges":                  true,
	"--sheet-id":                true,
	"--doc-id":                  true,
	"--document-id":             true,
	"--node-token":              true,
	"--wiki-token":              true,
	"--space-id":                true,
	"--folder-token":            true,
	"--app-token":               true,
	"--table-id":                true,
	"--view-id":                 true,
	"--record-id":               true,
	"--chat-id":                 true,
	"--message-id":              true,
	"--thread-id":               true,
	"--user-id":                 true,
	"--open-id":                 true,
	"--page-token":              true,
	"--page-size":               true,
	"--limit":                   true,
	"--query":                   true,
	"-q":                        true,
	"--filter":                  true,
	"--format":                  true,
	"--fields":                  true,
	"--value-render-option":     true,
	"--date-time-render-option": true,
	"--user-id-type":            true,
	"--start-time":              true,
	"--end-time":                true,
}

var pyReadOnlyExtraModules = map[string]bool{
	"subprocess": true,
	"os":         true,
	"tempfile":   true,
}

// ReadOnlyLarkCLIPythonCalls statically checks whether an inline Python segment (`python3 -c ...`, including
// quoted heredocs rewritten by LarkInlineStdinProgram) invokes lark-cli strictly through verified read-only
// subprocess argv lists with no shell execution, no dynamic subcommands, no other subprocesses, and no other
// gated connectors. Any deviation fails closed (returns nil, false).
func ReadOnlyLarkCLIPythonCalls(words []string, gates []proto.CommandGate, risk LarkRisk, opts LarkDownloadOpts) ([]LarkCall, bool) {
	code, ok := inlinePythonCodeArg(words)
	if !ok || !LarkCLIRe.MatchString(code) || GateNamed(gates, code) {
		return nil, false
	}
	bare, ok := PythonWithoutStrings(code)
	if !ok {
		return nil, false
	}
	sourceBare := bare
	bare, ok = PythonOnlySafeOSPath(bare)
	if !ok {
		return nil, false
	}
	// Strip Python comments from bare before structural checks so comments cannot interfere,
	// while still checking full bare for unsafe execution primitives and module-reach tricks (e.g. pathlib.os).
	if pyReadOnlyReachRe.MatchString(bare) ||
		strings.Contains(bare, "*") && regexp.MustCompile(`\bimport\s+\*`).MatchString(bare) {
		return nil, false
	}
	// Every shell=... keyword argument must explicitly be shell=False.
	if len(pyAnyShellArgRe.FindAllStringIndex(bare, -1)) != len(pyShellArgRe.FindAllStringIndex(bare, -1)) {
		return nil, false
	}
	// Restrict every import statement (including inline blocks) to pure stdlib modules plus
	// subprocess/os/tempfile, and disallow aliasing subprocess or `from subprocess import ...`.
	subprocessImportSpans, ok := validReadOnlyPythonImports(bare)
	if !ok {
		return nil, false
	}

	// A named argv may occur only in its definition and verified first-argument
	// positions. Account for every reference instead of guessing mutation syntax.
	assignedLists := collectPythonListAssignments(code, sourceBare)
	uses := make(map[string]int)
	callMatches := pySubprocessCallRe.FindAllStringIndex(code, -1)
	if len(callMatches) == 0 {
		return nil, false
	}
	// Ensure no hidden subprocess calls exist via bare code count parity, and account for every
	// subprocess identifier (rejecting getoutput/getstatusoutput, module aliases, and function aliases).
	bareCallMatches := pySubprocessCallRe.FindAllStringIndex(bare, -1)
	if len(bareCallMatches) != len(callMatches) || !allSubprocessRefsAccounted(bare, subprocessImportSpans, bareCallMatches) {
		return nil, false
	}

	var calls []LarkCall
	coveredSpans := make([][2]int, 0, len(callMatches))
	for _, loc := range callMatches {
		openParen := loc[1] - 1
		closeParen, ok := findMatchingPythonDelim(code, openParen, '(', ')')
		if !ok {
			return nil, false
		}
		argsBody := code[openParen+1 : closeParen]
		firstArg, restArgs, ok := splitFirstPythonArg(argsBody)
		if !ok || !validReadOnlySubprocessRestArgs(restArgs) {
			return nil, false
		}
		trimmed := strings.TrimSpace(firstArg)
		var listText string
		var span [2]int
		switch {
		case strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]"):
			listText = trimmed
			argOffset := openParen + 1 + strings.Index(argsBody, trimmed)
			span = [2]int{argOffset, argOffset + len(trimmed)}
		case pyIdentRe.MatchString(trimmed):
			entry, exists := assignedLists[trimmed]
			if !exists || entry.span[1] > loc[0] {
				return nil, false
			}
			uses[trimmed]++
			listText = entry.text
			span = entry.span
		default:
			return nil, false
		}
		call, ok := parsePythonReadOnlyLarkList(listText, risk, opts)
		if !ok {
			return nil, false
		}
		calls = append(calls, call)
		coveredSpans = append(coveredSpans, span)
	}
	if len(uses) > 0 {
		refs := make(map[string]int, len(uses))
		for _, name := range pyNameRe.FindAllString(sourceBare, -1) {
			if _, tracked := uses[name]; tracked {
				refs[name]++
			}
		}
		for name, calls := range uses {
			if refs[name] != 1+calls { // one definition plus verified calls only
				return nil, false
			}
		}
	}

	// Verify every non-comment occurrence of lark-cli in the script lives inside one of the verified list literals.
	if hasUncoveredLarkCLIRef(code, coveredSpans) {
		return nil, false
	}
	return calls, true
}

func validReadOnlyPythonImports(bare string) ([][2]int, bool) {
	importMatches := LarkPythonImport.FindAllStringSubmatchIndex(bare, -1)
	if len(pyImportWordRe.FindAllStringIndex(bare, -1)) != len(importMatches) {
		return nil, false
	}
	var subprocessImportSpans [][2]int
	for _, m := range importMatches {
		if m[6] >= 0 { // from <mod> import ...
			top, _, _ := strings.Cut(bare[m[8]:m[9]], ".")
			if top == "" || top == "subprocess" || (!LarkPythonPure[top] && !pyReadOnlyExtraModules[top]) {
				return nil, false
			}
			continue
		}
		end := m[1]
		for end < len(bare) && (bare[end] == ' ' || bare[end] == '\t') {
			end++
		}
		if end < len(bare) && bare[end] != '\n' && bare[end] != ';' {
			return nil, false
		}
		hasSubprocess := false
		for _, entry := range strings.Split(bare[m[4]:m[5]], ",") {
			fields := strings.Fields(entry)
			if len(fields) == 0 {
				return nil, false
			}
			for i := 0; i+1 < len(fields); i++ {
				if fields[i] == "as" && fields[i+1] == "subprocess" {
					return nil, false
				}
			}
			top, _, _ := strings.Cut(fields[0], ".")
			if top == "" || (!LarkPythonPure[top] && !pyReadOnlyExtraModules[top]) {
				return nil, false
			}
			if top == "subprocess" {
				if len(fields) != 1 || fields[0] != "subprocess" {
					return nil, false
				}
				hasSubprocess = true
			}
		}
		if hasSubprocess {
			subprocessImportSpans = append(subprocessImportSpans, [2]int{m[0], m[1]})
		}
	}
	return subprocessImportSpans, true
}

func allSubprocessRefsAccounted(bare string, importSpans [][2]int, callMatches [][]int) bool {
	for _, loc := range pySubprocessWordRe.FindAllStringIndex(bare, -1) {
		if loc[0] > 0 && bare[loc[0]-1] == '.' {
			return false
		}
		allowed := false
		for _, sp := range importSpans {
			if loc[0] >= sp[0] && loc[1] <= sp[1] {
				allowed = true
				break
			}
		}
		if !allowed {
			for _, cm := range callMatches {
				if loc[0] == cm[0] {
					allowed = true
					break
				}
			}
		}
		if !allowed {
			if attr := pySubprocessSafeAttrRe.FindStringIndex(bare[loc[0]:]); attr != nil {
				after := loc[0] + attr[1]
				for after < len(bare) && (bare[after] == ' ' || bare[after] == '\t') {
					after++
				}
				if after >= len(bare) || bare[after] != '=' || (after+1 < len(bare) && bare[after+1] == '=') {
					allowed = true
				}
			}
		}
		if !allowed {
			return false
		}
	}
	return true
}

func validReadOnlySubprocessRestArgs(rest string) bool {
	if strings.TrimSpace(maskPythonComments(rest)) == "" {
		return true
	}
	parts, ok := splitPythonTopLevel(rest, ',')
	if !ok {
		return false
	}
	for i, part := range parts {
		arg := strings.TrimSpace(maskPythonComments(part))
		if arg == "" {
			if i == len(parts)-1 {
				continue
			}
			return false
		}
		if strings.HasPrefix(arg, "*") {
			return false
		}
		key, val, hasEq := strings.Cut(arg, "=")
		if !hasEq {
			return false
		}
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if !pyIdentRe.MatchString(key) || val == "" || strings.HasPrefix(val, "=") {
			return false
		}
		if !pyReadOnlySafeSubprocessKwargs[key] {
			return false
		}
		if key == "shell" && val != "False" {
			return false
		}
	}
	return true
}

func inlinePythonCodeArg(words []string) (string, bool) {
	if len(words) < 3 || !strings.HasPrefix(filepath.Base(words[0]), "python") || !LarkInterpreter.MatchString(filepath.Base(words[0])) {
		return "", false
	}
	for i := 1; i < len(words); i++ {
		switch w := words[i]; {
		case w == "-c" && i+1 < len(words):
			for _, a := range words[i+2:] {
				if strings.ContainsAny(a, "|<>&") {
					return "", false
				}
			}
			return words[i+1], words[i+1] != ""
		case !LarkPythonStdinFlags.MatchString(w):
			return "", false
		}
	}
	return "", false
}

type pyListAssign struct {
	text string
	span [2]int
}

func collectPythonListAssignments(code, bare string) map[string]pyListAssign {
	out := map[string]pyListAssign{}
	// Only a complete, top-level literal assignment is supported. Cross-check
	// against executable code so quoted examples cannot supply a definition.
	raw := pyAssignListRe.FindAllStringSubmatchIndex(code, -1)
	defs := pyAssignListRe.FindAllStringSubmatch(bare, -1)
	if len(raw) != len(defs) {
		return nil
	}
	for i, loc := range raw {
		name := code[loc[2]:loc[3]]
		if name != defs[i][1] {
			return nil
		}
		openBracket := loc[1] - 1
		closeBracket, ok := findMatchingPythonDelim(code, openBracket, '[', ']')
		if !ok {
			continue
		}
		tail, _, _ := strings.Cut(code[closeBracket+1:], "\n")
		tail = strings.TrimSpace(tail)
		if tail != "" && !strings.HasPrefix(tail, "#") {
			continue
		}
		out[name] = pyListAssign{
			text: code[openBracket : closeBracket+1],
			span: [2]int{openBracket, closeBracket + 1},
		}
	}
	return out
}

func parsePythonReadOnlyLarkList(listText string, risk LarkRisk, opts LarkDownloadOpts) (LarkCall, bool) {
	if len(listText) < 2 || listText[0] != '[' || listText[len(listText)-1] != ']' {
		return LarkCall{}, false
	}
	elems, ok := splitPythonTopLevel(listText[1:len(listText)-1], ',')
	if !ok || len(elems) < 2 {
		return LarkCall{}, false
	}
	// Strip trailing empty element from trailing comma `[a, b,]`.
	if len(elems) > 0 && strings.TrimSpace(elems[len(elems)-1]) == "" {
		elems = elems[:len(elems)-1]
	}
	if len(elems) < 2 {
		return LarkCall{}, false
	}
	exe, ok := unquotePythonPlainString(elems[0])
	if !ok || !IsLarkCLI(exe) {
		return LarkCall{}, false
	}
	args := make([]string, 0, len(elems)-1)
	prevFlag := ""
	for i := 1; i < len(elems); i++ {
		raw := strings.TrimSpace(elems[i])
		if raw == "" {
			return LarkCall{}, false
		}
		// Reject starred unpacking (*extra) which can inject arbitrary flags or subcommands.
		if strings.HasPrefix(raw, "*") {
			return LarkCall{}, false
		}
		if lit, isLit := unquotePythonPlainString(raw); isLit {
			// Reject shell expansion syntax inside static args just like ParseLarkCLI.
			args = append(args, lit)
			if strings.HasPrefix(lit, "-") && !strings.Contains(lit, "=") {
				prevFlag = lit
			} else {
				prevFlag = ""
			}
			continue
		}
		// Non-literal Python expression: ONLY permitted as the value immediately following a safe read flag
		// (never in command/subcommand slots and never for --as, --profile, -o/--output, --data, --body, etc.).
		if prevFlag == "" || !pyReadOnlySafeValueFlags[prevFlag] {
			return LarkCall{}, false
		}
		args = append(args, "__py_value__")
		prevFlag = ""
	}
	c, deny, ok := ParseLarkCLIArgsWithOpts(args, risk, opts, true)
	if !ok || deny != "" || !c.CliRead() || c.Unverified || c.IsCLIResourceDownload() || LarkCallOutboundMessage(c) {
		return LarkCall{}, false
	}
	// Never allow `lark-cli api` through this Python heuristic when any argument was dynamic.
	if len(args) > 0 && strings.EqualFold(args[0], "api") && strings.Contains(strings.Join(args, " "), "__py_value__") {
		return LarkCall{}, false
	}
	return c, true
}

// unquotePythonPlainString parses a plain (non-f-string, non-bytes) single- or double-quoted Python string literal.
func unquotePythonPlainString(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) < 2 {
		return "", false
	}
	rawStr := false
	if (s[0] == 'r' || s[0] == 'R') && (s[1] == '\'' || s[1] == '"') {
		rawStr = true
		s = s[1:]
	}
	if len(s) < 2 || (s[0] != '\'' && s[0] != '"') {
		return "", false
	}
	q := s[0]
	// Reject triple-quoted strings for simplicity/safety.
	if len(s) >= 6 && s[1] == q && s[2] == q {
		return "", false
	}
	if s[len(s)-1] != q {
		return "", false
	}
	inner := s[1 : len(s)-1]
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		ch := inner[i]
		if ch == '\n' || ch == '\r' {
			return "", false
		}
		if ch == q {
			return "", false // adjacent/concatenated literals like "a" "b"
		}
		if ch == '\\' && !rawStr {
			if i+1 >= len(inner) {
				return "", false
			}
			i++
			switch inner[i] {
			case '\\', '\'', '"':
				b.WriteByte(inner[i])
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				return "", false
			}
			continue
		}
		b.WriteByte(ch)
	}
	return b.String(), true
}

func findMatchingPythonDelim(code string, openIdx int, openCh, closeCh byte) (int, bool) {
	if openIdx < 0 || openIdx >= len(code) || code[openIdx] != openCh {
		return -1, false
	}
	depth := 0
	for i := openIdx; i < len(code); {
		ch := code[i]
		if ch == '#' {
			for i < len(code) && code[i] != '\n' {
				i++
			}
			continue
		}
		if end, ok := skipPythonString(code, i); ok {
			i = end
			continue
		}
		switch ch {
		case '(', '[', '{':
			if ch == openCh {
				depth++
			} else {
				// Track nested delimiters generically by matching recursively.
				match := byte(')')
				if ch == '[' {
					match = ']'
				} else if ch == '{' {
					match = '}'
				}
				end, ok := findMatchingPythonDelim(code, i, ch, match)
				if !ok {
					return -1, false
				}
				i = end + 1
				continue
			}
		case closeCh:
			depth--
			if depth == 0 {
				return i, true
			}
		}
		i++
	}
	return -1, false
}

func skipPythonString(code string, i int) (int, bool) {
	start := i
	// Optional prefix (r, f, b, u, rf, fr, etc., up to 2 letters) followed by quote.
	for j := 0; j < 2 && i < len(code); j++ {
		c := code[i]
		if c == 'r' || c == 'R' || c == 'f' || c == 'F' || c == 'b' || c == 'B' || c == 'u' || c == 'U' {
			i++
		} else {
			break
		}
	}
	if i >= len(code) || (code[i] != '\'' && code[i] != '"') {
		return start, false
	}
	q := code[i]
	triple := i+2 < len(code) && code[i+1] == q && code[i+2] == q
	if triple {
		i += 3
		for i+2 < len(code) {
			if code[i] == '\\' {
				i += 2
				continue
			}
			if code[i] == q && code[i+1] == q && code[i+2] == q {
				return i + 3, true
			}
			i++
		}
		return len(code), true
	}
	i++
	for i < len(code) {
		if code[i] == '\\' {
			i += 2
			continue
		}
		if code[i] == q {
			return i + 1, true
		}
		i++
	}
	return len(code), true
}

func splitFirstPythonArg(body string) (first, rest string, ok bool) {
	parts, ok := splitPythonTopLevel(body, ',')
	if !ok || len(parts) == 0 {
		return "", "", false
	}
	if len(parts) == 1 {
		return parts[0], "", true
	}
	return parts[0], strings.Join(parts[1:], ","), true
}

func splitPythonTopLevel(s string, sep byte) ([]string, bool) {
	var parts []string
	depthParen, depthBrack, depthBrace := 0, 0, 0
	start := 0
	for i := 0; i < len(s); {
		ch := s[i]
		if ch == '#' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if end, ok := skipPythonString(s, i); ok {
			i = end
			continue
		}
		switch ch {
		case '(':
			depthParen++
		case ')':
			depthParen--
		case '[':
			depthBrack++
		case ']':
			depthBrack--
		case '{':
			depthBrace++
		case '}':
			depthBrace--
		default:
			if ch == sep && depthParen == 0 && depthBrack == 0 && depthBrace == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
		if depthParen < 0 || depthBrack < 0 || depthBrace < 0 {
			return nil, false
		}
		i++
	}
	if depthParen != 0 || depthBrack != 0 || depthBrace != 0 {
		return nil, false
	}
	parts = append(parts, s[start:])
	return parts, true
}

func hasUncoveredLarkCLIRef(code string, covered [][2]int) bool {
	// Mask comments with spaces (preserving byte offsets) before scanning for lark-cli references.
	masked := maskPythonComments(code)
	for _, loc := range LarkCLINamed.FindAllStringIndex(masked, -1) {
		inCovered := false
		for _, span := range covered {
			if loc[0] >= span[0] && loc[1] <= span[1] {
				inCovered = true
				break
			}
		}
		if !inCovered {
			return true
		}
	}
	return false
}

func maskPythonComments(code string) string {
	buf := []byte(code)
	for i := 0; i < len(buf); {
		if end, ok := skipPythonString(code, i); ok {
			i = end
			continue
		}
		if buf[i] == '#' {
			for i < len(buf) && buf[i] != '\n' {
				buf[i] = ' '
				i++
			}
			continue
		}
		i++
	}
	return string(buf)
}
