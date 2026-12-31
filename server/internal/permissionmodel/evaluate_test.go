package permissionmodel_test

import (
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/permissionmodel"
)

func TestEvaluateDefaultDeny(t *testing.T) {
	t.Parallel()
	req := ownerRequest("read_file")
	res := evaluate(t, req, permissionmodel.DefaultPolicy(), nil)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyNilRegistry {
		t.Fatalf("nil registry = %+v, want deny_nil_registry", res)
	}
	if res.TriggerCeiling != permissionmodel.OutcomeDeny || res.EffectiveCeiling != permissionmodel.OutcomeDeny || !res.RequiresAudit {
		t.Fatalf("nil registry ceilings/audit = %+v", res)
	}

	registry := mustRegistry(t, readAction("read_file"))
	res = evaluate(t, ownerRequest("unknown_action"), permissionmodel.DefaultPolicy(), registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyUnregisteredAction {
		t.Fatalf("unregistered action = %+v, want deny_unregistered_action", res)
	}

	badTrigger := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: "unknown"},
		Action:  "read_file",
	}
	res = evaluate(t, badTrigger, permissionmodel.DefaultPolicy(), registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyInvalidTrigger {
		t.Fatalf("invalid trigger = %+v, want deny_invalid_trigger", res)
	}

	res = evaluate(t, ownerRequest("read_file"), permissionmodel.Policy{}, registry)
	if res.Outcome != permissionmodel.OutcomeDeny {
		t.Fatalf("zero policy must fail closed, got %+v", res)
	}

	res = evaluate(t, ownerRequest("read_file"), permissionmodel.DefaultPolicy(), registry)
	if res.Outcome != permissionmodel.OutcomeAllow {
		t.Fatalf("baseline owner read = %+v, want allow", res)
	}
	req = ownerRequest("read_file")
	req.InheritedCeiling = "bogus"
	res = evaluate(t, req, permissionmodel.DefaultPolicy(), registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyInheritedCeiling {
		t.Fatalf("invalid inherited ceiling = %+v, want deny_inherited_ceiling_clamped", res)
	}
}

func TestWorkspaceTrackTiersAndHighRiskToggle(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t,
		readAction("read"),
		writeAction("write"),
		permissionmodel.ActionDescriptor{
			Name:       "generic_high_risk",
			Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
			SideEffect: permissionmodel.SideEffectHighRisk,
		},
		highRiskAction("force_push", permissionmodel.HighRiskForcePush),
		highRiskAction("protected_main_merge", permissionmodel.HighRiskProtectedMainMerge),
		highRiskAction("production_deploy", permissionmodel.HighRiskProductionDeploy),
		highRiskAction("irreversible_delete", permissionmodel.HighRiskIrreversibleDelete),
	)

	type want struct {
		action  string
		tier    permissionmodel.WorkspaceTier
		confirm bool
		outcome permissionmodel.Outcome
		reason  permissionmodel.ReasonCode
	}
	cases := []want{
		{"read", permissionmodel.WorkspaceAskEveryTime, true, permissionmodel.OutcomeAllow, permissionmodel.ReasonAllowWorkspaceRead},
		{"write", permissionmodel.WorkspaceAskEveryTime, true, permissionmodel.OutcomeConfirm, permissionmodel.ReasonConfirmWorkspaceWrite},
		{"force_push", permissionmodel.WorkspaceAskEveryTime, true, permissionmodel.OutcomeConfirm, permissionmodel.ReasonConfirmHighRisk},
		{"write", permissionmodel.WorkspaceAutoEdit, true, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowWorkspaceAutoEdit},
		{"read", permissionmodel.WorkspaceAutoEdit, true, permissionmodel.OutcomeAllow, permissionmodel.ReasonAllowWorkspaceRead},
		{"generic_high_risk", permissionmodel.WorkspaceAutoEdit, true, permissionmodel.OutcomeConfirm, permissionmodel.ReasonConfirmHighRisk},
		{"write", permissionmodel.WorkspaceFullAccess, true, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowWorkspaceFullAccess},
		{"read", permissionmodel.WorkspaceFullAccess, true, permissionmodel.OutcomeAllow, permissionmodel.ReasonAllowWorkspaceRead},
		{"force_push", permissionmodel.WorkspaceFullAccess, true, permissionmodel.OutcomeConfirm, permissionmodel.ReasonConfirmHighRisk},
		{"protected_main_merge", permissionmodel.WorkspaceFullAccess, true, permissionmodel.OutcomeConfirm, permissionmodel.ReasonConfirmHighRisk},
		{"production_deploy", permissionmodel.WorkspaceFullAccess, true, permissionmodel.OutcomeConfirm, permissionmodel.ReasonConfirmHighRisk},
		{"irreversible_delete", permissionmodel.WorkspaceFullAccess, true, permissionmodel.OutcomeConfirm, permissionmodel.ReasonConfirmHighRisk},
		{"force_push", permissionmodel.WorkspaceFullAccess, false, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowWorkspaceFullAccess},
		{"protected_main_merge", permissionmodel.WorkspaceFullAccess, false, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowWorkspaceFullAccess},
		{"production_deploy", permissionmodel.WorkspaceFullAccess, false, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowWorkspaceFullAccess},
		{"irreversible_delete", permissionmodel.WorkspaceFullAccess, false, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowWorkspaceFullAccess},
		{"generic_high_risk", permissionmodel.WorkspaceFullAccess, false, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowWorkspaceFullAccess},
	}
	for _, tc := range cases {
		policy := permissionmodel.DeveloperVelocityPreset()
		policy.Workspace.Tier = tc.tier
		policy.Workspace.ConfirmHighRiskChanges = tc.confirm
		res := evaluate(t, ownerRequest(tc.action), policy, registry)
		if res.Outcome != tc.outcome || res.ReasonCode != tc.reason {
			t.Errorf("tier=%s confirm=%v action=%s: got %s/%s, want %s/%s",
				tc.tier, tc.confirm, tc.action, res.Outcome, res.ReasonCode, tc.outcome, tc.reason)
		}
		if res.StrictestTrack != permissionmodel.TrackWorkspaceDevice {
			t.Errorf("action=%s strictest track = %q", tc.action, res.StrictestTrack)
		}
	}
}

