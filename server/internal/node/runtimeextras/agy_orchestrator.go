package runtimeextras

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CheckAgyOrchestrator asks the selected companion to validate roles without
// sending a prompt. Missing support or an unavailable peer leaves them unverified.
func CheckAgyOrchestrator(ctx context.Context, peer *rpc.Peer, channel *panebind.ChannelSpec, model, sessionID string, roles *proto.OrchestratorConfig) (bool, error) {
	params := map[string]any{"model": model, "orchestrator": roles}
	if sessionID != "" {
		params["session_id"] = sessionID
	}
	if channel != nil {
		params["channel"] = channel
	}
	var result struct {
		Checked bool `json:"orchestrator_checked"`
	}
	if err := peer.Call(PropagateRuntimeTrace(ctx), "launchers.orchestrator.check", params, &result); err != nil {
		switch RPCCode(err) {
		case proto.CodeOrchestratorOverrideUnsupported, "invalid_orchestrator_model":
			return false, err
		default:
			return false, nil
		}
	}
	return result.Checked, nil
}
