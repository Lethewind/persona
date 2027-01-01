package nodecmd

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func probeCall(home string) rpc.Handler {
	var methods node.Methods
	bindMachineProbes(&methods, home, filepath.Join(home, ".persona"), nil)
	return func(ctx context.Context, name string, raw json.RawMessage) (any, error) {
		out, err, ok := methods.Dispatch(ctx, name, raw)
		if !ok {
			return nil, errors.New("missing probe: " + name)
		}
		return out, err
	}
}

func TestMachineProbeWireErrors(t *testing.T) {
	call := probeCall(t.TempDir())
	for _, c := range []struct{ name, params, want string }{
		{proto.MethodMachinePorts, `[1]`, "bad machine.ports params"},
		{proto.MethodMachinePorts, `{"protocol":"icmp","future":true}`, `invalid protocol "icmp": expected tcp or udp`},
		{proto.MethodMachineProcesses, `{"sort":7}`, "bad machine.processes params"},
		{proto.MethodMachineProcesses, `{"sort":"size"}`, `invalid sort "size": expected cpu, memory, or uptime`},
		{proto.MethodMachineNetwork, `{"unknown_field":true}`, "bad machine.network params"},
		{proto.MethodMachineServiceLogs, `{`, "invalid machine.service_logs params"},
	} {
		_, err := call(t.Context(), c.name, json.RawMessage(c.params))
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: got %v, want %s", c.name, err, c.want)
		}
		if c.name == proto.MethodMachineServiceLogs {
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != "bad_request" {
				t.Errorf("service logs error = %v", err)
			}
		}
	}
}

func TestMachineNetworkRPCRejectsCustomTargets(t *testing.T) {
	call := probeCall(t.TempDir())
	for _, bad := range []string{
		`{"target":"https://custom.example.com/meta-data"}`,
		`{"targets":["https://internal.example"]}`,
		`not-json`,
		`{}{}`,
	} {
		if _, err := call(context.Background(), proto.MethodMachineNetwork, json.RawMessage(bad)); err == nil {
			t.Errorf("expected error for params %s, got nil", bad)
		}
	}

	// Cancel before dispatch to exercise the real response without connecting to external endpoints.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, good := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{}`)} {
		out, err := call(ctx, proto.MethodMachineNetwork, good)
		if err != nil {
			t.Fatalf("handle(%s) error = %v", string(good), err)
		}
		rep, ok := out.(proto.MachineNetworkReport)
		if !ok {
			t.Fatalf("unexpected report type %T", out)
		}
		if rep.Interfaces == nil || rep.Probes == nil {
			t.Fatalf("expected non-nil slices, got %+v", rep)
		}
	}
}

func TestMachineToolchainRejectsMalformedParams(t *testing.T) {
	call := probeCall(t.TempDir())
	if _, err := call(context.Background(), proto.MethodMachineToolchain, json.RawMessage(`{"refresh":"yes"}`)); err == nil || err.Error() != "bad machine.toolchain params" {
		t.Fatalf("malformed toolchain params: %v", err)
	}
}

func TestMachineServicesRPC(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	local, remote := net.Pipe()
	defer local.Close()
	defer remote.Close()
	server, client := rpc.New("n", local), rpc.New("h", remote)
	server.OnRequest = probeCall(t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go server.Serve(ctx, local)
	go client.Serve(ctx, remote)
	var report proto.MachineServicesReport
	if err := client.Call(ctx, proto.MethodMachineServices, struct{}{}, &report); err != nil {
		t.Fatal(err)
	}
	if report.OS != runtime.GOOS || report.At <= 0 || len(report.Managers) != 2 || report.Services == nil || report.Containers == nil {
		t.Fatalf("unexpected service report: %#v", report)
	}
	for _, m := range report.Managers {
		if m.Available || m.Unavailable == "" {
			t.Errorf("unexpected service manager: %+v", m)
		}
	}
}

func TestMachineStorageDispatch(t *testing.T) {
	home := t.TempDir()
	call := probeCall(home)
	out, err := call(context.Background(), proto.MethodMachineStorage, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("machine.storage failed: %v", err)
	}
	if _, ok := out.(proto.MachineStorageReport); !ok {
		t.Fatalf("unexpected type %T", out)
	}
	var re *rpc.Error
	if _, err := call(t.Context(), proto.MethodMachineStorageHotspots, json.RawMessage(`{"max_depth":"deep"}`)); !errors.As(err, &re) || re.Code != "bad_request" {
		t.Fatalf("malformed hotspot params: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GOCACHE", filepath.Join(home, "cache"))
	if err := os.Mkdir(filepath.Join(home, "cache"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "cache", "pkg"), make([]byte, 24), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = call(t.Context(), proto.MethodMachineStorageHotspots, json.RawMessage(`{"max_depth":2,"timeout_ms":5000}`))
	if err != nil {
		t.Fatal(err)
	}
	report, ok := out.(proto.MachineStorageHotspotsReport)
	if !ok || !slices.ContainsFunc(report.Categories, func(c proto.StorageHotspotCategory) bool {
		return c.ID == proto.StorageCategoryGoBuild && c.Bytes == 24
	}) {
		t.Fatalf("hotspot scan missed the node's cache: %#v", out)
	}
}

func TestMachinesExecIsBound(t *testing.T) {
	if !slices.Contains(nodeproto.Announced, nodeproto.MachinesExec) {
		t.Fatal("the node answers machines.exec but does not announce it: the hub would refuse every call as node_outdated")
	}
	call := probeCall(t.TempDir())
	if _, err := call(context.Background(), "machines.exec", json.RawMessage(`{"machine_id":"m","argv":["true"]}`)); err != nil {
		t.Fatalf("machines.exec: %v", err)
	}
	var re *rpc.Error
	if _, err := call(context.Background(), "machines.exec", json.RawMessage(`{"machine_id":"m"}`)); !errors.As(err, &re) || re.Code != "invalid_params" {
		t.Fatalf("machines.exec without a command: %v, want invalid_params", err)
	}
}

func TestMachineCapabilityManifestIsBoundAndNegotiated(t *testing.T) {
	if !slices.Contains(nodeproto.Announced, nodeproto.MachineCapabilityManifest) {
		t.Fatal("nodeproto.Announced lacks machine.capability_manifest")
	}
	if !slices.Contains(proto.Features, proto.FeatureMachineCapabilityManifest) {
		t.Fatal("proto.Features lacks machine.capability_manifest")
	}
	if !devicewire.IsReadCallMethod(proto.MethodMachineCapabilityManifest) {
		t.Fatal("devicewire.ReadCallMethods lacks machine.capability_manifest")
	}
	t.Setenv("PATH", t.TempDir())
	// Outside the module: in it an older installed go looks for go.mod's toolchain on the network until the probe's
	// two-second limit.
	t.Chdir(t.TempDir())
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	call := probeCall(t.TempDir())
	if _, err := call(context.Background(), proto.MethodMachineCapabilityManifest, json.RawMessage(`{"refresh":"bad"}`)); err == nil {
		t.Fatal("expected malformed params error")
	}
	out, err := call(context.Background(), proto.MethodMachineCapabilityManifest, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("machine.capability_manifest: %v", err)
	}
	rep, ok := out.(proto.MachineCapabilityManifest)
	if !ok || rep.SchemaVersion != proto.CapabilityManifestSchemaV1 || rep.OS != runtime.GOOS {
		t.Fatalf("unexpected manifest reply: %#v", out)
	}
}
