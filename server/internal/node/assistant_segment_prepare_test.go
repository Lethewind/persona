//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agytest"
)

// The mark of a verified local Antigravity is state of the root's connection.
func TestWorkspaceAgyEmptyPreparation(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["launcher"], hello["agent"] = "agy", "agy", "agy"
	host := dialRuntime(t, n, hello)
	agytest.CheckWorkspace(t, n.home, host.got, func(method string, p any) (json.RawMessage, error) { return nodeCall(t, n, method, p) }, func() {
		h := n.assistantRuntime("agy")
		h.mu.Lock()
		h.localAgy = true
		h.mu.Unlock()
	}, func(answer func(string, json.RawMessage) (any, error)) { host.answer = answer })
}
