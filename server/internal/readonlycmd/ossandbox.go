package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/shellread"
)

// EvaluateOSSandboxBash evaluates a Bash tool invocation when the runtime already enforces
// an OS-level read-only filesystem sandbox (such as Landlock, Seatbelt, or Agy readonly_sandbox).
// Rather than re-running a brittle static command allowlist on top of the kernel sandbox,
// it enforces only the two non-filesystem redlines that an OS read-only mount cannot prevent:
//  1. Raw personad JSON-RPC/stdio bypass attempts (PersonadJSONRPCBypass).
//  2. Reads of protected credential/secret paths (.ssh, .aws, .persona/hub.json, .env, *.pem, etc.).
func EvaluateOSSandboxBash(toolInput json.RawMessage, cwd string, stateDirs ...string) Verdict {
	rawCmd, ok := shellread.InputCommand(toolInput, false)
	if !ok {
		return Verdict{Code: "deny_command_unproven", Subject: "Bash"}
	}
	var line string
	if json.Unmarshal(rawCmd, &line) != nil || strings.TrimSpace(line) == "" {
		return Verdict{Code: "deny_command_unproven", Subject: "Bash"}
	}
	if shellread.PersonadJSONRPCBypass(line) {
		return Verdict{Code: "deny_shell_syntax", Subject: "personad"}
	}
	// Commands already proven read-only by the AST-verified static classifier (with shell
	// globs disabled so unquoted globs on non-file utilities still hit the path scanner)
	// understand argument roles (jq field paths, search patterns, regexes, --grep) and
	// validate every actual file/redirect operand against protected and credential paths.
	if evaluateStaticForOSSandbox(toolInput, cwd, stateDirs...).Allowed {
		return Verdict{Allowed: true}
	}
	if osSandboxCommandTouchesProtected(line, cwd, stateDirs...) {
		return Verdict{Code: "deny_protected_path", Subject: "Bash"}
	}
	return Verdict{Allowed: true}
}

func evaluateStaticForOSSandbox(toolInput json.RawMessage, cwd string, stateDirs ...string) Verdict {
	policy, ok := localScope(cwd, stateDirs...)
	if !ok {
		return Verdict{Code: "deny_protected_path", Subject: "Bash"}
	}
	policy.logicalRoot = cwd
	return policy.evaluatePathsWithGlob(toolInput, policy.root, nil, func(file string) bool {
		return workspaceFile(file, policy.root)
	}, false)
}

func isHarmlessDevicePath(p string) bool {
	switch filepath.ToSlash(filepath.Clean(p)) {
	case "/dev/null", "/dev/stdin", "/dev/stdout", "/dev/stderr", "/dev/zero":
		return true
	}
	return false
}

const (
	osSandboxMaxBraceExpansions = 32
	osSandboxMaxGlobMatches     = 256
)

type osSandboxWord struct {
	text             string
	hasUnquotedGlob  bool
	hasUnquotedBrace bool
}

const (
	osSandboxTokWord uint8 = iota
	osSandboxTokSeq
	osSandboxTokPipe
	osSandboxTokBg
	osSandboxTokLParen
	osSandboxTokRParen
	osSandboxTokBacktickOpen
	osSandboxTokBacktickClose
	osSandboxTokRedir
	osSandboxTokFailClosed
)

type osSandboxToken struct {
	kind uint8
	word osSandboxWord
}

