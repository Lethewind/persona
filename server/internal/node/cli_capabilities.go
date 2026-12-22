package node

import (
	"cmp"
	"context"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) cliCapabilityEngine(launcher string) assistantwire.CLIEngine {
	if m, ok := n.managedLauncher(launcher); ok {
		return assistantwire.EngineForCLIName(m.AgentType())
	}
	if engine := assistantwire.EngineForCLIName(launcher); engine != "" {
		return engine
	}
	if runtime := n.runtimes.launcherRuntime(launcher); runtime != nil {
		return assistantwire.EngineForCLIName(runtime.agent())
	}
	// A previously observed shell launcher is safe to classify without running any startup scripts.
	probeCache.Lock()
	defer probeCache.Unlock()
	return assistantwire.EngineForCLIName(probeCache.got[launcher].Agent)
}

// The assistant.cli_capabilities node RPC: one launcher's CLI inventory for the Skills & Tools settings. Not bound to a
// session, so it is answered from the method table (node_methods.go), not a case in Node.handleMethod.
func init() { nodeRPC(assistantwire.DeviceCLICapabilities, (*Node).cliCapabilitiesRPC) }

// cliCapabilitiesRPC answers the assistant.cli_capabilities node RPC with cliCapabilities.
func (n *Node) cliCapabilitiesRPC(_ context.Context, in assistantwire.CLICapabilitiesRequest) (assistantwire.CLICapabilities, error) {
	return n.cliCapabilities(in), nil
}

func (n *Node) cliCapabilities(in assistantwire.CLICapabilitiesRequest) assistantwire.CLICapabilities {
	engine := n.cliCapabilityEngine(in.Launcher)
	out := assistantwire.CLICapabilities{Launcher: in.Launcher, Engine: engine, Tools: assistantwire.CLIBuiltins(engine),
		Status: assistantwire.CLICapabilitiesNoConfig, Servers: []assistantwire.LocalMCPServer{}, Files: []assistantwire.CLIConfigFile{}}
	lang := i18n.Resolve(in.Language)
	for i, tool := range out.Tools {
		out.Tools[i].Description = i18n.T(lang, tool.DescriptionKey())
	}
	_, out.SkillSummaries = assistantskills.PinnedSection(in.PinnedSkills, n.skillSelection(cmp.Or(in.Cwd, n.assistantDirOf(".persona/assistant"))))
	var files []string
	switch engine {
	case assistantwire.CLIClaude:
		files = append(files, filepath.Join(n.home, ".claude.json"))
		if filepath.IsAbs(in.Cwd) {
			files = append(files, filepath.Join(in.Cwd, ".mcp.json"))
		}
	case assistantwire.CLICodex:
		files = append(files, filepath.Join(n.codexHome(), "config.toml"))
	case assistantwire.CLIAgy:
		files = append(files, filepath.Join(n.home, ".gemini", "config", "mcp_config.json"))
	default:
		out.Status = assistantwire.CLICapabilitiesUnsupported
		out.Tools = []assistantwire.CLIBuiltinTool{}
	}
	localext.ReadCLIServers(&out, files, in.Cwd)
	return out
}

// Enrich live local rows only. A current config cannot reconstruct an offline
// session. Runtime observations take precedence over local estimates.
func (n *Node) addContextInventory(s *proto.Session, p *codexListPass) {
	b := s.ContextBreakdown()
	if b == nil || s.Status == proto.StatusOffline || !filepath.IsAbs(n.home) || s.SourceInstanceID == agyRemoteRuntimeID {
		return
	}
	var profile string
	var tools []string
	switch s.Agent {
	case "codex":
		profile = n.codexHomeOf(s.SessionID)
	case "claude":
		// Use the most recent process scan without triggering another one.
		if dirs := n.cdirs; dirs != nil {
			dirs.mu.Lock()
			profile = dirs.bySession[s.SessionID].ConfigDir
			dirs.mu.Unlock()
		}
		if profile == "" && !s.Assistant && (n.sessionScope != nil || os.Getenv("CLAUDE_CONFIG_DIR") != "") {
			profile = n.defaultClaudeDir()
		}
		n.mu.Lock()
		tools = n.ctxTools[s.SessionID]
		n.mu.Unlock()
	case agyAgent:
		if len(b.MCPServers) == 0 {
			conversation, _, _ := agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID)
			profile = n.agyRootKnownFor(conversation)
		}
	default:
		return
	}
	if p == nil {
		p = newCodexListPass()
	}
	p.inventory.Add(s, n.home, profile, tools, p.stat)
}
