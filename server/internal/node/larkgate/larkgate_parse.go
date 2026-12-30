package larkgate

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/shellread"
	"github.com/nwverse/persona/server/internal/textfmt"
	"mvdan.cc/sh/v3/syntax"
)

var (
	LarkFilters = map[string]bool{"jq": true, "head": true, "tail": true, "grep": true, "egrep": true, "wc": true, "sort": true, "uniq": true, "cut": true, "tr": true, "column": true,
		// and commands that only print
		"echo": true, "printf": true, "true": true, "date": true, "seq": true, "which": true, "type": true, "cd": true}
	// curl flags a gated command passes on that cannot leak the token or reach another host, with whether they take a value.
	GateCurlFlags = map[string]bool{"--url-query": true, "-G": false, "--get": false, "--data-urlencode": true, "-d": true, "--data": true,
		"--data-raw": true, "-o": true, "--output": true, "-i": false, "--include": false, "-m": true, "--max-time": true, "-s": false,
		"-S": false, "-f": false, "--compressed": false, "-H": true, "--header": true, "--upload": true, "-X": true, "--request": true}
)

// ClassifyLark reads a Bash command against the command gates (curl / wget aimed at one's API is refused); cwd
// resolves @file bodies and query inputs; risk supplies CLI metadata when configured. Known read commands also have a
// static fallback. A PATH assignment may name only directories on this process's PATH and the system ones; larkCheck
// uses ClassifyLarkWith, which also knows the login shell's (LarkExtraPATH).
func ClassifyLark(cmd string, gates []proto.CommandGate, cwd string, risk LarkRisk) LarkVerdict {
	return ClassifyLarkWith(cmd, gates, cwd, risk, nil)
}

// LarkExtraPATH supplies directories a PATH assignment may name besides this process's PATH and the system ones: the
// login shell's, the PATH the assistant's Bash resolves programs in (CLILookup.TrustedPATH). nil: none. It is called only for
// a command that assigns PATH.
type LarkExtraPATH func() []string

// ClassifyLarkWith is ClassifyLark for a caller with a login shell in view.
func ClassifyLarkWith(cmd string, gates []proto.CommandGate, cwd string, risk LarkRisk, extraPATH LarkExtraPATH) LarkVerdict {
	return ClassifyLarkRelaxed(cmd, gates, cwd, risk, extraPATH, false)
}

// ClassifyLarkRelaxed is ClassifyLarkWith for a conversation whose permission mode lets classified calls through
// (relax: an assistant conversation in bypassPermissions, larkCheck). It also reads, as the usual reading cannot, a
// loop over a file's words that only runs lark-cli reads (LarkFileReadLoops) and a note written through a literal
// path variable (NormalizeLarkCommandRelaxed, LarkWritesFileVars), #15860. Every other mode keeps the usual reading.
func ClassifyLarkRelaxed(cmd string, gates []proto.CommandGate, cwd string, risk LarkRisk, extraPATH LarkExtraPATH, relax bool) LarkVerdict {
	return ClassifyLarkRelaxedWithPolicy(cmd, gates, cwd, risk, extraPATH, relax, LarkDownloadOpts{})
}

func ClassifyLarkRelaxedWithPolicy(cmd string, gates []proto.CommandGate, cwd string, risk LarkRisk, extraPATH LarkExtraPATH, relax bool, dlOpts LarkDownloadOpts) LarkVerdict {
	v := ClassifyLarkAt(cmd, gates, cwd, risk, extraPATH, 0, dlOpts.Remote, relax, dlOpts)
	// A relative @file body or query input is read from cwd at check time. Whatever else the command runs may run
	// the call elsewhere (cd in any spelling, env -C, sudo -D, a subshell) or change the file first (a redirect, an
	// earlier command), so its contents are known only for a lone call (LarkLoneGateCall, #8404).
	if slices.ContainsFunc(v.Calls, func(c LarkCall) bool { return c.RelFile }) && !LarkLoneGateCall(cmd, gates) {
		v.Other, v.Unknown = true, true
		for i := range v.Calls {
			if v.Calls[i].RelFile {
				v.Calls[i].Unverified = true
			}
		}
	}
	return v
}

// LarkLoneGateCall: the command is one gated call with literal words and no assignment or redirect, at most under
// `timeout <duration>`, piped only into output filters. Nothing in it runs before the call or changes its directory.
func LarkLoneGateCall(cmd string, gates []proto.CommandGate) bool {
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil || len(tree.Stmts) != 1 {
		return false
	}
	var calls []*syntax.CallExpr
	var walk func(*syntax.Stmt) bool
	walk = func(st *syntax.Stmt) bool {
		if st.Background || st.Coprocess || st.Negated || len(st.Redirs) != 0 {
			return false
		}
		switch c := st.Cmd.(type) {
		case *syntax.CallExpr:
			calls = append(calls, c)
			return true
		case *syntax.BinaryCmd:
			return c.Op == syntax.Pipe && walk(c.X) && walk(c.Y)
		}
		return false
	}
	if !walk(tree.Stmts[0]) {
		return false
	}
	for i, c := range calls {
		if len(c.Assigns) != 0 || len(c.Args) == 0 {
			return false
		}
		words := make([]string, len(c.Args))
		for j, arg := range c.Args {
			var dynamic bool
			if words[j], dynamic = ExecutionWord(arg); dynamic {
				return false
			}
		}
		if i > 0 {
			if !IsLarkFilter(words) || words[0] == "cd" {
				return false
			}
			continue
		}
		if words[0] == "timeout" && len(words) > 2 && TimeoutArg.MatchString(words[1]) {
			words = words[2:]
		}
		if GateOf(gates, words[0]) < 0 {
			return false
		}
	}
	return true
}

func LarkReadFormattingPipeline(cmd string, gates []proto.CommandGate) bool {
	return larkgateport.ReadFormattingPipeline(cmd, gates, TimeoutArg.MatchString)
}

