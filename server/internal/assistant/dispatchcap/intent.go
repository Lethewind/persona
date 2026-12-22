package dispatchcap

import "strings"

// PlanCapability names the explicit "plan" capability request. It is not a fourth privilege level: it means a
// workspace ceiling with a mandatory initial plan phase, so ExitPlanMode may be submitted and approval continues at
// workspace authority. The canonical level persisted on the launch is therefore "workspace" and the initial legacy
// permission mode is "plan".
const PlanCapability = "plan"

// IsPlanCapability reports whether raw names the explicit plan capability (case-insensitive, surrounding space
// ignored). It does not treat a legacy permission mode as a capability request.
func IsPlanCapability(raw string) bool {
	return strings.EqualFold(strings.TrimSpace(raw), PlanCapability)
}

// ReadonlyIntent is the single interpretation of a task/start's three spellings. readonly and capability=readonly are
// always restrictive. A bare permission mode "plan" remains the legacy read-only intent, but capability=plan is the
// distinct workspace-plus-plan posture and must never be folded into readonly. An explicit workspace/full capability
// with plan mode likewise keeps its requested ceiling.
func ReadonlyIntent(readonly bool, permission, capability string) bool {
	if readonly || strings.EqualFold(strings.TrimSpace(capability), "readonly") {
		return true
	}
	return strings.TrimSpace(permission) == "plan" && !IsPlanCapability(capability) && !NamedWriteCapability(capability)
}

// NamedWriteCapability reports whether capability explicitly names a ceiling above readonly.
func NamedWriteCapability(capability string) bool {
	switch strings.ToLower(strings.TrimSpace(capability)) {
	case "workspace", "full", PlanCapability:
		return true
	}
	return false
}

// PlanLaunchCapability pairs the initial plan mode with its approved ceiling.
// Other modes already identify their authority. Copying a stale capability
// for those modes could override a one-time permission choice.
func PlanLaunchCapability(readonly bool, permission, capability string) string {
	if permission != "plan" {
		return ""
	}
	if ReadonlyIntent(readonly, permission, capability) {
		return "readonly"
	}
	if IsPlanCapability(capability) {
		return "workspace"
	}
	return strings.ToLower(strings.TrimSpace(capability))
}

// CeilingRank orders the three canonical levels. It returns -1 for an unknown level; callers fail closed rather than
// treating an unreadable record as full.
func CeilingRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "readonly":
		return 0
	case "workspace":
		return 1
	case "full":
		return 2
	default:
		return -1
	}
}

// Covers reports whether ceiling permits requested. Plan asks for a workspace ceiling. Unknown values do not cover.
func Covers(ceiling, requested string) bool {
	c, r := CeilingRank(ceiling), CeilingRank(requested)
	if IsPlanCapability(requested) {
		r = CeilingRank("workspace")
	}
	return c >= 0 && r >= 0 && r <= c
}

// PlanRuntimeSupported reports whether a runtime is proven to provide the mandatory initial plan phase and submit
// ExitPlanMode. Unknown runtimes fail closed, as do the prompt-only/no-mode work agents, so capability=plan can never
// silently become an ordinary writable start.
func PlanRuntimeSupported(runtime string) bool {
	return profile(strings.ToLower(strings.TrimSpace(runtime))).planPhase
}

// WorkspacePlanThen clamps the mode a plan-phase session continues in after approval to a workspace-level
// permission mode. bypassPermissions/full, plan itself and unknown values fall back to default rather than
// escalating a capability=plan launch beyond its workspace ceiling.
func WorkspacePlanThen(then string) string {
	switch strings.TrimSpace(then) {
	case "default", "acceptEdits", "auto":
		return strings.TrimSpace(then)
	default:
		return "default"
	}
}

// TrustedSessionCeiling resolves a trusted owner-side Assistant conversation's current permission mode. Plan stays
// readonly for legacy callers; an unset mode on a trusted conversation keeps the manager-internal full default.
// Untrusted work agents never inherit authority from a cached session row and fail closed.
func TrustedSessionCeiling(trusted bool, mode string) (level, source string) {
	if !trusted {
		return "readonly", "unverified"
	}
	switch strings.TrimSpace(mode) {
	case "":
		return "full", "assistant_default"
	case "bypassPermissions":
		return "full", "session_mode"
	case "default", "acceptEdits", "auto":
		return "workspace", "session_mode"
	case "plan":
		return "readonly", "session_mode"
	default:
		return "readonly", "unverified"
	}
}

// PlanCeilingRank maps the canonical levels to task-plan coverage numbers (readonly 0, workspace 1, full 2).
func PlanCeilingRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "full":
		return 2
	case "workspace":
		return 1
	default:
		return 0
	}
}

// PlanThenAfterApproval selects the concrete node mode a plan start continues in. Workspace capability=plan is
// clamped by WorkspacePlanThen; a legacy readonly plan whose configured follow-up is "plan" leaves the value unset.
func PlanThenAfterApproval(capability, then string) string {
	if IsPlanCapability(capability) || strings.TrimSpace(capability) == "workspace" {
		return WorkspacePlanThen(then)
	}
	if strings.TrimSpace(then) == "plan" {
		if strings.TrimSpace(capability) == "full" {
			return "default"
		}
		return ""
	}
	return strings.TrimSpace(then)
}

// RequiredTaskCeiling is the authority a planned task needs. callerBypassPermission records the legacy exception in
// which a readonly task explicitly names bypassPermissions; ordinary writable work needs workspace and a bypass task
// needs full.
func RequiredTaskCeiling(readonly bool, permission, capability string, callerBypassPermission bool) string {
	if ReadonlyIntent(readonly, permission, capability) && !callerBypassPermission {
		return "readonly"
	}
	if strings.TrimSpace(permission) == "bypassPermissions" {
		return "full"
	}
	return "workspace"
}

// PermissionModeRank orders the explicit permission modes for A2A escalation checks. Unknown modes fail closed.
func PermissionModeRank(mode string) (int, bool) {
	switch mode {
	case "plan":
		return 0, true
	case "default":
		return 1, true
	case "acceptEdits":
		return 2, true
	case "auto":
		return 3, true
	case "bypassPermissions":
		return 4, true
	default:
		return -1, false
	}
}

// ModeRequiredCeiling is the authority needed to launch a resolved permission mode above plan.
func ModeRequiredCeiling(mode string) string {
	if mode == "bypassPermissions" {
		return "full"
	}
	return "workspace"
}

// DisplayCapability renders the capability a receipt should name. A workspace launch that starts in plan mode is the
// explicit plan posture to the caller, even though its canonical authority remains workspace. A readonly launch keeps
// "readonly" (and usually also reports permission_mode=plan).
func DisplayCapability(capability, deliveredMode string) string {
	if IsPlanCapability(capability) {
		return PlanCapability
	}
	if strings.TrimSpace(capability) == "workspace" && strings.TrimSpace(deliveredMode) == "plan" {
		return PlanCapability
	}
	return strings.TrimSpace(capability)
}
