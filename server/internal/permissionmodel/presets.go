package permissionmodel

import "github.com/nwverse/persona/server/internal/permissionmodel/modelwire"

// Preset profile names.
const (
	PresetStrictControl     PresetName = modelwire.PresetStrictControl
	PresetDeveloperVelocity PresetName = modelwire.PresetDeveloperVelocity
	PresetFullCustody       PresetName = modelwire.PresetFullCustody
)

// PresetNames returns the three preset profile names in canonical order.
func PresetNames() []PresetName {
	return []PresetName{PresetStrictControl, PresetDeveloperVelocity, PresetFullCustody}
}

// Preset returns the policy for name, or false when name is unknown.
func Preset(name PresetName) (Policy, bool) {
	switch name {
	case PresetStrictControl:
		return StrictControlPreset(), true
	case PresetDeveloperVelocity:
		return DeveloperVelocityPreset(), true
	case PresetFullCustody:
		return FullCustodyPreset(), true
	default:
		return Policy{}, false
	}
}

// RecommendedPreset returns the recommended default preset profile (Developer velocity).
func RecommendedPreset() Policy {
	return DeveloperVelocityPreset()
}

// DefaultPolicy returns the safe zero-setup policy: every workspace action asks, high-risk changes
// confirm, personal domains ask every time, credentials stay owner-isolated, automation rules use
// the rule allowlist (with no rules, denying automation) and external triggers are read-only drafts.
func DefaultPolicy() Policy {
	return Policy{
		Trigger: TriggerPolicy{
			AutomationTier: AutomationRuleAllowlist,
			ExternalTier:   ExternalReadOnlyDraft,
		},
		Workspace: WorkspacePolicy{
			Tier:                   WorkspaceAskEveryTime,
			ConfirmHighRiskChanges: true,
		},
		Personal: PersonalPolicies{
			MoneySpending:   PersonalDomainPolicy{Tier: PersonalAskEveryTime},
			HealthPrivacy:   PersonalDomainPolicy{Tier: PersonalAskEveryTime},
			SpeakingAsOwner: PersonalDomainPolicy{Tier: PersonalAskEveryTime},
		},
		Credentials: CredentialPolicies{
			PasswordsLogin:         CredentialDomainPolicy{Tier: CredentialOwnerIsolatedOnly},
			SecondFactor:           CredentialDomainPolicy{Tier: CredentialOwnerIsolatedOnly},
			DevicePhysicalLock:     CredentialDomainPolicy{Tier: CredentialOwnerIsolatedOnly},
			PolicySettingsMutation: CredentialDomainPolicy{Tier: CredentialOwnerIsolatedOnly},
		},
	}
}

// StrictControlPreset matches RFC 51621's Strict control profile: workspace Ask every time with
// the high-risk confirmation on; personal domains Ask every time; credentials Owner-isolated only;
// external triggers Ignore; automation rules Draft.
func StrictControlPreset() Policy {
	p := DefaultPolicy()
	p.Trigger.AutomationTier = AutomationDraft
	p.Trigger.ExternalTier = ExternalIgnore
	return p
}

// DeveloperVelocityPreset matches RFC 51621's Developer velocity (recommended) profile: workspace
// Full access with the high-risk confirmation on; personal domains Ask every time; credentials
// Owner-isolated only; external triggers Read-only and draft; automation rules Rule allowlist.
func DeveloperVelocityPreset() Policy {
	p := DefaultPolicy()
	p.Trigger.AutomationTier = AutomationRuleAllowlist
	p.Trigger.ExternalTier = ExternalReadOnlyDraft
	p.Workspace = WorkspacePolicy{
		Tier:                   WorkspaceFullAccess,
		ConfirmHighRiskChanges: true,
	}
	return p
}

// FullCustodyPreset matches RFC 51621's Full custody profile: workspace Full access with the
// high-risk confirmation off; personal domains Full delegation; credentials Full delegation;
// external triggers and automation rules Full delegation.
func FullCustodyPreset() Policy {
	p := DefaultPolicy()
	p.Trigger.AutomationTier = AutomationFullDelegation
	p.Trigger.ExternalTier = ExternalFullDelegation
	p.Workspace = WorkspacePolicy{
		Tier:                   WorkspaceFullAccess,
		ConfirmHighRiskChanges: false,
	}
	p.Personal = PersonalPolicies{
		MoneySpending:   PersonalDomainPolicy{Tier: PersonalFullDelegation},
		HealthPrivacy:   PersonalDomainPolicy{Tier: PersonalFullDelegation},
		SpeakingAsOwner: PersonalDomainPolicy{Tier: PersonalFullDelegation},
	}
	p.Credentials = CredentialPolicies{
		PasswordsLogin:         CredentialDomainPolicy{Tier: CredentialFullDelegation},
		SecondFactor:           CredentialDomainPolicy{Tier: CredentialFullDelegation},
		DevicePhysicalLock:     CredentialDomainPolicy{Tier: CredentialFullDelegation},
		PolicySettingsMutation: CredentialDomainPolicy{Tier: CredentialFullDelegation},
	}
	return p
}