// ClassifyLarkAt reads a command run here or on another machine through ssh. Remote paths name that machine's
// directories and cannot be verified against this machine's filesystem.
func ClassifyLarkAt(cmd string, gates []proto.CommandGate, cwd string, risk LarkRisk, extraPATH LarkExtraPATH, depth int, remote, relax bool, dlOpts LarkDownloadOpts) LarkVerdict {
	if remote {
		dlOpts.Remote = true
		dlOpts.RelaxedPath = false
	}
	var v LarkVerdict
	if depth > 16 {
		v.Other, v.Unparsed, v.Unknown = true, true, true
		v.NonCallMentionsGateOrCLI = true
		return v
	}
	// Keep the raw command for credential checks and literal loops. Even
	// their early returns need the normalized text for whole-command rules.
	resolvedPrefixes := map[int]bool{}
	stdinPrograms := map[string]bool{}
	v.AnalysisCommand = NormalizeLarkCommandRelaxed(cmd, cwd, gates, resolvedPrefixes, stdinPrograms, relax)
	v.Unknown = ShellCommandUnknown(cmd, false, depth)
	merge := func(child LarkVerdict) {
		v.Calls = append(v.Calls, child.Calls...)
		if child.Deny != "" {
			v.Deny = child.Deny
		}
		v.Unknown = v.Unknown || child.Unknown || child.Unparsed && LarkCLIRe.MatchString(cmd)
		v.Dynamic = v.Dynamic || child.Dynamic
		v.CliWrite = v.CliWrite || child.CliWrite
		v.SuspectOutbound = v.SuspectOutbound || child.SuspectOutbound
		v.Unread = append(v.Unread, child.Unread...)
		v.NonCallMentionsGateOrCLI = v.NonCallMentionsGateOrCLI || child.NonCallMentionsGateOrCLI
		v.ExecutableEnv = v.ExecutableEnv || child.ExecutableEnv
	}
	if gate, secret, denied := larkgateport.CredentialExposure(gates, cmd); denied {
		if secret != "" {
			v.Deny = "不要读取、打印或直接使用 " + secret + "：" + gate.Title + "一律用 " + gate.Command + "，它自己带凭据。"
		} else {
			v.Deny = "不要读取进程的环境变量（/proc/*/environ）：里面有凭据。"
		}
		return v
	}
	if larkgateport.MentionsConfigPath(cmd) {
		v.Deny = "不要读或改 lark-cli 的配置和凭据（~/.lark-cli）：飞书用 lark-cli 命令，它自己带登录。"
		return v
	}
	if commands, ok := LiteralLarkLoopCommands(cmd, gates, dlOpts.SafeProjectionPath); ok {
		v.Unknown, v.Other = false, true
		for _, command := range commands {
			child := ClassifyLarkAt(command, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
			merge(child)
			v.Unsure = v.Unsure || child.Unsure
			v.Unparsed = v.Unparsed || child.Unparsed
			// Loop expansion proves reads only. Writes (including GET deletion
			// routes) keep the whole-command approval and proxy restrictions.
			for _, call := range child.Calls {
				v.Unknown = v.Unknown || !LarkCallRead(gates, call) || !LarkBypassSafe(call)
			}
		}
		return v
	}
	if cmd != v.AnalysisCommand {
		cmd = v.AnalysisCommand
		v.Unknown = ShellCommandUnknown(cmd, false, depth)
	}
	segs, ok := shellcmd.Split(cmd)
	if !ok {
		// The line splitter cannot represent every compound statement. Walk the shell AST instead, preserving simple
		// statements and whole pipelines, and classify each one with the same rules. Unsupported compound syntax keeps
		// the original opaque verdict; no command is executed by this fallback.
		if tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), ""); err == nil {
			compound := true
			var walk func(*syntax.Stmt) bool
			walk = func(stmt *syntax.Stmt) bool {
				if len(tree.Stmts) == 1 && stmt == tree.Stmts[0] {
					if _, simple := stmt.Cmd.(*syntax.CallExpr); simple {
						return false // the splitter, not a compound statement, is what failed
					}
				}
				switch c := stmt.Cmd.(type) {
				case *syntax.CallExpr:
					for _, redirect := range stmt.Redirs {
						if redirect.Pos().Offset() < c.End().Offset() {
							return false // a redirect interleaved with arguments can change which words are the call
						}
					}
				case *syntax.BinaryCmd:
					if c.Op != syntax.Pipe && c.Op != syntax.PipeAll {
						return walk(c.X) && walk(c.Y)
					}
				case *syntax.Block:
					if len(stmt.Redirs) != 0 {
						return false
					}
					for _, inner := range c.Stmts {
						if !walk(inner) {
							return false
						}
					}
					return true
				case *syntax.Subshell:
					if len(stmt.Redirs) != 0 {
						return false
					}
					for _, inner := range c.Stmts {
						if !walk(inner) {
							return false
						}
					}
					return true
				default:
					return false
				}
				var text strings.Builder
				if syntax.NewPrinter().Print(&text, stmt) != nil || strings.TrimSpace(text.String()) == strings.TrimSpace(cmd) {
					return false // never recursively classify the same unsplittable text
				}
				child := ClassifyLarkAt(text.String(), gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
				merge(child)
				v.Other = true
				v.Unsure = v.Unsure || child.Unsure
				v.Unparsed = v.Unparsed || child.Unparsed
				return true
			}
			for _, stmt := range tree.Stmts {
				compound = walk(stmt) && compound
			}
			if compound {
				v.Other = true
				// Splitting statements also loses LarkTextRuns's cross-statement data flow (a heredoc written now and
				// executed later). Keep every compound fallback that names the CLI opaque; the per-call results above
				// are sufficient only when no such indirect execution text is present.
				v.Unknown = v.Unknown || LarkCLIRe.MatchString(cmd)
				return v
			}
		}
		v.Other, v.Unparsed, v.Unknown = true, true, v.Unknown || GateNamed(gates, cmd) || LarkCLIRe.MatchString(cmd) || ShellCommandUnknown(cmd, true, depth)
		if TextMentionsGateOrCLI(gates, cmd) {
			v.NonCallMentionsGateOrCLI = true
		}
		if depth < 16 {
			if tree, _ := syntax.NewParser().Parse(strings.NewReader(cmd), ""); tree != nil {
				syntax.Walk(tree, func(node syntax.Node) bool {
					if v.Deny != "" {
						return false
					}
					call, ok := node.(*syntax.CallExpr)
					if !ok || len(call.Args) == 0 {
						return true
					}
					words := make([]string, len(call.Args))
					dynamic := make([]bool, len(call.Args))
					expandsToMany := false
					for i, arg := range call.Args {
						words[i], dynamic[i] = ExecutionWord(arg)
						if WordExpandsToMany(arg) {
							expandsToMany = true
						}
					}
					if !dynamic[0] {
						words[0] = strings.TrimPrefix(words[0], "=")
					}
					rawWords := words
					words, parsed := UnwrapCommand(words)
					if !parsed || len(words) == 0 {
						if GateNamedFields(gates, words) {
							v.Unknown = true
							v.NonCallMentionsGateOrCLI = true
						}
						if !parsed {
							if GateNamedFields(gates, rawWords) && rawWordsHaveSuspectOutbound(rawWords) {
								v.SuspectOutbound = true
							}
							if allArgs, envCmd, hasSplit, ok := extractEnvSplitArgs(rawWords); hasSplit {
								if !ok {
									v.Unknown = true
								} else {
									child := ClassifyLarkAt(envCmd, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
									merge(child)
									if envSplitArgsHaveSuspectOutbound(gates, allArgs) {
										v.SuspectOutbound = true
									}
									if len(child.Calls) > 0 || child.SuspectOutbound || child.CliWrite {
										v.Unknown = true
									}
								}
							}
						}
						return true
					}
					if (words[0] == "bash" || words[0] == "sh") && len(words) > 1 && GateOf(gates, words[1]) >= 0 {
						words = words[1:]
					}
					scripts, _, opaque := extractShellScripts(words)
					if words[0] == "eval" && len(words) > 1 {
						scripts = append(scripts, strings.Join(words[1:], " "))
					}
					if len(scripts) > 0 {
						if opaque {
							v.Unknown = true
						}
						for _, script := range scripts {
							child := ClassifyLarkAt(script, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
							merge(child)
							if len(child.Calls) > 0 || child.SuspectOutbound || child.CliWrite {
								v.Unknown = true
							}
						}
						return true
					}
					if CodeBuiltinRuns(words[0], words) && (GateNamed(gates, cmd) || GateNamedFields(gates, words)) {
						v.Unknown = true
						scripts := extractEmulateScripts(words)
						if len(scripts) == 0 {
							if rawWordsHaveSuspectOutbound(words) {
								v.SuspectOutbound = true
							}
						} else {
							for _, script := range scripts {
								sub := ClassifyLarkAt(script, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
								v.SuspectOutbound = v.SuspectOutbound || sub.SuspectOutbound || LarkCallsHaveUserMessageSend(sub.Calls)
								v.CliWrite = v.CliWrite || sub.CliWrite
								if sub.Unparsed && rawWordsHaveSuspectOutbound(words) {
									v.SuspectOutbound = true
								}
							}
						}
						return true
					}
					if words[0] == "trap" && (GateNamed(gates, strings.Join(words[1:], " ")) || GateNamedFields(gates, words) || LarkCLIRe.MatchString(strings.Join(words[1:], " "))) {
						v.Unknown = true
						if scripts, queryOnly := extractTrapScripts(words); !queryOnly {
							if len(scripts) == 0 {
								if rawWordsHaveSuspectOutbound(words) {
									v.SuspectOutbound = true
								}
							} else {
								for _, script := range scripts {
									sub := ClassifyLarkAt(script, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
									v.SuspectOutbound = v.SuspectOutbound || sub.SuspectOutbound || LarkCallsHaveUserMessageSend(sub.Calls)
									v.CliWrite = v.CliWrite || sub.CliWrite
									if sub.Unparsed && rawWordsHaveSuspectOutbound(words) {
										v.SuspectOutbound = true
									}
								}
							}
						}
						return true
					}
					if gateIdx := GateOf(gates, words[0]); gateIdx >= 0 {
						g := gates[gateIdx]
						args := words[1:]
						if expandsToMany || slices.Contains(dynamic, true) {
							v.Unknown = true
							v.Unread = append(v.Unread, gateIdx)
							v.NonCallMentionsGateOrCLI = true
							if len(args) >= 2 && gateRawRouteSuspectsOutbound(effectiveGateRawMethod(args), args[1]) {
								v.SuspectOutbound = true
							}
							return true
						}
						c, deny, ok := ParseGateCall(g, args, nil, nil, cwd, nil)
						if deny != "" {
							v.Deny = deny
							return false
						}
						if !ok {
							v.Unknown = true
							v.Unread = append(v.Unread, gateIdx)
							v.NonCallMentionsGateOrCLI = true
							if len(args) >= 2 && gateRawRouteSuspectsOutbound(effectiveGateRawMethod(args), args[1]) {
								v.SuspectOutbound = true
							}
							return true
						}
						c.Gate = gateIdx
						v.Calls = append(v.Calls, c)
						return true
					}
					return true
				})
			}
		}
		return v
	}
	vars := map[string]string{}
	assignVars := map[string]string{}
	homeTrusted := !strings.Contains(cmd, "HOME=")
	setAssignVar := func(k, val string) {
		expanded := LarkExpandForConfigCheck(val, assignVars, homeTrusted)
		if strings.ContainsAny(expanded, "$`") {
			delete(assignVars, k)
		} else {
			assignVars[k] = expanded
		}
	}
	varsStable := LarkVariableScopeStable(cmd, gates)
	if !varsStable {
		// Outside straight-line code only a variable constant over the whole command expands (#16491).
		vars = LarkLiteralConstants(cmd, gates)
	}
	executableEnv := false
	cwdChanged := depth > 0
	// Text naming lark-cli is a call only where a program executes it (larkgate_text.go): flow notes each
	// segment for LarkTextRuns.
	flow := make([]LarkFlow, 0, len(segs))
	// sequential: a `;` / `&&` / `||` list of simple commands, run one after another in the order written.
	sequential := false
	if tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), ""); err == nil {
		_, sequential = LarkFlatStmts(tree.Stmts)
	}
	// fileLoops: every loop over a command substitution in the command iterates over a file's words and only reads
	// Lark (LarkFileReadLoops, #15860); only a bypass conversation reads it so (ClassifyLarkRelaxed).
	fileLoops := relax && LarkFileReadLoops(cmd, risk)
	// noteVars: the literal values a note's path may name (LarkWritesFileVars); nil keeps every variable path a write.
	var noteVars map[string]string
	if relax && varsStable {
		noteVars = vars
	}
	for position, s := range segs {
		writes, notes := LarkWritesFileVars(s.Redirect, noteVars)
		flow = append(flow, LarkFlow{text: s.Text, writes: writes, notes: notes})
		seg := &flow[len(flow)-1]
		seg.resolved = resolvedPrefixes[position]
		assignmentWords := s.Words
		for len(assignmentWords) > 0 && (assignmentWords[0] == "do" || assignmentWords[0] == "then" || assignmentWords[0] == "else") {
			assignmentWords = assignmentWords[1:]
		}
		resultAssignment := len(assignmentWords) == 1 && IsAssignment(assignmentWords[0])
		// A printed result may read a saved response. Keep file operands out of
		// local status queries and out of arguments passed to other programs.
		var projectFile func([]string) bool
		if len(s.Nested) > 0 && len(assignmentWords) > 0 && (assignmentWords[0] == "echo" || assignmentWords[0] == "printf") &&
			len(v.Calls) > 0 && !slices.ContainsFunc(v.Calls, func(c LarkCall) bool { return c.LocalQuery || !LarkCallRead(gates, c) }) {
			projectFile = func(words []string) bool {
				return larkgateport.FileProjection(words, segs[:position], dlOpts.SafeProjectionPath)
			}
		}
		nestedUnsure := false
		// fileReads: every substitution that is no filter only reads files (LarkFileReadSubstitution).
		fileReads := true
		for _, nested := range s.Nested {
			if inner, ok := LarkArithmetic(nested); ok {
				// $((…)) is arithmetic, not a subshell: it runs only its own $(…). It stays unsure (a variable's
				// value is evaluated as an expression, which may hold a substitution of its own).
				nestedUnsure, fileReads = true, false
				for _, c := range inner {
					child := ClassifyLarkAt(c, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
					if len(child.Calls) > 0 || child.Unknown || child.Unparsed {
						v.Other = true
					}
					merge(child)
				}
				continue
			}
			child := ClassifyLarkAt(nested, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
			if len(child.Calls) > 0 || child.Unknown || child.Unparsed {
				v.Other = true
			}
			filter := LarkFilterSubstitution(nested)
			formatting := filter || (resultAssignment || projectFile != nil) && LarkSubstitutionFilter(nested, resultAssignment, projectFile)
			readResult := resultAssignment && LarkClassifiedReadSubstitution(gates, child)
			nestedUnsure = nestedUnsure || !formatting && !readResult || child.Unknown || child.Unparsed || child.Unsure
			fileReads = fileReads && (filter || LarkFileReadSubstitution(nested)) &&
				len(child.Calls) == 0 && !child.Unknown && !child.Unparsed && !child.Unsure
			merge(child)
		}
		// Output filters in a substitution do not make the enclosing command
		// opaque. Gated calls and unresolved execution inside it still do. A lark-cli command's argument may also come
		// from a file (`$(cat ids.txt)`, `$(< ids.txt)`, #9101), as from $(head …): a write with it stays unknown by
		// the dynamic-argument rule below. In any other command's argument (curl's) a file read stays unsure: it could
		// carry the file elsewhere.
		cliFileRead := s.ArgSubst && nestedUnsure && fileReads && LarkSegmentCLI(s.Words)
		// The header of a loop over a file's words, when every such loop only reads Lark (fileLoops): its body is
		// classified segment by segment below, as any loop's.
		loopFileRead := fileLoops && len(s.Words) > 0 && s.Words[0] == "for"
		if s.ArgSubst && nestedUnsure && !cliFileRead && !loopFileRead {
			v.Unsure, v.Other = true, true
		}
		if v.Deny != "" {
			return v
		}
		words := s.Words
		// Loop bodies may prefix the invocation with both a shell keyword and environment assignments.
		for len(words) > 0 && (words[0] == "do" || words[0] == "then" || words[0] == "else") {
			words = words[1:]
			v.Other = true
		}
		// Leading assignments: alone they set a variable for later words; before ol only the account / timeout.
		envWords := words
		if len(envWords) > 0 && envWords[0] == "export" {
			envWords = envWords[1:]
		}
		for _, w := range envWords {
			if !IsAssignment(w) {
				break
			}
			executableEnv = executableEnv || LarkExecutableAssignment(w, remote, extraPATH)
			v.ExecutableEnv = v.ExecutableEnv || LarkPolicyExecutableAssignment(w, remote, extraPATH)
		}
		var env []string
		for len(words) > 0 && IsAssignment(words[0]) {
			env = append(env, words[0])
			words = words[1:]
		}
		if len(words) > 0 && words[0] == "export" {
			for _, w := range words[1:] {
				if !IsAssignment(w) {
					continue
				}
				k, val, _ := strings.Cut(w, "=")
				setAssignVar(k, val)
			}
		}
		if len(words) > 0 && words[0] == "unset" {
			for _, w := range words[1:] {
				if !strings.HasPrefix(w, "-") {
					delete(assignVars, w)
				}
			}
		}
		if len(words) == 0 {
			if SegmentMentionsGateOrCLI(gates, s.Text, s.Redirect, env) {
				v.NonCallMentionsGateOrCLI = true
			}
			for _, a := range env {
				k, val, _ := strings.Cut(a, "=")
				setAssignVar(k, val)
			}
			if varsStable {
				for _, a := range env {
					k, val, _ := strings.Cut(a, "=")
					if strings.ContainsAny(val, "$`") {
						delete(vars, k) // known only when it runs: stays a variable
						continue
					}
					vars[k] = val
				}
			}
			continue
		}
		for _, w := range words {
			if LarkWordMentionsConfigPath(w, vars, assignVars, homeTrusted) {
				v.Deny = "不要读或改 lark-cli 的配置和凭据（~/.lark-cli）：飞书用 lark-cli 命令，它自己带登录。"
				return v
			}
		}
		if s.Redirect != "" {
			for _, tok := range strings.Fields(s.Redirect) {
				target := strings.Trim(strings.TrimLeft(tok, "0123456789<>"), "\"'")
				if LarkWordMentionsConfigPath(tok, vars, assignVars, homeTrusted) ||
					target != "" && LarkWordMentionsConfigPath(target, vars, assignVars, homeTrusted) {
					v.Deny = "不要读或改 lark-cli 的配置和凭据（~/.lark-cli）：飞书用 lark-cli 命令，它自己带登录。"
					return v
				}
			}
		}
		for _, word := range words {
			if IsAssignment(word) {
				executableEnv = executableEnv || LarkExecutableAssignment(word, remote, extraPATH)
				v.ExecutableEnv = v.ExecutableEnv || LarkPolicyExecutableAssignment(word, remote, extraPATH)
			}
		}
		// zsh's `=cmd` expansion names the command it runs (`=sh` is `sh`, `=env` is `env`, `=ex` is the gate):
		// UnwrapCommand, ShellScriptIndex, GateOf and IsLarkCLI must all read the resolved name, not its `=` spelling,
		// or a shell, wrapper or gate behind it stays ordinary and its carried write reaches the gate without a card.
		words = append([]string{strings.TrimPrefix(words[0], "=")}, words[1:]...)
		rawWords := words
		var parsed bool
		words, parsed = UnwrapCommand(words)
		if !parsed {
			cwdChanged = true
			v.Other = true
			v.Unknown = v.Unknown || GateNamed(gates, s.Text) || GateNamedFields(gates, words) || LarkCLIRe.MatchString(s.Text)
			if SegmentMentionsGateOrCLI(gates, s.Text, s.Redirect, s.Words) {
				v.NonCallMentionsGateOrCLI = true
			}
			for _, word := range words {
				v.Unknown = v.Unknown || strings.ContainsAny(word, "$`*?[]{}")
			}
			if GateNamedFields(gates, rawWords) && rawWordsHaveSuspectOutbound(rawWords) {
				v.SuspectOutbound = true
			}
			if allArgs, envCmd, hasSplit, ok := extractEnvSplitArgs(rawWords); hasSplit {
				if !ok {
					v.Unknown = true
				} else {
					merge(ClassifyLarkAt(envCmd, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts))
					if envSplitArgsHaveSuspectOutbound(gates, allArgs) {
						v.SuspectOutbound = true
					}
				}
			}
			continue
		}
		if len(words) == 0 {
			continue
		}
		name := words[0]
		if LarkCommandChangesDir(name) {
			cwdChanged = true
		}
		gate := -1
		if (name == "bash" || name == "sh") && len(words) > 1 {
			if i := GateOf(gates, words[1]); i >= 0 {
				gate, words = i, words[1:]
			}
		}
		if gate < 0 {
			gate = GateOf(gates, name)
		}
		shellScripts, shellScriptSpans, shellScriptsOpaque := extractShellScripts(words)
		nonCallSegment := true
		switch {
		case len(shellScripts) > 0:
			nonCallSegment = false
			v.Other = true
			if shellScriptsOpaque {
				v.Unknown = true
			}
			prefixLen := len(s.Words) - len(words)
			if prefixLen > 0 && SegmentMentionsGateOrCLI(gates, "", "", s.Words[:prefixLen]) ||
				TextMentionsGateOrCLI(gates, s.Redirect) ||
				segmentNonScriptWordsMentionGateOrCLI(gates, words, shellScriptSpans) {
				v.NonCallMentionsGateOrCLI = true
			}
			for i, script := range shellScripts {
				span := shellScriptSpans[i]
				merge(LarkCarriedBodies(ClassifyLarkAt(script, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts), s, prefixLen+span[0], prefixLen+span[1]))
			}
		case name == "eval":
			nonCallSegment = false
			v.Other = true
			prefixLen := len(s.Words) - len(words)
			if prefixLen > 0 && SegmentMentionsGateOrCLI(gates, "", "", s.Words[:prefixLen]) ||
				TextMentionsGateOrCLI(gates, s.Redirect) {
				v.NonCallMentionsGateOrCLI = true
			}
			merge(LarkCarriedBodies(ClassifyLarkAt(strings.Join(words[1:], " "), gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts), s, prefixLen+1, len(s.Words)))
		case CodeBuiltinRuns(name, words) && (GateNamed(gates, s.Text) || GateNamedFields(gates, words)):
			v.Other, v.Unknown = true, true
			scripts := extractEmulateScripts(words)
			if len(scripts) == 0 {
				if rawWordsHaveSuspectOutbound(words) {
					v.SuspectOutbound = true
				}
			} else {
				for _, script := range scripts {
					sub := ClassifyLarkAt(script, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
					v.SuspectOutbound = v.SuspectOutbound || sub.SuspectOutbound || LarkCallsHaveUserMessageSend(sub.Calls)
					v.CliWrite = v.CliWrite || sub.CliWrite
					if sub.Unparsed && rawWordsHaveSuspectOutbound(words) {
						v.SuspectOutbound = true
					}
				}
			}
		case name == "trap" && (GateNamed(gates, strings.Join(words[1:], " ")) || GateNamedFields(gates, words) || LarkCLIRe.MatchString(strings.Join(words[1:], " "))):
			// The action runs later, but it is code this command carries: its gated call must be confirmed now.
			// GateNamedFields also sees a gate name packed inside a wrapper's quoted action (`sh -c "ex POST …"`),
			// which GateNamed stops at the wrapper word.
			v.Other, v.Unknown = true, true
			if scripts, queryOnly := extractTrapScripts(words); !queryOnly {
				if len(scripts) == 0 {
					if rawWordsHaveSuspectOutbound(words) {
						v.SuspectOutbound = true
					}
				} else {
					for _, script := range scripts {
						sub := ClassifyLarkAt(script, gates, cwd, risk, extraPATH, depth+1, remote, relax, dlOpts)
						v.SuspectOutbound = v.SuspectOutbound || sub.SuspectOutbound || LarkCallsHaveUserMessageSend(sub.Calls)
						v.CliWrite = v.CliWrite || sub.CliWrite
						if sub.Unparsed && rawWordsHaveSuspectOutbound(words) {
							v.SuspectOutbound = true
						}
					}
				}
			}
		case IsLarkCLI(name):
			// As for gated calls (ParseGateCall): literal assignments earlier in the command resolve; what stays a
			// variable may be a flag value of a read, never a command word, an api route or anything of a write.
			args := make([]string, len(words)-1)
			for i, a := range words[1:] {
				args[i] = ExpandKnownVars(a, vars)
			}
			dynamic := strings.ContainsAny(strings.Join(args, " "), "$`")
			callOpts := dlOpts
			if remote {
				callOpts.Remote = true
				callOpts.RelaxedPath = false
			}
			if cwdChanged || LarkSegmentChangesDir(s.Words, len(words)) {
				callOpts.Cwd = ""
			}
			c, deny, ok := parseLarkCLIWithOpts(args, risk, callOpts)
			if deny != "" {
				v.Deny = deny
				return v
			}
			if !ok {
				v.Other, v.CliWrite, v.Unknown = true, true, true
				v.NonCallMentionsGateOrCLI = true
				continue
			}
			// The download exemption depends on the whole flag list. A splitting expansion can change the
			// output argument or add flags, including when the initial value was statically resolved.
			if c.downloadLocal && SplitGateArguments(s.Text) {
				c.downloadLocal, c.Risk, c.Unverified = false, "", true
				v.Other, v.Unknown = true, true
			}
			if !c.CliRead() {
				v.CliWrite = true
			}
			// An unquoted variable can add words; that matters only to a read that --dry-run or --help made one
			// (a later --dry-run=false sends): a command's own risk and an api method are set by its literal words.
			flagRead := FlagOn(args, "--dry-run") || FlagOn(args, "-h", "--help")
			if dynamic && (!c.CliRead() || strings.Contains(c.Path, "$") || strings.Contains(strings.Join(args, " "), "`") || flagRead && SplitGateArguments(s.Text)) {
				c.Unverified = true
				v.Other, v.Unknown = true, true
			}
			if s.ArgSubst && nestedUnsure && !cliFileRead {
				c.Unverified = true
			}
			prefixLen := len(s.Words) - len(words)
			if prefixLen > 0 && SegmentMentionsGateOrCLI(gates, "", "", s.Words[:prefixLen]) ||
				TextMentionsGateOrCLI(gates, s.Redirect) {
				v.NonCallMentionsGateOrCLI = true
			}
			v.Calls = append(v.Calls, c)
			seg.call = true // its words go to lark-cli alone, its output is data
			continue
		case gate >= 0:
			nonCallSegment = false
			g := gates[gate]
			for _, a := range env {
				if k, _, _ := strings.Cut(a, "="); !slices.Contains(g.AllowedEnv, k) {
					v.Other = true
				}
			}
			if s.ArgSubst || SplitGateArgumentsForGate(s.Text) {
				v.Other, v.Unknown = true, true
				v.Unread = append(v.Unread, gate)
				v.NonCallMentionsGateOrCLI = true
				if len(words) > 2 && gateRawRouteSuspectsOutbound(effectiveGateRawMethod(words[1:]), words[2]) {
					v.SuspectOutbound = true
				}
				continue
			}
			args := words[1:]
			argsAt := len(s.Words) - len(args) // UnwrapCommand and the prefixes above leave a suffix of s.Words
			c, deny, ok := ParseGateCall(g, args, vars, env, cwd, func(i int) bool {
				literal := LarkSegmentLiterals(s)
				return argsAt+i < len(literal) && literal[argsAt+i]
			})
			if deny != "" {
				v.Deny = deny
				return v
			}
			if !ok {
				v.Other, v.Unknown = true, true
				v.Unread = append(v.Unread, gate)
				v.NonCallMentionsGateOrCLI = true
				if len(args) >= 2 && gateRawRouteSuspectsOutbound(effectiveGateRawMethod(args), args[1]) {
					// The strict parser rejected the route (traversal, encoded separator or bad encoding), but its
					// best-effort form is a send/reply/comment/mail shape. Full access must not auto-approve it.
					v.SuspectOutbound = true
				}
				continue
			}
			prefixLen := len(s.Words) - len(words)
			if prefixLen > 0 && SegmentMentionsGateOrCLI(gates, "", "", s.Words[:prefixLen]) ||
				TextMentionsGateOrCLI(gates, s.Redirect) {
				v.NonCallMentionsGateOrCLI = true
			}
			c.Gate = gate
			v.Calls = append(v.Calls, c)
		case name == "curl" || name == "wget" || name == "http" || name == "xh":
			if g, ok := GateAimed(gates, s.Text); ok {
				v.Deny = "不要直接 curl " + g.Title + " 的接口：用 " + g.Command + "，写操作要先在手机上确认。"
				return v
			}
			v.Other = true
		case filepath.Base(name) == "ssh":
			nonCallSegment = false
			v.Other = true
			remote, ok := SshRemoteCommand(words[1:])
			if !ok || remote == "" {
				seg.opaque = true // a login shell there runs whatever comes in
				v.Unknown = v.Unknown || LarkCLIRe.MatchString(s.Text)
				if SegmentMentionsGateOrCLI(gates, s.Text, s.Redirect, s.Words) {
					v.NonCallMentionsGateOrCLI = true
				}
				continue
			}
			prefixLen := len(s.Words) - len(words)
			if prefixLen > 0 && SegmentMentionsGateOrCLI(gates, "", "", s.Words[:prefixLen]) ||
				TextMentionsGateOrCLI(gates, s.Redirect) {
				v.NonCallMentionsGateOrCLI = true
			}
			// lark-cli there acts as the user too: only what the gate can read as reads stays out of the way.
			remoteOpts := dlOpts
			remoteOpts.Remote = true
			remoteOpts.RelaxedPath = false
			remoteOpts.Cwd = ""
			child := ClassifyLarkAt(remote, gates, "", risk, extraPATH, depth+1, true, relax, remoteOpts)
			for i := range child.Calls {
				child.Calls[i].BodyLiteral = false // the words ssh joined may have been expanded here first
				if !child.Calls[i].CLI {
					child.Unknown = true // a gated command there is not this machine's gate
					child.Calls[i].Unverified = true
				}
			}
			merge(child)
			v.Unsure = v.Unsure || child.Unsure
			v.Unknown = v.Unknown || child.Unparsed && LarkCLIRe.MatchString(remote)
			seg.call = true // the remote command, read above, is what its words do
		case filepath.Base(name) == "perl" && PerlSubstitution(words[1:]):
			v.Other = true // it edits text and runs none of it, whatever its pattern names
		case name == "for" || name == "done" || name == "fi":
			v.Other = true // a loop's words are its variable's values: run only where a command uses $var (DynamicCommandName)
		case IsLarkFilter(words) && len(env) == 0:
			seg.filter = true
		case (name == "ls" || name == "stat") && len(env) == 0:
			safe, deny := LarkSafePathInspection(cmd, s.Text, words, vars, assignVars)
			if deny {
				v.Deny = "不要读或改 lark-cli 的配置和凭据（~/.lark-cli）：飞书用 lark-cli 命令，它自己带登录。"
				return v
			}
			if safe {
				v.Other, seg.filter = true, true
			} else {
				v.Other, seg.program = true, true
				if LarkCLIRe.MatchString(s.Text) {
					v.Unknown = true
				}
			}
		case len(env) == 0 && (name == "test" || name == "[" || (name == "if" || name == "elif") && len(words) > 1 && (words[1] == "test" || words[1] == "[")):
			safe, deny := LarkSafePlainTestSegment(s.Text, vars, assignVars)
			if deny {
				v.Deny = "不要读或改 lark-cli 的配置和凭据（~/.lark-cli）：飞书用 lark-cli 命令，它自己带登录。"
				return v
			}
			if safe {
				v.Other, seg.filter = true, true
			} else {
				v.Other, seg.program = true, true
				if LarkCLIRe.MatchString(s.Text) {
					v.Unknown = true
				}
			}
		case name == "chmod" && len(env) == 0 && !LarkCLIRe.MatchString(s.Text):
			v.Other = true // chmod only changes file mode bits and cannot execute a written file
		case name == "tee":
			v.Other, seg.filter, seg.writes = true, true, true
		default:
			v.Other, seg.program = true, true
			// Inline Python that can start nothing holds lark-cli's name as data (#8148); it may write it to a file.
			inert := InertPythonCode(words)
			// In bypass/relaxed mode, an inline Python script whose only subprocess calls are statically proven
			// read-only lark-cli argv lists is classified as verified read-only calls instead of opaque unknown.
			var pyReadCalls []LarkCall
			pyReadOnly := false
			staticSeg := StaticSelfContainedSegment(s.Text, s.Words, words, stdinPrograms[s.Text])
			if relax && !inert && staticSeg && !larkgateport.ArgsHaveShellExpansion(s.Text, words) {
				pyReadCalls, pyReadOnly = ReadOnlyLarkCLIPythonCalls(words, gates, risk, dlOpts)
			}
			dynamicName := DynamicCommandName(name)
			if LarkCLIRe.MatchString(s.Text) && !inert && !pyReadOnly || dynamicName {
				v.Unknown = true // an interpreter, wrapper or script may invoke the CLI
			}
			v.Dynamic = v.Dynamic || dynamicName
			if pyReadOnly {
				v.Calls = append(v.Calls, pyReadCalls...)
				nonCallSegment = false
			}
			if inert && LarkCLIRe.MatchString(s.Text) {
				if files, ok := PythonWrites(words); ok {
					seg.notes = append(seg.notes, files...)
				} else {
					seg.writes = true
				}
			}
			// A program whose code the command does not show may run lark-cli; inline code that runs nothing
			// else is read by its own words above, provided no shell expansion, glob/brace, xargs, or unsafe env can alter it.
			seg.opaque = (IndirectLarkCommand(name) || SortExecutesProgram(words)) && !(staticSeg && (SelfContainedCode(words) || inert || pyReadOnly))
			// Code the shell fills in at run time ("$CODE", "${CODE}") is not the code InertPythonCode read.
			// The splitter's Words have quotes removed, so a character scan would also flag '$'/'`' that are
			// literal inside a single-quoted Python string; inspect the parsed argument words instead.
			seg.inline = (inert || pyReadOnly) && !larkgateport.ArgsHaveShellExpansion(s.Text, words)
			sequential = sequential && name != "trap" // its code runs later
		}
		if nonCallSegment && SegmentMentionsGateOrCLI(gates, s.Text, s.Redirect, s.Words) {
			v.NonCallMentionsGateOrCLI = true
		}
	}
	if LarkTextRuns(cmd, flow, sequential) {
		v.Other, v.Unknown = true, true
	}
	if executableEnv && (len(v.Calls) > 0 || LarkCLIRe.MatchString(cmd)) {
		v.Other, v.Unknown = true, true
	}
	if len(v.Calls) == 0 {
		v.Other = true
	}
	return v
}

func envSplitArgsHaveSuspectOutbound(gates []proto.CommandGate, allArgs []string) bool {
	for k := 0; k+2 < len(allArgs); k++ {
		if GateOf(gates, allArgs[k]) >= 0 && gateRawRouteSuspectsOutbound(effectiveGateRawMethod(allArgs[k+1:]), allArgs[k+2]) {
			return true
		}
	}
	return false
}

func rawWordsHaveSuspectOutbound(words []string) bool {
	joined := strings.ToLower(strings.Join(words, " "))
	hasWriteSignal := gateLiteralWriteMethod.MatchString(joined)
	if !hasWriteSignal {
		for _, w := range words {
			for _, field := range strings.FieldsFunc(w, func(r rune) bool {
				return r == ' ' || r == '\t' || r == '\n' || strings.ContainsRune("'\"`;&|()", r)
			}) {
				if field == "-d" || field == "--data" || strings.HasPrefix(field, "--data=") ||
					field == "--data-raw" || strings.HasPrefix(field, "--data-raw=") ||
					field == "--data-urlencode" || strings.HasPrefix(field, "--data-urlencode=") ||
					field == "--json" || strings.HasPrefix(field, "--json=") ||
					field == "-F" || field == "--form" || strings.HasPrefix(field, "--form=") ||
					field == "--form-string" || strings.HasPrefix(field, "--form-string=") ||
					field == "--upload" || strings.HasPrefix(field, "--upload=") ||
					strings.HasPrefix(field, "-X") && strings.ContainsAny(field, "$`") {
					hasWriteSignal = true
					break
				}
			}
			if hasWriteSignal {
				break
			}
		}
	}
	if !hasWriteSignal {
		return false
	}
	if LarkLooseOutboundKeyword.MatchString(joined) {
		return true
	}
	for _, w := range words {
		for _, field := range strings.FieldsFunc(w, func(r rune) bool {
			return r == ' ' || r == '\t' || r == '\n' || strings.ContainsRune("='\"`;&|()", r)
		}) {
			if gateRawRouteSuspectsOutbound("POST", field) {
				return true
			}
		}
	}
	return false
}

func segmentNonScriptWordsMentionGateOrCLI(gates []proto.CommandGate, words []string, spans [][2]int) bool {
	var nonScript []string
	for i, w := range words {
		inSpan := false
		for _, sp := range spans {
			if i >= sp[0] && i < sp[1] {
				inSpan = true
				break
			}
		}
		if !inSpan {
			nonScript = append(nonScript, w)
		}
	}
	return len(nonScript) > 0 && SegmentMentionsGateOrCLI(gates, "", "", nonScript)
}

func LarkCommandChangesDir(name string) bool {
	switch name {
	case "cd", "pushd", "popd", "builtin", "source", ".", "eval":
		return true
	}
	return DynamicCommandName(name)
}

func LarkSegmentChangesDir(rawWords []string, unwrappedLen int) bool {
	prefixLen := len(rawWords) - unwrappedLen
	if prefixLen <= 0 {
		return false
	}
	for _, w := range rawWords[:prefixLen] {
		if w == "-C" || w == "-D" || w == "--chdir" ||
			strings.HasPrefix(w, "-C") || strings.HasPrefix(w, "-D") || strings.HasPrefix(w, "--chdir=") {
			return true
		}
	}
	return false
}

// CodeBuiltinRuns reports a zsh builtin that executes code supplied as an argument. The code is not
// parsed here: when it names a gate, the whole command must be confirmed rather than treated as ordinary.
func CodeBuiltinRuns(name string, words []string) bool {
	if name != "emulate" {
		return false
	}
	return len(extractEmulateScripts(words)) > 0
}

func extractEmulateScripts(words []string) []string {
	if len(words) == 0 || words[0] != "emulate" {
		return nil
	}
	for i := 1; i < len(words); i++ {
		// A `--` only ends emulate's own options: the shell name and its -c still follow it (zsh's
		// `emulate -- zsh -c CODE` runs CODE), so keep scanning rather than treating it as a stop.
		w := words[i]
		if w == "--" {
			continue
		}
		if w == "-c" {
			if i+1 < len(words) {
				return []string{words[i+1]}
			}
			return nil
		}
		if strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") {
			if cIdx := strings.IndexByte(w[1:], 'c'); cIdx >= 0 {
				var scripts []string
				if tail := w[2+cIdx:]; tail != "" {
					scripts = append(scripts, tail)
				}
				if i+1 < len(words) {
					scripts = append(scripts, words[i+1])
				}
				return scripts
			}
		}
	}
	return nil
}

func extractTrapScripts(words []string) (scripts []string, queryOnly bool) {
	if len(words) <= 1 {
		return nil, true
	}
	i := 1
	for i < len(words) {
		w := words[i]
		if w == "--" {
			i++
			break
		}
		if !strings.HasPrefix(w, "-") || w == "-" {
			break
		}
		if strings.HasPrefix(w, "--") {
			return nil, false
		}
		for j := 1; j < len(w); j++ {
			if w[j] != 'l' && w[j] != 'p' {
				return nil, false
			}
			queryOnly = true
		}
		i++
	}
	if queryOnly {
		return nil, true
	}
	if i >= len(words) {
		return nil, false
	}
	action := words[i]
	if action == "" || action == "-" {
		return nil, false
	}
	return []string{action}, false
}

// LarkClassifiedReadSubstitution is a command substitution made solely of calls already proven to be reads. Its
// output can be stored or formatted as data; the enclosing executable and any eval/shell use are checked separately.
func LarkClassifiedReadSubstitution(gates []proto.CommandGate, v LarkVerdict) bool {
	return len(v.Calls) > 0 && !v.Other && !v.Unknown && !v.Unparsed && !v.Unsure &&
		!slices.ContainsFunc(v.Calls, func(c LarkCall) bool { return !LarkCallRead(gates, c) || !LarkBypassSafe(c) })
}

func LarkFilterSubstitution(cmd string) bool {
	return LarkSubstitutionFilter(cmd, false, nil)
}

// Only assignments may use self-contained inline code. Only a printed
// pipeline may start with a file projection, with no redirects or nested calls.
func LarkSubstitutionFilter(cmd string, inlineCode bool, projectFile func([]string) bool) bool {
	segs, ok := shellcmd.Split(cmd)
	if !ok || len(segs) == 0 {
		return false
	}
	for i, s := range segs {
		if s.Subst || len(s.Words) == 0 || projectFile != nil && s.Redirect != "" {
			return false
		}
		words, ok := UnwrapCommand(s.Words)
		if !ok || len(words) == 0 || len(words) != len(s.Words) {
			return false
		}
		if i == 0 && projectFile != nil && projectFile(words) {
			continue
		}
		if !IsLarkFilter(words) && (!inlineCode || !SelfContainedSegment(words, s.Words, s.Text)) {
			return false
		}
	}
	return true
}

func (opts LarkDownloadOpts) SafeProjectionPath(path string) bool {
	return !opts.Remote && larkgateport.SafeReadOnlyPath(path) && !IsVirtualFSPath(path) && !InboxHasCredentialSegment(path) &&
		(opts.SecretCheck == nil || !opts.SecretCheck(path, opts.Cwd))
}

func LarkFileReadSubstitution(cmd string) bool {
	return larkgateport.FileReadSubstitution(cmd, larkgateport.SafeReadOnlyPath)
}

// LarkSegmentCLI: a segment's command, past loop keywords, assignments and wrappers (timeout N…), is lark-cli.
func LarkSegmentCLI(words []string) bool {
	for len(words) > 0 && (words[0] == "do" || words[0] == "then" || words[0] == "else" || IsAssignment(words[0])) {
		words = words[1:]
	}
	words, ok := UnwrapCommand(words)
	return ok && len(words) > 0 && IsLarkCLI(words[0])
}

// IsAssignment reports a shell variable assignment word. The implementation
// lives in the shellcmd leaf so command-gate packages can share it without
// importing larkgate's larger dependency closure.
func IsAssignment(w string) bool {
	return shellcmd.IsAssignment(w)
}

// IndirectLarkCommand identifies opaque execution in a command already naming the CLI.
// Without that context, interpreters and script files stay outside this gate.
func IndirectLarkCommand(name string) bool {
	if name == "[" || name == "[[" {
		return false
	}
	if strings.ContainsAny(name, "$`*?[]{}~") {
		return true
	}
	base := filepath.Base(name)
	if LarkInterpreter.MatchString(base) {
		return true
	}
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "python", "python2", "python3", "node", "nodejs", "perl", "ruby", "lua", "php", "eval", "xargs", "source", ".", "env", "exec", "command", "sudo", "timeout", "builtin", "busybox", "time", "!", "nohup", "nice", "setsid", "ssh", "awk", "gawk", "sed", "find":
		return true
	}
	if strings.Contains(name, "/") {
		if dir := filepath.Dir(name); dir == "/bin" || dir == "/usr/bin" {
			if LarkFilters[base] {
				return false
			}
			switch base {
			case "rm", "git", "tee", "ls", "cat", "curl", "wget":
				return false
			}
		}
		return true
	}
	return strings.HasSuffix(name, ".sh") || strings.HasSuffix(name, ".py") || strings.HasSuffix(name, ".js")
}

// These variables can replace the executable or load code before a nominally read-only CLI call.
var LarkExecutableEnv = map[string]bool{
	"PATH": true, "NODE_OPTIONS": true, "NODE_PATH": true, "BASH_ENV": true, "ENV": true, "ZDOTDIR": true,
	"LD_PRELOAD": true, "LD_LIBRARY_PATH": true, "DYLD_INSERT_LIBRARIES": true,
	"PYTHONPATH": true, "PYTHONSTARTUP": true, "PYTHONUSERBASE": true, "PYTHONHOME": true,
	"RUBYOPT": true, "RUBYLIB": true,
	"PERL5OPT": true, "PERL5LIB": true, "PERL5DB": true,
	"LUA_INIT": true, "LUA_INIT_5_3": true, "LUA_INIT_5_4": true, "LUA_PATH": true, "LUA_CPATH": true,
	"AWKPATH": true, "AWKLIBPATH": true,
	"PHPRC": true, "PHP_INI_SCAN_DIR": true,
}

var LarkInterpreter = lazyre.New(`^(?:python|node|perl|ruby|lua|php)(?:[0-9]+(?:\.[0-9]+)*)?$`)

var RedirectFD = lazyre.New(`^[0-9]*[<>]&[0-9]+$`)

// SafeRedirect is used only by readsOnlyMemory. It accepts /tmp and /dev/null;
// readsOnlyMemory rejects /tmp separately. Lark redirect targets are not checked here.
func SafeRedirect(r string) bool {
	for _, t := range strings.Fields(r) {
		if strings.ContainsAny(t, "$`*?[]{}~\"'\\") {
			return false
		}
		if strings.HasSuffix(t, ">") || strings.HasSuffix(t, "<") {
			return false
		}
		if RedirectFD.MatchString(t) {
			continue
		}
		t = strings.TrimLeft(t, "0123456789&>")
		t = shellcmd.CleanPath(t) // a POSIX path on every host: filepath.Clean reads /dev/null as \dev\null on Windows
		if t == "/dev/null" || strings.HasPrefix(t, "/tmp/") {
			continue
		}
		return false
	}
	return true
}

func GateOf(gates []proto.CommandGate, name string) int {
	return larkgateport.GateIndex(gates, name)
}

// GateAimed: text reaches a gate's API (its base's host, or its path prefix).
func GateAimed(gates []proto.CommandGate, text string) (proto.CommandGate, bool) {
	return larkgateport.DirectTarget(gates, text)
}

// GateNamed reports literal gate command words in a command the shell
// splitter could not read. The AST preserves names next to redirections;
// the fallback is deliberately conservative about quoted text.
func GateNamed(gates []proto.CommandGate, cmd string) bool {
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err == nil {
		found := false
		syntax.Walk(tree, func(node syntax.Node) bool {
			call, ok := node.(*syntax.CallExpr)
			if !ok || len(call.Args) == 0 || found {
				return !found
			}
			words := make([]string, len(call.Args))
			for i, word := range call.Args {
				words[i], _ = ExecutionWord(word)
			}
			suffix, ok := UnwrapCommand(words)
			if ok && len(suffix) > 0 {
				found = GateOf(gates, suffix[0]) >= 0
				if !found && (suffix[0] == "bash" || suffix[0] == "sh") && len(suffix) > 1 {
					found = GateOf(gates, suffix[1]) >= 0
				}
			}
			return !found
		})
		return found
	}
	cmd = strings.NewReplacer("<", " ", ">", " ").Replace(cmd)
	for _, word := range strings.Fields(cmd) {
		if GateOf(gates, strings.Trim(word, "'\"`;&|()")) >= 0 {
			return true
		}
	}
	return false
}

// GateNamedFields keeps a gate name visible when an unsupported wrapper leaves its
// command packed inside one quoted or option=value word (for example env -S).
// This fallback only confirms; it never reinterprets or executes those words.
func GateNamedFields(gates []proto.CommandGate, words []string) bool {
	for _, word := range words {
		fields := strings.FieldsFunc(word, func(r rune) bool {
			return r == ' ' || r == '\t' || r == '\n' || strings.ContainsRune("='\"`;&|()", r)
		})
		for _, field := range fields {
			if GateOf(gates, field) >= 0 {
				return true
			}
		}
	}
	return false
}

// LarkVariableScopeStable reports whether straight-line assignments can be
// used to expand a later route. Only known read-only commands can appear
// between those assignments and the gated call.
func LarkVariableScopeStable(cmd string, gates []proto.CommandGate) bool {
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return false
	}
	stable := true
	syntax.Walk(tree, func(node syntax.Node) bool {
		if !stable {
			return false
		}
		switch n := node.(type) {
		case *syntax.IfClause, *syntax.ForClause, *syntax.WhileClause, *syntax.CaseClause, *syntax.FuncDecl, *syntax.DeclClause:
			stable = false
			return false
		case *syntax.Stmt:
			if n.Background || n.Negated || n.Coprocess {
				stable = false
				return false
			}
		case *syntax.BinaryCmd:
			// A pipeline's parts and what follows && or || may run in a subshell or not at all: an assignment there
			// may never reach later commands. Commands there are checked as anywhere else.
			syntax.Walk(n, func(inner syntax.Node) bool {
				if call, ok := inner.(*syntax.CallExpr); ok && len(call.Assigns) > 0 {
					stable = false
				}
				return stable
			})
			return stable
		case *syntax.Assign:
			if n.Append || n.Index != nil || n.Array != nil || n.Value == nil {
				stable = false
				return false
			}
		case *syntax.ArithmExp:
			stable = false
			return false
		case *syntax.ParamExp:
			if n.Exp != nil {
				stable = false
				return false
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			words := make([]string, len(n.Args))
			for i, word := range n.Args {
				words[i], _ = ExecutionWord(word)
			}
			suffix, ok := UnwrapCommand(words)
			if !ok || len(suffix) == 0 {
				stable = false
				return false
			}
			name := suffix[0]
			allowed := GateOf(gates, name) >= 0 || IsLarkCLI(name)
			if !allowed && (name == "bash" || name == "sh") && len(suffix) > 1 {
				allowed = GateOf(gates, suffix[1]) >= 0
			}
			if !allowed {
				allowed = map[string]bool{"cat": true, "tee": true, "ls": true, "git": true, "go": true, "pwd": true, "sleep": true, "false": true, ":": true}[name] ||
					IsLarkFilter(suffix) && name != "printf" && name != "cd"
			}
			if !allowed {
				stable = false
				return false
			}
		}
		return true
	})
	return stable
}

var (
	LarkConstantValue = lazyre.New(`^[A-Za-z0-9_-]+$`)
	LarkConstantName  = lazyre.New(`^(?:[a-z][A-Za-z0-9_]*|[A-Z])$`)
	// zsh's lowercase special parameters and hook arrays: the shell sets or reads them itself (=~ fills match, cd runs
	// chpwd_functions). bash's are all uppercase or start with "_", which LarkConstantName already rules out.
	LarkShellLowercase = map[string]bool{"argv": true, "status": true, "pipestatus": true, "path": true, "cdpath": true,
		"fpath": true, "fignore": true, "mailpath": true, "manpath": true, "module_path": true, "psvar": true, "watch": true,
		"match": true, "mbegin": true, "mend": true, "reply": true, "signals": true, "histchars": true, "prompt": true,
		"funcstack": true, "funcfiletrace": true, "funcsourcetrace": true, "functrace": true, "options": true,
		"parameters": true, "commands": true, "aliases": true, "galiases": true, "saliases": true, "functions": true,
		"builtins": true, "reswords": true, "history": true, "historywords": true, "jobdirs": true, "jobstates": true,
		"jobtexts": true, "dirstack": true, "modules": true, "nameddirs": true, "userdirs": true, "usergroups": true,
		"errnos": true, "sysparams": true, "termcap": true, "terminfo": true, "mapfile": true, "epochtime": true,
		"langinfo": true, "keymaps": true, "widgets": true, "patchars": true, "words": true, "compstate": true}
)

// LarkPlainTest: test / [ arguments that are only string and file tests, as in [[ ]]; zsh evaluates the operands of
// the others (-t, -v, -eq, …) as arithmetic or a subscript. An expansion is only an operand, right after a literal
// operator, never in an operator's place.
func LarkPlainTest(args []*syntax.Word) bool {
	unary := []string{"-n", "-z", "-e", "-f", "-d", "-s", "-r", "-w", "-x"}
	binary := []string{"=", "==", "!="}
	words := make([]string, len(args))
	dynamic := make([]bool, len(args))
	for i, w := range args {
		words[i], dynamic[i] = ExecutionWord(w)
	}
	for i, w := range words {
		switch {
		case dynamic[i]:
			prevOp := i > 0 && !dynamic[i-1] && (slices.Contains(unary, words[i-1]) || slices.Contains(binary, words[i-1]))
			nextOp := i+1 < len(words) && !dynamic[i+1] && slices.Contains(binary, words[i+1])
			if !prevOp && !nextOp {
				return false
			}
		case strings.HasPrefix(w, "-") && !slices.Contains(unary, w) && w != "-a" && w != "-o":
			return false
		}
	}
	return true
}

// LarkPlainTestWordSafe ensures a word contains only safe literals and plain scalar parameter expansions,
// rejecting zsh subscripts/modifiers, arithmetic/command substitutions, array indexes, and parameter operators.
func LarkPlainTestWordSafe(word *syntax.Word) bool {
	if !LarkScriptWordSafe(word) {
		return false
	}
	safe := true
	syntax.Walk(word, func(node syntax.Node) bool {
		if !safe {
			return false
		}
		if p, ok := node.(*syntax.ParamExp); ok && !ScalarParameter(p) {
			safe = false
			return false
		}
		return true
	})
	return safe
}

// LarkStripLeadingKeywords removes shell control keywords that shellcmd.Split keeps at the start of a segment.
func LarkStripLeadingKeywords(raw string, keywords ...string) string {
	s := strings.TrimSpace(raw)
	for {
		stripped := false
		for _, kw := range keywords {
			if len(s) > len(kw) && s[:len(kw)] == kw && strings.ContainsRune(" \t\n", rune(s[len(kw)])) {
				s = strings.TrimSpace(s[len(kw):])
				stripped = true
			}
		}
		if !stripped {
			return s
		}
	}
}

// LarkExpandForConfigCheck expands known variables (and trusted $HOME/${HOME}) for credential-path denial checks.
// Used exclusively to trigger denials, never to allow a command.
func LarkExpandForConfigCheck(s string, table map[string]string, homeTrusted bool) string {
	expanded := ExpandKnownVars(s, table)
	if homeTrusted {
		if _, overridden := table["HOME"]; !overridden && strings.Contains(expanded, "$") {
			expanded = ExpandKnownVars(expanded, map[string]string{"HOME": "/home"})
		}
	}
	return expanded
}

// LarkWordMentionsConfigPath checks a single shell word (raw and path-cleaned) against larkgateport.MentionsConfigPath.
func LarkWordMentionsConfigPath(w string, vars, assignVars map[string]string, homeTrusted bool) bool {
	check := func(candidate string) bool {
		if larkgateport.MentionsConfigPath(candidate) {
			return true
		}
		if strings.Contains(candidate, "lark-cli") && larkgateport.MentionsConfigPath(shellcmd.CleanPath(candidate)) {
			return true
		}
		return false
	}
	if check(w) {
		return true
	}
	if check(LarkExpandForConfigCheck(w, assignVars, homeTrusted)) {
		return true
	}
	return check(LarkExpandForConfigCheck(w, vars, homeTrusted))
}

// LarkSafePathInspection validates a bare `ls` or `stat` segment so read-only binary path checks mentioning
// `lark-cli` do not raise false-positive cards while credential paths and unresolved variable paths stay blocked.
func LarkSafePathInspection(cmd, rawText string, words []string, vars, assignVars map[string]string) (safe, deny bool) {
	trimmed := LarkStripLeadingKeywords(rawText, "do", "then", "else")
	tree, err := syntax.NewParser().Parse(strings.NewReader(trimmed), "")
	if err != nil || len(tree.Stmts) != 1 {
		return false, false
	}
	st := tree.Stmts[0]
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || st.Background || st.Coprocess || len(call.Assigns) != 0 || len(call.Args) == 0 {
		return false, false
	}
	cmdName, dyn := ExecutionWord(call.Args[0])
	if dyn || cmdName != "ls" && cmdName != "stat" {
		return false, false
	}
	homeTrusted := !strings.Contains(cmd, "HOME=")
	for _, arg := range call.Args[1:] {
		if !LarkPlainTestWordSafe(arg) {
			return false, false
		}
	}
	for _, w := range words[1:] {
		if LarkWordMentionsConfigPath(w, vars, assignVars, homeTrusted) {
			return false, true
		}
		expanded := ExpandKnownVars(w, vars)
		if LarkCLIRe.MatchString(w) || LarkCLIRe.MatchString(expanded) {
			check := expanded
			if homeTrusted {
				check = strings.ReplaceAll(check, "$HOME/", "/home/")
				check = strings.ReplaceAll(check, "${HOME}/", "/home/")
			}
			if larkgateport.MentionsConfigPath(check) || larkgateport.MentionsConfigPath(shellcmd.CleanPath(check)) {
				return false, true
			}
			if strings.ContainsAny(check, "$`") {
				return false, false
			}
		}
	}
	return true, false
}

// LarkSafePlainTestSegment validates a bare `test` / `[` segment (including after `do`/`then`/`else`/`if`/`elif`)
// against LarkPlainTest and LarkPlainTestWordSafe while keeping credential directories denied.
func LarkSafePlainTestSegment(rawText string, vars, assignVars map[string]string) (safe, deny bool) {
	trimmed := LarkStripLeadingKeywords(rawText, "do", "then", "else", "if", "elif")
	tree, err := syntax.NewParser().Parse(strings.NewReader(trimmed), "")
	if err != nil || len(tree.Stmts) != 1 {
		return false, false
	}
	st := tree.Stmts[0]
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || st.Background || st.Coprocess || len(call.Assigns) != 0 || len(call.Args) < 2 {
		return false, false
	}
	cmdName, dyn := ExecutionWord(call.Args[0])
	if dyn || cmdName != "test" && cmdName != "[" {
		return false, false
	}
	checkArgs := call.Args[1:]
	if cmdName == "[" {
		last, lastDyn := ExecutionWord(checkArgs[len(checkArgs)-1])
		if lastDyn || last != "]" {
			return false, false
		}
		checkArgs = checkArgs[:len(checkArgs)-1]
	}
	if len(checkArgs) == 0 || !LarkPlainTest(checkArgs) {
		return false, false
	}
	for _, arg := range checkArgs {
		if !LarkPlainTestWordSafe(arg) {
			return false, false
		}
		for _, table := range []map[string]string{vars, assignVars} {
			if val, _, ok := LiteralLoopWord(arg, table); ok && (larkgateport.MentionsConfigPath(val) || larkgateport.MentionsConfigPath(shellcmd.CleanPath(val))) {
				return false, true
			}
		}
	}
	return true, false
}

// LarkConstantSafeCommands: commands that cannot set a variable of the shell running them: programs that run in a
// process of their own, and builtins that only print or test. Not printf / print (-v), read, set, or any modifier.
var LarkConstantSafeCommands = map[string]bool{"cd": true, "echo": true, "true": true, "false": true, ":": true,
	"test": true, "[": true, "pwd": true, "cat": true, "tee": true, "ls": true, "head": true, "tail": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "wc": true, "sort": true, "uniq": true, "cut": true,
	"tr": true, "column": true, "jq": true, "awk": true, "sed": true, "paste": true, "seq": true, "date": true,
	"sleep": true, "rm": true, "mkdir": true, "rmdir": true, "cp": true, "mv": true, "touch": true, "basename": true,
	"dirname": true, "diff": true, "comm": true, "nl": true, "fold": true, "base64": true}

// LarkShellUppercase: bash's and zsh's uppercase parameters that the shell itself rewrites while a command runs (cd,
// =~, read, getopts, every command or second). A literal binding of one says nothing about its later value.
var LarkShellUppercase = map[string]bool{"PWD": true, "OLDPWD": true, "FUNCNAME": true, "REPLY": true, "OPTARG": true,
	"OPTIND": true, "LINENO": true, "RANDOM": true, "SRANDOM": true, "SECONDS": true, "EPOCHSECONDS": true,
	"EPOCHREALTIME": true, "HISTCMD": true, "PIPESTATUS": true, "MATCH": true, "MBEGIN": true, "MEND": true,
	"COPROC": true, "MAPFILE": true, "DIRSTACK": true, "GROUPS": true, "PPID": true, "UID": true, "EUID": true,
	"SHLVL": true, "COLUMNS": true, "LINES": true, "TTYIDLE": true, "ERRNO": true}

// LarkShellManaged: a name bash or zsh sets or acts on by itself.
func LarkShellManaged(name string) bool {
	return name == "_" || name == "IFS" || strings.HasPrefix(name, "BASH") || LarkShellUppercase[name] ||
		LarkShellLowercase[name] || strings.HasSuffix(name, "_functions") || strings.HasPrefix(name, "zsh_") ||
		strings.HasPrefix(name, "zle_") || strings.HasPrefix(name, "comp")
}

// LarkConstantNameOK: a lowercase name or one capital letter that the shell never sets itself.
func LarkConstantNameOK(name string) bool {
	return LarkConstantName.MatchString(name) && !LarkShellManaged(name)
}

// LarkLiteralConstants returns the variables provably constant over the whole command, for routes in loops and lists
// that LarkVariableScopeStable rejects (#16491). A constant is assigned exactly once, as `NAME=value` on its own, by a
// top-level statement that always runs: a `;` / newline statement, or an `&&` operand after only `true`, `:` or, in the
// first statement, `cd /tmp`. Its value is a literal of
// [A-Za-z0-9_-], so it cannot change which route a call reaches; its name is one the shell never sets itself
// (LarkConstantNameOK); it is not used before that statement, and no other assignment of it appears. Every command in
// it must be one that cannot set a variable (LarkConstantSafeCommands), every assignment in it must be to such a name,
// and nothing in it may evaluate arithmetic, a subscript or a non-string test; otherwise there are no constants at all.
func LarkLiteralConstants(cmd string, gates []proto.CommandGate) map[string]string {
	out := map[string]string{}
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return out
	}
	type constant struct {
		value string
		at    syntax.Pos
	}
	candidates := map[string]constant{}
	assigned := map[string]int{} // every assignment of each name, anywhere
	used := map[string][]syntax.Pos{}
	opaque := false
	alwaysRuns := func(st *syntax.Stmt, first bool) bool {
		call, ok := st.Cmd.(*syntax.CallExpr)
		if !ok || st.Negated || st.Background || st.Coprocess || len(st.Redirs) > 0 || len(call.Assigns) > 0 {
			return false
		}
		words := make([]string, len(call.Args))
		for i, arg := range call.Args {
			var dynamic bool
			if words[i], dynamic = ExecutionWord(arg); dynamic {
				return false
			}
		}
		switch {
		case len(words) == 1 && (words[0] == "true" || words[0] == ":"):
			return true
		case len(words) == 2 && words[0] == "cd" && words[1] == "/tmp" && first:
			// Only /tmp, as the command's first statement: every user may enter it, and nothing before it runs.
			info, err := os.Stat("/tmp")
			return err == nil && info.IsDir()
		}
		return false
	}
	candidate := func(st *syntax.Stmt) {
		call, ok := st.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) != 0 || len(call.Assigns) != 1 || len(st.Redirs) > 0 || st.Background || st.Coprocess || st.Negated {
			return
		}
		a := call.Assigns[0]
		if a.Append || a.Index != nil || a.Array != nil || a.Naked || a.Value == nil || a.Name == nil {
			return
		}
		value, dynamic := ExecutionWord(a.Value)
		if dynamic || !LarkConstantValue.MatchString(value) || !LarkConstantNameOK(a.Name.Value) {
			return
		}
		candidates[a.Name.Value] = constant{value: value, at: st.Pos()}
	}
	for si, st := range tree.Stmts {
		// A top-level `a && b && NAME=v` is a left-nested chain; walk it in order.
		var chain []*syntax.Stmt
		for cur := st; ; {
			b, ok := cur.Cmd.(*syntax.BinaryCmd)
			if !ok || b.Op != syntax.AndStmt || cur.Negated || cur.Background || cur.Coprocess || len(cur.Redirs) > 0 {
				chain = append([]*syntax.Stmt{cur}, chain...)
				break
			}
			chain = append([]*syntax.Stmt{b.Y}, chain...)
			cur = b.X
		}
		for i, part := range chain {
			if !slices.ContainsFunc(chain[:i], func(prev *syntax.Stmt) bool { return !alwaysRuns(prev, si == 0) }) {
				candidate(part)
			}
		}
	}
	syntax.Walk(tree, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Assign:
			opaque = opaque || n.Index != nil // a[expr]=v evaluates expr as arithmetic
			if n.Name != nil {
				assigned[n.Name.Value]++
				// Only ordinary names: IFS changes how constants split, PATH what runs, and an assignment to one of zsh's
				// integer specials (HISTSIZE=e) evaluates its value as arithmetic.
				opaque = opaque || !LarkConstantNameOK(n.Name.Value) || LarkExecutableEnv[n.Name.Value]
			}
		case *syntax.WordIter:
			if n.Name != nil {
				assigned[n.Name.Value] += 2 // a loop variable is never a constant
			}
		case *syntax.ParamExp:
			if n.Index != nil || n.Slice != nil {
				opaque = true // a subscript or offset is arithmetic
			}
			if n.Param != nil {
				if n.Exp != nil || n.Excl || n.Names != 0 {
					assigned[n.Param.Value] += 2 // ${NAME:=x}, ${!NAME}: assigns or reads indirectly
				}
				used[n.Param.Value] = append(used[n.Param.Value], n.Pos())
			}
		case *syntax.ArithmCmd, *syntax.ArithmExp:
			// Arithmetic can assign (`$((N=1))`), also through a variable whose value is an expression.
			opaque = true
		case *syntax.UnaryTest:
			// Only string and file tests: zsh evaluates other operands (-t, -v, …) as arithmetic or a subscript.
			switch n.Op {
			case syntax.TsExists, syntax.TsRegFile, syntax.TsDirect, syntax.TsRead, syntax.TsWrite, syntax.TsExec,
				syntax.TsNoEmpty, syntax.TsEmpStr, syntax.TsNempStr, syntax.TsNot:
			default:
				opaque = true
			}
		case *syntax.BinaryTest:
			switch n.Op {
			case syntax.TsMatchShort, syntax.TsMatch, syntax.TsNoMatch, syntax.AndTest, syntax.OrTest:
			default:
				opaque = true // -eq and the like evaluate arithmetic; =~ fills match variables
			}
		case *syntax.ExtGlob:
			opaque = true // zsh glob qualifiers can run code
		case *syntax.Lit:
			// An unquoted or double-quoted [ is a glob or, after $name in zsh, a subscript evaluated as arithmetic; a $
			// left in a literal is an expansion the parser did not read ($~name turns on zsh's glob qualifiers).
			if strings.Contains(n.Value, "[") && n.Value != "[" || strings.Contains(n.Value, "$") {
				opaque = true
			}
		case *syntax.FuncDecl, *syntax.DeclClause, *syntax.LetClause, *syntax.CoprocClause:
			opaque = true
		case *syntax.Redirect:
			if n.N != nil && strings.Trim(n.N.Value, "0123456789") != "" {
				opaque = true // {name}>file assigns name
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			// Only a program in a process of its own cannot set this shell's variables. bash and zsh have many builtins
			// and precommand modifiers that can (print -v, zstyle -s, set -A, emulate -c, noglob eval, repeat, …):
			// every command must be a gated one, lark-cli, or a name known to be one of those programs or an inert
			// builtin; anything else leaves no constants.
			name, dynamic := ExecutionWord(n.Args[0])
			if dynamic || GateOf(gates, name) < 0 && !IsLarkCLI(name) && !LarkConstantSafeCommands[name] {
				opaque = true
			}
			if name == "test" || name == "[" {
				opaque = opaque || !LarkPlainTest(n.Args[1:])
			}
		}
		return true
	})
	if opaque {
		return map[string]string{}
	}
	for name, c := range candidates {
		if assigned[name] != 1 || slices.ContainsFunc(used[name], func(p syntax.Pos) bool { return p.Offset() < c.at.Offset() }) {
			continue
		}
		out[name] = c.value
	}
	return out
}

