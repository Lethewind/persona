package larkgate

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/voicelint"
)

var gateLiteralWriteMethod = lazyre.New(`(?i)(POST|PUT|PATCH|DELETE)\b`)

// GateWrite reports whether a gated command (or its script) is called with a method that is not a read anywhere in
// the command.
func GateWrite(gates []proto.CommandGate, command string) (proto.CommandGate, bool) {
	g, write, _ := GateWriteDepth(gates, command, 0)
	return g, write
}

// GateWriteDepth is GateWrite with script/eval recursion depth and the known-write-method flag.
func GateWriteDepth(gates []proto.CommandGate, command string, depth int) (proto.CommandGate, bool, bool) {
	if depth < 16 {
		if segments, ok := shellcmd.Split(command); ok {
			for _, segment := range segments {
				words := segment.Words
				for len(words) > 0 && IsAssignment(words[0]) {
					words = words[1:]
				}
				words, parsed := UnwrapCommand(words)
				if !parsed {
					continue
				}
				script := ""
				if i := ShellScriptIndex(words); i >= 0 {
					script = words[i]
				}
				if len(words) > 0 && words[0] == "eval" {
					script = strings.Join(words[1:], " ")
				}
				if script != "" {
					if g, write, known := GateWriteDepth(gates, script, depth+1); write {
						return g, true, known
					}
				}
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
