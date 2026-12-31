package permissionmodel

import (
	"fmt"
	"strings"
)

// MigrateLegacy maps a legacy split permission snapshot into the canonical 3+1 policy with zero
// silent privilege escalation. Regardless of the snapshot, personal domains stay ask_every_time,
// credentials stay owner_isolated_only, external triggers stay read_only_draft and the high-risk
// confirmation stays true. Conflicting legacy facts set LegacyMixed and ReconciliationRequired
// and clamp the workspace to the stricter reading instead of silently elevating.
func MigrateLegacy(s LegacySnapshot) MigrationResult {
	policy := DefaultPolicy()
	policy.Trigger.AutomationTier = AutomationDraft
	policy.Trigger.ExternalTier = ExternalReadOnlyDraft
	policy.Trigger.AutomationRules = nil
	policy.Trigger.ExternalAllowedActions = nil
	policy.Workspace.Tier = WorkspaceAskEveryTime
	policy.Workspace.ConfirmHighRiskChanges = true
	policy.Personal = PersonalPolicies{
		MoneySpending:   PersonalDomainPolicy{Tier: PersonalAskEveryTime},
		HealthPrivacy:   PersonalDomainPolicy{Tier: PersonalAskEveryTime},
		SpeakingAsOwner: PersonalDomainPolicy{Tier: PersonalAskEveryTime},
	}
	policy.Credentials = CredentialPolicies{
		PasswordsLogin:         CredentialDomainPolicy{Tier: CredentialOwnerIsolatedOnly},
		SecondFactor:           CredentialDomainPolicy{Tier: CredentialOwnerIsolatedOnly},
		DevicePhysicalLock:     CredentialDomainPolicy{Tier: CredentialOwnerIsolatedOnly},
		PolicySettingsMutation: CredentialDomainPolicy{Tier: CredentialOwnerIsolatedOnly},
	}

	var reasons, warnings []string
	legacyMixed := false
	reconciliationRequired := false

	tierRaw := strings.TrimSpace(s.PermissionTier)
	modeRaw := strings.TrimSpace(s.DefaultPermissionMode)
	orchRaw := strings.TrimSpace(s.OrchestrationPolicy)

	tierPresent := tierRaw != ""
	modePresent := modeRaw != ""
	orchPresent := orchRaw != ""

	tierVal, tierKnown := mapLegacyWorkspaceValue(tierRaw)
	modeVal, modeKnown := mapLegacyWorkspaceValue(modeRaw)
	autonomous, orchKnown := mapLegacyOrchestration(orchRaw)

	if tierPresent && !tierKnown {
		warnings = append(warnings, fmt.Sprintf(
			"permission_tier %q is not a recognized legacy value; treated as ask_every_time", tierRaw))
		reconciliationRequired = true
	}
	if modePresent && !modeKnown {
		warnings = append(warnings, fmt.Sprintf(
			"default_permission_mode %q is not a recognized legacy value; treated as ask_every_time", modeRaw))
		reconciliationRequired = true
	}
	if orchPresent && !orchKnown {
		warnings = append(warnings, fmt.Sprintf(
			"orchestration_policy %q is not a recognized legacy value; treated as guided", orchRaw))
		reconciliationRequired = true
	}
	if orchPresent && strings.EqualFold(orchRaw, "model_led") {
		warnings = append(warnings, "orchestration_policy model_led is retired; treated as guided")
	}

	workspace := WorkspaceAskEveryTime
	switch {
	case tierPresent:
		workspace = tierVal
		if !tierKnown {
			workspace = WorkspaceAskEveryTime
		}
		if modePresent && modeVal != workspace {
			legacyMixed = true
			chosen := stricterWorkspace(workspace, modeVal)
			warnings = append(warnings, fmt.Sprintf(
				"permission_tier maps to %s but default_permission_mode maps to %s; chose the stricter %s",
				workspace, modeVal, chosen))
			reasons = append(reasons, "legacy workspace fields disagree; the stricter reading wins")
			workspace = chosen
		}
		if workspace == WorkspaceFullAccess && !autonomous {
			legacyMixed = true
			reasons = append(reasons, "full access claimed without autonomous orchestration; workspace clamped to ask_every_time")
			warnings = append(warnings, "legacy full access conflicts with non-autonomous orchestration and is not migrated")
			workspace = WorkspaceAskEveryTime
		}
		if workspace != WorkspaceFullAccess && autonomous {
			legacyMixed = true
			reasons = append(reasons, "autonomous orchestration conflicts with a lower workspace tier; the stricter tier wins")
			warnings = append(warnings, fmt.Sprintf(
				"orchestration_policy is autonomous but the workspace tier is %s; kept %s", workspace, workspace))
		}
	case modePresent:
		workspace = modeVal
		if !modeKnown {
			workspace = WorkspaceAskEveryTime
		}
		if workspace == WorkspaceFullAccess && !autonomous {
			legacyMixed = true
			reasons = append(reasons, "default_permission_mode bypassPermissions conflicts with non-autonomous orchestration; workspace clamped to ask_every_time")
			warnings = append(warnings, "bypassPermissions without autonomous orchestration is a legacy mixed state and is not migrated as full access")
			workspace = WorkspaceAskEveryTime
		}
		if workspace != WorkspaceFullAccess && autonomous {
			legacyMixed = true
			reasons = append(reasons, "orchestration_policy autonomous conflicts with default_permission_mode; the stricter tier wins")
			workspace = stricterWorkspace(workspace, WorkspaceFullAccess)
		}
	default:
		if autonomous {
			workspace = WorkspaceFullAccess
		} else {
			workspace = WorkspaceAskEveryTime
		}
	}
	policy.Workspace.Tier = workspace

	automation := AutomationDraft
	if autonomous {
		automation = AutomationRuleAllowlist
		reconciliationRequired = true
		reasons = append(reasons, "autonomous orchestration maps to automation rule_allowlist, never full_delegation")
		warnings = append(warnings, "legacy autonomous orchestration is not silently promoted to full delegation; define explicit automation rules")
	}
	policy.Trigger.AutomationTier = automation

	if workspace == WorkspaceFullAccess {
		reconciliationRequired = true
		reasons = append(reasons, "workspace full_access preserved only from consistent legacy full-access state with high-risk confirmation kept on")
	}

	switch s.OutboundUserConfirm {
	case OptionalBoolFalse:
		reconciliationRequired = true
		reasons = append(reasons, "outbound_user_confirm=false does not elevate speaking_as_owner; it stays ask_every_time")
		warnings = append(warnings, "legacy outbound_user_confirm=false requires owner reconciliation; speaking_as_owner remains ask_every_time")
	case "", OptionalBoolUnset, OptionalBoolTrue:
	default:
		reconciliationRequired = true
		warnings = append(warnings, fmt.Sprintf("legacy outbound_user_confirm %q is not a recognized state; treated as unset", s.OutboundUserConfirm))
	}
	switch s.AutoReversible {
	case OptionalBoolTrue:
		reconciliationRequired = true
		reasons = append(reasons, "auto_reversible=true does not elevate credentials or policy settings; credentials stay owner_isolated_only")
		warnings = append(warnings, "legacy auto_reversible=true requires owner reconciliation; policy mutations remain protected")
	case "", OptionalBoolUnset, OptionalBoolFalse:
	default:
		reconciliationRequired = true
		warnings = append(warnings, fmt.Sprintf("legacy auto_reversible %q is not a recognized state; treated as unset", s.AutoReversible))
	}
	if legacyMixed {
		reconciliationRequired = true
	}

	reasons = append(reasons,
		fmt.Sprintf("workspace tier %s mapped from legacy settings", workspace),
		fmt.Sprintf("automation tier %s mapped from orchestration_policy", automation),
		"personal domains stay ask_every_time",
		"credentials stay owner_isolated_only",
		"external triggers stay read_only_draft",
		"confirm_high_risk_changes stays true",
	)

	return MigrationResult{
		Policy:                 policy,
		LegacyMixed:            legacyMixed,
		ReconciliationRequired: reconciliationRequired,
		Reasons:                reasons,
		Warnings:               warnings,
	}
}

func mapLegacyWorkspaceValue(raw string) (WorkspaceTier, bool) {
	if strings.TrimSpace(raw) == "" {
		return WorkspaceAskEveryTime, true
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "acceptedits", "auto":
		return WorkspaceAutoEdit, true
	case "bypasspermissions", "bypass", "danger", "full", "autonomous":
		return WorkspaceFullAccess, true
	case "default", "plan", "guided", "model_led":
		return WorkspaceAskEveryTime, true
	default:
		return WorkspaceAskEveryTime, false
	}
}

func mapLegacyOrchestration(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return false, true
	case "autonomous":
		return true, true
	case "guided", "model_led":
		return false, true
	default:
		return false, false
	}
}

func stricterWorkspace(a, b WorkspaceTier) WorkspaceTier {
	if workspaceRank(a) <= workspaceRank(b) {
		return a
	}
	return b
}

func workspaceRank(t WorkspaceTier) int {
	switch t {
	case WorkspaceAutoEdit:
		return 1
	case WorkspaceFullAccess:
		return 2
	default:
		return 0
	}
}
