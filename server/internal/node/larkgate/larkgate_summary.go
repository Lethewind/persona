package larkgate

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

const GatedSummaryMaxNames = 3

var (
	// A literal CLI name and adjacent command words, including quoted argv such as a Python argument list.
	GatedCLIText = lazyre.New("(?:^|[^A-Za-z0-9_.-])lark-cli((?:[ \t,'\"]+[+A-Za-z][A-Za-z0-9_+\\-]{0,31}\\b){1,3})")
	GatedCLIWord = lazyre.New("^[+A-Za-z][A-Za-z0-9_+\\-]{0,31}$")
	PythonName   = lazyre.New("^python(?:[23](?:\\.[0-9]+)?)?$")
	PythonFileIO = lazyre.New("\\b(?:open|read_text|read_bytes|write_text|write_bytes)\\s*\\(")
)

// SummarizeGatedCommand uses the same parsed calls as the gate. The extra syntax and text hints are descriptive
// only. In particular, finding a read command in a string or a heredoc proves nothing about the whole script.
func SummarizeGatedCommand(gates []proto.CommandGate, v LarkVerdict, command string) *proto.GatedCommandSummary {
	s := &proto.GatedCommandSummary{
		Risk:      proto.GatedCommandUnknown,
		Script:    v.Other,
		LineCount: 1 + strings.Count(strings.TrimSuffix(command, "\n"), "\n"),
	}
	allRead := len(v.Calls) > 0 && !v.Other && !v.Unknown && !v.Unparsed && !v.Unsure && !v.Dynamic && len(v.Unread) == 0
	var writes, others []string
	for _, c := range v.Calls {
		ref := GatedCallReference(gates, c)
		read := LarkCallRead(gates, c)
		write := LarkKnownWrite(c) || c.Method != "CLI" && (LarkDeletionCall(c) || LarkRead(c) && !read)
		if write {
			s.Risk = proto.GatedCommandWrite
			writes = AddGatedSummaryName(writes, ref)
		} else {
			others = AddGatedSummaryName(others, ref)
		}
		allRead = allRead && read && !write
		s.LocalFiles = s.LocalFiles || c.FileBody
	}
	if allRead {
		s.Risk = proto.GatedCommandRead
	}
	s.References = writes
	for _, ref := range others {
		s.References = AddGatedSummaryName(s.References, ref)
	}
	for _, gate := range v.Unread {
		s.References = AddGatedSummaryName(s.References, gates[gate].Command)
	}
	if s.Script {
		// Opaque execution can leave no parsed calls. Search only for known command names in the submitted text.
		for _, match := range GatedCLIText.FindAllStringSubmatch(command, GatedSummaryMaxNames*8) {
			if len(s.References) >= GatedSummaryMaxNames {
				break
			}
			words := strings.FieldsFunc(match[1], func(r rune) bool {
				return strings.ContainsRune(" \t,'\"", r)
			})
			if ref := GatedCLIReference(words, false); ref != "lark-cli" {
				s.References = AddGatedSummaryName(s.References, ref)
			}
		}
		if LarkCLINamed.MatchString(command) {
			s.References = AddGatedSummaryTool(s.References, "lark-cli")
		}
		AddGatedScriptHints(s, gates, command)
	}
	return s
}

// DescribeLarkDownloadApproval uses the whole submitted command, including any calls that have their own allow
// rules. A remote write, an opaque program, or a shell redirect with an unknown effect keeps the outward flag.
func DescribeLarkDownloadApproval(ix *proto.Interaction, gates []proto.CommandGate, v LarkVerdict, command string, gateWrite bool, lang i18n.Lang) {
	if !slices.ContainsFunc(v.Calls, func(c LarkCall) bool {
		return c.downloadLocal || c.IsCLIResourceDownload() && !c.CliRead()
	}) {
		return
	}
	if gateWrite || v.Other || v.Unknown || v.Dynamic || v.Unparsed || v.Unsure || len(v.Unread) > 0 ||
		slices.ContainsFunc(v.Calls, func(c LarkCall) bool { return !c.downloadLocal && !LarkCallRead(gates, c) }) ||
		!LarkDownloadRedirectsLocal(command) {
		ix.OutwardWrite = true
		return
	}
	ix.OutwardWrite = false
	if ix.GatedCommand == nil {
		ix.GatedCommand = SummarizeGatedCommand(gates, v, command)
	}
	ix.GatedCommand.Risk, ix.GatedCommand.LocalFiles = proto.GatedCommandWrite, true
	ix.Summary = i18n.T(lang, "node-larkgate.download_local") + "\n" + PrettyBody(command)
}

