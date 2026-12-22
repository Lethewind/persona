package runtimeextras_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCheckAgyOrchestrator(t *testing.T) {
	const model = "gemini-pro-orchestrator-neon"
	roles := &proto.OrchestratorConfig{Executor: "gemini-helium-high"}
	for _, tc := range []struct {
		name      string
		code      string
		checked   bool
		wantError bool
		channel   *panebind.ChannelSpec
	}{
		{name: "supported", checked: true},
		{name: "profile", checked: true, channel: &panebind.ChannelSpec{ID: "profile", AuthMode: "oauth"}},
		{name: "unloaded"},
		{name: "known conflict", code: proto.CodeOrchestratorOverrideUnsupported, wantError: true},
		{name: "invalid selection", code: "invalid_orchestrator_model", wantError: true},
		{name: "older companion", code: "method_not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer, _ := newPipedRuntimePeers(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				var args struct {
					SessionID    string                    `json:"session_id"`
					Model        string                    `json:"model"`
					Prompt       json.RawMessage           `json:"prompt"`
					Orchestrator *proto.OrchestratorConfig `json:"orchestrator"`
					Channel      *panebind.ChannelSpec     `json:"channel"`
				}
				if method != "launchers.orchestrator.check" || json.Unmarshal(raw, &args) != nil ||
					args.SessionID != "current" || args.Model != model || args.Prompt != nil ||
					!args.Orchestrator.Equal(roles) || !reflect.DeepEqual(args.Channel, tc.channel) {
					t.Errorf("unexpected role check %s %s", method, raw)
				}
				if tc.code != "" {
					return nil, &rpc.Error{Code: tc.code, Message: "Unsupported"}
				}
				return map[string]bool{"orchestrator_checked": tc.checked}, nil
			})
			checked, err := runtimeextras.CheckAgyOrchestrator(t.Context(), peer, tc.channel, model, "current", roles)
			if checked != tc.checked || (err != nil) != tc.wantError || tc.wantError && runtimeextras.RPCCode(err) != tc.code {
				t.Fatalf("check = (%v, %v), want checked=%v, error=%v", checked, err, tc.checked, tc.wantError)
			}
		})
	}
}
