package node

import (
	"context"
	"encoding/json"
	"slices"

	machineops "github.com/nwverse/persona/server/internal/node/machineops"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Machine RPC wiring: process, storage, report and service rules live in
// machineops; this file only decodes parameters and binds other owners.

func (n *Node) machineNodeInfo(ctx context.Context, params json.RawMessage) (any, error) {
	var q nodeproto.NodeInfoQuery
	parsed := json.Unmarshal(params, &q) == nil
	if parsed && q.ClaudeVersionOnly {
		// This is a follow-up read. Do not replay the handshake or
		// change any manager features while the shell is running.
		return proto.NodeInfo{ClaudeVersion: n.claudeV.get(ctx)}, nil
	}
	if len(params) == 0 || parsed {
		n.stopLoss.ObserveManagerSync(slices.Contains(q.ManagerFeatures, nodeproto.StopLossSync))
	}
	if parsed {
		// Source evidence is opt-in on the very first handshake. An empty
		// feature list cannot be upgraded by a subsequent info probe.
		n.sourceSend.CompareAndSwap(nil, new(slices.Contains(q.ManagerFeatures, nodeproto.SourcePermissions)))
		resident.ApplyManagerFeatures(q.ManagerFeatures, &n.managerInfoOnce, &n.managerToolVisibility, &n.managerNetTunnel, &n.managerRouteLeases, &n.managerListPatch, &n.managerGoalWait, n.hookOut.FirstTry())
		n.resident.ManagerEpochs().NoteHandshake(&n.mgrEpoch, q.ManagerScope, q.ManagerEpoch, rpc.CallerEpoch(ctx))
		n.resident.HandoverHold().ObserveHandshake(ctx, &n.mgrEpoch, n.peer, q.ManagerEpoch, rpc.CallerEpoch(ctx), q.Probation)
		if q.RouteEpochPrefix != "" {
			n.execution().Routes().NotePrefix(q.RouteEpochPrefix)
		}
		n.writeUnread(ctx, q.Replay) // before the answer: the last manager's unread events come first
	}
	return n.connectionInfo(ctx, parsed && slices.Contains(q.ManagerFeatures, nodeproto.DeferredClaudeVersion)), nil
}

func (n *Node) machineHerdrServerStart(ctx context.Context, params json.RawMessage) (any, error) {
	return n.startHerdrServer(ctx)
}

func (n *Node) machineHerdrServerStatus(ctx context.Context, params json.RawMessage) (any, error) {
	running, known := n.herdrRunning(ctx)
	installing, installErr := n.herdrInstalling() // herdrinstall.go
	out := map[string]any{"running": running, "known": known, "installing": installing, "install_error": installErr}
	var q struct {
		CheckStart bool `json:"check_start"`
	}
	if json.Unmarshal(params, &q) == nil && q.CheckStart && known {
		out["start_blocked"] = !running && !installing && n.herdrStartBlocked(ctx)
	}
	return out, nil
}

func (n *Node) machineCredentialGhToken(ctx context.Context, params json.RawMessage) (any, error) {
	var c struct {
		Host string `json:"host"`
	}
	_ = json.Unmarshal(params, &c)
	return ghToken(ctx, c.Host)
}

func (n *Node) machineClaudeDirsList(ctx context.Context, params json.RawMessage) (any, error) {
	return map[string]any{"dirs": n.claudeDirsOwner().ListDirs()}, nil
}

func (n *Node) machineScreenDial(ctx context.Context, params json.RawMessage) (any, error) {
	return n.screenMethod(ctx, "screen.dial", params)
}

func (n *Node) machineScreenPhone(ctx context.Context, params json.RawMessage) (any, error) {
	return n.screenMethod(ctx, "screen.phone", params)
}

func init() {
	nodeRequest("node.info", (*Node).machineNodeInfo)
	nodeRequest("herdr.server.start", (*Node).machineHerdrServerStart)
	nodeRequest("herdr.server.status", (*Node).machineHerdrServerStatus)
	nodeRequest("credential.gh_token", (*Node).machineCredentialGhToken)
	nodeRequest("claude.dirs.list", (*Node).machineClaudeDirsList)
	nodeRequest("health.reports.list", func(n *Node, _ context.Context, raw json.RawMessage) (any, error) {
		return filelocal.ReportsCall(n.home, n.logger.Printf, "health.reports.list", raw)
	})
	nodeRequest("health.reports.delete", func(n *Node, _ context.Context, raw json.RawMessage) (any, error) {
		return filelocal.ReportsCall(n.home, n.logger.Printf, "health.reports.delete", raw)
	})
	nodeRequest(proto.MethodMachineProcessKill, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		return machineops.ProcessKillCall(ctx, raw, machineops.NewProcessKillDeps())
	})
	nodeRequest(proto.MethodMachineServiceAction, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		return machineops.ServiceActionCall(ctx, raw, filelocal.NewServiceController())
	})
	nodeRequest(proto.MethodMachineStorageCleanup, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		return machineops.StorageCleanupCall(ctx, raw, machineops.NewCleanupDeps(n.home, n.dir, n.logger))
	})
	nodeRequest("screen.dial", (*Node).machineScreenDial)
	nodeRequest("screen.phone", (*Node).machineScreenPhone)
}
