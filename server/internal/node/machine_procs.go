package node

import (
	"context"
	"encoding/json"
	"errors"

	machineops "github.com/nwverse/persona/server/internal/machineops"
	"github.com/nwverse/persona/server/internal/proto"
)

// machineProcsOps is the node-side injection seam for process inspection and
// signaling. RPC tests substitute deterministic functions; the guardrail engine
// itself lives in machineops (process_kill.go).
type machineProcsOps struct {
	inspect    func(context.Context, int) (proto.MachineProcess, bool, string, error)
	sendSignal func(int, string) error
}

func init() {
	nodeRPC(proto.MethodMachineProcessKill, (*Node).machineProcessKill)
}

// machineProcessKill handles machine.process.kill with strict ownership and
// Persona self-protection guardrails.
func (n *Node) machineProcessKill(ctx context.Context, params json.RawMessage) (any, error) {
	var p proto.MachineProcessKillParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, errors.New("bad machine.process.kill params")
	}
	deps := machineops.NewProcessKillDeps()
	if ops := n.machineProcs; ops != nil {
		deps = machineops.NewProcessKillDepsWith(ops.inspect, ops.sendSignal)
	}
	return machineops.KillProcess(ctx, p, deps)
}
