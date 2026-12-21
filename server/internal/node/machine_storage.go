package node

import (
	"context"
	"encoding/json"

	machineops "github.com/nwverse/persona/server/internal/machineops"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// machine.storage.cleanup is the RPC entry point for the selective cleanup engine. The
// validation, target scanning, command orchestration and accounting live in
// machineops (storage_cleanup.go); this shell only decodes params and supplies the
// node's real operating-system dependencies.
func (n *Node) machineStorageCleanup(ctx context.Context, params json.RawMessage) (any, error) {
	var p proto.StorageCleanupParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: machineops.StorageCodeBadRequest, Message: err.Error()}
	}
	return machineops.RunStorageCleanup(ctx, n.defaultStorageDeps(), p)
}

func (n *Node) defaultStorageDeps() machineops.CleanupDeps {
	return machineops.NewCleanupDeps(n.home, n.dir, n.logger)
}
