// Package deploymentwake holds the pure routing and validation rules for
// deployment-failure wakes that have no responsible to-do. The root assistant
// package keeps the durable relay, locks and prompt rendering; this package
// owns only the decisions that would otherwise add files and lines to the
// root package's shrinking ratchet.
//
//persona:layer library
package deploymentwake

import (
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TargetMain is the only non-default wake target.
const TargetMain = assistantwire.DeploymentFailureTargetMain

// FromMain is the fixed server-side relay attribution for a whole-batch wake.
// It is never taken from the script payload.
const FromMain = "deployment_batch"

// FromTitleMain labels the relay message in the main chat.
const FromTitleMain = "Deployment batch"

const (
	maxBatchLen       = 200
	maxStageLen       = 200
	maxLogLen         = 2000
	maxFingerprintLen = 256
	maxSummaryLen     = 4000
	maxPRs            = 50
	maxPRLen          = 500
)

// ValidTarget reports whether target is the default task route or the main route.
func ValidTarget(target string) bool { return target == "" || target == TargetMain }

// Check validates the target and the wire bounds shared by both routes.
func Check(f assistantwire.DeploymentFailure) error {
	if !ValidTarget(f.Target) {
		return errors.New("invalid deployment failure target")
	}
	return Validate(f)
}

// Validate enforces the wire bounds shared by the task and main routes.
func Validate(f assistantwire.DeploymentFailure) error {
	if f.Batch == "" || f.Stage == "" || f.Log == "" || f.Fingerprint == "" || f.Summary == "" ||
		len(f.Batch) > maxBatchLen || len(f.Stage) > maxStageLen || len(f.Log) > maxLogLen ||
		len(f.Fingerprint) > maxFingerprintLen || len(f.Summary) > maxSummaryLen || len(f.PRs) > maxPRs {
		return errors.New("invalid deployment failure report")
	}
	for _, pr := range f.PRs {
		if len(pr) > maxPRLen {
			return errors.New("deployment PR reference is too long")
		}
	}
	return nil
}

// ResolveMain applies the machine gate: the recipient is always the
// server-configured main conversation, and only the machine that routes it
// may address it. sameMachine is supplied by the root Service.
func ResolveMain(main, routeMachine, machine string, sameMachine func(a, b string) bool) (string, bool) {
	if main == "" || sameMachine == nil || !sameMachine(machine, routeMachine) {
		return "", false
	}
	return main, true
}

// IdentityParts returns the dedup identity namespace for a route so equal
// fingerprints on the task and main routes never collide.
func IdentityParts(machine, route, fingerprint string) []string {
	return []string{machine, route, fingerprint}
}
