package node

import (
	"cmp"
	"context"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/localext"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) cliCapabilityEngine(launcher string) assistantwire.CLIEngine {
	if m, ok := n.managed.Launcher(launcher); ok {
		return assistantwire.EngineForCLIName(m.AgentType())
	}
	if engine := assistantwire.EngineForCLIName(launcher); engine != "" {
		return engine
	}
	if runtime := n.runtimes.launcherRuntime(launcher); runtime != nil {
		return assistantwire.EngineForCLIName(runtime.agent())
	}
	detail, _ := mprobe.DefaultLauncherCache.CachedDetail(launcher)
	return assistantwire.EngineForCLIName(detail.Agent)
}

func init() {
	nodeRPC(assistantwire.DeviceCLICapabilities, func(n *Node, _ context.Context, in assistantwire.CLICapabilitiesRequest) (assistantwire.CLICapabilities, error) {
		return n.cliCapabilities(in), nil
	})
}

func (n *Node) cliCapabilities(in assistantwire.CLICapabilitiesRequest) assistantwire.CLICapabilities {
	return localext.CLICapabilities(in, n.cliCapabilityEngine(in.Launcher), n.home, n.codexHome, n.skillSelection(cmp.Or(in.Cwd, assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant"))))
}

// A current profile cannot reconstruct an offline session.
func (n *Node) addContextInventory(s *proto.Session, p *listRound) {
	if s.ContextBreakdown() == nil || s.Status == proto.StatusOffline || !filepath.IsAbs(n.home) || s.SourceInstanceID == agyRemoteRuntimeID {
		return
	}
	profile, _, tools, _ := n.cli(s.Agent).contextSources(s, false)
	if p == nil {
		p = newListRound()
	}
	p.inventory.Add(s, n.home, profile, tools, p.files().stat)
}

func (n *Node) sessionContextDetail(ctx context.Context, id string) (any, error) {
	var s *proto.Session
	if list, at := n.inventory.Probe(); !at.IsZero() {
		s = localext.ContextSession(list, id, agyRemoteRuntimeID)
	}
	if s != nil {
		if guest, _, _, _, _ := n.guests(nil).Lookup(id, s.Cwd, false); !guest {
			profile, transcriptPath, tools, deferred := n.cli(s.Agent).contextSources(s, true)
			assistantDir := assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant")
			return localext.NewContextSources(n.home, profile, transcriptPath, tools, deferred).
				InAssistant(assistantDir, n.memoryOwner().Dir(cmp.Or(s.Cwd, assistantDir)), n.sessionFlags().Visitor(s.SessionID), n.canonicalAssistantSession(s.SessionID), n.discoverMCP).
				Collect(ctx, s)
		}
	}
	return nil, refusal("not_found", i18n.T(i18n.From(ctx), "assistant-conversation_segments.unavailable"), nil)
}
