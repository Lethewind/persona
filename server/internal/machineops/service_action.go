package machineops

import (
	"context"

	machineprobe "github.com/nwverse/persona/server/internal/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ServiceActionRunner performs the permitted systemd/launchd/Docker actions on
// this machine. The node supplies the local ServiceController-backed runner;
// tests substitute deterministic commands. PlatformGOOS preserves the
// systemd-on-Linux / launchd-on-macOS availability gates.
type ServiceActionRunner interface {
	PlatformGOOS() string
	SystemdAction(ctx context.Context, unit proto.ServiceID, action string) (proto.MachineServiceActionResult, error)
	LaunchdAction(ctx context.Context, label proto.ServiceID, action string) (proto.MachineServiceActionResult, error)
	DockerAction(ctx context.Context, id proto.ServiceID, action string) (proto.MachineServiceActionResult, error)
}

// RunServiceAction validates and dispatches machine.service_action. It keeps
// the confirmation, service-id/action and protected-service rules on the
// machineops side so the node only decodes params and supplies the runner.
func RunServiceAction(ctx context.Context, a proto.MachineServiceActionParams, runner ServiceActionRunner) (proto.MachineServiceActionResult, error) {
	if err := proto.ValidateServiceID(a.Kind, a.ID); err != nil {
		return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: err.Error()}
	}
	if err := proto.ValidateServiceAction(a.Action); err != nil {
		return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: err.Error()}
	}
	if !a.Confirmed {
		return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: "explicit confirmation is required"}
	}

	if protected, note := machineprobe.IsProtectedService(a.Kind, a.ID, a.ID.String()); protected {
		return proto.MachineServiceActionResult{}, &rpc.Error{Code: proto.CodeServiceProtected, Message: note}
	}

	switch a.Kind {
	case proto.ServiceKindSystemd:
		if runner.PlatformGOOS() != "linux" {
			return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: "systemd is only available on Linux"}
		}
		return runner.SystemdAction(ctx, a.ID, a.Action)
	case proto.ServiceKindLaunchd:
		if runner.PlatformGOOS() != "darwin" {
			return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: "launchd is only available on macOS"}
		}
		return runner.LaunchdAction(ctx, a.ID, a.Action)
	case proto.ServiceKindDocker:
		return runner.DockerAction(ctx, a.ID, a.Action)
	default:
		return proto.MachineServiceActionResult{}, &rpc.Error{Code: "bad_request", Message: "invalid service kind"}
	}
}