func LarkDownloadRedirectsLocal(command string) bool {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	safe := true
	syntax.Walk(file, func(node syntax.Node) bool {
		if redirect, ok := node.(*syntax.Redirect); ok {
			safe = safe && LarkBindingRedirects([]*syntax.Redirect{redirect})
		}
		return safe
	})
	return safe
}

func AddGatedSummaryTool(refs []string, tool string) []string {
	if slices.ContainsFunc(refs, func(ref string) bool { return strings.HasPrefix(ref, tool+" ") }) {
		return refs
	}
	return AddGatedSummaryName(refs, tool)
}

func AddGatedSummaryName(names []string, name string) []string {
	if name != "" && len(names) < GatedSummaryMaxNames && !slices.Contains(names, name) {
		return append(names, name)
	}
	return names
}

func GatedCallReference(gates []proto.CommandGate, c LarkCall) string {
	if c.CLI {
		if c.Method != "CLI" {
			return "lark-cli api " + c.Method
		}
		return GatedCLIReference(strings.Split(strings.TrimPrefix(c.Path, "/"), "/"), c.Risk != "" && c.Risk != LarkCLIMissing)
	}
	name := gates[c.Gate].Command
	if name != "" && HttpMethod.MatchString(c.Method) {
		return name + " " + c.Method
	}
	return name
}

func GatedCLIReference(words []string, classified bool) string {
	words = words[:min(len(words), 3)]
	if len(words) > 0 {
		switch {
		case LarkCLIRead[words[0]]:
			words = words[:1]
		case words[0] == "auth" || words[0] == "event" || len(words) > 1 && strings.HasPrefix(words[1], "+"):
			words = words[:min(len(words), 2)]
		}
	}
	for i, word := range words {
		if !GatedCLIWord.MatchString(word) {
			words = words[:i]
			break
		}
	}
	for size := len(words); size > 0; size-- {
		prefix := words[:size]
		path := strings.Join(prefix, "/")
		known := LarkCLIKnownReads[path] || LarkCLIKnownWrites[path] || LarkCLINamedRead(prefix)
		if size == 2 {
			known = known || prefix[0] == "auth" && LarkCLIAuthRead[prefix[1]] ||
				prefix[0] == "event" && LarkCLIEventRead[prefix[1]] ||
				prefix[0] == "api" && HttpMethod.MatchString(prefix[1])
		}
		if classified || known || size == 1 && LarkCLIRead[prefix[0]] {
			return "lark-cli " + strings.Join(prefix, " ")
		}
	}
	return "lark-cli"
}

func AddGatedScriptHints(s *proto.GatedCommandSummary, gates []proto.CommandGate, command string) {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch x := node.(type) {
		case *syntax.Redirect:
			switch x.Op {
			case syntax.RdrIn, syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.RdrAll, syntax.AppAll, syntax.ClbOut:
				target, _ := ExecutionWord(x.Word)
				s.LocalFiles = s.LocalFiles || target != "/dev/null"
			}
		case *syntax.CallExpr:
			if len(x.Args) == 0 {
				break
			}
			word, dynamic := ExecutionWord(x.Args[0])
			if dynamic {
				break
			}
			if gate := GateOf(gates, word); gate >= 0 {
				s.References = AddGatedSummaryTool(s.References, gates[gate].Command)
			}
			name := filepath.Base(word)
			switch name {
			case "bash", "sh", "zsh", "dash", "ksh", "fish", "node", "nodejs", "ruby", "perl", "php":
				s.Interpreters = AddGatedSummaryName(s.Interpreters, name)
			default:
				if PythonName.MatchString(name) {
					s.Interpreters = AddGatedSummaryName(s.Interpreters, name)
					s.LocalFiles = s.LocalFiles || PythonFileIO.MatchString(command)
				}
			}
		}
		return true
	})
}

// Older clients read Summary as the command to review. Keep the command preview there until those clients
// can render the structured summary and disclose the original tool input themselves.
func GatedCommandFallback(lang i18n.Lang, summary *proto.GatedCommandSummary, command string) string {
	var lead string
	switch {
	case summary.Risk == proto.GatedCommandWrite:
		lead = i18n.T(lang, "node-larkgate.script_write")
	case summary.Script:
		lead = i18n.T(lang, "node-larkgate.script_unknown")
	default:
		lead = i18n.T(lang, "node-larkgate.command_unknown")
	}
	return lead + "\n" + PrettyBody(command)
}
