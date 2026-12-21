package handover

import (
	"context"
	"fmt"
	"os"

	"github.com/nwverse/persona/server/internal/sessionhost"
)

// VerifyFaultEnv is the explicit, drill-only switch for the rollback exercise: a Verify mismatch must drive the
// existing automatic rollback chain. It is unset in every normal run; only a controlled drill or test process sets it
// to "1".
const VerifyFaultEnv = "PERSONA_HANDOVER_INJECT_VERIFY_FAIL"

// VerifyFaultHook is the VerifyFunc a taking-over node wires into its Resume coordinator (WithVerify; the node's
// installRunnerAdoptions). When the drill variable is explicitly "1" it fails the Verify stage with a synthetic
// mismatch that wraps ErrVerify, so Coordinator.Resume runs its rollback path and the restored image takes the same
// generation back with TakeBack. The error is synthetic and carries no session or machine data.
//
// The variable is read once, when the adoption coordinator is constructed (at most once per node process start). With
// it unset the hook is nil: the coordinator behaves exactly as without the option and there is no per-handover or
// per-request overhead.
func VerifyFaultHook() VerifyFunc {
	if os.Getenv(VerifyFaultEnv) != "1" {
		return nil
	}
	return func(context.Context, sessionhost.Report) error {
		return fmt.Errorf("%w: synthetic Verify mismatch injected via %s", ErrVerify, VerifyFaultEnv)
	}
}
