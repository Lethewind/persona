package node

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

var modelProbeCache = struct {
	sync.Mutex
	results map[string]modelProbeResult
}{results: map[string]modelProbeResult{}}

type modelProbeResult struct {
	at    time.Time
	agent string
	err   error
}

// launcherModelCheck verifies argument forwarding without contacting a model API.
// A fixed --model flag must not silently win over the user's purpose-specific choice.
func (n *Node) launcherModelCheck(ctx context.Context, name, model string) (string, error) {
	if err := (modelExecution{Model: model}).check(name); err != nil {
		return "", err
	}
	if proto.IsExternalLauncher(name) {
		if n.external != nil {
			if target, ok := n.external.lookup(name); ok {
				for _, candidate := range target.Models {
					if candidate.ID == model {
						return "claude", nil
					}
				}
				return "", externalRefusal(ctx, "adapter_model_not_found")
			}
		}
		return "", externalRefusal(ctx, "adapter_target_not_found")
	}
	// A runtime's launcher first: where ctx's start host is an engine that runs only its own launchers, its provider
	// of the name runs whatever else has it (#8140); elsewhere a runtime never has a managed or a shell launcher's name.
	if res, ok := n.runtimeLauncherModelsIn(ctx, name); ok {
		return res.Agent, nil
	}
	if m, managed := n.managedLauncher(name); managed {
		return m.AgentType(), nil
	}
	if _, ok := n.codexLauncher(ctx, name); ok {
		return "codex", nil
	}
	key := n.home + "\x00" + name + "\x00" + model
	modelProbeCache.Lock()
	cached, ok := modelProbeCache.results[key]
	modelProbeCache.Unlock()
	if ok && time.Since(cached.at) < 10*time.Minute {
		return cached.agent, cached.err
	}
	probe, err := n.keptProbe(ctx, name, "--model", model) // kept and renewed with the message's other probes (#9097)
	if err != nil {
		return "", fmt.Errorf("launcher %q probe did not answer; refusing to start a session: %w", name, err)
	}
	agent := probe.Agent
	err = forwardedModel(probe, model)
	modelProbeCache.Lock()
	if len(modelProbeCache.results) > 256 {
		modelProbeCache.results = map[string]modelProbeResult{}
	}
	modelProbeCache.results[key] = modelProbeResult{at: time.Now(), agent: agent, err: err}
	modelProbeCache.Unlock()
	return agent, err
}

// launcherOrchestratorCheck queries the runtime that would run this Assistant binding.
// An absent owner or an older companion leaves the configuration unverified.
func (n *Node) launcherOrchestratorCheck(ctx context.Context, name, model, sessionID string, roles *proto.OrchestratorConfig) (bool, error) {
	if err := runtimeextras.ValidateRuntimeOrchestratorModel(model, roles, refusal); err != nil {
		return false, err
	}
	if !assistantLauncherPurpose(ctx) {
		return false, nil
	}
	h := n.assistantRuntime(name)
	if h == nil || h.agent() != agyAgent {
		return false, nil
	}
	if sessionID != "" && !n.runtimes.owns(h, sessionID) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	channel, err := n.agyChannelForRuntime(ctx, h, name)
	if err != nil {
		return false, nil
	}
	return runtimeextras.CheckAgyOrchestrator(ctx, h.peer, channel, model, sessionID, roles)
}

func forwardedModel(probe Probe, model string) error {
	return modelswitch.ForwardedModel(probe.Agent, probe.Args, model)
}
