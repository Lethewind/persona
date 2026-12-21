package host

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDefaultRPCLimits(t *testing.T) {
	t.Setenv(rpc.EnvLimitsMode, "")
	lim := DefaultRPCLimits("demo", nil)
	if lim.FrameBytes != 32<<20 || lim.ConcurrentRequests != 32 || lim.PendingCalls != 64 || lim.ControlReserve != 8 || lim.Mode != rpc.LimitsObserve {
		t.Fatalf("unexpected default extension limits: %+v", lim)
	}
	for _, m := range []string{extension.MPing, extension.MDrain, extension.MInitialize, extension.MManifest} {
		if !slices.Contains(lim.ControlMethods, m) {
			t.Fatalf("missing control method %q", m)
		}
	}
	t.Setenv(rpc.EnvLimitsMode, "enforce")
	if got := DefaultRPCLimits("demo", nil).Mode; got != rpc.LimitsEnforce {
		t.Fatalf("enforce mode=%v, want enforce", got)
	}
}
