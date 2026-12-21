package node

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The cleanup engine and its dependency-injected suite live in machineops
// (storage_cleanup_test.go). This keeps the node shell's RPC dispatch covered.
func TestNodeHandleMachineStorageCleanupDispatch(t *testing.T) {
	n := &Node{home: t.TempDir()}
	if _, err := n.handle(context.Background(), proto.MethodMachineStorageCleanup, json.RawMessage(`{"targets":["/"]}`)); err == nil {
		t.Fatal("expected bad_request for non-allowlisted target via handle")
	}
}
