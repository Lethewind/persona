package machineops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	machinelocal "github.com/nwverse/persona/server/internal/machineops/local"
	machineprobe "github.com/nwverse/persona/server/internal/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// sendProcessSignal delegates to the standalone local process helper, which
// reports the unsupported platform.
func sendProcessSignal(pid int, sig string) error {
	return machinelocal.SendProcessSignal(pid, sig)
}

// ProcessKillDeps is the injectable inspection/signal seam for the process-kill
// guardrail. The concrete record is unexported so the package adds no
// app-exported-record; the alias lets the node composition root and tests wire
// deterministic implementations.
type ProcessKillDeps = processKillDeps

type processKillDeps struct {
	Inspect    func(context.Context, int) (proto.MachineProcess, bool, string, error)
	SendSignal func(int, string) error
}

// NewProcessKillDeps wires the real process inspector and signal sender.
func NewProcessKillDeps() ProcessKillDeps {
	return processKillDeps{Inspect: machineprobe.InspectProcess, SendSignal: sendProcessSignal}
}

// NewProcessKillDepsWith builds the seam with caller-supplied inspector and
// signal sender (the node RPC tests substitute deterministic implementations).
func NewProcessKillDepsWith(inspect func(context.Context, int) (proto.MachineProcess, bool, string, error), sendSignal func(int, string) error) ProcessKillDeps {
	return processKillDeps{Inspect: inspect, SendSignal: sendSignal}
}

// KillProcess applies machine.process.kill with strict ownership and Persona
// self-protection guardrails. It is the pure guardrail engine: the node decodes
// params and supplies the OS seam.
func KillProcess(ctx context.Context, p proto.MachineProcessKillParams, deps ProcessKillDeps) (proto.MachineProcessKillResult, error) {
	sig := strings.ToUpper(strings.TrimSpace(p.Signal))
	switch sig {
	case "SIGTERM", "SIGKILL":
	default:
		return proto.MachineProcessKillResult{}, processKillRefusal(proto.CodeInvalidSignal, "signal must be SIGTERM or SIGKILL", processKillData{Signal: p.Signal})
	}
	if p.PID <= 1 {
		return proto.MachineProcessKillResult{}, processKillRefusal(proto.CodeProcessProtected, "refusing to signal system or invalid PID", processKillData{PID: p.PID, Reason: "system_pid"})
	}

	if deps.Inspect == nil {
		deps = NewProcessKillDeps()
	}
	target, supported, unsupported, err := deps.Inspect(ctx, p.PID)
	if err != nil {
		return proto.MachineProcessKillResult{}, err
	}
	if !supported {
		return proto.MachineProcessKillResult{}, processKillRefusal(proto.CodeProcessUnsupported, unsupported, processKillData{})
	}

	if target.PID == 0 {
		return proto.MachineProcessKillResult{}, processKillRefusal(proto.CodeProcessNotFound, fmt.Sprintf("process %d was not found", p.PID), processKillData{PID: p.PID})
	}

	if !target.Owned {
		return proto.MachineProcessKillResult{}, processKillRefusal(proto.CodeProcessNotOwned, fmt.Sprintf("process %d is owned by another user", p.PID), processKillData{PID: p.PID})
	}

	if reason := target.ProtectedReason; reason != "" {
		return proto.MachineProcessKillResult{}, processKillRefusal(proto.CodeProcessProtected, fmt.Sprintf("process %d is protected (%s)", p.PID, reason), processKillData{PID: p.PID, Reason: reason})
	}

	if err := deps.SendSignal(p.PID, sig); err != nil {
		if errors.Is(err, os.ErrProcessDone) || strings.Contains(strings.ToLower(err.Error()), "no such process") {
			return proto.MachineProcessKillResult{}, processKillRefusal(proto.CodeProcessNotFound, fmt.Sprintf("process %d has already exited", p.PID), processKillData{PID: p.PID})
		}
		if errors.Is(err, os.ErrPermission) {
			return proto.MachineProcessKillResult{}, processKillRefusal(proto.CodeProcessNotOwned, fmt.Sprintf("permission denied signaling process %d", p.PID), processKillData{PID: p.PID})
		}
		return proto.MachineProcessKillResult{}, err
	}
	return proto.MachineProcessKillResult{PID: p.PID, Signal: sig, Sent: true}, nil
}

// processKillData is the typed error detail payload. Delivered preserves the
// node refusal contract that every remote RPC failure is marked undelivered.
type processKillData struct {
	Delivered string `json:"delivered"`
	Signal    string `json:"signal,omitempty"`
	PID       int    `json:"pid,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func processKillRefusal(code, message string, data processKillData) error {
	data.Delivered = "none"
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}