// ScalarParameter is a plain quoted scalar expansion, not "$@", an array
// expansion, or a parameter operation whose result needs further parsing.
func ScalarParameter(p *syntax.ParamExp) bool {
	return p != nil && p.Param != nil && p.Param.Value != "@" && p.Param.Value != "*" &&
		!p.Excl && !p.Length && !p.Width && p.Index == nil && p.Slice == nil && p.Repl == nil && p.Exp == nil && p.Names == 0
}

// BraceExpansion recognizes braces across the literal and quoted parts of one
// word. Quoted content is a placeholder because it does not itself expand.
func BraceExpansion(word *syntax.Word) bool {
	var text strings.Builder
	for _, part := range word.Parts {
		if lit, ok := part.(*syntax.Lit); ok {
			text.WriteString(lit.Value)
		} else {
			text.WriteByte('_')
		}
	}
	value := text.String()
	return strings.Contains(value, "{") && strings.Contains(value, "}") && strings.Contains(value, ",")
}

// WordExpandsToMany reports shell syntax that can produce extra arguments.
// Double quotes protect scalar variables, but not "$@" or array expansions.
func WordExpandsToMany(word *syntax.Word) bool {
	if BraceExpansion(word) {
		return true
	}
	found := false
	syntax.Walk(word, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.SglQuoted:
			return false
		case *syntax.DblQuoted:
			syntax.Walk(n, func(inner syntax.Node) bool {
				if p, ok := inner.(*syntax.ParamExp); ok && !ScalarParameter(p) {
					found = true
					return false
				}
				return true
			})
			return false
		case *syntax.ParamExp, *syntax.BraceExp, *syntax.ArithmExp, *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ExtGlob:
			found = true
			return false
		case *syntax.Lit:
			if strings.ContainsAny(n.Value, "*?[") {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// SplitGateArguments reports an expansion that can produce extra arguments.
// Redirect targets are excluded.
func SplitGateArguments(cmd string) bool {
	return SplitGateArgumentsMode(cmd, false)
}

// SplitGateArgumentsForGate permits only the narrowly proven unquoted read-query case below. lark-cli's flags keep
// the stricter SplitGateArguments check.
func SplitGateArgumentsForGate(cmd string) bool {
	return SplitGateArgumentsMode(cmd, true)
}

func SplitGateArgumentsMode(cmd string, unmatchedReadQuery bool) bool {
	cmd = strings.TrimSpace(cmd)
	for {
		stripped := false
		for _, keyword := range []string{"do", "then", "else"} {
			if len(cmd) > len(keyword) && cmd[:len(keyword)] == keyword && strings.ContainsRune(" \t\n", rune(cmd[len(keyword)])) {
				cmd = strings.TrimSpace(cmd[len(keyword):])
				stripped = true
			}
		}
		if !stripped {
			break
		}
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if err != nil {
		return true
	}
	found := false
	syntax.Walk(tree, func(node syntax.Node) bool {
		if found {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		for i, arg := range call.Args {
			if unmatchedReadQuery && GateUnmatchedReadQuery(call.Args, i) {
				continue
			}
			found = WordExpandsToMany(arg)
			if found {
				break
			}
		}
		return false
	})
	return found
}

// GateUnmatchedReadQuery proves that an unquoted '?' in the final argument cannot produce a different request.
// The method is a literal GET/HEAD, the route is absolute, no other glob or expansion occurs, the pathname glob has
// no match, and the whole word still passes the deletion-action boundary with its query retained as path text. With
// no match, an ordinary shell leaves the bytes alone; nullglob removes only the final route, leaving no request, and
// failglob runs nothing. A match, a later argument or a non-read method stays unknown.
func GateUnmatchedReadQuery(args []*syntax.Word, index int) bool {
	if index < 2 || index != len(args)-1 {
		return false
	}
	method, methodDynamic := ExecutionWord(args[index-1])
	if methodDynamic || method != "GET" && method != "HEAD" {
		return false
	}
	value, dynamic := ExecutionWord(args[index])
	if dynamic || !strings.HasPrefix(value, "/") || !strings.Contains(value, "?") || strings.ContainsAny(value, "*[") {
		return false
	}
	_, query, found := strings.Cut(value, "?")
	if !found || !strings.Contains(query, "=") || !LarkBypassSafe(LarkCall{Method: method, Path: strings.ToLower(value)}) {
		return false
	}
	matches, err := filepath.Glob(value)
	return err == nil && len(matches) == 0
}

// ExpandKnownVars replaces $NAME and ${NAME} with their values in vars. A bare $NAME followed by `:` or `[` stays: zsh
// applies a modifier ($F:s/x/y/) or a subscript there, so the value is not what the shell would use.
func ExpandKnownVars(s string, vars map[string]string) string {
	if !strings.Contains(s, "$") {
		return s
	}
	var out strings.Builder
	last := 0
	for _, m := range ShellVarRef.FindAllStringIndex(s, -1) {
		ref := s[m[0]:m[1]]
		val, ok := vars[strings.Trim(ref, "${}")]
		if bare := !strings.HasPrefix(ref, "${"); bare && m[1] < len(s) && (s[m[1]] == ':' || s[m[1]] == '[') {
			ok = false
		}
		if strings.HasPrefix(ref, "${") && !strings.HasSuffix(ref, "}") {
			ok = false // ${NAME followed by an operator, not a plain reference
		}
		out.WriteString(s[last:m[0]])
		if ok {
			out.WriteString(val)
		} else {
			out.WriteString(ref)
		}
		last = m[1]
	}
	out.WriteString(s[last:])
	return out.String()
}

// LarkSegmentLiterals reports, for each of s's words, whether the shell passes it on exactly as the splitter read it:
// no parameter, command or arithmetic expansion and no $'…' quoting in it, so a $ there is a literal one (single-quoted
// or \$). It parses the segment again as the shell does (ExecutionWord); a word that does not line up with that parse
// is not literal, nor is an assignment (#22201).
func LarkSegmentLiterals(s shellcmd.Segment) []bool {
	literal := make([]bool, len(s.Words))
	tree, err := syntax.NewParser().Parse(strings.NewReader(s.Text), "")
	if err != nil || len(tree.Stmts) != 1 {
		return literal
	}
	call, ok := tree.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns)+len(call.Args) != len(s.Words) {
		return literal
	}
	for j, arg := range call.Args {
		i := len(call.Assigns) + j
		value, dynamic := ExecutionWord(arg)
		literal[i] = !dynamic && value == s.Words[i]
	}
	return literal
}

// LarkCarriedBodies keeps bodyLiteral on the calls of child, read from code that s's words [from, to) carry (sh -c,
// eval), only when every one of those words is literal: an expansion in them happens before the carried code is
// parsed, so a $ that looks single-quoted there may already be another text (#22201).
func LarkCarriedBodies(child LarkVerdict, s shellcmd.Segment, from, to int) LarkVerdict {
	if !slices.ContainsFunc(child.Calls, func(c LarkCall) bool { return c.BodyLiteral }) {
		return child
	}
	literal := LarkSegmentLiterals(s)
	carried := from >= 0 && from <= to && to <= len(literal) && !slices.Contains(literal[from:to], false)
	if !carried {
		for i := range child.Calls {
			child.Calls[i].BodyLiteral = false
		}
	}
	return child
}

// ParseGateCall reads `METHOD PATH [BODY] [curl flags]` after a gated command. literal reports whether the shell
// passes args[i] on as written (nil: no argument is known to be); it decides bodyLiteral.
func ParseGateCall(g proto.CommandGate, args []string, vars map[string]string, env []string, cwd string, literal func(i int) bool) (LarkCall, string, bool) {
	expand := func(s string) (string, bool) {
		if !strings.Contains(s, "$") {
			return s, true
		}
		out := ExpandKnownVars(s, vars)
		return out, !strings.Contains(out, "$")
	}
	if larkgateport.LocalQuery(g.Command, args, env, literal) {
		return LarkCall{LocalQuery: true, Method: "LOCAL", Path: "/local/" + strings.Join(args, "/")}, "", true
	}
	// A literal method is part of the call's identity: even a previously
	// assigned variable could change before a loop invokes it. A literal GET
	// can keep variables in its query, but an unresolved route could hide a
	// deletion action or a configured deny rule.
	if len(args) < 2 || !HttpMethod.MatchString(strings.ToUpper(args[0])) {
		return LarkCall{}, "", false // a subcommand of its own (ol events …): not a call the rules know
	}
	method := strings.ToUpper(args[0])
	path, resolved := expand(args[1])
	path, _, _ = strings.Cut(path, "#") // curl never sends a URL fragment, including one after a raw path query.
	route, query, _ := strings.Cut(path, "?")
	if strings.Contains(route, "$") || strings.Contains(path, "$(") || strings.Contains(path, "`") || !resolved && method != "GET" {
		return LarkCall{}, "", false
	}
	// ValidateGateProxyPath rejects ambiguous/traversal routes and returns the decoded canonical route the proxy
	// forwards. We deliberately keep c.Path on the RAW spelling for rule matching and grant identity: the hook is
	// conservative about encoded ids (an encoded conversation id must not silently match a served allow rule; it
	// asks, and only the proxy decodes once it enforces). The outbound hard boundary decodes the route itself so an
	// encoded send suffix (`%6dessages`) cannot evade confirmation.
	if _, err := ValidateGateProxyPath(strings.TrimPrefix(route, "/")); err != nil {
		return LarkCall{}, "", false
	}
	c := LarkCall{Method: method, Path: execpolicy.GateRelativePath(route, g.PathPrefix), Query: query}
	queryFlagSeen, queryFragment, get, hasData, hasUpload := false, false, false, false, false
	accountHeader := GateAgentAccountHeader(g)
	accountHeaderValue := ""
	rest, restAt := args[2:], 2 // rest[i] is args[restAt+i]
	bodyArg := -1               // the argument Body was read from: a file's name is literal too, its content never expands
	if len(rest) > 0 && (strings.HasPrefix(rest[0], "{") || strings.HasPrefix(rest[0], "[")) {
		c.Body, rest, restAt, hasData, bodyArg = rest[0], rest[1:], 3, true, 2
	} else if len(rest) > 0 && strings.HasPrefix(rest[0], "@") {
		c.Body, c.FileBodyTruncated, c.FileBodyAmbiguous = ReadBodyFileMeta(rest[0][1:], cwd)
		c.FileBody, c.RelFile, rest, restAt = true, !filepath.IsAbs(rest[0][1:]), rest[1:], 3
		hasData, bodyArg = true, 2
	}
	for i := 0; i < len(rest); i++ {
		f := rest[i]
		if larkgateport.DeniedCurlFlag(f) {
			return LarkCall{}, "不要给 " + g.Command + " 加会打印请求头（含凭据）或改写请求的 curl 参数（" + f + "）。", false
		}
		name, val, inline := strings.Cut(f, "=")
		if strings.HasPrefix(f, "-X") && len(f) > 2 { // -XPOST
			name, val, inline = "-X", f[2:], true
		}
		takes, known := GateCurlFlags[name]
		if !known {
			return LarkCall{}, "", false // a positional word would be another URL curl sends the token to
		}
		if takes && !inline {
			if i+1 >= len(rest) {
				return LarkCall{}, "", false
			}
			i++
			val = rest[i]
		}
		switch name {
		case "-X", "--request":
			upper := strings.ToUpper(val)
			if strings.ContainsAny(val, "$`") || !HttpMethod.MatchString(upper) {
				return LarkCall{}, "", false
			}
			c.Method = upper // curl takes the last -X
		case "-G", "--get":
			get = true
		case "-H", "--header":
			headerName, headerValue, _ := strings.Cut(val, ":")
			headerName = strings.ToLower(strings.TrimSpace(headerName))
			if !slices.Contains(g.Headers, headerName) {
				return LarkCall{}, "", false
			}
			if headerName == accountHeader {
				accountHeaderValue = strings.TrimSpace(headerValue)
			}
		case "--upload":
			c.Body, bodyArg, hasUpload = "上传文件 "+val, -1, true
		case "--url-query":
			if GateCurlQueryExpansionUnknown(val) {
				c.QueryUnknown = true
			}
			query, relative := "", false
			if strings.HasPrefix(val, "+") {
				query = val[1:] // curl's leading plus says the rest is already encoded.
			} else if name, value, found := strings.Cut(val, "="); found {
				// A name is already literal: curl escapes only the value. A leading equals instead marks unnamed content,
				// which it encodes without emitting that equals sign.
				if name != "" {
					query = name + "="
				}
				query += GateCurlQueryEscape(value)
			} else if name, p, file := strings.Cut(val, "@"); file {
				// With no equals, name@file is curl's file form; @file is the same form without a name.
				if p == "-" {
					query = val
					c.QueryUnknown = true
				} else if p == "" {
					return LarkCall{}, "读不到 --url-query 文件 ：empty path", false
				} else if p == os.DevNull {
					// Curl reads os.DevNull as an empty file; skip opening the device node.
				} else {
					relative = !filepath.IsAbs(p)
					if relative {
						p = filepath.Join(cwd, p)
					}
					p = filepath.Clean(p)
					b, err := ReadSafeRegularBodyFile(p)
					if err != nil {
						return LarkCall{}, "读不到 --url-query 文件 " + p + "：" + err.Error(), false
					}
					if len(b) > 0 { // curl adds nothing for an empty file, even when it has a name.
						query = GateCurlQueryEscape(string(b))
						if name != "" {
							query = name + "=" + query
						}
					}
				}
			} else {
				query = GateCurlQueryEscape(val)
			}
			// A literal name or leading-plus content may introduce the final URL's fragment. Unlike a fragment already in
			// the path (which curl parses before applying query flags), everything appended after this marker belongs to
			// that fragment. Escaped values and file contents contain %23 instead and never set this state.
			query, _, hasFragment := strings.Cut(query, "#")
			c.RelFile = c.RelFile || relative
			if queryFragment {
				continue
			}
			if queryFlagSeen {
				// Every later query flag adds a separator, even when the preceding argument was empty or the URL query
				// already ended in one. Empty arguments and files therefore remain visible in the raw query identity.
				c.Query += "&"
			} else if c.Query != "" && !strings.HasSuffix(c.Query, "&") {
				// The first query flag appends to a nonempty URL query, but does not duplicate its trailing separator.
				c.Query += "&"
			}
			c.Query += query
			queryFlagSeen = true
			queryFragment = hasFragment
		case "-d", "--data", "--data-raw", "--data-urlencode":
			hasData = true
			if (name == "-d" || name == "--data") && strings.HasPrefix(val, "@") ||
				name == "--data-urlencode" && HasCurlDataFile(val) {
				c.FileBody = true
			}
			if c.Body == "" {
				c.Body, bodyArg = val, restAt+i // the flag's word (--data=…) or the one after it
			}
		}
	}
	c.BodyLiteral = bodyArg >= 0 && literal != nil && strings.Contains(c.Body, "$") && literal(bodyArg)
	if get && hasData {
		// Curl moves data into the URL query for -G, including GET/HEAD and even with -X POST, and its combination with
		// --url-query is not the order in which the flags appear. Mark every method unknown: rule-allowed calls can still
		// go, while larkCheck refuses to create a confirmation grant for a different request.
		c.QueryUnknown = true
		c.DataInQuery = true
	}
	if (hasUpload || hasData && !get) && (c.Method == "GET" || c.Method == "HEAD") {
		// Without -G/--get, curl promotes GET/HEAD with body-data/-upload flags to POST.
		c.Method = "POST"
	}
	if _, agent := GateAgentToken(g); agent {
		account := ""
		if name := GateAgentAccountEnv(g); name != "" {
			account = g.Env[name]
			if value, ok := vars[name]; ok {
				account = value
			}
			for _, assignment := range env {
				if key, value, ok := strings.Cut(assignment, "="); ok && key == name {
					account = value
				}
			}
		}
		if account == "" {
			account = GateAgentQueryAccount(c.Query)
		}
		if accountHeaderValue != "" {
			account = accountHeaderValue
		}
		c.Account = NormalizeAgentAccount(account)
	}
	return c, "", true
}

// GateCurlQueryExpansionUnknown reports every shell expansion in a raw --url-query argument. Quote information is gone
// by this point, so even a previously assigned $NAME is unsafe to expand: single quotes would have kept it literal.
// Literal dollars that cannot start an expansion remain data; +a=%24value is the explicit preencoded literal alternative.
func GateCurlQueryExpansionUnknown(raw string) bool {
	if strings.Contains(raw, "`") || ShellVarRef.MatchString(raw) {
		return true
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '$' || i+1 == len(raw) {
			continue
		}
		next := raw[i+1]
		if next == '{' || next == '(' || next == '[' || next >= '0' && next <= '9' ||
			next >= 'A' && next <= 'Z' || next >= 'a' && next <= 'z' || next == '_' || strings.ContainsRune("*@#?$!-", rune(next)) {
			return true // an unsupported, positional, special, arithmetic or command substitution
		}
		// Every other dollar is literal data (for example the $' in an already quoted reserved-byte argument).
	}
	return false
}

// GateCurlQueryEscape is curl --url-query's form escaping without its leading-plus or @file handling: unreserved bytes
// stay as they are, a space becomes plus, and every other byte becomes a lowercase percent escape. Escaping bytes rather
// than URL-parsing the argument also keeps existing percent signs, ampersands and equals signs from acquiring structure.
func GateCurlQueryEscape(s string) string {
	const hex = "0123456789abcdef"
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.~", rune(c)) {
			out.WriteByte(c)
		} else if c == ' ' {
			out.WriteByte('+')
		} else {
			out.WriteByte('%')
			out.WriteByte(hex[c>>4])
			out.WriteByte(hex[c&15])
		}
	}
	return out.String()
}

const MaxBodyFileBytes = 1 << 20

// HasCurlDataFile reports whether a curl --data-urlencode value uses @file or name@file form.
func HasCurlDataFile(val string) bool {
	before, _, ok := strings.Cut(val, "@")
	return ok && !strings.Contains(before, "=")
}

// IsLarkFilter reports whether words invokes a pure output-only filter from LarkFilters, rejecting
// flags that write files, execute programs, read arbitrary files, or mutate system state (#8413).
func IsLarkFilter(words []string) bool {
	if len(words) == 0 {
		return false
	}
	switch words[0] {
	case "nl":
		return len(words) == 1 // number stdin only, with no file operands
	case "head":
		// Gate projections also accept a leading plus in a head count.
		return shellread.StdinHeadTailArgs(words[1:])
	case "tail", "sed", "awk", "cat", "jq", "grep", "egrep", "fgrep", "column":
		return shellread.StreamFilter(words)
	case "cut":
		return isStdinCutArgs(words[1:])
	case "wc":
		return isSafeWCArgs(words[1:])
	case "yq":
		return shellread.YqQuery(words)
	}
	// rg can search the working tree without a file operand. Leave it to the
	// local read policy, which also checks the command supplying its input.
	return LarkFilters[words[0]] && IsSafeFilterInvocation(words[0], words[1:])
}

// isStdinCutArgs accepts cut invocations that read strictly from stdin with no file operands.
func isStdinCutArgs(args []string) bool {
	hasSelector := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return hasSelector && i == len(args)-1
		}
		if strings.HasPrefix(a, "--") {
			key, val, inline := strings.Cut(a, "=")
			switch key {
			case "--complement", "--only-delimited", "--zero-terminated":
				if inline {
					return false
				}
			case "--bytes", "--characters", "--fields":
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" {
					return false
				}
				hasSelector = true
			case "--delimiter", "--output-delimiter":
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
		if !strings.HasPrefix(a, "-") || len(a) < 2 {
			return false
		}
		for j := 1; j < len(a); j++ {
			switch a[j] {
			case 's', 'n', 'z':
			case 'b', 'c', 'f':
				val := a[j+1:]
				if val == "" {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" {
					return false
				}
				hasSelector = true
				j = len(a)
			case 'd':
				if j+1 == len(a) {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
				j = len(a)
			default:
				return false
			}
		}
	}
	return hasSelector
}

// isSafeWCArgs accepts wc invocations with known count flags and optional safe read-only
// file operands, rejecting --files0-from, unknown flags, and sensitive credential paths.
func isSafeWCArgs(args []string) bool {
	afterEnd := false
	for _, a := range args {
		if !afterEnd && a == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(a, "--") {
			switch a {
			case "--bytes", "--lines", "--words", "--chars", "--max-line-length":
				continue
			default:
				return false
			}
		}
		if !afterEnd && strings.HasPrefix(a, "-") && len(a) > 1 {
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'c', 'l', 'w', 'm', 'L':
				default:
					return false
				}
			}
			continue
		}
		if a == "-" && !afterEnd {
			continue
		}
		if !larkgateport.SafeReadOnlyPath(a) {
			return false
		}
	}
	return true
}

