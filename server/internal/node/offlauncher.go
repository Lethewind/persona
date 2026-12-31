package node

import (
	"path/filepath"
	"strings"
)

// Persona starts every Claude Code Agent with its own command (claudeCommandLine): the launcher, with its --settings
// and --model, and always --mcp-config <node dir>/mcp.json. A restart can bring the conversation back without it:
// herdr older than 0.9.2 resumes it with its bare `claude --resume <id>` (#11792), and anyone can type a resume by
// hand. The record still names the launcher it was started on, so the Agent was listed there, and moving it back to
// that launcher was taken as a move to the launcher it runs on already: the assistant refused it, the node dropped it.
//
// So the record is checked against the process. The scan of running claudes (claudedirs.go) keeps each one's
// --mcp-config values; a Persona-started Claude whose claude was started without Persona's is off its launcher
// (Session.OffLauncher). A launcher switch to the launcher it was started on is then a switch like any other
// (switchflow.Flow.Pick, Apply): carried out with the next message, it quits the agent and resumes it there with
// Persona's command, after which it is on its launcher again.

// offLauncher: session id was started by Persona on a launcher (its record names one), and the live claude running it,
// as the scan of running claudes last saw it, was not started with Persona's --mcp-config. False when the scan saw no
// live claude of it (stopped, gone since, two claudes on it, a system whose command lines the scan does not read), and
// for an assistant conversation, which runs with an MCP config of its own.
func (n *Node) offLauncher(id string) bool {
	if st, ok := n.state.Get(id); !ok || st.Launcher() == "" {
		return false
	}
	r, ok := n.claudeDirsOwner().SessionRun(id)
	if !ok || !processAlive(r.RunPID(), r.RunStart()) || n.isAssistantSession(id) {
		return false
	}
	return !mcpConfigsHold(r.RunMCPConfig(), n.agentMCPConfig())
}

// agentMCPConfig is the --mcp-config every Claude Code Agent Persona starts carries (claudeCommandLine): what tells
// its claude from one started otherwise.
func (n *Node) agentMCPConfig() string { return filepath.Join(n.dir, "mcp.json") }

// mcpConfigsHold: path is one of configs, the NUL-separated --mcp-config values of a claude (claude.MCPConfigs).
func mcpConfigsHold(configs, path string) bool {
	want := filepath.Clean(path)
	for _, c := range strings.Split(configs, "\x00") {
		if c != "" && filepath.Clean(c) == want {
			return true
		}
	}
	return false
}
