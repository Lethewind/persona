package larkgate

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellread"
)

const scriptedQueryCommand = "ol"

// ScriptedQueryDenial returns the model-facing correction when a command is a
// scripted read-only query through the supported query CLI and every call the
// classifier could bind is an allowed GET/HEAD. write is the whole-command write
// fallback from the node. preserve keeps remote, Inbox and Full-access flows on
// their existing approval paths. An empty string means "not this case".
func ScriptedQueryDenial(command string, v LarkVerdict, cfg proto.AssistantLark, write, preserve bool, lang i18n.Lang) string {
	if preserve || write || v.CliWrite || v.SuspectOutbound || v.ExecutableEnv || v.Deny != "" {
		return ""
	}
	// A complete classification already has a policy decision, including
	// literal queries piped through approved output filters.
	if !v.Other && !v.Unsure && !v.Unknown && !v.Unparsed && len(v.Unread) == 0 {
		return ""
	}
	if !shellread.ScriptedReadOnlyQuery(command, scriptedQueryCommand) {
		return ""
	}
	olGates := map[int]bool{}
	for i, gate := range cfg.Gates {
		name := strings.ToLower(filepath.Base(strings.ReplaceAll(gate.Command, "\\", "/")))
		if name == scriptedQueryCommand {
			olGates[i] = true
		}
	}
	if len(olGates) == 0 {
		return ""
	}
	for _, call := range v.Calls {
		if !olGates[call.Gate] || !LarkCallRead(cfg.Gates, call) || LarkDecision(cfg, call) != "allow" {
			return ""
		}
	}
	for _, index := range v.Unread {
		if !olGates[index] {
			return ""
		}
	}
	return i18n.T(lang, "node-larkgate.scripted_readonly_query")
}