func isOSSandboxWordSep(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', ';', '|', '&', '(', ')', '<', '>', '`':
		return true
	}
	return false
}

// extractOSSandboxShellWords reconstructs shell words by merging adjacent quoted,
// ANSI-C ($'...'), and backslash-escaped segments so quote-splitting (.""env),
// escapes (.\env), and hex/octal $'...' sequences cannot hide protected paths.
func extractOSSandboxShellWords(line string) []osSandboxWord {
	tokens := extractOSSandboxShellTokens(line)
	words := make([]osSandboxWord, 0, len(tokens))
	for _, tok := range tokens {
		if tok.kind == osSandboxTokWord {
			words = append(words, tok.word)
		}
	}
	return words
}

const osSandboxMaxBacktickDepth = 8

func scanOSSandboxBacktickBody(line string, start int, inDoubleQuote bool) (string, int) {
	var b strings.Builder
	n := len(line)
	i := start
	for i < n {
		c := line[i]
		if c == '`' {
			return b.String(), i + 1
		}
		if c == '\\' && i+1 < n {
			next := line[i+1]
			if next == '\n' {
				i += 2
				continue
			}
			if next == '$' || next == '`' || next == '\\' || (inDoubleQuote && next == '"') {
				b.WriteByte(next)
				i += 2
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String(), n
}

func extractOSSandboxShellTokens(line string) []osSandboxToken {
	tokens, _ := extractOSSandboxShellTokensUntil(line, 0, false, 0)
	return tokens
}

func extractOSSandboxShellTokensUntil(line string, start int, stopAtRParen bool, btDepth int) ([]osSandboxToken, int) {
	if btDepth >= osSandboxMaxBacktickDepth {
		return []osSandboxToken{{kind: osSandboxTokFailClosed}}, len(line)
	}
	var tokens []osSandboxToken
	n := len(line)
	parenDepth := 0
	for i := start; i < n; {
		for i < n && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r') {
			i++
		}
		if i >= n {
			break
		}
		if line[i] == '#' {
			for i < n && line[i] != '\n' {
				i++
			}
			continue
		}
		switch line[i] {
		case '\n':
			tokens = append(tokens, osSandboxToken{kind: osSandboxTokSeq})
			i++
			continue
		case ';':
			tokens = append(tokens, osSandboxToken{kind: osSandboxTokSeq})
			if i+1 < n && line[i+1] == ';' {
				i += 2
			} else {
				i++
			}
			continue
		case '(':
			tokens = append(tokens, osSandboxToken{kind: osSandboxTokLParen})
			parenDepth++
			i++
			continue
		case ')':
			tokens = append(tokens, osSandboxToken{kind: osSandboxTokRParen})
			if stopAtRParen && parenDepth == 0 {
				return tokens, i + 1
			}
			if parenDepth > 0 {
				parenDepth--
			}
			i++
			continue
		case '`':
			var body string
			body, i = scanOSSandboxBacktickBody(line, i+1, false)
			tokens = append(tokens, osSandboxToken{kind: osSandboxTokBacktickOpen})
			inner, _ := extractOSSandboxShellTokensUntil(body, 0, false, btDepth+1)
			tokens = append(tokens, inner...)
			tokens = append(tokens, osSandboxToken{kind: osSandboxTokBacktickClose})
			continue
		case '|':
			if i+1 < n && line[i+1] == '|' {
				tokens = append(tokens, osSandboxToken{kind: osSandboxTokSeq})
				i += 2
			} else if i+1 < n && line[i+1] == '&' {
				tokens = append(tokens, osSandboxToken{kind: osSandboxTokPipe})
				i += 2
			} else {
				tokens = append(tokens, osSandboxToken{kind: osSandboxTokPipe})
				i++
			}
			continue
		case '&':
			if i+1 < n && line[i+1] == '&' {
				tokens = append(tokens, osSandboxToken{kind: osSandboxTokSeq})
				i += 2
			} else if i+1 < n && line[i+1] == '>' {
				tokens = append(tokens, osSandboxToken{kind: osSandboxTokRedir})
				i += 2
				if i < n && line[i] == '>' {
					i++
				}
			} else {
				tokens = append(tokens, osSandboxToken{kind: osSandboxTokBg})
				i++
			}
			continue
		case '<', '>':
			op := line[i]
			tokens = append(tokens, osSandboxToken{kind: osSandboxTokRedir})
			i++
			if i < n && (line[i] == op || line[i] == '&' || (op == '>' && line[i] == '|') || (op == '<' && line[i] == '>')) {
				i++
				if op == '<' && i < n && line[i] == '<' {
					i++
				}
			}
			continue
		}
		var b strings.Builder
		var w osSandboxWord
		allDigits := true
		unquoted := true
		for i < n && !isOSSandboxWordSep(line[i]) {
			c := line[i]
			switch c {
			case '\\':
				unquoted = false
				if i+1 < n {
					if line[i+1] == '\n' {
						i += 2
						continue
					}
					b.WriteByte(line[i+1])
					i += 2
				} else {
					b.WriteByte(c)
					i++
				}
			case '\'':
				unquoted = false
				i++
				for i < n && line[i] != '\'' {
					b.WriteByte(line[i])
					i++
				}
				if i < n {
					i++
				}
			case '"':
				unquoted = false
				i++
				for i < n && line[i] != '"' {
					if line[i] == '\\' && i+1 < n {
						next := line[i+1]
						if next == '"' || next == '\\' || next == '$' || next == '`' {
							b.WriteByte(next)
							i += 2
							continue
						}
						if next == '\n' {
							i += 2
							continue
						}
					}
					if line[i] == '$' && i+1 < n && line[i+1] == '(' && !(i+2 < n && line[i+2] == '(') {
						if b.Len() > 0 {
							tokens = append(tokens, osSandboxToken{
								kind: osSandboxTokWord,
								word: osSandboxWord{text: b.String()},
							})
							b.Reset()
						}
						tokens = append(tokens, osSandboxToken{kind: osSandboxTokLParen})
						var inner []osSandboxToken
						inner, i = extractOSSandboxShellTokensUntil(line, i+2, true, btDepth)
						tokens = append(tokens, inner...)
						continue
					}
					if line[i] == '`' {
						if b.Len() > 0 {
							tokens = append(tokens, osSandboxToken{
								kind: osSandboxTokWord,
								word: osSandboxWord{text: b.String()},
							})
							b.Reset()
						}
						var body string
						body, i = scanOSSandboxBacktickBody(line, i+1, true)
						tokens = append(tokens, osSandboxToken{kind: osSandboxTokBacktickOpen})
						inner, _ := extractOSSandboxShellTokensUntil(body, 0, false, btDepth+1)
						tokens = append(tokens, inner...)
						tokens = append(tokens, osSandboxToken{kind: osSandboxTokBacktickClose})
						continue
					}
					b.WriteByte(line[i])
					i++
				}
				if i < n {
					i++
				}
			case '$':
				if i+1 < n && line[i+1] == '\'' {
					unquoted = false
					i += 2
					i = decodeANSICQuoted(line, i, &b)
					continue
				}
				allDigits = false
				b.WriteByte(c)
				i++
			default:
				if c < '0' || c > '9' {
					allDigits = false
				}
				if c == '*' || c == '?' || c == '[' {
					w.hasUnquotedGlob = true
				} else if c == '{' {
					w.hasUnquotedBrace = true
				}
				b.WriteByte(c)
				i++
			}
		}
		w.text = b.String()
		if w.text != "" {
			if allDigits && unquoted && i < n && (line[i] == '<' || line[i] == '>') {
				continue
			}
			tokens = append(tokens, osSandboxToken{kind: osSandboxTokWord, word: w})
		}
	}
	return tokens, n
}