func TestPersonalDomainOutcomesAndScopeStepUp(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t,
		personalAction("spend", permissionmodel.SubMoneySpending, permissionmodel.SideEffectMoney),
		personalAction("read_health", permissionmodel.SubHealthPrivacy, permissionmodel.SideEffectRead),
		personalAction("speak", permissionmodel.SubSpeakingAsOwner, permissionmodel.SideEffectOutward),
	)
	for _, tc := range []struct {
		sub    permissionmodel.OutwardSubDomain
		action string
	}{
		{permissionmodel.OutwardMoneySpending, "spend"},
		{permissionmodel.OutwardHealthPrivacy, "read_health"},
		{permissionmodel.OutwardSpeakingAsOwner, "speak"},
	} {
		for _, tier := range []struct {
			tier    permissionmodel.PersonalTier
			outcome permissionmodel.Outcome
		}{
			{permissionmodel.PersonalDisabled, permissionmodel.OutcomeDeny},
			{permissionmodel.PersonalAskEveryTime, permissionmodel.OutcomeConfirm},
			{permissionmodel.PersonalFullDelegation, permissionmodel.OutcomeAllowAudit},
		} {
			policy := permissionmodel.DeveloperVelocityPreset()
			policy = setPersonalTier(policy, tc.sub, tier.tier)
			res := evaluate(t, ownerRequest(tc.action), policy, registry)
			if res.Outcome != tier.outcome {
				t.Errorf("%s tier %s = %s, want %s", tc.sub, tier.tier, res.Outcome, tier.outcome)
			}
			if res.StrictestTrack != permissionmodel.TrackOutwardPersonal {
				t.Errorf("%s strictest track = %q", tc.sub, res.StrictestTrack)
			}
		}
	}

	policy := permissionmodel.DeveloperVelocityPreset()
	policy = setPersonalTier(policy, permissionmodel.OutwardMoneySpending, permissionmodel.PersonalAutoWithinScope)
	policy.Personal.MoneySpending.Scope = permissionmodel.ScopeLimits{
		PerTransactionCapCents: 1000,
		DailyCapCents:          5000,
		AllowedMerchants:       []string{"shop.example", "grocer.*"},
	}
	inScope := permissionmodel.EvalRequest{
		Trigger:     permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:      "spend",
		Merchant:    "shop.example",
		AmountCents: 500, DailySpentCents: 1000,
	}
	res := evaluate(t, inScope, policy, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit || res.ReasonCode != permissionmodel.ReasonAllowScopedAuto || res.StepUpRequired {
		t.Fatalf("in-scope spend = %+v, want allow_scoped_auto", res)
	}
	for name, mutate := range map[string]func(*permissionmodel.EvalRequest){
		"per-transaction cap": func(r *permissionmodel.EvalRequest) { r.AmountCents = 1001 },
		"daily cap":           func(r *permissionmodel.EvalRequest) { r.AmountCents = 500; r.DailySpentCents = 4501 },
		"merchant":            func(r *permissionmodel.EvalRequest) { r.Merchant = "evil.example" },
		"negative amount":     func(r *permissionmodel.EvalRequest) { r.AmountCents = -1 },
		"missing identifier":  func(r *permissionmodel.EvalRequest) { r.Merchant = ""; r.Target = "" },
	} {
		req := inScope
		mutate(&req)
		res := evaluate(t, req, policy, registry)
		if res.Outcome != permissionmodel.OutcomeConfirm || res.ReasonCode != permissionmodel.ReasonConfirmScopeExceeded || !res.StepUpRequired {
			t.Errorf("%s = %+v, want confirm scope step-up", name, res)
		}
	}
	wildcard := inScope
	wildcard.Merchant = "grocer.example"
	if res := evaluate(t, wildcard, policy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("wildcard merchant = %+v, want allow_audit", res)
	}

	emptyScopePolicy := setPersonalTier(policy, permissionmodel.OutwardMoneySpending, permissionmodel.PersonalAutoWithinScope)
	emptyScopePolicy.Personal.MoneySpending.Scope = permissionmodel.ScopeLimits{}
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "spend", Merchant: "shop.example", AmountCents: 1,
	}, emptyScopePolicy, registry)
	if res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("empty scope = %+v, want confirm step-up", res)
	}

	speakPolicy := permissionmodel.DeveloperVelocityPreset()
	speakPolicy = setPersonalTier(speakPolicy, permissionmodel.OutwardSpeakingAsOwner, permissionmodel.PersonalAutoWithinScope)
	speakPolicy.Personal.SpeakingAsOwner.Scope = permissionmodel.ScopeLimits{AllowedRecipients: []string{"me@example.com"}}
	req := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "speak", Recipient: "me@example.com",
	}
	if res := evaluate(t, req, speakPolicy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("allowlisted recipient = %+v, want allow_audit", res)
	}
	req.Recipient = "other@example.com"
	if res := evaluate(t, req, speakPolicy, registry); res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("non-allowlisted recipient = %+v, want confirm step-up", res)
	}

	healthPolicy := permissionmodel.DeveloperVelocityPreset()
	healthPolicy = setPersonalTier(healthPolicy, permissionmodel.OutwardHealthPrivacy, permissionmodel.PersonalAutoWithinScope)
	healthPolicy.Personal.HealthPrivacy.Scope = permissionmodel.ScopeLimits{AllowedChannels: []string{"clinic.example"}}
	req = permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "read_health", Channel: "clinic.example",
	}
	if res := evaluate(t, req, healthPolicy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("allowlisted channel = %+v, want allow_audit", res)
	}
	req.Channel = "web.example"
	if res := evaluate(t, req, healthPolicy, registry); res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("non-allowlisted channel = %+v, want confirm step-up", res)
	}

	targetPolicy := permissionmodel.DeveloperVelocityPreset()
	targetPolicy = setPersonalTier(targetPolicy, permissionmodel.OutwardHealthPrivacy, permissionmodel.PersonalAutoWithinScope)
	targetPolicy.Personal.HealthPrivacy.Scope = permissionmodel.ScopeLimits{AllowedRecipients: []string{"clinic/*"}}
	req = permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "read_health", Target: "clinic/records",
	}
	if res := evaluate(t, req, targetPolicy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("target fallback allowlist = %+v, want allow_audit", res)
	}
	req.Target = "other/records"
	if res := evaluate(t, req, targetPolicy, registry); res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("target fallback miss = %+v, want confirm step-up", res)
	}
}

