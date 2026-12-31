package permissionmodel_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/permissionmodel"
)

func testRank(o permissionmodel.Outcome) int {
	switch o {
	case permissionmodel.OutcomeAllow:
		return 0
	case permissionmodel.OutcomeAllowAudit:
		return 1
	case permissionmodel.OutcomeConfirm:
		return 2
	case permissionmodel.OutcomeIsolate:
		return 3
	case permissionmodel.OutcomeDeny:
		return 4
	default:
		return 5
	}
}

type failer interface {
	Fatalf(format string, args ...any)
}

func mustRegistry(t failer, descriptors ...permissionmodel.ActionDescriptor) *permissionmodel.CapabilityRegistry {
	registry, err := permissionmodel.NewCapabilityRegistry(descriptors...)
	if err != nil {
		t.Fatalf("NewCapabilityRegistry: %v", err)
	}
	return registry
}

func readAction(name string) permissionmodel.ActionDescriptor {
	return permissionmodel.ActionDescriptor{
		Name:       name,
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
		SideEffect: permissionmodel.SideEffectRead,
		TargetKind: permissionmodel.TargetKindRepository,
	}
}

func writeAction(name string) permissionmodel.ActionDescriptor {
	return permissionmodel.ActionDescriptor{
		Name:       name,
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
		SideEffect: permissionmodel.SideEffectWrite,
		TargetKind: permissionmodel.TargetKindWorkspacePath,
	}
}

func highRiskAction(name string, kind permissionmodel.HighRiskKind) permissionmodel.ActionDescriptor {
	return permissionmodel.ActionDescriptor{
		Name:         name,
		Tracks:       []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
		SideEffect:   permissionmodel.SideEffectHighRisk,
		HighRiskKind: kind,
		TargetKind:   permissionmodel.TargetKindRepository,
	}
}

func personalAction(name string, sub permissionmodel.SubDomain, sideEffect permissionmodel.SideEffectClass) permissionmodel.ActionDescriptor {
	return permissionmodel.ActionDescriptor{
		Name:       name,
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackOutwardPersonal},
		SubDomains: []permissionmodel.SubDomain{sub},
		SideEffect: sideEffect,
		TargetKind: permissionmodel.TargetKindGeneric,
	}
}

func credentialAction(name string, sub permissionmodel.SubDomain) permissionmodel.ActionDescriptor {
	return permissionmodel.ActionDescriptor{
		Name:       name,
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackCredentialsSovereignty},
		SubDomains: []permissionmodel.SubDomain{sub},
		SideEffect: permissionmodel.SideEffectCredential,
		TargetKind: permissionmodel.TargetKindCredential,
	}
}

func policyMutationAction(name string) permissionmodel.ActionDescriptor {
	return permissionmodel.ActionDescriptor{
		Name:       name,
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackCredentialsSovereignty},
		SubDomains: []permissionmodel.SubDomain{permissionmodel.SubPolicySettingsMutation},
		SideEffect: permissionmodel.SideEffectPolicyMutation,
		TargetKind: permissionmodel.TargetKindSettings,
	}
}

func ownerRequest(action string) permissionmodel.EvalRequest {
	return permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  action,
		Target:  "repo/example",
	}
}

func evaluate(t *testing.T, req permissionmodel.EvalRequest, policy permissionmodel.Policy, registry *permissionmodel.CapabilityRegistry) permissionmodel.EvalResult {
	t.Helper()
	return permissionmodel.Evaluate(req, policy, registry)
}

func setPersonalTier(policy permissionmodel.Policy, sub permissionmodel.OutwardSubDomain, tier permissionmodel.PersonalTier) permissionmodel.Policy {
	d := permissionmodel.PersonalDomainPolicy{Tier: tier}
	switch sub {
	case permissionmodel.OutwardMoneySpending:
		d.Scope = policy.Personal.MoneySpending.Scope
		policy.Personal.MoneySpending = d
	case permissionmodel.OutwardHealthPrivacy:
		d.Scope = policy.Personal.HealthPrivacy.Scope
		policy.Personal.HealthPrivacy = d
	case permissionmodel.OutwardSpeakingAsOwner:
		d.Scope = policy.Personal.SpeakingAsOwner.Scope
		policy.Personal.SpeakingAsOwner = d
	}
	return policy
}

func setCredentialTier(policy permissionmodel.Policy, sub permissionmodel.CredentialSubDomain, tier permissionmodel.CredentialTier) permissionmodel.Policy {
	d := permissionmodel.CredentialDomainPolicy{Tier: tier}
	switch sub {
	case permissionmodel.CredentialPasswordsLogin:
		d.AllowedVaultTargets = policy.Credentials.PasswordsLogin.AllowedVaultTargets
		policy.Credentials.PasswordsLogin = d
	case permissionmodel.CredentialSecondFactor:
		d.AllowedVaultTargets = policy.Credentials.SecondFactor.AllowedVaultTargets
		policy.Credentials.SecondFactor = d
	case permissionmodel.CredentialDevicePhysicalLock:
		d.AllowedVaultTargets = policy.Credentials.DevicePhysicalLock.AllowedVaultTargets
		policy.Credentials.DevicePhysicalLock = d
	case permissionmodel.CredentialPolicySettingsMutation:
		d.AllowedVaultTargets = policy.Credentials.PolicySettingsMutation.AllowedVaultTargets
		policy.Credentials.PolicySettingsMutation = d
	}
	return policy
}
