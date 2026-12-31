package permissionmodel_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/permissionmodel"
)

func TestPresetProfilesMatchRFC51621(t *testing.T) {
	t.Parallel()
	strict := permissionmodel.StrictControlPreset()
	if strict.Workspace.Tier != permissionmodel.WorkspaceAskEveryTime || !strict.Workspace.ConfirmHighRiskChanges {
		t.Fatalf("strict workspace = %+v, want ask_every_time with high-risk confirmation on", strict.Workspace)
	}
	if strict.Personal.MoneySpending.Tier != permissionmodel.PersonalAskEveryTime ||
		strict.Personal.HealthPrivacy.Tier != permissionmodel.PersonalAskEveryTime ||
		strict.Personal.SpeakingAsOwner.Tier != permissionmodel.PersonalAskEveryTime {
		t.Fatalf("strict personal = %+v, want ask_every_time for every sub-domain", strict.Personal)
	}
	if strict.Credentials.PasswordsLogin.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		strict.Credentials.SecondFactor.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		strict.Credentials.DevicePhysicalLock.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		strict.Credentials.PolicySettingsMutation.Tier != permissionmodel.CredentialOwnerIsolatedOnly {
		t.Fatalf("strict credentials = %+v, want owner_isolated_only", strict.Credentials)
	}
	if strict.Trigger.AutomationTier != permissionmodel.AutomationDraft || strict.Trigger.ExternalTier != permissionmodel.ExternalIgnore {
		t.Fatalf("strict trigger = %+v, want draft + ignore", strict.Trigger)
	}

	velocity := permissionmodel.DeveloperVelocityPreset()
	if velocity.Workspace.Tier != permissionmodel.WorkspaceFullAccess || !velocity.Workspace.ConfirmHighRiskChanges {
		t.Fatalf("developer velocity workspace = %+v, want full_access with high-risk confirmation on", velocity.Workspace)
	}
	if velocity.Personal.MoneySpending.Tier != permissionmodel.PersonalAskEveryTime ||
		velocity.Personal.HealthPrivacy.Tier != permissionmodel.PersonalAskEveryTime ||
		velocity.Personal.SpeakingAsOwner.Tier != permissionmodel.PersonalAskEveryTime {
		t.Fatalf("developer velocity personal = %+v, want ask_every_time", velocity.Personal)
	}
	if velocity.Credentials.PasswordsLogin.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		velocity.Credentials.PolicySettingsMutation.Tier != permissionmodel.CredentialOwnerIsolatedOnly {
		t.Fatalf("developer velocity credentials = %+v, want owner_isolated_only", velocity.Credentials)
	}
	if velocity.Trigger.AutomationTier != permissionmodel.AutomationRuleAllowlist ||
		velocity.Trigger.ExternalTier != permissionmodel.ExternalReadOnlyDraft {
		t.Fatalf("developer velocity trigger = %+v, want rule_allowlist + read_only_draft", velocity.Trigger)
	}
	if !reflect.DeepEqual(velocity, permissionmodel.RecommendedPreset()) {
		t.Fatalf("recommended preset must equal developer velocity")
	}

	custody := permissionmodel.FullCustodyPreset()
	if custody.Workspace.Tier != permissionmodel.WorkspaceFullAccess || custody.Workspace.ConfirmHighRiskChanges {
		t.Fatalf("full custody workspace = %+v, want full_access with high-risk confirmation off", custody.Workspace)
	}
	if custody.Personal.MoneySpending.Tier != permissionmodel.PersonalFullDelegation ||
		custody.Personal.HealthPrivacy.Tier != permissionmodel.PersonalFullDelegation ||
		custody.Personal.SpeakingAsOwner.Tier != permissionmodel.PersonalFullDelegation {
		t.Fatalf("full custody personal = %+v, want full_delegation", custody.Personal)
	}
	if custody.Credentials.PasswordsLogin.Tier != permissionmodel.CredentialFullDelegation ||
		custody.Credentials.SecondFactor.Tier != permissionmodel.CredentialFullDelegation ||
		custody.Credentials.DevicePhysicalLock.Tier != permissionmodel.CredentialFullDelegation ||
		custody.Credentials.PolicySettingsMutation.Tier != permissionmodel.CredentialFullDelegation {
		t.Fatalf("full custody credentials = %+v, want full_delegation", custody.Credentials)
	}
	if custody.Trigger.AutomationTier != permissionmodel.AutomationFullDelegation ||
		custody.Trigger.ExternalTier != permissionmodel.ExternalFullDelegation {
		t.Fatalf("full custody trigger = %+v, want full_delegation both", custody.Trigger)
	}
}

func TestDefaultPolicyIsZeroSetupSafe(t *testing.T) {
	t.Parallel()
	p := permissionmodel.DefaultPolicy()
	if p.Workspace.Tier != permissionmodel.WorkspaceAskEveryTime || !p.Workspace.ConfirmHighRiskChanges {
		t.Fatalf("default workspace = %+v", p.Workspace)
	}
	if p.Personal.MoneySpending.Tier != permissionmodel.PersonalAskEveryTime ||
		p.Personal.HealthPrivacy.Tier != permissionmodel.PersonalAskEveryTime ||
		p.Personal.SpeakingAsOwner.Tier != permissionmodel.PersonalAskEveryTime {
		t.Fatalf("default personal = %+v", p.Personal)
	}
	if p.Credentials.PasswordsLogin.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		p.Credentials.SecondFactor.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		p.Credentials.DevicePhysicalLock.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		p.Credentials.PolicySettingsMutation.Tier != permissionmodel.CredentialOwnerIsolatedOnly {
		t.Fatalf("default credentials = %+v", p.Credentials)
	}
	if p.Trigger.AutomationTier != permissionmodel.AutomationRuleAllowlist ||
		p.Trigger.ExternalTier != permissionmodel.ExternalReadOnlyDraft {
		t.Fatalf("default trigger = %+v", p.Trigger)
	}
	if p.Trigger.AutomationTier == permissionmodel.AutomationFullDelegation {
		t.Fatal("default automation must never be full delegation")
	}
}

func TestPresetLookupAndCopiesAreIndependent(t *testing.T) {
	t.Parallel()
	names := permissionmodel.PresetNames()
	if len(names) != 3 {
		t.Fatalf("PresetNames = %v, want 3", names)
	}
	for _, name := range names {
		policy, ok := permissionmodel.Preset(name)
		if !ok {
			t.Fatalf("Preset(%q) not found", name)
		}
		if policy.Workspace.Tier == "" {
			t.Fatalf("Preset(%q) returned empty workspace tier", name)
		}
	}
	if _, ok := permissionmodel.Preset("unknown"); ok {
		t.Fatal("unknown preset must not resolve")
	}
	first := permissionmodel.DeveloperVelocityPreset()
	first.Workspace.Tier = permissionmodel.WorkspaceAskEveryTime
	second := permissionmodel.DeveloperVelocityPreset()
	if second.Workspace.Tier != permissionmodel.WorkspaceFullAccess {
		t.Fatal("mutating one preset value must not change the next")
	}
}