func TestCredentialTrackAndPolicyMutationProtection(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t,
		credentialAction("login", permissionmodel.SubPasswordsLogin),
		credentialAction("totp", permissionmodel.SubSecondFactor),
		credentialAction("unlock", permissionmodel.SubDevicePhysicalLock),
		policyMutationAction("edit_permissions"),
	)
	tiers := []struct {
		tier    permissionmodel.CredentialTier
		outcome permissionmodel.Outcome
	}{
		{permissionmodel.CredentialDisabled, permissionmodel.OutcomeDeny},
		{permissionmodel.CredentialOwnerIsolatedOnly, permissionmodel.OutcomeIsolate},
		{permissionmodel.CredentialFullDelegation, permissionmodel.OutcomeAllowAudit},
	}
	for _, tc := range []struct {
		sub    permissionmodel.CredentialSubDomain
		action string
	}{
		{permissionmodel.CredentialPasswordsLogin, "login"},
		{permissionmodel.CredentialSecondFactor, "totp"},
		{permissionmodel.CredentialDevicePhysicalLock, "unlock"},
	} {
		for _, tier := range tiers {
			policy := permissionmodel.DeveloperVelocityPreset()
			policy = setCredentialTier(policy, tc.sub, tier.tier)
			res := evaluate(t, ownerRequest(tc.action), policy, registry)
			if res.Outcome != tier.outcome {
				t.Errorf("%s tier %s = %s, want %s", tc.sub, tier.tier, res.Outcome, tier.outcome)
			}
		}
		policy := permissionmodel.DeveloperVelocityPreset()
		policy = setCredentialTier(policy, tc.sub, permissionmodel.CredentialManagedVaultAutoFill)
		if tc.sub == permissionmodel.CredentialPasswordsLogin {
			policy.Credentials.PasswordsLogin.AllowedVaultTargets = []string{"vault://login/*"}
		} else if tc.sub == permissionmodel.CredentialSecondFactor {
			policy.Credentials.SecondFactor.AllowedVaultTargets = []string{"vault://login/*"}
		} else {
			policy.Credentials.DevicePhysicalLock.AllowedVaultTargets = []string{"vault://login/*"}
		}
		req := ownerRequest(tc.action)
		req.Target = "vault://login/example"
		res := evaluate(t, req, policy, registry)
		if res.Outcome != permissionmodel.OutcomeAllowAudit || res.ReasonCode != permissionmodel.ReasonAllowVaultAutoFill {
			t.Errorf("%s allowlisted vault = %+v", tc.sub, res)
		}
		req.Target = "vault://other/example"
		res = evaluate(t, req, policy, registry)
		if res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired || res.ReasonCode != permissionmodel.ReasonConfirmVaultNotAllowlisted {
			t.Errorf("%s non-allowlisted vault = %+v", tc.sub, res)
		}
	}

	mutationTiers := []struct {
		tier    permissionmodel.CredentialTier
		outcome permissionmodel.Outcome
		reason  permissionmodel.ReasonCode
	}{
		{permissionmodel.CredentialDisabled, permissionmodel.OutcomeDeny, permissionmodel.ReasonDenyPolicyMutationDisabled},
		{permissionmodel.CredentialOwnerIsolatedOnly, permissionmodel.OutcomeIsolate, permissionmodel.ReasonIsolatePolicyOwnerIsolated},
		{permissionmodel.CredentialManagedVaultAutoFill, permissionmodel.OutcomeConfirm, permissionmodel.ReasonConfirmPolicyMutationEdit},
		{permissionmodel.CredentialFullDelegation, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowPolicyFullDelegationAudited},
	}
	for _, mt := range mutationTiers {
		for _, wsTier := range []permissionmodel.WorkspaceTier{
			permissionmodel.WorkspaceAskEveryTime,
			permissionmodel.WorkspaceAutoEdit,
			permissionmodel.WorkspaceFullAccess,
		} {
			for _, confirm := range []bool{true, false} {
				policy := permissionmodel.FullCustodyPreset()
				policy.Workspace.Tier = wsTier
				policy.Workspace.ConfirmHighRiskChanges = confirm
				policy = setCredentialTier(policy, permissionmodel.CredentialPolicySettingsMutation, mt.tier)
				res := evaluate(t, ownerRequest("edit_permissions"), policy, registry)
				if res.Outcome != mt.outcome || res.ReasonCode != mt.reason {
					t.Errorf("policy mutation cred=%s workspace=%s confirm=%v: got %s/%s, want %s/%s",
						mt.tier, wsTier, confirm, res.Outcome, res.ReasonCode, mt.outcome, mt.reason)
				}
				if res.Outcome == permissionmodel.OutcomeAllow {
					t.Errorf("policy mutation must never be plain allow: %+v", res)
				}
				if res.StrictestTrack != permissionmodel.TrackCredentialsSovereignty {
					t.Errorf("policy mutation strictest track = %q, want credentials", res.StrictestTrack)
				}
			}
		}
	}
}

func TestPolicyMutationAlwaysDeniedForAutomationAndExternal(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t, policyMutationAction("edit_permissions"))
	for _, policy := range []permissionmodel.Policy{
		permissionmodel.StrictControlPreset(),
		permissionmodel.DeveloperVelocityPreset(),
		permissionmodel.FullCustodyPreset(),
	} {
		for _, trigger := range []permissionmodel.TriggerContext{
			{Source: permissionmodel.TriggerAutomationRule, Origin: "webhook", RuleID: "r1"},
			{Source: permissionmodel.TriggerExternalUntrusted, Origin: "dm"},
		} {
			for _, inherited := range []permissionmodel.Outcome{"", permissionmodel.OutcomeAllow, permissionmodel.OutcomeConfirm, permissionmodel.OutcomeDeny} {
				req := permissionmodel.EvalRequest{Trigger: trigger, Action: "edit_permissions", InheritedCeiling: inherited}
				res := evaluate(t, req, policy, registry)
				if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyPolicyMutationTrigger {
					t.Errorf("policy mutation trigger=%s inherited=%q = %+v, want deny_policy_mutation_trigger", trigger.Source, inherited, res)
				}
				if res.StrictestTrack != permissionmodel.TrackCredentialsSovereignty || !res.RequiresAudit {
					t.Errorf("policy mutation trigger deny metadata = %+v", res)
				}
			}
		}
	}
}

func TestPolicyMutationRoutesThroughTrack3EvenWithoutDeclaredTrack(t *testing.T) {
	t.Parallel()
	workspaceOnly := permissionmodel.ActionDescriptor{
		Name:       "undeclared_policy_edit",
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
		SideEffect: permissionmodel.SideEffectPolicyMutation,
		TargetKind: permissionmodel.TargetKindSettings,
	}
	registry := mustRegistry(t, workspaceOnly)
	for _, tier := range []struct {
		credTier permissionmodel.CredentialTier
		outcome  permissionmodel.Outcome
	}{
		{permissionmodel.CredentialDisabled, permissionmodel.OutcomeDeny},
		{permissionmodel.CredentialOwnerIsolatedOnly, permissionmodel.OutcomeIsolate},
		{permissionmodel.CredentialManagedVaultAutoFill, permissionmodel.OutcomeConfirm},
		{permissionmodel.CredentialFullDelegation, permissionmodel.OutcomeAllowAudit},
	} {
		for _, ws := range []permissionmodel.WorkspaceTier{
			permissionmodel.WorkspaceAskEveryTime,
			permissionmodel.WorkspaceAutoEdit,
			permissionmodel.WorkspaceFullAccess,
		} {
			policy := permissionmodel.FullCustodyPreset()
			policy.Workspace.Tier = ws
			policy = setCredentialTier(policy, permissionmodel.CredentialPolicySettingsMutation, tier.credTier)
			res := evaluate(t, ownerRequest("undeclared_policy_edit"), policy, registry)
			if testRank(res.Outcome) < testRank(tier.outcome) {
				t.Errorf("undeclared policy mutation cred=%s ws=%s = %s, looser than credential verdict %s",
					tier.credTier, ws, res.Outcome, tier.outcome)
			}
			if ws == permissionmodel.WorkspaceFullAccess && res.Outcome != tier.outcome {
				t.Errorf("undeclared policy mutation cred=%s ws=full_access = %s, want %s",
					tier.credTier, res.Outcome, tier.outcome)
			}
			if res.Outcome == permissionmodel.OutcomeAllow {
				t.Errorf("undeclared policy mutation was silently allowed: %+v", res)
			}
		}
	}
	badTrigger := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "undeclared_policy_edit",
	}
	if res := evaluate(t, badTrigger, permissionmodel.FullCustodyPreset(), registry); res.Outcome != permissionmodel.OutcomeDeny {
		t.Fatalf("undeclared policy mutation external = %+v, want deny", res)
	}
}

