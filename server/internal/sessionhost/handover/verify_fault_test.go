package handover_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// Without the explicit drill variable the injection hook is nil: the adoption coordinator runs the normal Verify
// path with no added behavior and no per-call cost.
func TestHandoverVerifyFaultHookDisabledByDefault(t *testing.T) {
	t.Setenv(handover.VerifyFaultEnv, "")
	if h := handover.VerifyFaultHook(); h != nil {
		t.Fatalf("hook with unset/empty %s = %v, want nil", handover.VerifyFaultEnv, h)
	}
}

// With the drill variable explicitly set, the hook fails Verify with a synthetic mismatch that wraps
// handover.ErrVerify, so the coordinator's existing rollback chain classifies and handles it. The failure is
// synthetic and independent of the report contents.
func TestHandoverVerifyFaultHookInjectsSyntheticMismatch(t *testing.T) {
	t.Setenv(handover.VerifyFaultEnv, "1")
	hook := handover.VerifyFaultHook()
	if hook == nil {
		t.Fatal("the injection hook is nil with the drill variable set")
	}
	err := hook(context.Background(), sessionhost.Report{Generation: 7, Before: 3, Reattached: 3})
	if err == nil {
		t.Fatal("the injected Verify hook must fail")
	}
	if !errors.Is(err, handover.ErrVerify) {
		t.Fatalf("injected error %v does not wrap handover.ErrVerify", err)
	}
	if !strings.Contains(err.Error(), handover.VerifyFaultEnv) {
		t.Fatalf("injected error %q does not name the injection switch", err.Error())
	}
	if err := hook(context.Background(), sessionhost.Report{}); err == nil {
		t.Fatal("the injected hook must fail for every report, including an empty one")
	}
}
