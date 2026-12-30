package larkgate

import (
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/voicelint"
	"mvdan.cc/sh/v3/syntax"
)

var gateLiteralWriteMethod = lazyre.New(`(?i)(POST|PUT|PATCH|DELETE)\b`)

// GateWrite reports whether a gated command (or its script) is called with a method that is not a read anywhere in
// the command.
func GateWrite(gates []proto.CommandGate, command string) (proto.CommandGate, bool) {
	g, write, _ := GateWriteDepth(gates, command, 0)
	return g, write
}

func gateRawArgsWrite(args []string) (write, known bool) {
	if len(args) == 0 {
		return false, false
	}
	info := scanGateCurlMethodFlags(args)
	isKnownWrite := func(m string) bool {
		return m == http.MethodPost || m == http.MethodPut || m == http.MethodPatch || m == http.MethodDelete
	}
	if isKnownWrite(info.posMethod) {
		return true, true
	}
	if info.posDynamic {
		return true, isKnownWrite(info.explicitOverride) || (info.hasBodyUpload && !info.hasGetFlag)
	}
	if info.overrideDynamic {
		return true, false
	}
	if info.explicitOverride != "" && info.explicitOverride != http.MethodGet && info.explicitOverride != http.MethodHead {
		return true, isKnownWrite(info.explicitOverride)
	}
	if info.forcePost || (info.hasBodyUpload && !info.hasGetFlag) {
		return true, true
	}
	return false, false
}

func gateWriteInspectWords(gates []proto.CommandGate, words []string, depth int) (proto.CommandGate, bool, bool) {
	if len(words) == 0 {
		return proto.CommandGate{}, false, false
	}
	words = append([]string{strings.TrimPrefix(words[0], "=")}, words[1:]...)
	rawWords := words
	words, parsed := UnwrapCommand(words)
	if !parsed || len(words) == 0 {
		if !parsed && depth < 16 {
			if allArgs, envCmd, hasSplit, ok := extractEnvSplitArgs(rawWords); hasSplit {
				if ok {
					if g, write, known := GateWriteDepth(gates, envCmd, depth+1); write {
						return g, true, known
					}
					for k := 0; k+1 < len(allArgs); k++ {
						if gateIdx := GateOf(gates, allArgs[k]); gateIdx >= 0 {
							if write, known := gateRawArgsWrite(allArgs[k+1:]); write {
								return gates[gateIdx], true, known
							}
						}
					}
				} else if GateNamedFields(gates, rawWords) {
					for _, g := range gates {
						if GateNamedFields([]proto.CommandGate{g}, rawWords) {
							return g, true, false
						}
					}
				}
			}
		}
		return proto.CommandGate{}, false, false
	}
	if (words[0] == "bash" || words[0] == "sh") && len(words) > 1 && GateOf(gates, words[1]) >= 0 {
		words = words[1:]
	}
	if depth < 16 {
		scripts, _, _ := extractShellScripts(words)
		if words[0] == "eval" && len(words) > 1 {
			scripts = append(scripts, strings.Join(words[1:], " "))
		}
		if CodeBuiltinRuns(words[0], words) {
			scripts = append(scripts, extractEmulateScripts(words)...)
		}
		if words[0] == "trap" {
			if trapScripts, queryOnly := extractTrapScripts(words); !queryOnly {
				scripts = append(scripts, trapScripts...)
			}
		}
		for _, script := range scripts {
			if g, write, known := GateWriteDepth(gates, script, depth+1); write {
				return g, true, known
			}
		}
	}
	if gateIdx := GateOf(gates, words[0]); gateIdx >= 0 {
		if write, known := gateRawArgsWrite(words[1:]); write {
			return gates[gateIdx], true, known
		}
	}
	return proto.CommandGate{}, false, false
}