func TestTriggerTrustAxisAndRuleMatching(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t, readAction("read"), writeAction("deploy"), writeAction("send_message"))

	policy := permissionmodel.DeveloperVelocityPreset()
	req := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule, Origin: "webhook:alerts"},
		Action:  "read",
	}
	res := evaluate(t, req, policy, registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyAutomationRuleNotMatched {
		t.Fatalf("automation rule_allowlist without rule = %+v, want deny_automation_rule_not_matched", res)
	}

	draft := permissionmodel.DeveloperVelocityPreset()
	draft.Trigger.AutomationTier = permissionmodel.AutomationDraft
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule},
		Action:  "read",
	}, draft, registry)
	if res.Outcome != permissionmodel.OutcomeAllow || !res.RequiresAudit {
		t.Fatalf("automation draft read = %+v, want allow + audit", res)
	}
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule},
		Action:  "deploy",
	}, draft, registry)
	if res.Outcome != permissionmodel.OutcomeConfirm || res.ReasonCode != permissionmodel.ReasonConfirmAutomationDraft {
		t.Fatalf("automation draft write = %+v, want confirm_automation_draft", res)
	}

	allowlist := permissionmodel.DeveloperVelocityPreset()
	allowlist.Trigger.AutomationRules = []permissionmodel.AutomationRuleSpec{{
		ID:              "rule-1",
		Source:          "webhook:alerts",
		AllowedActions:  []string{"deploy"},
		TargetAllowlist: []string{"repo/*"},
	}}
	match := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule, Origin: "webhook:alerts"},
		Action:  "deploy",
		Target:  "repo/service",
	}
	res = evaluate(t, match, allowlist, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit || res.MatchedRuleID != "rule-1" || !res.RequiresAudit {
		t.Fatalf("rule allowlist match = %+v, want allow_audit with rule-1", res)
	}
	for name, mutate := range map[string]func(*permissionmodel.EvalRequest){
		"source":       func(r *permissionmodel.EvalRequest) { r.Trigger.Origin = "webhook:other" },
		"action":       func(r *permissionmodel.EvalRequest) { r.Action = "send_message" },
		"target":       func(r *permissionmodel.EvalRequest) { r.Target = "other/service" },
		"empty target": func(r *permissionmodel.EvalRequest) { r.Target = "" },
		"rule id":      func(r *permissionmodel.EvalRequest) { r.Trigger.RuleID = "other" },
	} {
		req := match
		mutate(&req)
		res := evaluate(t, req, allowlist, registry)
		if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyAutomationRuleNotMatched {
			t.Errorf("rule mismatch %s = %+v, want deny_automation_rule_not_matched", name, res)
		}
	}
	withID := match
	withID.Trigger.RuleID = "rule-1"
	if res := evaluate(t, withID, allowlist, registry); res.Outcome != permissionmodel.OutcomeAllowAudit || res.MatchedRuleID != "rule-1" {
		t.Fatalf("explicit rule id match = %+v", res)
	}
	wildcard := permissionmodel.DeveloperVelocityPreset()
	wildcard.Trigger.AutomationRules = []permissionmodel.AutomationRuleSpec{{
		ID: "wild", Source: "*", AllowedActions: []string{"*"}, TargetAllowlist: []string{"*"},
	}}
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule, Origin: "anything"},
		Action:  "deploy", Target: "repo/x",
	}, wildcard, registry); res.Outcome != permissionmodel.OutcomeAllowAudit || res.MatchedRuleID != "wild" {
		t.Fatalf("wildcard rule = %+v", res)
	}
	emptyTargets := permissionmodel.DeveloperVelocityPreset()
	emptyTargets.Trigger.AutomationRules = []permissionmodel.AutomationRuleSpec{{
		ID: "empty", Source: "webhook:alerts", AllowedActions: []string{"deploy"},
	}}
	if res := evaluate(t, match, emptyTargets, registry); res.Outcome != permissionmodel.OutcomeDeny {
		t.Fatalf("empty target allowlist = %+v, want deny", res)
	}

	fullDelegation := permissionmodel.DeveloperVelocityPreset()
	fullDelegation.Trigger.AutomationTier = permissionmodel.AutomationFullDelegation
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule},
		Action:  "deploy",
	}, fullDelegation, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit || res.ReasonCode != permissionmodel.ReasonAllowWorkspaceFullAccess {
		t.Fatalf("automation full delegation = %+v", res)
	}
	invalidAutomation := permissionmodel.DeveloperVelocityPreset()
	invalidAutomation.Trigger.AutomationTier = ""
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule},
		Action:  "read",
	}, invalidAutomation, registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyInvalidAutomationTier {
		t.Fatalf("invalid automation tier = %+v", res)
	}

	ignore := permissionmodel.DeveloperVelocityPreset()
	ignore.Trigger.ExternalTier = permissionmodel.ExternalIgnore
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "read",
	}, ignore, registry); res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyExternalIgnored {
		t.Fatalf("external ignore = %+v", res)
	}

	readonly := permissionmodel.DeveloperVelocityPreset()
	readonly.Trigger.ExternalTier = permissionmodel.ExternalReadOnlyDraft
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "read",
	}, readonly, registry); res.Outcome != permissionmodel.OutcomeAllow || !res.RequiresAudit {
		t.Fatalf("external read_only_draft read = %+v", res)
	}
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "deploy",
	}, readonly, registry); res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyExternalReadOnlyDraft {
		t.Fatalf("external read_only_draft write = %+v", res)
	}

	allowlisted := permissionmodel.DeveloperVelocityPreset()
	allowlisted.Trigger.ExternalTier = permissionmodel.ExternalAllowlisted
	allowlisted.Trigger.ExternalAllowedActions = []string{"send_message"}
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "send_message",
	}, allowlisted, registry); res.Outcome != permissionmodel.OutcomeAllowAudit || res.ReasonCode != permissionmodel.ReasonAllowWorkspaceFullAccess {
		t.Fatalf("external allowlisted action = %+v", res)
	}
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "deploy",
	}, allowlisted, registry); res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyExternalNotAllowlisted {
		t.Fatalf("external non-allowlisted action = %+v", res)
	}

	externalFull := permissionmodel.DeveloperVelocityPreset()
	externalFull.Trigger.ExternalTier = permissionmodel.ExternalFullDelegation
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "deploy",
	}, externalFull, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("external full delegation = %+v", res)
	}
	invalidExternal := permissionmodel.DeveloperVelocityPreset()
	invalidExternal.Trigger.ExternalTier = "invalid"
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "read",
	}, invalidExternal, registry); res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyInvalidExternalTier {
		t.Fatalf("invalid external tier = %+v", res)
	}
}

