package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"

	machineops "github.com/nwverse/persona/server/internal/machineops"
	machinelocal "github.com/nwverse/persona/server/internal/machineops/local"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// machineServiceRunner is the node-side injection seam for service actions. The command, timeout and
// protection logic lives in machineops/local; these fields let RPC tests substitute deterministic
// commands without a real systemd/launchd/Docker.
type machineServiceRunner struct {
	goos     string
	uid      func() int
	lookPath func(string) (string, error)
	run      func(ctx context.Context, maxBytes int, name string, args ...string) ([]byte, bool, error)
}

func (n *Node) servicesRunner() *machineServiceRunner {
	if n.serviceRunner != nil {
		return n.serviceRunner
	}
	return &machineServiceRunner{
		goos:     runtime.GOOS,
		uid:      os.Getuid,
		lookPath: exec.LookPath,
		run:      machinelocal.RunBoundedCommand,
	}
}

// controller builds the standalone local controller matching this runner's injected dependencies.
func (r *machineServiceRunner) controller() *machinelocal.ServiceController {
	return machinelocal.NewServiceController(
		machinelocal.WithGOOS(r.goos),
		machinelocal.WithUID(r.uid),
		machinelocal.WithLookPath(r.lookPath),
		machinelocal.WithCommandRunner(r.run),
	)
}

func init() {
	nodeRPC(proto.MethodMachineServiceAction, (*Node).machineServiceAction)
}

func (n *Node) machineServiceAction(ctx context.Context, params json.RawMessage) (any, error) {
	var a proto.MachineServiceActionParams
	if len(params) == 0 || json.Unmarshal(params, &a) != nil {
		return nil, &rpc.Error{Code: "bad_request", Message: "invalid machine.service_action params"}
	}
	return machineops.RunServiceAction(ctx, a, n.servicesRunner())
}

// PlatformGOOS reports the target platform the runner's commands are built for.
func (r *machineServiceRunner) PlatformGOOS() string { return r.goos }

// SystemdAction implements machineops.ServiceActionRunner.
func (r *machineServiceRunner) SystemdAction(ctx context.Context, unit proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	return r.controller().SystemdAction(ctx, unit, action)
}

// LaunchdAction implements machineops.ServiceActionRunner.
func (r *machineServiceRunner) LaunchdAction(ctx context.Context, label proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	return r.controller().LaunchdAction(ctx, label, action)
}

// DockerAction implements machineops.ServiceActionRunner.
func (r *machineServiceRunner) DockerAction(ctx context.Context, id proto.ServiceID, action string) (proto.MachineServiceActionResult, error) {
	return r.controller().DockerAction(ctx, id, action)
}
