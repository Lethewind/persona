package permconfirm

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/capability/capabilityadapt"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
)

// HasPlanSupervisionRole evaluates whether a caller holds a supervision role eligible to orchestrate plans.
func HasPlanSupervisionRole(
	sessionID string,
	home string,
	isGuest func() bool,
	isLeader bool,
	isMain bool,
	mainPlansWait bool,
	isBackground bool,
	workingRole func() (ok bool, isMain bool),
) bool {
	if sessionID == "" {
		return false
	}
	if home != "" && isGuest() {
		return false
	}
	if isLeader {
		return true
	}
	if isMain {
		return !mainPlansWait
	}
	if isBackground {
		return true
	}
	if home != "" {
		if ok, roleMain := workingRole(); ok {
			if roleMain {
				return !mainPlansWait
			}
			return true
		}
	}
	return false
}

// CallerCapabilityCeiling computes the effective capability ceiling and its source label.
func CallerCapabilityCeiling(
	sessionID string,
	resolvedOK bool,
	resolvedCap, resolvedMode string,
	readonlyErr bool,
	readonlyTask bool,
	sourceProofValid bool,
	sourceProofClass string,
	trusted bool,
	sessPermMode string,
) (string, string) {
	if sessionID == "" {
		return "full", "assistant_default"
	}
	if resolvedOK {
		if level := capabilityadapt.ResolvedLevel(resolvedCap, resolvedMode).Level; level != "" {
			return level, "custody"
		}
	}
	if readonlyErr {
		return "readonly", "unverified"
	}
	if readonlyTask {
		return "readonly", "task_plan"
	}
	if sourceProofValid {
		switch sourceProofClass {
		case "bypass":
			return "full", "source_permission"
		case "prompting":
			return "workspace", "source_permission"
		}
	}
	return dispatchcap.TrustedSessionCeiling(trusted, sessPermMode)
}

// PlanCapabilityCovers reports whether ceiling covers every non-skipped task in [0, count).
func PlanCapabilityCovers(ceiling, count int, taskInfo func(i int) (skipped, readonly bool, perm, cap string, callerBypass bool)) bool {
	for i := range count {
		skipped, readonly, perm, capName, callerBypass := taskInfo(i)
		if skipped {
			continue
		}
		if dispatchcap.PlanCeilingRank(dispatchcap.RequiredTaskCeiling(readonly, perm, capName, callerBypass)) > ceiling {
			return false
		}
	}
	return true
}

// PlanFleetAutonomyAllowed reports whether a fleet plan may run autonomously.
func PlanFleetAutonomyAllowed(
	count int,
	space string,
	trustedCaller bool,
	capabilityCovers bool,
	taskCheck func(i int) (skipped bool, confirmedMachine bool, cwd, runDir, home, real string),
) bool {
	if count == 0 || strings.TrimSpace(space) != "" || !trustedCaller || !capabilityCovers {
		return false
	}
	for i := range count {
		skipped, confirmed, cwd, runDir, home, realPath := taskCheck(i)
		if skipped {
			continue
		}
		if !confirmed || !cardpolicy.ValidFleetTaskDir(cwd, home, realPath) || !cardpolicy.ValidFleetTaskDir(runDir, home, realPath) {
			return false
		}
	}
	return true
}
