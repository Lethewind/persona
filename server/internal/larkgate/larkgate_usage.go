package larkgate

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

// GateUsageArgs are the one-token invocations a gated command's usage wrapper answers.
var GateUsageArgs = []string{"--help", "-h", "help", "--version"}

// GateUsageRequested reports whether args is exactly one usage request.
func GateUsageRequested(args []string) bool {
	return len(args) == 1 && slices.Contains(GateUsageArgs, args[0])
}

// GateUsageText builds the usage line the wrapper prints.
func GateUsageText(command string) string {
	return "usage: " + command + " METHOD PATH [BODY]"
}

// GateCommandWrapper builds the generated PATH wrapper that answers usage before loading extension code.
func GateCommandWrapper(g proto.CommandGate, script string) string {
	return larkgateport.CommandWrapper(GateWrapperMark, strings.Join(GateUsageArgs, "|"), osproc.ShellQuote(GateUsageText(g.Command)), osproc.ShellQuote(script), g.BaseEnv)
}

// GateWrapperMark identifies a wrapper generated for a skill's gated command.
const GateWrapperMark = "# a skill's gated command"

// LegacyWrapperMark identifies the older node-written wrapper for one gated command.
const LegacyWrapperMark = ", on the assistant's PATH (node/larkgate.go)."

// GateUsagePipeline accepts one literal usage invocation under an optional timeout, with stdout/stderr
// duplication and stdin-only line filters.
func GateUsagePipeline(command string, gates []proto.CommandGate, name string) bool {
	tree, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(tree.Stmts) != 1 {
		return false
	}
	pipeline := LarkPipeline(tree.Stmts[0])
	if len(pipeline) == 0 {
		return false
	}
	for i, stmt := range pipeline {
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Assigns) != 0 || len(call.Args) == 0 {
			return false
		}
		for _, redirect := range stmt.Redirs {
			fd, dynamic := ExecutionWord(redirect.Word)
			if redirect.Op != syntax.DplOut || dynamic || fd != "1" && fd != "2" ||
				redirect.N != nil && redirect.N.Value != "1" && redirect.N.Value != "2" {
				return false
			}
		}
		words := make([]string, len(call.Args))
		for j, arg := range call.Args {
			value, dynamic := ExecutionWord(arg)
			if dynamic {
				return false
			}
			words[j] = value
		}
		if i == 0 {
			if words[0] == "timeout" && GateOf(gates, "timeout") < 0 && len(words) > 2 && TimeoutArg.MatchString(words[1]) {
				words = words[2:]
			}
			if len(words) != 2 || words[0] != name || !GateUsageRequested(words[1:]) {
				return false
			}
		} else if GateOf(gates, words[0]) >= 0 || !GateUsageLineFilter(words) {
			return false
		}
	}
	return true
}

// GateUsageLineFilter accepts only head/tail line-limiting filters with a literal count.
func GateUsageLineFilter(words []string) bool {
	if words[0] != "head" && words[0] != "tail" {
		return false
	}
	var count string
	switch len(words) {
	case 1:
		return true
	case 2:
		flag, ok := strings.CutPrefix(words[1], "-")
		if !ok {
			return false
		}
		count = strings.TrimPrefix(flag, "n")
	case 3:
		if words[1] != "-n" {
			return false
		}
		count = words[2]
	}
	return count != "" && strings.Trim(count, "0123456789") == ""
}

// SafeCommandName reports whether name is a plain file name usable as a command on PATH.
func SafeCommandName(s string) bool {
	return CommandNameRe.MatchString(s) && s != "lark-cli"
}