func IsSafeFilterInvocation(base string, args []string) bool {
	switch base {
	case "sort":
		writesFile, runsProgram := InspectSortArgs(args)
		return !writesFile && !runsProgram && isSafeSortFilterArgs(args)
	case "date":
		return secgate.SafeDateArgs(args) && isSafeDateFilterArgs(args)
	case "uniq":
		return larkgateport.SafeUniqArgs(args) && isSafeUniqFilterArgs(args)
	default:
		return true
	}
}

func isSafeSortFilterArgs(args []string) bool {
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			if key != "--field-separator" && IsLongFlagPrefix(arg, "--files0-from", 4) {
				return false
			}
			if key != "--random-sort" && IsLongFlagPrefix(arg, "--random-source", 4) {
				return false
			}
			if !inline {
				switch key {
				case "--key", "--field-separator", "--temporary-directory", "--buffer-size",
					"--batch-size", "--parallel", "--sort":
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'k', 't', 'T', 'S':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				}
			}
			continue
		}
		if afterEnd || arg != "-" {
			if !larkgateport.SafeReadOnlyPath(arg) {
				return false
			}
		}
	}
	return true
}

func isSafeUniqFilterArgs(args []string) bool {
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if !strings.Contains(arg, "=") {
				switch arg {
				case "--skip-fields", "--skip-chars", "--check-chars":
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'f', 's', 'w':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				}
			}
			continue
		}
		if afterEnd || arg != "-" {
			if !larkgateport.SafeReadOnlyPath(arg) {
				return false
			}
		}
	}
	return true
}

