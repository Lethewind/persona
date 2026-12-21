package nodecmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/machineops/machinesexec"
	machineprobe "github.com/nwverse/persona/server/internal/machineops/probe"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// One provider per connection keeps the toolchain cache across calls. Only the
// methods with their own wire errors or empty requests need adapters.
func bindMachineProbes(methods *node.Methods, home, dir string, logger *log.Logger) {
	local := machineprobe.NewLocal(home, dir, logger)
	// machines.exec: one owner-confirmed command, the manager and the hub having checked it first (#16741).
	node.Bind(methods, "machines.exec", func(ctx context.Context, raw json.RawMessage) (wire.MachinesExecResult, error) {
		return machinesexec.Run(ctx, raw, home, "")
	})
	node.Bind(methods, proto.MethodMachinePorts, local.Ports)
	node.Bind(methods, proto.MethodMachineProcesses, local.Processes)
	node.Bind(methods, proto.MethodMachineToolchain, local.Toolchain)
	node.Bind(methods, proto.MethodMachineCapabilityManifest, local.CapabilityManifest)
	node.Bind(methods, proto.MethodMachineServices, func(ctx context.Context, _ json.RawMessage) (proto.MachineServicesReport, error) {
		return local.Services(ctx)
	})
	node.Bind(methods, proto.MethodMachineStorage, func(ctx context.Context, _ json.RawMessage) (proto.MachineStorageReport, error) {
		return local.Storage(ctx)
	})
	node.Bind(methods, proto.MethodMachineStorageHotspots, func(ctx context.Context, raw json.RawMessage) (proto.MachineStorageHotspotsReport, error) {
		var p proto.StorageHotspotsParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return proto.MachineStorageHotspotsReport{}, &rpc.Error{Code: "bad_request", Message: err.Error()}
			}
		}
		return local.StorageHotspots(ctx, p)
	})
	node.Bind(methods, proto.MethodMachineServiceLogs, func(ctx context.Context, raw json.RawMessage) (proto.MachineServiceLogsResult, error) {
		var p proto.MachineServiceLogsParams
		if len(raw) > 0 && json.Unmarshal(raw, &p) != nil {
			return proto.MachineServiceLogsResult{}, &rpc.Error{Code: "bad_request", Message: "invalid machine.service_logs params"}
		}
		return local.ServiceLogs(ctx, p)
	})
	node.Bind(methods, proto.MethodMachineNetwork, func(ctx context.Context, raw json.RawMessage) (proto.MachineNetworkReport, error) {
		if err := validateMachineNetworkParams(raw); err != nil {
			return proto.MachineNetworkReport{}, err
		}
		return local.Network(ctx)
	})
}

func validateMachineNetworkParams(params json.RawMessage) error {
	trimmed := bytes.TrimSpace(params)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var p proto.MachineNetworkParams
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return errors.New("bad machine.network params")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("bad machine.network params")
	}
	return nil
}
