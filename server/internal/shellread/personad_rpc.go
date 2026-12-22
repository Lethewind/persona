package shellread

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"mvdan.cc/sh/v3/syntax"
)

// This guard stops an Agent from replacing missing Persona MCP tools with a hand-written
// JSON-RPC or node-protocol session on a local personad stdio endpoint. The supported one-shot
// CLI (`personad tool ...`, `personad status`, ...) is intentionally not a raw RPC endpoint and
// stays allowed; the hook layer turns a positive result into model-facing remediation.
//
// Only execution positions are inspected. Text inside an ordinary commit message, PR body or
// search pattern is data, not a shell invocation, and must not trigger the guard.

const personadBypassMaxDepth = 4

var (
	// Marker quotes may be shell-escaped (\"jsonrpc\") when the JSON sits inside a quoted
	// interpreter script.
	jsonRPCMarkerPattern = lazyre.New(`(?i)(\\?["']?jsonrpc\\?["']?\s*[:=]|notifications/initialized|tools/(call|list)|\\?["']kind\\?["']\s*:\s*\\?["']mcp\.)`)
	personaSocketMarker  = lazyre.New(`(?i)(node|hub|personad?|jarvisd)\.sock|\.(?:persona|jarvis)[\\/][^\s"']*\.sock`)
	// Fallback for unparseable text only; parsed commands use socketClients at command position.
	socketClientWords = []string{
		"curl ", "nc ", "ncat ", "socat ", "netcat ", "/dev/tcp/",
		"python ", "python3 ", "perl ", "ruby ", "node ",
	}
	pythonListRPCPattern    = lazyre.New(`(?i)(?:run|Popen|call|check_call|check_output)\s*\(\s*\[\s*["'][^"']*(?:personad|jarvisd|persona-node)(?:\.exe)?["']\s*,\s*["'](?:mcp|node)["']`)
	interpreterShellPattern = lazyre.New(`(?i)(?:system|exec|execSync|spawn|spawnSync)\s*\(\s*["'` + "`" + `][^"'` + "`" + `]{0,180}(?:personad|jarvisd|persona-node)[^"'` + "`" + `]{0,40}\s+mcp\b`)
	printfVerbPattern       = lazyre.New(`%[-+ #0-9.]*[sbqd]`)
	envAssignmentPattern    = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*=`)
	scriptEscapes           = strings.NewReplacer(`\n`, "\n", `\t`, "\t")
)

var personadNames = map[string]bool{
	"personad": true, "personad.exe": true,
	"persona-node": true, "persona-node.exe": true,
	strings.ToLower(compat.DaemonBinary):          true,
	strings.ToLower(compat.DaemonBinary) + ".exe": true,
}

var personadWrapperCommands = map[string]bool{
	"command": true, "doas": true, "env": true, "exec": true, "nice": true,
	"nohup": true, "sudo": true, "stdbuf": true, "timeout": true, "xargs": true,
}

var shellCommands = map[string]bool{
	"bash": true, "dash": true, "ksh": true, "sh": true, "zsh": true,
}

// socketClients can open a local Unix socket and write a request to it.
var socketClients = map[string]bool{
	"curl": true, "nc": true, "ncat": true, "netcat": true, "socat": true,
	"node": true, "nodejs": true, "perl": true, "python": true, "python3": true, "ruby": true,
}

// PersonadJSONRPCBypass reports whether line executes a raw local personad protocol endpoint
// from a shell, or tunnels JSON-RPC to a Persona socket through a local socket client. It is a
// conservative deny check, not a general parser policy: ordinary personad CLI subcommands and
// pipelines that only format their output remain allowed.
func PersonadJSONRPCBypass(line string) bool {
	return personadJSONRPCBypass(line, 0)
}

func personadJSONRPCBypass(line string, depth int) bool {
	line = strings.TrimSpace(line)
	if line == "" || depth > personadBypassMaxDepth || len(line) > maxCommandBytes || strings.ContainsRune(line, 0) {
		return false
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(line), "")
	if err != nil {
		// Unparseable shell is left to the ordinary command gates. Do not substring-match
		// personad mcp here: that text may be a commit message, PR body or search pattern.
		// Only the narrow socket-plus-protocol shape is kept as a conservative fallback.
		return rawSocketJSONRPCBypass(line)
	}
	v := rpcBypassVisitor{depth: depth}
	syntax.Walk(file, func(node syntax.Node) bool {
		if v.blocked {
			return false
		}
		switch n := node.(type) {
		case *syntax.CallExpr:
			v.blocked = v.callBlocked(n.Args, wordTexts(n.Args), "")
		case *syntax.Stmt:
			v.blocked = v.stdinScriptBlocked(n)
		case *syntax.BinaryCmd:
			v.blocked = (n.Op == syntax.Pipe || n.Op == syntax.PipeAll) && v.pipeBlocked(n)
		}
		return !v.blocked
	})
	return v.blocked
}

type rpcBypassVisitor struct {
	depth   int
	blocked bool
}

func (v *rpcBypassVisitor) nested(script string) bool {
	return personadJSONRPCBypass(script, v.depth+1)
}

// callBlocked inspects only command-position executables (after any wrapper chain such as
// `sudo timeout 10 env K=V`), the script arguments of shells, eval and inline interpreters, and
// socket clients aimed at a Persona socket. stdin is request text fed to the command by a
// pipeline or heredoc, used only for the socket-client check.
func (v *rpcBypassVisitor) callBlocked(words []*syntax.Word, values []string, stdin string) bool {
	start, split, ok := commandStart(values)
	if !ok {
		return false
	}
	if split != "" {
		return v.nested(split)
	}
	exe, args := canonicalBinary(values[start]), values[start+1:]
	if socketClients[exe] && socketRequest(args, stdin) {
		return true
	}
	if stdin != "" {
		// Data-only re-check of a pipeline/heredoc consumer; command rules already ran.
		return false
	}
	if shellCommands[exe] {
		script, inline := inlineShellScript(args)
		return inline && v.nested(script)
	}
	if exe == "eval" {
		return v.nested(strings.Join(args, " "))
	}
	if script, inline := interpreterCode(exe, args); inline {
		return interpreterRPCScript(script)
	}
	if dynamicExecutable(words[start]) {
		// The executable is only known at run time ($P, $(command -v personad)). Judge its
		// arguments as personad's, and also as a command it might wrap ("$SUDO" personad mcp).
		return personadRawEndpoint(args) || v.callBlocked(words[start+1:], args, "")
	}
	return personadNames[exe] && personadRawEndpoint(args)
}

// personadRawEndpoint reports whether args (after the personad executable) select the raw MCP
// or node stdio protocol rather than a supported one-shot subcommand or its help.
func personadRawEndpoint(args []string) bool {
	subcommand, rest := personadArguments(args)
	switch subcommand {
	case "mcp":
		return !hasHelpFlag(rest)
	case "node":
		return personadNodeRawStdio(rest) && !hasHelpFlag(rest)
	}
	// `tool` (the documented one-shot CLI) and every other subcommand stay allowed.
	return false
}

// commandStart unwraps wrapper commands layer by layer and returns the index of the executable
// they finally run. ok is false for a lookup such as `command -v` or a wrapper with nothing to
// run; split is the script of `env -S`.
func commandStart(values []string) (start int, split string, ok bool) {
	for start < len(values) {
		base := canonicalBinary(values[start])
		if !personadWrapperCommands[base] {
			return start, "", true
		}
		if base == "env" {
			if script, found := envSplitString(values[start+1:]); found {
				return start, script, true
			}
		}
		next, query := wrapperExecutableIndex(values[start:])
		if query || next == 0 {
			return 0, "", false
		}
		start += next
	}
	return 0, "", false
}

func envSplitString(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return "", false
		case arg == "--split-string":
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		case strings.HasPrefix(arg, "--split-string="):
			return strings.TrimPrefix(arg, "--split-string="), true
		case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 1:
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'S':
					if j+1 < len(arg) {
						return arg[j+1:], true
					}
					if i+1 < len(args) {
						return args[i+1], true
					}
					return "", false
				case 'u', 'C', 'P':
					if j+1 == len(arg) {
						i++
					}
					j = len(arg)
				}
			}
		case wrapperOptionTakesValue("env", arg):
			i++
		case !strings.HasPrefix(arg, "-") && !envAssignmentPattern.MatchString(arg):
			return "", false
		}
	}
	return "", false
}

// socketRequest reports whether a socket client's arguments or stdin (a heredoc script, a
// piped request) name a Persona socket and carry a JSON-RPC or node-protocol request.
func socketRequest(args []string, stdin string) bool {
	text := strings.Join(args, " ") + "\n" + stdin
	return personaSocketMarker.MatchString(text) && jsonRPCMarkerPattern.MatchString(text)
}

// stdinScriptBlocked handles a shell whose script, or a socket client whose request, arrives
// through a heredoc, here-string or process substitution. Heredocs belonging to cat, editors or
// other commands are not inspected.
func (v *rpcBypassVisitor) stdinScriptBlocked(st *syntax.Stmt) bool {
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	var input []string
	for _, redir := range st.Redirs {
		switch {
		case redir.Hdoc != nil:
			input = append(input, wordText(redir.Hdoc))
		case redir.Word != nil && redir.Op == syntax.WordHdoc:
			input = append(input, wordText(redir.Word))
		case redir.Word != nil && redir.Op == syntax.RdrIn:
			if text, ok := procSubstOutput(redir.Word); ok {
				input = append(input, text)
			}
		}
	}
	if len(input) == 0 {
		return false
	}
	stdin := strings.Join(input, "\n")
	if shellReadsStdin(call) && v.nested(stdin) {
		return true
	}
	return v.callBlocked(call.Args, wordTexts(call.Args), stdin)
}

// pipeBlocked handles `printf ... | bash`, `echo personad mcp | bash -s` and request text piped
// into a socket client. The left command's printed output is reconstructed only for echo and
// printf; for other producers their words are inspected as a best effort.
func (v *rpcBypassVisitor) pipeBlocked(binary *syntax.BinaryCmd) bool {
	producer := stmtText(binary.X)
	if right, ok := binary.Y.Cmd.(*syntax.CallExpr); ok && len(right.Args) > 0 {
		if script, ok := producerOutput(binary.X); ok && shellReadsStdin(right) && v.nested(script) {
			return true
		}
		if v.callBlocked(right.Args, wordTexts(right.Args), producer) {
			return true
		}
	}
	blocked := false
	syntax.Walk(binary.Y, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && !blocked && len(call.Args) > 0 {
			blocked = v.callBlocked(call.Args, wordTexts(call.Args), producer)
		}
		return !blocked
	})
	return blocked
}

// producerOutput reconstructs what a simple echo or printf statement writes to stdout.
func producerOutput(st *syntax.Stmt) (string, bool) {
	left, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(left.Args) < 2 {
		return "", false
	}
	values := wordTexts(left.Args)
	args := values[1:]
	switch canonicalBinary(values[0]) {
	case "echo":
		for len(args) > 0 && isEchoFlag(args[0]) {
			args = args[1:]
		}
		return scriptEscapes.Replace(strings.Join(args, " ")), true
	case "printf":
		if args[0] == "--" {
			args = args[1:]
		}
		if len(args) == 0 {
			return "", false
		}
		return printfOutput(args[0], args[1:]), true
	}
	return strings.Join(args, " "), true
}

func isEchoFlag(arg string) bool {
	if len(arg) < 2 || arg[0] != '-' {
		return false
	}
	return strings.Trim(arg[1:], "neE") == ""
}

// printfOutput applies format to args the way printf does for string verbs, reusing the format
// while arguments remain.
func printfOutput(format string, args []string) string {
	var out strings.Builder
	for {
		used := 0
		out.WriteString(printfVerbPattern.ReplaceAllStringFunc(format, func(string) string {
			if used >= len(args) {
				return ""
			}
			used++
			return args[used-1]
		}))
		if used == 0 || used >= len(args) {
			break
		}
		args = args[used:]
	}
	return scriptEscapes.Replace(out.String())
}

// procSubstOutput returns the output of `<(echo ...)` or `<(printf ...)` used as a redirect.
func procSubstOutput(word *syntax.Word) (string, bool) {
	if len(word.Parts) != 1 {
		return "", false
	}
	proc, ok := word.Parts[0].(*syntax.ProcSubst)
	if !ok || len(proc.Stmts) != 1 {
		return "", false
	}
	return producerOutput(proc.Stmts[0])
}

func stmtText(st *syntax.Stmt) string {
	var printed strings.Builder
	if err := syntax.NewPrinter().Print(&printed, st); err != nil {
		return ""
	}
	return printed.String()
}

// dynamicExecutable reports whether the executable's final path component is only known at run
// time. "$DIR/env" names env; $P, ${BIN} and $(command -v personad) do not name anything.
func dynamicExecutable(word *syntax.Word) bool {
	var parts []syntax.WordPart
	for _, part := range word.Parts {
		if dq, ok := part.(*syntax.DblQuoted); ok {
			parts = append(parts, dq.Parts...)
			continue
		}
		parts = append(parts, part)
	}
	for i := len(parts) - 1; i >= 0; i-- {
		switch p := parts[i].(type) {
		case *syntax.Lit:
			if strings.Contains(p.Value, "/") {
				return false
			}
		case *syntax.SglQuoted:
			if strings.Contains(p.Value, "/") {
				return false
			}
		default:
			return true
		}
	}
	return false
}

func canonicalBinary(token string) string {
	lower := strings.ToLower(strings.TrimSpace(token))
	if lower == "" {
		return ""
	}
	// POSIX shells drop a backslash escape (/usr/bin/pers\onad runs personad); Windows paths
	// use it as the separator (C:\Persona\personad.exe). Prefer whichever names a command we
	// care about.
	posix := filepath.Base(strings.ReplaceAll(lower, "\\", ""))
	windows := filepath.Base(strings.ReplaceAll(lower, "\\", "/"))
	for _, name := range []string{posix, windows} {
		if personadNames[name] {
			return name
		}
	}
	if knownExecutable(posix) {
		return posix
	}
	return windows
}

func knownExecutable(name string) bool {
	return shellCommands[name] || personadWrapperCommands[name] || socketClients[name] || name == "eval"
}

func wordTexts(words []*syntax.Word) []string {
	values := make([]string, len(words))
	for i, word := range words {
		values[i] = wordText(word)
	}
	return values
}

// wordText reconstructs the literal text of a shell word, dropping quote syntax. Parameter
// expansions stay in their printed form; callers detect them separately where it matters.
func wordText(word *syntax.Word) string {
	var out strings.Builder
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			out.WriteString(p.Value)
		case *syntax.SglQuoted:
			out.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				if lit, ok := inner.(*syntax.Lit); ok {
					out.WriteString(lit.Value)
					continue
				}
				var printed strings.Builder
				if err := syntax.NewPrinter().Print(&printed, inner); err == nil {
					out.WriteString(printed.String())
				}
			}
		default:
			var printed strings.Builder
			if err := syntax.NewPrinter().Print(&printed, part); err == nil {
				out.WriteString(printed.String())
			}
		}
	}
	return out.String()
}

// wrapperExecutableIndex skips only one wrapper's own options, positional options (timeout's
// duration, sudo's -u user, and so on) and environment assignments (env K=V, sudo K=V). It
// returns the index of the next command word; later words are never searched for a personad
// token.
func wrapperExecutableIndex(values []string) (int, bool) {
	if len(values) == 0 {
		return 0, false
	}
	base := canonicalBinary(values[0])
	if !personadWrapperCommands[base] {
		return 0, false
	}
	i := 1
	for i < len(values) {
		arg := values[i]
		if arg == "--" {
			i++
			break
		}
		if (base == "env" || base == "sudo") && envAssignmentPattern.MatchString(arg) {
			i++
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			break
		}
		if base == "command" && (arg == "-v" || arg == "-V") {
			return 0, true
		}
		if wrapperOptionTakesValue(base, arg) {
			i += 2
			continue
		}
		i++
	}
	if base == "timeout" && i < len(values) {
		// timeout DURATION COMMAND [ARGS…]
		i++
	}
	if i >= len(values) {
		return 0, false
	}
	return i, false
}

func wrapperOptionTakesValue(base, arg string) bool {
	switch base {
	case "sudo", "doas":
		switch arg {
		case "-u", "--user", "-g", "--group", "-C", "-r", "-t", "-p", "--prompt", "-U":
			return true
		}
	case "timeout":
		switch arg {
		case "-k", "--kill-after", "-s", "--signal":
			return true
		}
	case "nice":
		return arg == "-n" || arg == "--adjustment"
	case "stdbuf":
		switch arg {
		case "-i", "--input", "-o", "--output", "-e", "--error":
			return true
		}
	case "xargs":
		// GNU --eof takes its value only attached (--eof=X), so it is not listed here.
		switch arg {
		case "-I", "-L", "-n", "-P", "-s", "-d", "-E", "-a",
			"--max-args", "--max-lines", "--max-procs", "--max-chars", "--delimiter", "--arg-file":
			return true
		}
	case "env":
		switch arg {
		case "-u", "--unset", "-C", "--chdir", "-P":
			return true
		}
	case "exec":
		return execShortTakesValue(arg)
	}
	return false
}

func execShortTakesValue(arg string) bool {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	return arg[len(arg)-1] == 'a' && strings.Trim(arg[1:len(arg)-1], "cl") == ""
}

// personadArguments skips global flags and their separate values, returning the first
// positional subcommand and all remaining words.
func personadArguments(values []string) (string, []string) {
	skip := false
	for i, value := range values {
		if skip {
			skip = false
			continue
		}
		if value == "" {
			continue
		}
		if !strings.HasPrefix(value, "-") {
			return strings.ToLower(value), values[i+1:]
		}
		switch value {
		case "--persona-home", "--home", "--config", "--profile":
			skip = true
		}
	}
	return "", values
}

func hasHelpFlag(args []string) bool {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

// personadNodeRawStdio recognizes `personad node` with no subcommand (which defaults to the
// stdio protocol) or with explicit --stdio. Resident and diagnostic subcommands such as
// `node --attach` and `node doctor` stay allowed.
func personadNodeRawStdio(args []string) bool {
	if len(args) == 0 {
		return true
	}
	for _, arg := range args {
		if arg == "--stdio" {
			return true
		}
	}
	return false
}

// parseShellInvocation parses POSIX/bash/zsh shell options to distinguish inline -c scripts,
// stdin execution (including -s and option-only invocations), and script filenames.
func parseShellInvocation(args []string) (script string, hasScript bool, readsStdin bool) {
	var sawC, sawS bool
	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "--" || arg == "-" {
			i++
			break
		}
		if strings.HasPrefix(arg, "--") {
			switch arg {
			case "--rcfile", "--init-file":
				i += 2
			default:
				i++
			}
			continue
		}
		if len(arg) < 2 || (arg[0] != '-' && arg[0] != '+') {
			break
		}
		consumeNext := 0
		for _, ch := range arg[1:] {
			switch ch {
			case 'c':
				if arg[0] == '-' {
					sawC = true
				}
			case 's':
				if arg[0] == '-' {
					sawS = true
				}
			case 'o', 'O':
				consumeNext++
			}
		}
		i += 1 + consumeNext
	}
	if sawC {
		if i < len(args) {
			return args[i], true, false
		}
		return "", false, false
	}
	if sawS || i >= len(args) {
		return "", false, true
	}
	return "", false, false
}

// inlineShellScript extracts the script of shell -c/-lc/-ec/-ce/-ic and similar option
// combinations. It never treats a script filename as inline code.
func inlineShellScript(args []string) (string, bool) {
	script, hasScript, _ := parseShellInvocation(args)
	return script, hasScript
}

func shellReadsStdin(call *syntax.CallExpr) bool {
	if len(call.Args) == 0 || !shellCommands[canonicalBinary(wordText(call.Args[0]))] {
		return false
	}
	args := make([]string, 0, len(call.Args)-1)
	for _, arg := range call.Args[1:] {
		args = append(args, wordText(arg))
	}
	_, _, readsStdin := parseShellInvocation(args)
	return readsStdin
}

func interpreterCode(exe string, args []string) (string, bool) {
	switch exe {
	case "python", "python3":
		return pythonInlineCode(args)
	case "perl":
		return perlInlineCode(args)
	case "ruby":
		return rubyInlineCode(args)
	case "node", "nodejs":
		return nodeInlineCode(args)
	default:
		return "", false
	}
}

func pythonInlineCode(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
			return "", false
		}
		if strings.HasPrefix(arg, "--") {
			if arg == "--check-hash-based-pycs" {
				i++
			}
			continue
		}
		for j := 1; j < len(arg); j++ {
			switch arg[j] {
			case 'c':
				if j+1 < len(arg) {
					return arg[j+1:], true
				}
				if i+1 < len(args) {
					return args[i+1], true
				}
				return "", false
			case 'm':
				return "", false
			case 'W', 'X':
				if j+1 == len(arg) {
					i++
				}
				j = len(arg)
			}
		}
	}
	return "", false
}

func perlInlineCode(args []string) (string, bool) {
	var scripts []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
			break
		}
		if strings.HasPrefix(arg, "--") {
			continue
		}
		for j := 1; j < len(arg); j++ {
			switch arg[j] {
			case 'e', 'E':
				if j+1 < len(arg) {
					scripts = append(scripts, arg[j+1:])
				} else if i+1 < len(args) {
					i++
					scripts = append(scripts, args[i])
				}
				j = len(arg)
			case 'I':
				if j+1 == len(arg) {
					i++
				}
				j = len(arg)
			case 'M', 'm', 'F', 'd', 'D', 'i', 'x', '0', 'C', 'V':
				j = len(arg)
			}
		}
	}
	if len(scripts) == 0 {
		return "", false
	}
	return strings.Join(scripts, "\n"), true
}

func rubyInlineCode(args []string) (string, bool) {
	var scripts []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
			break
		}
		if strings.HasPrefix(arg, "--") {
			switch arg {
			case "--encoding", "--external-encoding", "--internal-encoding":
				i++
			}
			continue
		}
		for j := 1; j < len(arg); j++ {
			switch arg[j] {
			case 'e':
				if j+1 < len(arg) {
					scripts = append(scripts, arg[j+1:])
				} else if i+1 < len(args) {
					i++
					scripts = append(scripts, args[i])
				}
				j = len(arg)
			case 'I', 'r', 'C', 'E':
				if j+1 == len(arg) {
					i++
				}
				j = len(arg)
			case 'F', 'i', 'K', 'W', 'T', 'x', '0':
				j = len(arg)
			}
		}
	}
	if len(scripts) == 0 {
		return "", false
	}
	return strings.Join(scripts, "\n"), true
}

func nodeInlineCode(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
			return "", false
		}
		switch {
		case arg == "-e" || arg == "--eval" || arg == "-p" || arg == "--print" || arg == "-pe":
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		case strings.HasPrefix(arg, "--eval="):
			return strings.TrimPrefix(arg, "--eval="), true
		case nodeOptionTakesValue(arg):
			i++
		}
	}
	return "", false
}

func nodeOptionTakesValue(arg string) bool {
	switch arg {
	case "-r", "--require", "--import", "-C", "--conditions", "--env-file",
		"--env-file-if-exists", "--loader", "--experimental-loader",
		"--input-type", "--title", "--redirect-warnings", "--watch-path":
		return true
	}
	return false
}

func interpreterRPCScript(script string) bool {
	return pythonListRPCPattern.MatchString(script) || interpreterShellPattern.MatchString(script)
}

func rawSocketJSONRPCBypass(line string) bool {
	if !jsonRPCMarkerPattern.MatchString(line) || !personaSocketMarker.MatchString(line) {
		return false
	}
	lower := strings.ToLower(line)
	for _, word := range socketClientWords {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}