func TestCompoundActionsTakeStrictestTrack(t *testing.T) {
	t.Parallel()
	loginPurchase := permissionmodel.ActionDescriptor{
		Name: "login_and_purchase",
		Tracks: []permissionmodel.CapabilityTrack{
			permissionmodel.TrackCredentialsSovereignty,
			permissionmodel.TrackOutwardPersonal,
		},
		SubDomains: []permissionmodel.SubDomain{
			permissionmodel.SubPasswordsLogin,
			permissionmodel.SubMoneySpending,
		},
		SideEffect: permissionmodel.SideEffectMoney,
		TargetKind: permissionmodel.TargetKindPayment,
	}
	workspacePersonal := permissionmodel.ActionDescriptor{
		Name:       "edit_and_speak",
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice, permissionmodel.TrackOutwardPersonal},
		SubDomains: []permissionmodel.SubDomain{permissionmodel.SubSpeakingAsOwner},
		SideEffect: permissionmodel.SideEffectOutward,
		TargetKind: permissionmodel.TargetKindMessage,
	}
	policyMutationCompound := permissionmodel.ActionDescriptor{
		Name: "edit_workspace_and_permissions",
		Tracks: []permissionmodel.CapabilityTrack{
			permissionmodel.TrackWorkspaceDevice, permissionmodel.TrackCredentialsSovereignty,
		},
		SubDomains: []permissionmodel.SubDomain{permissionmodel.SubPolicySettingsMutation},
		SideEffect: permissionmodel.SideEffectPolicyMutation,
		TargetKind: permissionmodel.TargetKindSettings,
	}
	registry := mustRegistry(t, loginPurchase, workspacePersonal, policyMutationCompound)

	dev := permissionmodel.DeveloperVelocityPreset()
	res := evaluate(t, ownerRequest("login_and_purchase"), dev, registry)
	if res.Outcome != permissionmodel.OutcomeIsolate || res.StrictestTrack != permissionmodel.TrackCredentialsSovereignty {
		t.Fatalf("login+purchase dev = %+v, want isolate from credentials", res)
	}
	disabledMoney := setPersonalTier(dev, permissionmodel.OutwardMoneySpending, permissionmodel.PersonalDisabled)
	res = evaluate(t, ownerRequest("login_and_purchase"), disabledMoney, registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.StrictestTrack != permissionmodel.TrackOutwardPersonal {
		t.Fatalf("login+purchase disabled money = %+v, want deny from outward", res)
	}
	full := permissionmodel.FullCustodyPreset()
	res = evaluate(t, ownerRequest("login_and_purchase"), full, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("login+purchase full custody = %+v, want allow_audit", res)
	}

	res = evaluate(t, ownerRequest("edit_and_speak"), dev, registry)
	if res.Outcome != permissionmodel.OutcomeConfirm || res.StrictestTrack != permissionmodel.TrackOutwardPersonal {
		t.Fatalf("workspace+speaking dev = %+v, want confirm from outward", res)
	}
	fullSpeakingDisabled := setPersonalTier(full, permissionmodel.OutwardSpeakingAsOwner, permissionmodel.PersonalDisabled)
	res = evaluate(t, ownerRequest("edit_and_speak"), fullSpeakingDisabled, registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.StrictestTrack != permissionmodel.TrackOutwardPersonal {
		t.Fatalf("workspace full access must not unlock personal = %+v, want deny", res)
	}
	fullSpeaking := permissionmodel.FullCustodyPreset()
	res = evaluate(t, ownerRequest("edit_and_speak"), fullSpeaking, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("workspace+speaking full custody = %+v, want allow_audit", res)
	}

	custodyIsolated := setCredentialTier(full, permissionmodel.CredentialPolicySettingsMutation, permissionmodel.CredentialOwnerIsolatedOnly)
	res = evaluate(t, ownerRequest("edit_workspace_and_permissions"), custodyIsolated, registry)
	if res.Outcome != permissionmodel.OutcomeIsolate || res.StrictestTrack != permissionmodel.TrackCredentialsSovereignty {
		t.Fatalf("workspace+policy mutation isolated = %+v, want isolate from credentials", res)
	}
	res = evaluate(t, ownerRequest("edit_workspace_and_permissions"), full, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit || res.StrictestTrack != permissionmodel.TrackCredentialsSovereignty {
		t.Fatalf("workspace+policy mutation full = %+v, want audited allow tracked by credentials", res)
	}
	if res.Outcome == permissionmodel.OutcomeAllow {
		t.Fatal("workspace full access silently unlocked policy mutation")
	}
}

func TestCompoundWithoutSubDomainsEvaluatesAllSubDomains(t *testing.T) {
	t.Parallel()
	outwardAll := permissionmodel.ActionDescriptor{
		Name:       "outward_generic",
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackOutwardPersonal},
		SideEffect: permissionmodel.SideEffectOutward,
		TargetKind: permissionmodel.TargetKindGeneric,
	}
	credAll := permissionmodel.ActionDescriptor{
		Name:       "credential_generic",
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackCredentialsSovereignty},
		SideEffect: permissionmodel.SideEffectCredential,
		TargetKind: permissionmodel.TargetKindCredential,
	}
	registry := mustRegistry(t, outwardAll, credAll)
	policy := permissionmodel.FullCustodyPreset()
	policy = setPersonalTier(policy, permissionmodel.OutwardHealthPrivacy, permissionmodel.PersonalAskEveryTime)
	res := evaluate(t, ownerRequest("outward_generic"), policy, registry)
	if res.Outcome != permissionmodel.OutcomeConfirm || res.StrictestTrack != permissionmodel.TrackOutwardPersonal {
		t.Fatalf("outward generic = %+v, want confirm from health", res)
	}
	policy = setPersonalTier(policy, permissionmodel.OutwardHealthPrivacy, permissionmodel.PersonalDisabled)
	if res := evaluate(t, ownerRequest("outward_generic"), policy, registry); res.Outcome != permissionmodel.OutcomeDeny {
		t.Fatalf("outward generic disabled = %+v, want deny", res)
	}

	res = evaluate(t, ownerRequest("credential_generic"), permissionmodel.FullCustodyPreset(), registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("credential generic full = %+v, want allow_audit", res)
	}
	isolated := setCredentialTier(permissionmodel.FullCustodyPreset(), permissionmodel.CredentialSecondFactor, permissionmodel.CredentialOwnerIsolatedOnly)
	res = evaluate(t, ownerRequest("credential_generic"), isolated, registry)
	if res.Outcome != permissionmodel.OutcomeIsolate || res.StrictestTrack != permissionmodel.TrackCredentialsSovereignty {
		t.Fatalf("credential generic isolated 2fa = %+v, want isolate", res)
	}
	disabled := setCredentialTier(permissionmodel.FullCustodyPreset(), permissionmodel.CredentialDevicePhysicalLock, permissionmodel.CredentialDisabled)
	if res := evaluate(t, ownerRequest("credential_generic"), disabled, registry); res.Outcome != permissionmodel.OutcomeDeny {
		t.Fatalf("credential generic disabled lock = %+v, want deny", res)
	}
}