// GateWriteDepth is GateWrite with script/eval recursion depth and the known-write-method flag.
func GateWriteDepth(gates []proto.CommandGate, command string, depth int) (proto.CommandGate, bool, bool) {
	if depth < 16 {
		if segments, ok := shellcmd.Split(command); ok {
			for _, segment := range segments {
				for _, nested := range segment.Nested {
					if inner, isArith := LarkArithmetic(nested); isArith {
						for _, c := range inner {
							if g, write, known := GateWriteDepth(gates, c, depth+1); write {
								return g, true, known
							}
						}
						continue
					}
					if g, write, known := GateWriteDepth(gates, nested, depth+1); write {
						return g, true, known
					}
				}
				words := segment.Words
				for len(words) > 0 && (words[0] == "do" || words[0] == "then" || words[0] == "else") {
					words = words[1:]
				}
				for len(words) > 0 && IsAssignment(words[0]) {
					words = words[1:]
				}
				if g, write, known := gateWriteInspectWords(gates, words, depth); write {
					return g, true, known
				}
			}
		} else if tree, _ := syntax.NewParser().Parse(strings.NewReader(command), ""); tree != nil {
			var foundGate proto.CommandGate
			var foundWrite, foundKnown bool
			syntax.Walk(tree, func(node syntax.Node) bool {
				if foundWrite {
					return false
				}
				call, ok := node.(*syntax.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				words := make([]string, len(call.Args))
				for i, arg := range call.Args {
					words[i], _ = ExecutionWord(arg)
				}
				if g, write, known := gateWriteInspectWords(gates, words, depth); write {
					foundGate, foundWrite, foundKnown = g, true, known
					return false
				}
				return true
			})
			if foundWrite {
				return foundGate, true, foundKnown
			}
		}
	}
	for _, g := range gates {
		var names []string
		if g.Command != "" {
			names = append(names, regexp.QuoteMeta(g.Command))
		}
		if g.Script != "" {
			names = append(names, `\S*/`+regexp.QuoteMeta(path.Base(g.Script)))
		}
		if len(names) == 0 {
			continue
		}
		matches := GateWriteRe(strings.Join(names, "|")).FindAllString(command, -1)
		if len(matches) == 0 {
			continue
		}
		known := slices.ContainsFunc(matches, gateLiteralWriteMethod.MatchString)
		return g, true, known
	}
	return proto.CommandGate{}, false, false
}

// gateWriteRes caches gateWrite's regexp by its alternation of names: gates come from config, so there are few.
var gateWriteRes sync.Map // string -> *regexp.Regexp

// GateWriteRe matches one of names (an alternation of quoted names) called with a write method.
func GateWriteRe(names string) *regexp.Regexp {
	if re, ok := gateWriteRes.Load(names); ok {
		return re.(*regexp.Regexp)
	}
	re := regexp.MustCompile("(?i)(^|[\\s;&|(`])(" + names + ")\\s+((POST|PUT|PATCH|DELETE)\\b|\"?\\$)")
	gateWriteRes.Store(names, re)
	return re
}

// WholeCommandTitle names the place a whole-command card acts on, from what the command shows: the gate it writes
// through, lark-cli named in it, or a gate call read off it. "" when it shows none.
func WholeCommandTitle(gates []proto.CommandGate, v LarkVerdict, command string, g proto.CommandGate, write bool) string {
	if write {
		return g.Title
	}
	if v.CliWrite || LarkCLINamed.MatchString(command) || slices.ContainsFunc(v.Calls, func(c LarkCall) bool { return c.CLI }) {
		return CallTitle(gates, LarkCall{Gate: -1})
	}
	if len(v.Calls) > 0 {
		return CallTitle(gates, v.Calls[0])
	}
	if len(v.Unread) > 0 {
		return CallTitle(gates, LarkCall{Gate: v.Unread[0]})
	}
	return ""
}

// CanRelaxNonGatedBypassScript is the pure Full-access relaxation predicate for non-gated scripts. It applies only
// to local, non-Inbox, non-space, non-remote, non-guest bypass sessions and keeps every hard redline.
func CanRelaxNonGatedBypassScript(
	policy proto.CommandGatePolicy,
	cfg proto.AssistantLark,
	v LarkVerdict,
	rawCommand, analysisCommand string,
	bypass bool,
	origin string,
	gateWriteFound, boundary bool,
) bool {
	if !policy.RelaxNonGatedBypassScripts || !bypass || origin == "inbox" {
		return false
	}
	if v.Deny != "" || gateWriteFound || boundary || v.CliWrite || len(v.Unread) > 0 {
		return false
	}
	if len(v.Calls) > 0 && v.ExecutableEnv {
		return false
	}
	for _, c := range v.Calls {
		if c.Unverified || !LarkCallRead(cfg.Gates, c) || LarkDecision(cfg, c) != "allow" || !LarkCallCanBypass(cfg.Gates, c) {
			return false
		}
	}
	if v.Unparsed {
		return !TextMentionsGateOrCLI(cfg.Gates, rawCommand) &&
			!TextMentionsGateOrCLI(cfg.Gates, analysisCommand)
	}
	if len(v.Calls) == 0 {
		return !TextMentionsGateOrCLI(cfg.Gates, rawCommand) &&
			!TextMentionsGateOrCLI(cfg.Gates, analysisCommand)
	}
	return !v.NonCallMentionsGateOrCLI && !StrippedHeredocsMentionGateOrCLI(rawCommand, cfg.Gates)
}

// LarkCallHasVoiceHardBlocks reports whether a strict voice gate blocks a message call.
func LarkCallHasVoiceHardBlocks(cfg proto.AssistantLark, c LarkCall) bool {
	if cfg.OutboundVoiceGate != proto.OutboundVoiceGateModeStrict {
		return false
	}
	if c.CLI || c.Gate < 0 || c.Gate >= len(cfg.Gates) || cfg.Gates[c.Gate].Auth == nil || c.RelFile || c.FileBody || c.DataInQuery || c.QueryUnknown {
		return false
	}
	if kind, _, _ := LarkMessageTarget(c); kind == "" {
		return false
	}
	_, text, ok := EditableTextFields(c.Body)
	if !ok || strings.TrimSpace(text) == "" {
		return false
	}
	return len(voicelint.LintMessage(text, voicelint.WithHardBlocksOnly()).HardBlocks) > 0
}

// VerifiedCLIReads requires at least one statically identified call. Opaque commands
// must not acquire CLI trust merely because a script mentions an executable by name.
func VerifiedCLIReads(gates []proto.CommandGate, v LarkVerdict) bool {
	return v.Deny == "" && !v.Unknown && !v.Unparsed && !v.Unsure && !v.Dynamic && !v.CliWrite &&
		len(v.Unread) == 0 && len(v.Calls) > 0 && !slices.ContainsFunc(v.Calls, func(c LarkCall) bool {
		return !c.CLI || !LarkCallRead(gates, c)
	})
}
