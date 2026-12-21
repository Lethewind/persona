package runtimeextras

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestApplyNodeAndRuntimeLimits(t *testing.T) {
	t.Setenv(rpc.EnvLimitsMode, "")
	np := rpc.New("n", nil)
	ApplyNodeLimits(np, nil)
	if np.ReadLimit != nodeproto.RPCReadLimit || np.Limits.FrameBytes != nodeproto.RPCReadLimit ||
		np.Limits.ConcurrentRequests != 128 || np.Limits.PendingCalls != 256 || np.Limits.ControlReserve != 16 ||
		np.Limits.Mode != rpc.LimitsObserve {
		t.Fatalf("unexpected node limits: %+v", np.Limits)
	}
	for _, m := range []string{"node.info", "engine.use"} {
		if !slices.Contains(np.Limits.ControlMethods, m) {
			t.Fatalf("missing node control method %q", m)
		}
	}

	t.Setenv(rpc.EnvLimitsMode, "enforce")
	rp := rpc.New("r", nil)
	ApplyRuntimeLimits(rp, "runtime", nil)
	if rp.Limits.FrameBytes != 64<<20 || rp.Limits.ConcurrentRequests != 64 || rp.Limits.PendingCalls != 128 ||
		rp.Limits.ControlReserve != 16 || rp.Limits.Mode != rpc.LimitsEnforce {
		t.Fatalf("unexpected runtime limits: %+v", rp.Limits)
	}
	for _, m := range []string{"runtime.ping", "runtime.hello", "ping"} {
		if !slices.Contains(rp.Limits.ControlMethods, m) {
			t.Fatalf("missing runtime control method %q", m)
		}
	}
}