func TestTriggerIntersectionClampsEveryTrack(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t,
		readAction("read"),
		writeAction("write"),
		personalAction("spend", permissionmodel.SubMoneySpending, permissionmodel.SideEffectMoney),
		highRiskAction("force_push", permissionmodel.HighRiskForcePush),
	)
	readonlyExternal := permissionmodel.DeveloperVelocityPreset()
	readonlyExternal.Trigger.ExternalTier = permissionmodel.ExternalReadOnlyDraft
	res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "read",
	}, readonlyExternal, registry)
	if res.Outcome != permissionmodel.OutcomeAllow {
		t.Fatalf("external read under full access = %+v, want allow", res)
	}
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "write",
	}, readonlyExternal, registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.TriggerCeiling != permissionmodel.OutcomeDeny {
		t.Fatalf("external write under full access = %+v, want deny by trigger ceiling", res)
	}
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "force_push",
	}, readonlyExternal, registry)
	if res.Outcome != permissionmodel.OutcomeDeny {
		t.Fatalf("external high risk under full access = %+v, want deny", res)
	}

	personalDisabled := setPersonalTier(permissionmodel.FullCustodyPreset(), permissionmodel.OutwardMoneySpending, permissionmodel.PersonalDisabled)
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "spend",
	}, personalDisabled, registry)
	if res.Outcome != permissionmodel.OutcomeDeny || res.StrictestTrack != permissionmodel.TrackOutwardPersonal {
		t.Fatalf("external + disabled personal = %+v, want track deny", res)
	}

	fullExternalSpend := permissionmodel.FullCustodyPreset()
	fullExternalSpend.Trigger.ExternalTier = permissionmodel.ExternalFullDelegation
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "spend",
	}, fullExternalSpend, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("external full delegation + personal full = %+v, want allow_audit", res)
	}
	automationDisabled := permissionmodel.FullCustodyPreset()
	automationDisabled.Trigger.AutomationTier = permissionmodel.AutomationFullDelegation
	automationDisabled = setPersonalTier(automationDisabled, permissionmodel.OutwardMoneySpending, permissionmodel.PersonalAskEveryTime)
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule},
		Action:  "spend",
	}, automationDisabled, registry)
	if res.Outcome != permissionmodel.OutcomeConfirm || res.StrictestTrack != permissionmodel.TrackOutwardPersonal {
		t.Fatalf("automation full + personal ask = %+v, want confirm", res)
	}
}

func TestInheritedCeilingIsMonotonic(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t, readAction("read"), writeAction("write"), highRiskAction("force_push", permissionmodel.HighRiskForcePush))
	full := permissionmodel.FullCustodyPreset()

	res := evaluate(t, ownerRequest("write"), full, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit || res.EffectiveCeiling != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("parent write = %+v, want allow_audit effective", res)
	}
	parentCeiling := res.EffectiveCeiling
	cases := []struct {
		action    string
		inherited permissionmodel.Outcome
		outcome   permissionmodel.Outcome
		reason    permissionmodel.ReasonCode
	}{
		{"write", permissionmodel.OutcomeAllow, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowWorkspaceFullAccess},
		{"write", permissionmodel.OutcomeAllowAudit, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonAllowWorkspaceFullAccess},
		{"write", permissionmodel.OutcomeConfirm, permissionmodel.OutcomeConfirm, permissionmodel.ReasonDenyInheritedCeiling},
		{"write", permissionmodel.OutcomeIsolate, permissionmodel.OutcomeIsolate, permissionmodel.ReasonDenyInheritedCeiling},
		{"write", permissionmodel.OutcomeDeny, permissionmodel.OutcomeDeny, permissionmodel.ReasonDenyInheritedCeiling},
		{"read", permissionmodel.OutcomeAllow, permissionmodel.OutcomeAllow, permissionmodel.ReasonAllowWorkspaceRead},
		{"read", permissionmodel.OutcomeAllowAudit, permissionmodel.OutcomeAllowAudit, permissionmodel.ReasonDenyInheritedCeiling},
		{"read", permissionmodel.OutcomeConfirm, permissionmodel.OutcomeConfirm, permissionmodel.ReasonDenyInheritedCeiling},
	}
	for _, tc := range cases {
		req := ownerRequest(tc.action)
		req.InheritedCeiling = tc.inherited
		got := evaluate(t, req, full, registry)
		if got.Outcome != tc.outcome || got.ReasonCode != tc.reason {
			t.Errorf("action=%s inherited=%s: got %s/%s, want %s/%s",
				tc.action, tc.inherited, got.Outcome, got.ReasonCode, tc.outcome, tc.reason)
		}
		if testRank(got.Outcome) < testRank(tc.inherited) {
			t.Errorf("inherited ceiling loosened: %s -> %s", tc.inherited, got.Outcome)
		}
		if got.EffectiveCeiling != got.Outcome {
			t.Errorf("effective ceiling %s != outcome %s", got.EffectiveCeiling, got.Outcome)
		}
	}

	// Three-hop delegation: EffectiveCeiling carried from parent to child can only tighten.
	hop1Req := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule},
		Action:  "force_push",
	}
	hop1 := evaluate(t, hop1Req, full, registry)
	if testRank(hop1.Outcome) < testRank(parentCeiling) {
		t.Fatalf("hop1 loosened parent ceiling: parent=%s hop1=%s", parentCeiling, hop1.Outcome)
	}
	hop2Req := ownerRequest("read")
	hop2Req.InheritedCeiling = hop1.EffectiveCeiling
	hop2 := evaluate(t, hop2Req, full, registry)
	if testRank(hop2.Outcome) < testRank(hop1.EffectiveCeiling) {
		t.Fatalf("hop2 loosened hop1 ceiling: hop1=%s hop2=%s", hop1.EffectiveCeiling, hop2.Outcome)
	}
	hop3Req := ownerRequest("write")
	hop3Req.InheritedCeiling = hop2.EffectiveCeiling
	hop3 := evaluate(t, hop3Req, full, registry)
	if testRank(hop3.Outcome) < testRank(hop2.EffectiveCeiling) {
		t.Fatalf("hop3 loosened hop2 ceiling: hop2=%s hop3=%s", hop2.EffectiveCeiling, hop3.Outcome)
	}
}