func isSafeDateFilterArgs(args []string) bool {
	afterEnd := false
	noSet := false
	hasShortF := false
	nonFormatPos := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, val, inline := strings.Cut(arg, "=")
			if IsLongFlagPrefix(arg, "--file", 3) {
				return false
			}
			if IsLongFlagPrefix(arg, "--reference", 4) {
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
					val = args[i]
				}
				if val == "" || (val != "-" && !larkgateport.SafeReadOnlyPath(val)) {
					return false
				}
				continue
			}
			if !inline {
				switch key {
				case "--date", "--rfc-3339":
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'j':
					noSet = true
				case 'd', 'v', 'z':
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'I':
					j = len(arg)
				case 'f':
					hasShortF = true
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				case 'r':
					var val string
					if j+1 < len(arg) {
						val = arg[j+1:]
					} else {
						if i+1 >= len(args) {
							return false
						}
						i++
						val = args[i]
					}
					if val == "" || (val != "-" && !larkgateport.SafeReadOnlyPath(val)) {
						return false
					}
					j = len(arg)
				}
			}
			continue
		}
		if !strings.HasPrefix(arg, "+") {
			nonFormatPos++
		}
	}
	// Reject GNU `date -f <file>` batch file reading; only BSD `date -j -f <strptime-fmt> <value>` uses -f as a format.
	if hasShortF && !(noSet && nonFormatPos == 1) {
		return false
	}
	return true
}

