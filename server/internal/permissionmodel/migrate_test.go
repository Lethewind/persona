package permissionmodel_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/permissionmodel"
)

type errorfer interface {
	Errorf(format string, args ...any)
}

func assertMigrationSafetyInvariants(t errorfer, result permissionmodel.MigrationResult) {
	p := result.Policy
	if p.Personal.MoneySpending.Tier != permissionmodel.PersonalAskEveryTime ||
		p.Personal.HealthPrivacy.Tier != permissionmodel.PersonalAskEveryTime ||
		p.Personal.SpeakingAsOwner.Tier != permissionmodel.PersonalAskEveryTime {
		t.Errorf("personal domains elevated: %+v", p.Personal)
	}
	if p.Credentials.PasswordsLogin.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		p.Credentials.SecondFactor.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		p.Credentials.DevicePhysicalLock.Tier != permissionmodel.CredentialOwnerIsolatedOnly ||
		p.Credentials.PolicySettingsMutation.Tier != permissionmodel.CredentialOwnerIsolatedOnly {
		t.Errorf("credentials elevated: %+v", p.Credentials)
	}
	if p.Trigger.ExternalTier != permissionmodel.ExternalReadOnlyDraft {
		t.Errorf("external trigger elevated: %q", p.Trigger.ExternalTier)
	}
	if p.Trigger.AutomationTier == permissionmodel.AutomationFullDelegation {
		t.Errorf("automation upgraded to full delegation")
	}
	if len(p.Trigger.AutomationRules) != 0 || len(p.Trigger.ExternalAllowedActions) != 0 {
		t.Errorf("migration must not invent allowlists: %+v", p.Trigger)
	}
	if !p.Workspace.ConfirmHighRiskChanges {
		t.Errorf("ConfirmHighRiskChanges must remain true")
	}
	if result.LegacyMixed && !result.ReconciliationRequired {
		t.Errorf("LegacyMixed requires ReconciliationRequired")
	}
}