func TestAuditAndStepUpFlags(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t, readAction("read"), writeAction("write"), highRiskAction("force_push", permissionmodel.HighRiskForcePush))
	res := evaluate(t, ownerRequest("read"), permissionmodel.DefaultPolicy(), registry)
	if res.RequiresAudit || res.StepUpRequired {
		t.Fatalf("owner direct read allow = %+v, want no audit/step-up", res)
	}
	res = evaluate(t, ownerRequest("write"), permissionmodel.DefaultPolicy(), registry)
	if !res.RequiresAudit || res.StepUpRequired || res.Outcome != permissionmodel.OutcomeConfirm {
		t.Fatalf("owner direct write confirm = %+v, want audit true, step-up false", res)
	}
	res = evaluate(t, ownerRequest("write"), permissionmodel.DeveloperVelocityPreset(), registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit || !res.RequiresAudit || res.StepUpRequired {
		t.Fatalf("owner direct full write = %+v", res)
	}
	res = evaluate(t, ownerRequest("force_push"), permissionmodel.DeveloperVelocityPreset(), registry)
	if res.Outcome != permissionmodel.OutcomeConfirm || !res.RequiresAudit || res.StepUpRequired {
		t.Fatalf("high risk confirm = %+v want step-up false", res)
	}
	res = evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted},
		Action:  "read",
	}, permissionmodel.DeveloperVelocityPreset(), registry)
	if res.Outcome != permissionmodel.OutcomeAllow || !res.RequiresAudit {
		t.Fatalf("external read allow = %+v, want audit true", res)
	}
}

func TestTargetExtractorOverridesRequestFields(t *testing.T) {
	t.Parallel()
	extracted := permissionmodel.ActionDescriptor{
		Name:       "spend_extracted",
		Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackOutwardPersonal},
		SubDomains: []permissionmodel.SubDomain{permissionmodel.SubMoneySpending},
		SideEffect: permissionmodel.SideEffectMoney,
		TargetKind: permissionmodel.TargetKindPayment,
		TargetExtractor: func(permissionmodel.EvalRequest) permissionmodel.TargetInfo {
			return permissionmodel.TargetInfo{Target: "order-1", Merchant: "shop.example", AmountCents: 100, DailySpentCents: 0}
		},
	}
	registry := mustRegistry(t, extracted)
	policy := permissionmodel.DeveloperVelocityPreset()
	policy = setPersonalTier(policy, permissionmodel.OutwardMoneySpending, permissionmodel.PersonalAutoWithinScope)
	policy.Personal.MoneySpending.Scope = permissionmodel.ScopeLimits{
		PerTransactionCapCents: 500,
		DailyCapCents:          1000,
		AllowedMerchants:       []string{"shop.example"},
	}
	req := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "spend_extracted", Merchant: "evil.example", AmountCents: 9999,
	}
	res := evaluate(t, req, policy, registry)
	if res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("extractor result not used: %+v", res)
	}
}