func SortExecutesProgram(words []string) bool {
	if len(words) == 0 || filepath.Base(words[0]) != "sort" {
		return false
	}
	_, runsProgram := InspectSortArgs(words[1:])
	return runsProgram
}

func IsLongFlagPrefix(flag, full string, minPrefix int) bool {
	name, _, _ := strings.Cut(flag, "=")
	return len(name) >= minPrefix && strings.HasPrefix(full, name)
}

func InspectSortArgs(args []string) (writesFile, runsProgram bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			if IsLongFlagPrefix(arg, "--output", 3) {
				writesFile = true
				if !strings.Contains(arg, "=") {
					i++
				}
				continue
			}
			if IsLongFlagPrefix(arg, "--compress-program", 4) {
				runsProgram = true
				if !strings.Contains(arg, "=") {
					i++
				}
				continue
			}
			if !strings.Contains(arg, "=") {
				switch arg {
				case "--key", "--field-separator", "--temporary-directory", "--buffer-size",
					"--batch-size", "--parallel", "--random-source", "--sort", "--files0-from":
					i++
				}
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'o':
					writesFile = true
					if j+1 == len(arg) {
						i++
					}
					j = len(arg)
				case 'k', 't', 'T', 'S':
					if j+1 == len(arg) {
						i++
					}
					j = len(arg)
				}
			}
		}
	}
	return writesFile, runsProgram
}

