package bus

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestApplyLimitsObserveDefaultAndEnforceEnv(t *testing.T) {
	t.Setenv(rpc.EnvLimitsMode, "")
	p := rpc.New("h", nil)
	ApplyLimits(p, MaxMessage, "mgr-1", nil)
	if p.ReadLimit != MaxMessage || p.WriteLimit != MaxMessage || p.Limits.FrameBytes != MaxMessage {
		t.Fatalf("frame limits=%d/%d/%d, want %d", p.ReadLimit, p.WriteLimit, p.Limits.FrameBytes, MaxMessage)
	}
	if p.Limits.Mode != rpc.LimitsObserve {
		t.Fatalf("default mode=%v, want observe", p.Limits.Mode)
	}
	if p.Limits.ConcurrentRequests != DefaultConcurrentRequests || p.Limits.PendingCalls != DefaultPendingCalls || p.Limits.ControlReserve != DefaultControlReserve {
		t.Fatalf("unexpected budgets: %+v", p.Limits)
	}
	for _, m := range []string{MethodPing, assistantwire.MethodHello, assistantwire.MethodHealthDeep, assistantwire.MethodDebugGoroutineDump} {
		if !slices.Contains(p.Limits.ControlMethods, m) {
			t.Fatalf("missing control method %q in %v", m, p.Limits.ControlMethods)
		}
	}
	t.Setenv(rpc.EnvLimitsMode, "enforce")
	ApplyLimits(p, MaxMessage, "mgr-1", nil)
	if p.Limits.Mode != rpc.LimitsEnforce {
		t.Fatalf("enforce env mode=%v, want enforce", p.Limits.Mode)
	}
}