func decodeANSICQuoted(s string, i int, b *strings.Builder) int {
	n := len(s)
	for i < n && s[i] != '\'' {
		if s[i] != '\\' || i+1 >= n {
			b.WriteByte(s[i])
			i++
			continue
		}
		i++
		switch s[i] {
		case 'a':
			b.WriteByte('\a')
			i++
		case 'b':
			b.WriteByte('\b')
			i++
		case 'e', 'E':
			b.WriteByte(0x1b)
			i++
		case 'f':
			b.WriteByte('\f')
			i++
		case 'n':
			b.WriteByte('\n')
			i++
		case 'r':
			b.WriteByte('\r')
			i++
		case 't':
			b.WriteByte('\t')
			i++
		case 'v':
			b.WriteByte('\v')
			i++
		case '\\', '\'', '"', '?':
			b.WriteByte(s[i])
			i++
		case 'x':
			i++
			start := i
			for i < n && i-start < 2 && isHexDigit(s[i]) {
				i++
			}
			if i > start {
				if v, err := strconv.ParseUint(s[start:i], 16, 8); err == nil {
					b.WriteByte(byte(v))
				}
			} else {
				b.WriteString(`\x`)
			}
		case 'u', 'U':
			maxLen := 4
			if s[i] == 'U' {
				maxLen = 8
			}
			esc := s[i]
			i++
			start := i
			for i < n && i-start < maxLen && isHexDigit(s[i]) {
				i++
			}
			if i > start {
				if v, err := strconv.ParseUint(s[start:i], 16, 32); err == nil {
					b.WriteRune(rune(v))
				}
			} else {
				b.WriteByte('\\')
				b.WriteByte(esc)
			}
		case '0', '1', '2', '3', '4', '5', '6', '7':
			start := i
			for i < n && i-start < 3 && s[i] >= '0' && s[i] <= '7' {
				i++
			}
			if v, err := strconv.ParseUint(s[start:i], 8, 8); err == nil {
				b.WriteByte(byte(v))
			}
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
			i++
		}
	}
	if i < n && s[i] == '\'' {
		i++
	}
	return i
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// expandOSSandboxBraces expands simple bash comma-brace expressions ({a,b}) up to
// a bounded budget so patterns like .{e,x}nv or ~/.{ssh,aws}/id_ed25519 are checked.
func expandOSSandboxBraces(word string, depth int) []string {
	if depth > 2 {
		return []string{word}
	}
	open := strings.IndexByte(word, '{')
	if open < 0 {
		return []string{word}
	}
	level := 0
	closeIdx := -1
	var parts []string
	partStart := open + 1
	for i := open; i < len(word); i++ {
		switch word[i] {
		case '{':
			level++
		case '}':
			level--
			if level == 0 {
				parts = append(parts, word[partStart:i])
				closeIdx = i
			}
		case ',':
			if level == 1 {
				parts = append(parts, word[partStart:i])
				partStart = i + 1
			}
		}
		if closeIdx >= 0 {
			break
		}
	}
	if closeIdx < 0 || len(parts) < 2 {
		return []string{word}
	}
	prefix := word[:open]
	suffix := word[closeIdx+1:]
	out := make([]string, 0, min(len(parts), osSandboxMaxBraceExpansions))
	for _, p := range parts {
		for _, expanded := range expandOSSandboxBraces(prefix+p+suffix, depth+1) {
			out = append(out, expanded)
			if len(out) >= osSandboxMaxBraceExpansions {
				return out
			}
		}
	}
	return out
}

func joinRawPath(base, rel string) string {
	if base == "" {
		return rel
	}
	if strings.HasSuffix(base, string(filepath.Separator)) {
		return base + rel
	}
	return base + string(filepath.Separator) + rel
}

func isOSSandboxCmdPrefixKeyword(word string) bool {
	switch word {
	case "{", "!", "if", "then", "else", "elif", "while", "until", "do", "time", "builtin", "command":
		return true
	}
	return false
}

func isOSSandboxFlagPrefixCmd(word string) bool {
	switch word {
	case "command", "builtin", "time":
		return true
	}
	return false
}

func appendUniqueDir(dirs []string, dir string) []string {
	if dir == "" {
		return dirs
	}
	for _, existing := range dirs {
		if existing == dir {
			return dirs
		}
	}
	if len(dirs) >= 8 {
		return dirs
	}
	return append(dirs, dir)
}

func cloneDirs(dirs []string) []string {
	if len(dirs) == 0 {
		return nil
	}
	out := make([]string, len(dirs))
	copy(out, dirs)
	return out
}

func isOSSandboxShellCmd(word string) bool {
	switch filepath.Base(word) {
	case "sh", "bash", "dash", "ash", "zsh", "ksh":
		return true
	}
	return false
}

func extractOSSandboxShellCScript(args []osSandboxWord) (string, bool) {
	sawC := false
	idx := 0
	for idx < len(args) {
		arg := args[idx].text
		if arg == "--" {
			idx++
			break
		}
		if arg == "-" || (!strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "+")) {
			break
		}
		if arg == "-o" || arg == "+o" || arg == "-O" || arg == "+O" || arg == "--rcfile" || arg == "--init-file" {
			idx += 2
			continue
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(arg[1:], 'c') {
			sawC = true
		}
		idx++
	}
	if !sawC || idx >= len(args) {
		return "", false
	}
	return args[idx].text, true
}

func extractOSSandboxEvalScript(args []osSandboxWord) (string, bool) {
	idx := 0
	if idx < len(args) && args[idx].text == "--" {
		idx++
	}
	if idx >= len(args) {
		return "", false
	}
	parts := make([]string, 0, len(args)-idx)
	for ; idx < len(args); idx++ {
		parts = append(parts, args[idx].text)
	}
	script := strings.Join(parts, " ")
	if strings.TrimSpace(script) == "" {
		return "", false
	}
	return script, true
}

func osSandboxCommandTouchesProtected(line, cwd string, stateDirs ...string) bool {
	policy := scope{rootHint: cwd}
	if cwd != "" {
		if loc, ok := localScope(cwd, stateDirs...); ok {
			policy = loc
		} else if readonlyGuardedDir(policy.mask(cwd)) {
			return true
		}
	}
	home, _ := os.UserHomeDir()
	var initialDirs []string
	if cwd != "" {
		initialDirs = []string{cwd}
	}
	touches, _ := osSandboxCommandTouchesProtectedAt(line, cwd, policy, home, stateDirs, initialDirs, 0)
	return touches
}

func osSandboxCommandTouchesProtectedAt(line, cwd string, policy scope, home string, stateDirs []string, initialDirs []string, depth int) (bool, []string) {
	if depth >= 4 {
		return true, nil
	}
	checkStateDirs := func(target, phys string, hasPhys bool) bool {
		for _, dir := range stateDirs {
			if dir == "" {
				continue
			}
			resolvedDir := dir
			if p, ok := physicalPath(dir); ok {
				resolvedDir = p
			}
			inManagedRoot := policy.local() && policy.managedStateFor(policy.root) == resolvedDir
			if within(target, dir) && !(inManagedRoot && within(target, policy.root)) {
				return true
			}
			if hasPhys && within(phys, resolvedDir) && !(inManagedRoot && within(phys, policy.root)) {
				return true
			}
		}
		return false
	}
	checkResolvedPath := func(target string) bool {
		if isHarmlessDevicePath(target) {
			return false
		}
		if protected(policy.mask(target)) || readonlyGuardedDir(policy.mask(target)) {
			return true
		}
		phys, hasPhys := physicalPath(target)
		if hasPhys && !isHarmlessDevicePath(phys) && (protected(policy.mask(phys)) || readonlyGuardedDir(policy.mask(phys))) {
			return true
		}
		return checkStateDirs(target, phys, hasPhys)
	}
	checkCandidateInDir := func(cand string, allowGlob bool, baseDir string, checkBare bool) bool {
		if cand == "" || isHarmlessDevicePath(cand) {
			return false
		}
		expanded := cand
		if home != "" {
			if expanded == "~" {
				expanded = home
			} else if strings.HasPrefix(expanded, "~/") {
				expanded = joinRawPath(home, strings.TrimPrefix(expanded, "~/"))
			}
			expanded = strings.ReplaceAll(expanded, "$HOME", home)
			expanded = strings.ReplaceAll(expanded, "${HOME}", home)
		}
		if baseDir != "" {
			expanded = strings.ReplaceAll(expanded, "$PWD", baseDir)
			expanded = strings.ReplaceAll(expanded, "${PWD}", baseDir)
		} else if cwd != "" {
			expanded = strings.ReplaceAll(expanded, "$PWD", cwd)
			expanded = strings.ReplaceAll(expanded, "${PWD}", cwd)
		}
		if isHarmlessDevicePath(expanded) {
			return false
		}
		masked := policy.mask(expanded)
		if protected(masked) || readonlyGuardedDir(masked) {
			return true
		}
		if allowGlob && strings.ContainsAny(expanded, "*?[") {
			pattern := expanded
			if !filepath.IsAbs(pattern) && baseDir != "" {
				pattern = joinRawPath(baseDir, pattern)
			}
			if matches, err := filepath.Glob(pattern); err == nil {
				for i, match := range matches {
					if i >= osSandboxMaxGlobMatches {
						break
					}
					if checkResolvedPath(match) {
						return true
					}
				}
			}
		}
		if strings.Contains(expanded, "/") {
			target := expanded
			if !filepath.IsAbs(target) && baseDir != "" {
				target = joinRawPath(baseDir, target)
			}
			return checkResolvedPath(target)
		}
		// Bare relative filename in baseDir: guard symlinks pointing to protected/credential/state paths,
		// and when baseDir != cwd check resolved paths relative to baseDir.
		if baseDir != "" && !strings.HasPrefix(expanded, "-") {
			target := joinRawPath(baseDir, expanded)
			if checkBare {
				if checkResolvedPath(target) {
					return true
				}
			}
			if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
				phys, hasPhys := physicalPath(target)
				if !hasPhys {
					return true
				}
				if !isHarmlessDevicePath(phys) && (protected(policy.mask(phys)) || readonlyGuardedDir(policy.mask(phys))) {
					return true
				}
				if checkStateDirs(target, phys, hasPhys) {
					return true
				}
			}
		}
		return false
	}
	checkCandidate := func(cand string, allowGlob bool, activeDirs []string) bool {
		checkedCwd := false
		for _, dir := range activeDirs {
			if dir == "" {
				continue
			}
			if dir == cwd {
				checkedCwd = true
				if checkCandidateInDir(cand, allowGlob, cwd, false) {
					return true
				}
			} else if checkCandidateInDir(cand, allowGlob, dir, true) {
				return true
			}
		}
		if !checkedCwd {
			return checkCandidateInDir(cand, allowGlob, cwd, false)
		}
		return false
	}
	checkWithEquals := func(tok string, allowGlob bool, activeDirs []string) bool {
		if checkCandidate(tok, allowGlob, activeDirs) {
			return true
		}
		for rest := tok; ; {
			_, rhs, hasEq := strings.Cut(rest, "=")
			if !hasEq {
				break
			}
			if checkCandidate(rhs, allowGlob, activeDirs) {
				return true
			}
			rest = rhs
		}
		return false
	}

	type dirFrame struct {
		activeDirs      []string
		prevDirs        []string
		pipelineBaseDir []string
		inPipeline      bool
	}
	state := dirFrame{activeDirs: cloneDirs(initialDirs)}
	var scopeStack []dirFrame
	var pushdStack [][]string
	cmdStartDirs := cloneDirs(state.activeDirs)
	atCmdStart := true
	prefixCmd := ""
	prefixEndOfOpts := false
	skipRedirTarget := false
	pendingCmd := ""
	var pendingArgs []osSandboxWord

	applyDirChange := func(cmd string, args []osSandboxWord) bool {
		if cmd == "popd" {
			if len(pushdStack) > 0 {
				state.prevDirs = state.activeDirs
				state.activeDirs = pushdStack[len(pushdStack)-1]
				pushdStack = pushdStack[:len(pushdStack)-1]
			}
			return false
		}
		physicalMode := false
		endOfOpts := false
		noChdir := false
		var targetWord *osSandboxWord
		for idx := range args {
			arg := args[idx].text
			if !endOfOpts && arg == "--" {
				endOfOpts = true
				continue
			}
			if !endOfOpts && arg != "-" && strings.HasPrefix(arg, "-") {
				if cmd == "pushd" && arg == "-n" {
					noChdir = true
					continue
				}
				for j := 1; j < len(arg); j++ {
					switch arg[j] {
					case 'P':
						physicalMode = true
					case 'L':
						physicalMode = false
					case 'e', '@':
					default:
						return true
					}
				}
				continue
			}
			if cmd == "pushd" && !endOfOpts && strings.HasPrefix(arg, "+") {
				return true
			}
			if targetWord == nil {
				targetWord = &args[idx]
			} else {
				return true
			}
		}
		if noChdir {
			return false
		}
		var nextDirs []string
		if targetWord == nil {
			if cmd == "pushd" {
				if len(pushdStack) == 0 {
					return false
				}
				top := pushdStack[len(pushdStack)-1]
				pushdStack[len(pushdStack)-1] = state.activeDirs
				state.prevDirs = state.activeDirs
				state.activeDirs = top
				return false
			}
			if home == "" {
				return true
			}
			if checkResolvedPath(home) {
				return true
			}
			physHome, hasPhys := physicalPath(home)
			if !hasPhys {
				return true
			}
			if !physicalMode {
				lexHome := filepath.Clean(home)
				if lexHome != home && checkResolvedPath(lexHome) {
					return true
				}
				nextDirs = appendUniqueDir(nextDirs, lexHome)
			}
			nextDirs = appendUniqueDir(nextDirs, physHome)
		} else {
			if targetWord.hasUnquotedBrace || targetWord.hasUnquotedGlob {
				return true
			}
			rawArg := targetWord.text
			if rawArg == "-" {
				if len(state.prevDirs) == 0 {
					return true
				}
				for _, prev := range state.prevDirs {
					if checkResolvedPath(prev) {
						return true
					}
					physPrev, hasPhys := physicalPath(prev)
					if !hasPhys {
						return true
					}
					if !physicalMode {
						nextDirs = appendUniqueDir(nextDirs, filepath.Clean(prev))
					}
					nextDirs = appendUniqueDir(nextDirs, physPrev)
				}
			} else {
				bases := state.activeDirs
				if len(bases) == 0 {
					bases = []string{""}
				}
				for _, base := range bases {
					dir := rawArg
					if home != "" {
						if dir == "~" {
							dir = home
						} else if strings.HasPrefix(dir, "~/") {
							dir = joinRawPath(home, strings.TrimPrefix(dir, "~/"))
						}
						dir = strings.ReplaceAll(dir, "$HOME", home)
						dir = strings.ReplaceAll(dir, "${HOME}", home)
					}
					pwdVal := base
					if pwdVal == "" {
						pwdVal = cwd
					}
					if pwdVal != "" {
						dir = strings.ReplaceAll(dir, "$PWD", pwdVal)
						dir = strings.ReplaceAll(dir, "${PWD}", pwdVal)
					}
					if dir == "" || strings.HasPrefix(dir, "~") || strings.ContainsRune(dir, '$') {
						return true
					}
					var rawDest, lexDest string
					if filepath.IsAbs(dir) {
						rawDest = dir
						lexDest = filepath.Clean(dir)
					} else {
						if base == "" {
							return true
						}
						rawDest = joinRawPath(base, dir)
						lexDest = filepath.Join(base, dir)
					}
					if checkResolvedPath(rawDest) {
						return true
					}
					physDest, hasPhys := physicalPath(rawDest)
					if !hasPhys {
						return true
					}
					if !physicalMode {
						if lexDest != rawDest && checkResolvedPath(lexDest) {
							return true
						}
						nextDirs = appendUniqueDir(nextDirs, lexDest)
					}
					nextDirs = appendUniqueDir(nextDirs, physDest)
				}
			}
		}
		if cmd == "pushd" {
			pushdStack = append(pushdStack, state.activeDirs)
		}
		state.prevDirs = state.activeDirs
		state.activeDirs = nextDirs
		return false
	}

	flushPending := func() bool {
		if pendingCmd == "" {
			return false
		}
		cmd := pendingCmd
		args := pendingArgs
		pendingCmd = ""
		pendingArgs = nil
		switch {
		case cmd == "cd" || cmd == "pushd" || cmd == "popd":
			return applyDirChange(cmd, args)
		case cmd == "eval":
			script, ok := extractOSSandboxEvalScript(args)
			if !ok {
				return false
			}
			touches, finalDirs := osSandboxCommandTouchesProtectedAt(script, cwd, policy, home, stateDirs, state.activeDirs, depth+1)
			if touches {
				return true
			}
			if len(finalDirs) > 0 {
				state.activeDirs = finalDirs
			}
			return false
		case isOSSandboxShellCmd(cmd):
			script, ok := extractOSSandboxShellCScript(args)
			if !ok {
				return false
			}
			touches, _ := osSandboxCommandTouchesProtectedAt(script, cwd, policy, home, stateDirs, state.activeDirs, depth+1)
			return touches
		}
		return false
	}

	resetCmdStart := func(atStart bool) {
		atCmdStart = atStart
		prefixCmd = ""
		prefixEndOfOpts = false
	}

	// Pass 1: shell-aware words (merges quote splits, backslash escapes, and $'...' sequences,
	// plus bounded unquoted brace and glob expansion) with command-position cd tracking.
	for _, tok := range extractOSSandboxShellTokens(line) {
		switch tok.kind {
		case osSandboxTokFailClosed:
			return true, nil
		case osSandboxTokRedir:
			skipRedirTarget = true
			continue
		case osSandboxTokSeq:
			if flushPending() {
				return true, nil
			}
			skipRedirTarget = false
			if state.inPipeline {
				state.activeDirs = state.pipelineBaseDir
				state.inPipeline = false
			}
			cmdStartDirs = cloneDirs(state.activeDirs)
			resetCmdStart(true)
			continue
		case osSandboxTokPipe:
			if flushPending() {
				return true, nil
			}
			skipRedirTarget = false
			if !state.inPipeline {
				state.pipelineBaseDir = cmdStartDirs
				state.inPipeline = true
			}
			state.activeDirs = cloneDirs(state.pipelineBaseDir)
			cmdStartDirs = cloneDirs(state.activeDirs)
			resetCmdStart(true)
			continue
		case osSandboxTokBg:
			if flushPending() {
				return true, nil
			}
			skipRedirTarget = false
			if state.inPipeline {
				state.activeDirs = state.pipelineBaseDir
				state.inPipeline = false
			} else {
				state.activeDirs = cmdStartDirs
			}
			cmdStartDirs = cloneDirs(state.activeDirs)
			resetCmdStart(true)
			continue
		case osSandboxTokLParen, osSandboxTokBacktickOpen:
			if flushPending() {
				return true, nil
			}
			skipRedirTarget = false
			scopeStack = append(scopeStack, dirFrame{
				activeDirs:      cloneDirs(state.activeDirs),
				prevDirs:        cloneDirs(state.prevDirs),
				pipelineBaseDir: cloneDirs(state.pipelineBaseDir),
				inPipeline:      state.inPipeline,
			})
			state.inPipeline = false
			cmdStartDirs = cloneDirs(state.activeDirs)
			resetCmdStart(true)
			continue
		case osSandboxTokRParen, osSandboxTokBacktickClose:
			if flushPending() {
				return true, nil
			}
			skipRedirTarget = false
			if len(scopeStack) > 0 {
				state = scopeStack[len(scopeStack)-1]
				scopeStack = scopeStack[:len(scopeStack)-1]
			}
			cmdStartDirs = cloneDirs(state.activeDirs)
			resetCmdStart(false)
			continue
		}

		w := tok.word
		if w.hasUnquotedBrace {
			for _, expanded := range expandOSSandboxBraces(w.text, 0) {
				if checkWithEquals(expanded, w.hasUnquotedGlob || strings.ContainsAny(expanded, "*?["), state.activeDirs) {
					return true, nil
				}
			}
		} else if checkWithEquals(w.text, w.hasUnquotedGlob, state.activeDirs) {
			return true, nil
		}

		hasNonCwdDir := false
		for _, dir := range state.activeDirs {
			if dir != "" && dir != cwd {
				hasNonCwdDir = true
				break
			}
		}
		if hasNonCwdDir {
			subTokens := strings.FieldsFunc(w.text, func(r rune) bool {
				switch r {
				case ' ', '\t', '\n', '\r', ';', '|', '&', '(', ')', '<', '>', '\'', '"', '`', ',', '{', '}':
					return true
				}
				return false
			})
			for _, sub := range subTokens {
				for rest := sub; ; {
					for _, dir := range state.activeDirs {
						if dir != "" && dir != cwd && checkCandidateInDir(rest, false, dir, false) {
							return true, nil
						}
					}
					_, rhs, hasEq := strings.Cut(rest, "=")
					if !hasEq {
						break
					}
					rest = rhs
				}
			}
		}

		if skipRedirTarget {
			skipRedirTarget = false
			continue
		}
		if atCmdStart {
			if prefixCmd == "" && isEnvAssignmentWord(w.text) {
				continue
			}
			if prefixCmd != "" && !prefixEndOfOpts {
				if w.text == "--" {
					prefixEndOfOpts = true
					continue
				}
				if strings.HasPrefix(w.text, "-") && len(w.text) > 1 {
					if prefixCmd == "command" && strings.ContainsAny(w.text[1:], "vV") {
						resetCmdStart(false)
						continue
					}
					continue
				}
			}
			if isOSSandboxCmdPrefixKeyword(w.text) {
				if isOSSandboxFlagPrefixCmd(w.text) {
					prefixCmd = w.text
				} else {
					prefixCmd = ""
				}
				prefixEndOfOpts = false
				continue
			}
			resetCmdStart(false)
			if w.text == "cd" || w.text == "pushd" || w.text == "popd" || w.text == "eval" || isOSSandboxShellCmd(w.text) {
				pendingCmd = w.text
				pendingArgs = nil
			}
			continue
		}
		if pendingCmd != "" {
			pendingArgs = append(pendingArgs, w)
		}
	}
	if flushPending() {
		return true, nil
	}

	// Pass 2: conservative raw sub-token scan so credential paths embedded inside inline scripts
	// (for example `python3 -c 'open("~/.ssh/id_ed25519").read()'`) remain caught.
	tokens := strings.FieldsFunc(line, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', ';', '|', '&', '(', ')', '<', '>', '\'', '"', '`', ',', '{', '}':
			return true
		}
		return false
	})
	for _, tok := range tokens {
		for rest := tok; ; {
			if checkCandidateInDir(rest, false, cwd, false) {
				return true, nil
			}
			for _, dir := range initialDirs {
				if dir != "" && dir != cwd && checkCandidateInDir(rest, false, dir, false) {
					return true, nil
				}
			}
			_, rhs, hasEq := strings.Cut(rest, "=")
			if !hasEq {
				break
			}
			rest = rhs
		}
	}
	return false, state.activeDirs
}