func IsVirtualFSPath(p string) bool {
	clean := filepath.ToSlash(filepath.Clean(p))
	for _, root := range []string{"/proc", "/dev", "/sys"} {
		if clean == root || strings.HasPrefix(clean, root+"/") {
			return true
		}
	}
	return false
}

func ReadSafeRegularBodyFile(p string) ([]byte, error) {
	if IsVirtualFSPath(p) {
		return nil, errors.New("virtual filesystem path")
	}
	base := filepath.Base(p)
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return nil, errors.New("not a regular file")
	}
	resolvedDir, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return nil, err
	}
	if IsVirtualFSPath(resolvedDir) || IsVirtualFSPath(filepath.Join(resolvedDir, base)) {
		return nil, errors.New("virtual filesystem path")
	}
	root, err := os.OpenRoot(resolvedDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Confirm the pinned root inode still matches a canonical non-virtual directory after open.
	afterDir, err := filepath.EvalSymlinks(resolvedDir)
	if err != nil || IsVirtualFSPath(afterDir) {
		return nil, errors.New("virtual filesystem path")
	}
	afterInfo, err := os.Lstat(afterDir)
	if err != nil {
		return nil, err
	}
	rootInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(afterInfo, rootInfo) {
		return nil, errors.New("parent directory changed during open")
	}
	st, err := root.Lstat(base)
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() || Dataless(st) {
		return nil, errors.New("not a regular file")
	}
	if st.Size() > MaxBodyFileBytes {
		return nil, errors.New("file too large")
	}
	f, err := OpenKnowledgeFile(root, base)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fst.Mode().IsRegular() || !os.SameFile(st, fst) {
		return nil, errors.New("not a regular file")
	}
	if fst.Size() > MaxBodyFileBytes {
		return nil, errors.New("file too large")
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxBodyFileBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > MaxBodyFileBytes {
		return nil, errors.New("file too large")
	}
	return b, nil
}

func ReadBodyFile(p, cwd string) string {
	clipped, _, _ := ReadBodyFileMeta(p, cwd)
	return clipped
}

func ReadBodyFileMeta(p, cwd string) (clipped string, truncated, ambiguous bool) {
	if p == "" || p == "-" {
		return "（读不到 " + p + "）", false, false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	b, err := ReadSafeRegularBodyFile(p)
	if err != nil {
		return "（读不到 " + p + "）", false, false
	}
	raw := string(b)
	clipped = textfmt.Clip(raw, 4000)
	truncated = clipped != raw
	if _, ok := DecodeGateJSON(b); !ok && IsAmbiguousJSONPayload(b) {
		ambiguous = true
	}
	return clipped, truncated, ambiguous
}

var HttpMethod = lazyre.New(`^(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS)$`)

var (
	// TimeoutArg is the duration of a leading `timeout 20 …` (also read by readsOnlyMemory).
	TimeoutArg = lazyre.New(`^[0-9.]+[smh]?$`)
	// ShellVarRef is a $NAME or ${NAME} reference ParseGateCall expands.
	ShellVarRef = lazyre.New(`\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?`)
	// CommandNameRe is what safeCommandName lets onto PATH.
	CommandNameRe = lazyre.New(`^[a-z][a-z0-9_-]{0,31}$`)
)