func TestMigrateLegacyMatrix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		snapshot     permissionmodel.LegacySnapshot
		workspace    permissionmodel.WorkspaceTier
		automation   permissionmodel.AutomationTier
		mixed        bool
		reconcile    bool
		warnOrReason string
	}{
		{
			name:       "empty defaults to safe",
			snapshot:   permissionmodel.LegacySnapshot{},
			workspace:  permissionmodel.WorkspaceAskEveryTime,
			automation: permissionmodel.AutomationDraft,
		},
		{
			name:       "default guided",
			snapshot:   permissionmodel.LegacySnapshot{DefaultPermissionMode: "default", OrchestrationPolicy: "guided"},
			workspace:  permissionmodel.WorkspaceAskEveryTime,
			automation: permissionmodel.AutomationDraft,
		},
		{
			name:       "acceptEdits guided",
			snapshot:   permissionmodel.LegacySnapshot{DefaultPermissionMode: "acceptEdits", OrchestrationPolicy: "guided"},
			workspace:  permissionmodel.WorkspaceAutoEdit,
			automation: permissionmodel.AutomationDraft,
		},
		{
			name:       "auto guided",
			snapshot:   permissionmodel.LegacySnapshot{DefaultPermissionMode: "auto", OrchestrationPolicy: "guided"},
			workspace:  permissionmodel.WorkspaceAutoEdit,
			automation: permissionmodel.AutomationDraft,
		},
		{
			name:         "bypass with guided is mixed",
			snapshot:     permissionmodel.LegacySnapshot{DefaultPermissionMode: "bypassPermissions", OrchestrationPolicy: "guided"},
			workspace:    permissionmodel.WorkspaceAskEveryTime,
			automation:   permissionmodel.AutomationDraft,
			mixed:        true,
			reconcile:    true,
			warnOrReason: "mixed",
		},
		{
			name:         "bypass with empty orchestration is mixed",
			snapshot:     permissionmodel.LegacySnapshot{DefaultPermissionMode: "bypassPermissions"},
			workspace:    permissionmodel.WorkspaceAskEveryTime,
			automation:   permissionmodel.AutomationDraft,
			mixed:        true,
			reconcile:    true,
			warnOrReason: "bypassPermissions",
		},
		{
			name:         "bypass with autonomous preserves full access",
			snapshot:     permissionmodel.LegacySnapshot{DefaultPermissionMode: "bypassPermissions", OrchestrationPolicy: "autonomous"},
			workspace:    permissionmodel.WorkspaceFullAccess,
			automation:   permissionmodel.AutomationRuleAllowlist,
			reconcile:    true,
			warnOrReason: "rule_allowlist",
		},
		{
			name:         "autonomous alone becomes allowed workspace",
			snapshot:     permissionmodel.LegacySnapshot{OrchestrationPolicy: "autonomous"},
			workspace:    permissionmodel.WorkspaceFullAccess,
			automation:   permissionmodel.AutomationRuleAllowlist,
			reconcile:    true,
			warnOrReason: "rule_allowlist",
		},
		{
			name:         "permission tier bypass with guided is mixed",
			snapshot:     permissionmodel.LegacySnapshot{PermissionTier: "bypassPermissions", OrchestrationPolicy: "guided"},
			workspace:    permissionmodel.WorkspaceAskEveryTime,
			automation:   permissionmodel.AutomationDraft,
			mixed:        true,
			reconcile:    true,
			warnOrReason: "conflicts",
		},
		{
			name:       "permission tier bypass with autonomous",
			snapshot:   permissionmodel.LegacySnapshot{PermissionTier: "bypassPermissions", OrchestrationPolicy: "autonomous"},
			workspace:  permissionmodel.WorkspaceFullAccess,
			automation: permissionmodel.AutomationRuleAllowlist,
			reconcile:  true,
		},
		{
			name:         "permission tier default with autonomous conflicts",
			snapshot:     permissionmodel.LegacySnapshot{PermissionTier: "default", OrchestrationPolicy: "autonomous"},
			workspace:    permissionmodel.WorkspaceAskEveryTime,
			automation:   permissionmodel.AutomationRuleAllowlist,
			mixed:        true,
			reconcile:    true,
			warnOrReason: "stricter",
		},
		{
			name:         "permission tier differs from default mode",
			snapshot:     permissionmodel.LegacySnapshot{PermissionTier: "auto", DefaultPermissionMode: "default"},
			workspace:    permissionmodel.WorkspaceAskEveryTime,
			automation:   permissionmodel.AutomationDraft,
			mixed:        true,
			reconcile:    true,
			warnOrReason: "stricter",
		},
		{
			name:       "permission tier acceptEdits agrees with auto",
			snapshot:   permissionmodel.LegacySnapshot{PermissionTier: "acceptEdits", DefaultPermissionMode: "auto"},
			workspace:  permissionmodel.WorkspaceAutoEdit,
			automation: permissionmodel.AutomationDraft,
		},
		{
			name:         "model_led retires to guided",
			snapshot:     permissionmodel.LegacySnapshot{PermissionTier: "model_led", OrchestrationPolicy: "model_led"},
			workspace:    permissionmodel.WorkspaceAskEveryTime,
			automation:   permissionmodel.AutomationDraft,
			warnOrReason: "retired",
		},
		{
			name:         "unknown values fail closed",
			snapshot:     permissionmodel.LegacySnapshot{PermissionTier: "weird", DefaultPermissionMode: "strange", OrchestrationPolicy: "mystery"},
			workspace:    permissionmodel.WorkspaceAskEveryTime,
			automation:   permissionmodel.AutomationDraft,
			reconcile:    true,
			warnOrReason: "not a recognized",
		},
		{
			name:         "outbound confirm off keeps personal ask",
			snapshot:     permissionmodel.LegacySnapshot{OutboundUserConfirm: permissionmodel.OptionalBoolFalse},
			workspace:    permissionmodel.WorkspaceAskEveryTime,
			automation:   permissionmodel.AutomationDraft,
			reconcile:    true,
			warnOrReason: "outbound_user_confirm=false",
		},
		{
			name:       "outbound confirm on is clean",
			snapshot:   permissionmodel.LegacySnapshot{OutboundUserConfirm: permissionmodel.OptionalBoolTrue},
			workspace:  permissionmodel.WorkspaceAskEveryTime,
			automation: permissionmodel.AutomationDraft,
		},
		{
			name:         "auto reversible true requires reconciliation",
			snapshot:     permissionmodel.LegacySnapshot{AutoReversible: permissionmodel.OptionalBoolTrue},
			workspace:    permissionmodel.WorkspaceAskEveryTime,
			automation:   permissionmodel.AutomationDraft,
			reconcile:    true,
			warnOrReason: "auto_reversible=true",
		},
		{
			name:       "auto reversible false is clean",
			snapshot:   permissionmodel.LegacySnapshot{AutoReversible: permissionmodel.OptionalBoolFalse},
			workspace:  permissionmodel.WorkspaceAskEveryTime,
			automation: permissionmodel.AutomationDraft,
		},
		{
			name:         "full custody legacy flags never elevate personal or credentials",
			snapshot:     permissionmodel.LegacySnapshot{PermissionTier: "bypassPermissions", OrchestrationPolicy: "autonomous", OutboundUserConfirm: permissionmodel.OptionalBoolFalse, AutoReversible: permissionmodel.OptionalBoolTrue},
			workspace:    permissionmodel.WorkspaceFullAccess,
			automation:   permissionmodel.AutomationRuleAllowlist,
			reconcile:    true,
			warnOrReason: "owner reconciliation",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := permissionmodel.MigrateLegacy(tc.snapshot)
			assertMigrationSafetyInvariants(t, got)
			if got.Policy.Workspace.Tier != tc.workspace {
				t.Errorf("workspace = %s, want %s", got.Policy.Workspace.Tier, tc.workspace)
			}
			if got.Policy.Trigger.AutomationTier != tc.automation {
				t.Errorf("automation = %s, want %s", got.Policy.Trigger.AutomationTier, tc.automation)
			}
			if got.LegacyMixed != tc.mixed {
				t.Errorf("LegacyMixed = %v, want %v", got.LegacyMixed, tc.mixed)
			}
			if got.ReconciliationRequired != tc.reconcile {
				t.Errorf("ReconciliationRequired = %v, want %v", got.ReconciliationRequired, tc.reconcile)
			}
			if tc.warnOrReason != "" {
				joined := strings.Join(append(append([]string{}, got.Reasons...), got.Warnings...), "\n")
				if !strings.Contains(joined, tc.warnOrReason) {
					t.Errorf("reasons/warnings %q do not contain %q", joined, tc.warnOrReason)
				}
			}
			again := permissionmodel.MigrateLegacy(tc.snapshot)
			if !reflect.DeepEqual(got, again) {
				t.Errorf("MigrateLegacy is not deterministic:\n%+v\n%+v", got, again)
			}
		})
	}
}

func TestMigrateLegacyBypassGuidedNeverElevates(t *testing.T) {
	t.Parallel()
	for _, orch := range []string{"", "guided", "model_led", "model-led", "mystery"} {
		got := permissionmodel.MigrateLegacy(permissionmodel.LegacySnapshot{
			DefaultPermissionMode: "bypassPermissions",
			OrchestrationPolicy:   orch,
		})
		if got.Policy.Workspace.Tier != permissionmodel.WorkspaceAskEveryTime {
			t.Errorf("bypass + orchestration %q workspace = %s, want ask_every_time", orch, got.Policy.Workspace.Tier)
		}
		if !got.LegacyMixed || !got.ReconciliationRequired {
			t.Errorf("bypass + orchestration %q flags = mixed:%v reconcile:%v, want both true",
				orch, got.LegacyMixed, got.ReconciliationRequired)
		}
		assertMigrationSafetyInvariants(t, got)
	}
}