func TestEvaluateIsDeterministicAndRaceFree(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t,
		readAction("read"),
		writeAction("write"),
		highRiskAction("force_push", permissionmodel.HighRiskForcePush),
		personalAction("spend", permissionmodel.SubMoneySpending, permissionmodel.SideEffectMoney),
		policyMutationAction("edit_permissions"),
	)
	policy := permissionmodel.FullCustodyPreset()
	policy.Trigger.AutomationTier = permissionmodel.AutomationRuleAllowlist
	policy.Trigger.AutomationRules = []permissionmodel.AutomationRuleSpec{{
		ID: "r1", Source: "webhook", AllowedActions: []string{"write"}, TargetAllowlist: []string{"repo/*"},
	}}
	requests := []permissionmodel.EvalRequest{
		ownerRequest("read"),
		ownerRequest("write"),
		ownerRequest("force_push"),
		ownerRequest("edit_permissions"),
		{Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule, Origin: "webhook"}, Action: "write", Target: "repo/x"},
		{Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerExternalUntrusted}, Action: "spend", Recipient: "r@example.com"},
	}
	baseline := make([]permissionmodel.EvalResult, len(requests))
	for i, req := range requests {
		baseline[i] = permissionmodel.Evaluate(req, policy, registry)
	}
	for i := 0; i < 100; i++ {
		for j, req := range requests {
			if got := permissionmodel.Evaluate(req, policy, registry); !reflect.DeepEqual(got, baseline[j]) {
				t.Fatalf("non-deterministic result at %d/%d: %+v vs %+v", i, j, got, baseline[j])
			}
		}
	}
	var wg sync.WaitGroup
	errs := make(chan permissionmodel.EvalResult, len(requests)*16)
	for worker := 0; worker < 16; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j, req := range requests {
				got := permissionmodel.Evaluate(req, policy, registry)
				if !reflect.DeepEqual(got, baseline[j]) {
					errs <- got
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for got := range errs {
		t.Fatalf("concurrent evaluation differed: %+v", got)
	}
}

func TestScopeFieldOwnershipIsSubDomainSpecific(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t,
		personalAction("spend", permissionmodel.SubMoneySpending, permissionmodel.SideEffectMoney),
		personalAction("read_health", permissionmodel.SubHealthPrivacy, permissionmodel.SideEffectRead),
		personalAction("speak", permissionmodel.SubSpeakingAsOwner, permissionmodel.SideEffectOutward),
	)
	policy := permissionmodel.DeveloperVelocityPreset()
	policy = setPersonalTier(policy, permissionmodel.OutwardMoneySpending, permissionmodel.PersonalAutoWithinScope)
	policy.Personal.MoneySpending.Scope = permissionmodel.ScopeLimits{
		PerTransactionCapCents: 1000,
		DailyCapCents:          5000,
		AllowedMerchants:       []string{"shop.example"},
	}
	moneyBase := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "spend", Merchant: "shop.example", AmountCents: 100,
	}
	if res := evaluate(t, moneyBase, policy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("money base = %+v, want allow_audit", res)
	}
	moneyIgnoredChannel := moneyBase
	moneyIgnoredChannel.Channel = "web.example"
	if res := evaluate(t, moneyIgnoredChannel, policy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("money channel must be ignored: %+v", res)
	}
	// Channel is not a money dimension: an AllowedChannels-only scope does not configure money.
	channelOnly := policy
	channelOnly.Personal.MoneySpending.Scope = permissionmodel.ScopeLimits{AllowedChannels: []string{"web.example"}}
	if res := evaluate(t, moneyBase, channelOnly, registry); res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("money channel-only scope = %+v, want confirm step-up", res)
	}
	// A non-empty applicable Recipient requires a configured non-empty matching allowlist.
	moneyRecipientMissing := moneyBase
	moneyRecipientMissing.Recipient = "me@example.com"
	if res := evaluate(t, moneyRecipientMissing, policy, registry); res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("money recipient without allowlist = %+v, want confirm step-up", res)
	}
	bothConfigured := policy
	bothConfigured.Personal.MoneySpending.Scope = permissionmodel.ScopeLimits{
		PerTransactionCapCents: 1000,
		DailyCapCents:          5000,
		AllowedMerchants:       []string{"shop.example"},
		AllowedRecipients:      []string{"me@example.com"},
	}
	if res := evaluate(t, moneyRecipientMissing, bothConfigured, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("money merchant+recipient matching = %+v, want allow_audit", res)
	}
	moneyRecipientWrong := moneyRecipientMissing
	moneyRecipientWrong.Recipient = "other@example.com"
	if res := evaluate(t, moneyRecipientWrong, bothConfigured, registry); res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("money recipient mismatch = %+v, want confirm step-up", res)
	}
	moneyRecipientAbsent := moneyBase
	if res := evaluate(t, moneyRecipientAbsent, bothConfigured, registry); res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("configured recipient absent = %+v, want confirm step-up", res)
	}

	healthPolicy := permissionmodel.DeveloperVelocityPreset()
	healthPolicy = setPersonalTier(healthPolicy, permissionmodel.OutwardHealthPrivacy, permissionmodel.PersonalAutoWithinScope)
	healthPolicy.Personal.HealthPrivacy.Scope = permissionmodel.ScopeLimits{
		AllowedChannels: []string{"clinic.example"},
	}
	healthBase := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "read_health", Channel: "clinic.example",
	}
	if res := evaluate(t, healthBase, healthPolicy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("health base = %+v, want allow_audit", res)
	}
	healthIgnoredMerchant := healthBase
	healthIgnoredMerchant.Merchant = "evil.example"
	if res := evaluate(t, healthIgnoredMerchant, healthPolicy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("health merchant must be ignored: %+v", res)
	}
	healthChannelMissing := healthBase
	healthChannelMissing.Channel = ""
	if res := evaluate(t, healthChannelMissing, healthPolicy, registry); res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("configured health channel absent = %+v, want confirm step-up", res)
	}

	speakPolicy := permissionmodel.DeveloperVelocityPreset()
	speakPolicy = setPersonalTier(speakPolicy, permissionmodel.OutwardSpeakingAsOwner, permissionmodel.PersonalAutoWithinScope)
	speakPolicy.Personal.SpeakingAsOwner.Scope = permissionmodel.ScopeLimits{
		AllowedRecipients: []string{"me@example.com"},
	}
	speakBase := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "speak", Recipient: "me@example.com",
	}
	speakIgnoredMerchant := speakBase
	speakIgnoredMerchant.Merchant = "evil.example"
	if res := evaluate(t, speakIgnoredMerchant, speakPolicy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("speaking merchant must be ignored: %+v", res)
	}
	speakChannelUnexpected := speakBase
	speakChannelUnexpected.Channel = "web.example"
	if res := evaluate(t, speakChannelUnexpected, speakPolicy, registry); res.Outcome != permissionmodel.OutcomeConfirm || !res.StepUpRequired {
		t.Fatalf("speaking channel without allowlist = %+v, want confirm step-up", res)
	}
	speakBothConfigured := speakPolicy
	speakBothConfigured.Personal.SpeakingAsOwner.Scope = permissionmodel.ScopeLimits{
		AllowedChannels:   []string{"web.example"},
		AllowedRecipients: []string{"me@example.com"},
	}
	if res := evaluate(t, speakChannelUnexpected, speakBothConfigured, registry); res.Outcome != permissionmodel.OutcomeAllowAudit {
		t.Fatalf("speaking channel+recipient matching = %+v, want allow_audit", res)
	}
}

func TestWildcardAllowlistsFailClosedOnEmptyOrWhitespaceTargets(t *testing.T) {
	t.Parallel()
	registry := mustRegistry(t,
		writeAction("deploy"),
		credentialAction("login", permissionmodel.SubPasswordsLogin),
	)
	rulePolicy := permissionmodel.DeveloperVelocityPreset()
	rulePolicy.Trigger.AutomationRules = []permissionmodel.AutomationRuleSpec{{
		ID:              "wild",
		Source:          "*",
		AllowedActions:  []string{"*"},
		TargetAllowlist: []string{"*"},
	}}
	for _, target := range []string{"", " ", "\t", "\n  "} {
		res := evaluate(t, permissionmodel.EvalRequest{
			Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule, Origin: "webhook:alerts"},
			Action:  "deploy",
			Target:  target,
		}, rulePolicy, registry)
		if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyAutomationRuleNotMatched {
			t.Fatalf("automation wildcard target %q = %+v, want deny_automation_rule_not_matched", target, res)
		}
	}
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerAutomationRule, Origin: "webhook:alerts"},
		Action:  "deploy",
		Target:  "repo/service",
	}, rulePolicy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit || res.MatchedRuleID != "wild" {
		t.Fatalf("automation wildcard non-empty target = %+v, want allow_audit", res)
	}

	vaultPolicy := permissionmodel.DeveloperVelocityPreset()
	vaultDomain := permissionmodel.CredentialDomainPolicy{
		Tier:                permissionmodel.CredentialManagedVaultAutoFill,
		AllowedVaultTargets: []string{"*"},
	}
	vaultPolicy.Credentials = permissionmodel.CredentialPolicies{
		PasswordsLogin:         vaultDomain,
		SecondFactor:           vaultDomain,
		DevicePhysicalLock:     vaultDomain,
		PolicySettingsMutation: vaultDomain,
	}
	for _, target := range []string{"", " ", "\t", "\n  "} {
		res := evaluate(t, permissionmodel.EvalRequest{
			Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
			Action:  "login",
			Target:  target,
		}, vaultPolicy, registry)
		if res.Outcome != permissionmodel.OutcomeConfirm || res.ReasonCode != permissionmodel.ReasonConfirmVaultNotAllowlisted || !res.StepUpRequired {
			t.Fatalf("vault wildcard target %q = %+v, want confirm_vault_not_allowlisted step-up", target, res)
		}
	}
	if res := evaluate(t, permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
		Action:  "login",
		Target:  "vault://login/example",
	}, vaultPolicy, registry); res.Outcome != permissionmodel.OutcomeAllowAudit || res.ReasonCode != permissionmodel.ReasonAllowVaultAutoFill {
		t.Fatalf("vault wildcard non-empty target = %+v, want allow_vault_auto_fill", res)
	}
}
