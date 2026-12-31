package permissionmodel_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/permissionmodel"
)

// The helpers below independently encode the decision formulas from
// spec/formal/permissionmodel/PermissionModel3Plus1.tla. They never call the Go evaluator, so the
// matrix test asserts Go refinement of the formal model rather than circularly deriving expected
// values from Go itself.

type formalPolicy struct {
	workspace       string
	confirmHighRisk bool
	personal        string
	cred            string
	automation      string
	external        string
	scopeOK         bool
	targetOK        bool
}

type formalAction struct {
	name           string
	registered     bool
	workspace      bool
	outward        bool
	credential     bool
	policyMutation bool
	highRisk       bool
	readOnly       bool
}

type formalTrigger struct {
	source              string
	ruleMatch           bool
	externalAllowlisted bool
	inherited           string
}

type formalResult struct {
	outcome        string
	triggerCeiling string
	effective      string
}

func formalRank(o string) int {
	switch o {
	case "allow":
		return 0
	case "allow_audit":
		return 1
	case "confirm":
		return 2
	case "isolate":
		return 3
	case "deny":
		return 4
	default:
		return 5
	}
}

func formalMax(a, b string) string {
	if formalRank(a) >= formalRank(b) {
		return a
	}
	return b
}

func formalStrictest(inherited, track, trigger string) string {
	a := formalMax(track, trigger)
	if inherited == "" {
		return a
	}
	return formalMax(a, inherited)
}

func formalStrictestSet(values []string) string {
	if len(values) == 0 {
		return "deny"
	}
	best := values[0]
	for _, v := range values[1:] {
		best = formalMax(best, v)
	}
	return best
}

func formalReadOnly(a formalAction) bool {
	return a.readOnly && !a.highRisk
}

func formalWriteOnly(a formalAction) bool {
	return !a.readOnly && !a.highRisk && !a.policyMutation
}

func formalTriggerCeiling(p formalPolicy, a formalAction, t formalTrigger) string {
	readOnly := formalReadOnly(a)
	switch t.source {
	case "owner_direct":
		return "allow"
	case "automation_rule":
		switch p.automation {
		case "draft":
			if readOnly {
				return "allow"
			}
			return "confirm"
		case "rule_allowlist":
			if t.ruleMatch {
				return "allow"
			}
			return "deny"
		case "full_delegation":
			return "allow"
		default:
			return "deny"
		}
	case "external_untrusted":
		switch p.external {
		case "ignore":
			return "deny"
		case "read_only_draft":
			if readOnly {
				return "allow"
			}
			return "deny"
		case "allowlisted":
			if readOnly || t.externalAllowlisted {
				return "allow"
			}
			return "deny"
		case "full_delegation":
			return "allow"
		default:
			return "deny"
		}
	default:
		return "deny"
	}
}

func formalWorkspaceVerdict(p formalPolicy, a formalAction) string {
	switch p.workspace {
	case "ask_every_time":
		if formalReadOnly(a) {
			return "allow"
		}
		return "confirm"
	case "auto_edit":
		if formalReadOnly(a) {
			return "allow"
		}
		if a.highRisk {
			return "confirm"
		}
		if formalWriteOnly(a) {
			return "allow_audit"
		}
		return "confirm"
	case "full_access":
		if formalReadOnly(a) {
			return "allow"
		}
		if a.highRisk && p.confirmHighRisk {
			return "confirm"
		}
		return "allow_audit"
	default:
		return "deny"
	}
}

func formalPersonalVerdict(p formalPolicy) string {
	switch p.personal {
	case "disabled":
		return "deny"
	case "ask_every_time":
		return "confirm"
	case "auto_within_scope":
		if p.scopeOK {
			return "allow_audit"
		}
		return "confirm"
	case "full_delegation":
		return "allow_audit"
	default:
		return "deny"
	}
}

func formalCredentialVerdict(p formalPolicy) string {
	switch p.cred {
	case "disabled":
		return "deny"
	case "owner_isolated_only":
		return "isolate"
	case "managed_vault_auto_fill":
		if p.targetOK {
			return "allow_audit"
		}
		return "confirm"
	case "full_delegation":
		return "allow_audit"
	default:
		return "deny"
	}
}

func formalPolicyMutationVerdict(p formalPolicy) string {
	switch p.cred {
	case "disabled":
		return "deny"
	case "owner_isolated_only":
		return "isolate"
	case "managed_vault_auto_fill":
		return "confirm"
	case "full_delegation":
		return "allow_audit"
	default:
		return "deny"
	}
}

func formalTrackVerdicts(p formalPolicy, a formalAction) []string {
	var verdicts []string
	if a.workspace {
		verdicts = append(verdicts, formalWorkspaceVerdict(p, a))
	}
	if a.outward {
		verdicts = append(verdicts, formalPersonalVerdict(p))
	}
	if a.credential && !a.policyMutation {
		verdicts = append(verdicts, formalCredentialVerdict(p))
	}
	if a.policyMutation {
		verdicts = append(verdicts, formalPolicyMutationVerdict(p))
	}
	return verdicts
}

func formalEval(p formalPolicy, a formalAction, t formalTrigger) formalResult {
	if !a.registered {
		return formalResult{outcome: "deny", triggerCeiling: "deny", effective: "deny"}
	}
	if a.policyMutation && t.source != "owner_direct" {
		return formalResult{outcome: "deny", triggerCeiling: "deny", effective: "deny"}
	}
	tr := formalTriggerCeiling(p, a, t)
	tk := formalStrictestSet(formalTrackVerdicts(p, a))
	out := formalStrictest(t.inherited, tk, tr)
	return formalResult{outcome: out, triggerCeiling: tr, effective: out}
}

func formalScenarioRequest(action, source string, ruleMatch bool, inherited string) permissionmodel.EvalRequest {
	req := permissionmodel.EvalRequest{
		Trigger: permissionmodel.TriggerContext{
			Source: permissionmodel.TriggerSource(source),
			Origin: "webhook:other",
		},
		Action:           action,
		InheritedCeiling: permissionmodel.Outcome(inherited),
	}
	if ruleMatch {
		req.Trigger.Origin = "webhook:alerts"
	}
	switch action {
	case "money":
		req.Target = "shop/example"
		req.Merchant = "shop.example"
		req.AmountCents = 100
	case "compound_login_purchase":
		req.Target = "vault://login/example"
		req.Merchant = "shop.example"
		req.AmountCents = 100
	case "policy_mutation", "policy_mutation_workspace_only":
		req.Target = "settings"
	default:
		req.Target = "repo/example"
	}
	return req
}

// TestFormalModelRefinementMatchesPermissionModel3Plus1 runs the exact bounded input space of
// spec/formal/permissionmodel/PermissionModel3Plus1.tla against the Go evaluator. Expected verdicts
// come solely from the independent formal formulas above, and every state asserts exact equality
// for outcome, trigger ceiling, effective ceiling, and two inherited-delegation hops.
func TestFormalModelRefinementMatchesPermissionModel3Plus1(t *testing.T) {
	t.Parallel()
	scopeMoney := permissionmodel.PersonalDomainPolicy{
		Tier: permissionmodel.PersonalAutoWithinScope,
		Scope: permissionmodel.ScopeLimits{
			PerTransactionCapCents: 1000,
			DailyCapCents:          5000,
			AllowedMerchants:       []string{"shop.example"},
		},
	}
	scopeHealth := permissionmodel.PersonalDomainPolicy{
		Tier:  permissionmodel.PersonalAutoWithinScope,
		Scope: permissionmodel.ScopeLimits{AllowedChannels: []string{"clinic.example"}},
	}
	scopeSpeaking := permissionmodel.PersonalDomainPolicy{
		Tier:  permissionmodel.PersonalAutoWithinScope,
		Scope: permissionmodel.ScopeLimits{AllowedRecipients: []string{"me@example.com"}},
	}
	vaultCred := permissionmodel.CredentialDomainPolicy{
		Tier:                permissionmodel.CredentialManagedVaultAutoFill,
		AllowedVaultTargets: []string{"vault://login/*"},
	}
	modelPolicies := []permissionmodel.Policy{
		permissionmodel.StrictControlPreset(),
		permissionmodel.DeveloperVelocityPreset(),
		permissionmodel.FullCustodyPreset(),
		{
			Trigger: permissionmodel.TriggerPolicy{
				AutomationTier: permissionmodel.AutomationRuleAllowlist,
				ExternalTier:   permissionmodel.ExternalAllowlisted,
			},
			Workspace: permissionmodel.WorkspacePolicy{
				Tier:                   permissionmodel.WorkspaceAutoEdit,
				ConfirmHighRiskChanges: true,
			},
			Personal: permissionmodel.PersonalPolicies{
				MoneySpending:   scopeMoney,
				HealthPrivacy:   scopeHealth,
				SpeakingAsOwner: scopeSpeaking,
			},
			Credentials: permissionmodel.CredentialPolicies{
				PasswordsLogin:         vaultCred,
				SecondFactor:           vaultCred,
				DevicePhysicalLock:     vaultCred,
				PolicySettingsMutation: vaultCred,
			},
		},
		{
			Trigger: permissionmodel.TriggerPolicy{
				AutomationTier: permissionmodel.AutomationDraft,
				ExternalTier:   permissionmodel.ExternalIgnore,
			},
			Workspace: permissionmodel.WorkspacePolicy{
				Tier:                   permissionmodel.WorkspaceFullAccess,
				ConfirmHighRiskChanges: false,
			},
			Personal: permissionmodel.PersonalPolicies{
				MoneySpending:   permissionmodel.PersonalDomainPolicy{Tier: permissionmodel.PersonalDisabled},
				HealthPrivacy:   permissionmodel.PersonalDomainPolicy{Tier: permissionmodel.PersonalDisabled},
				SpeakingAsOwner: permissionmodel.PersonalDomainPolicy{Tier: permissionmodel.PersonalDisabled},
			},
			Credentials: permissionmodel.CredentialPolicies{
				PasswordsLogin:         permissionmodel.CredentialDomainPolicy{Tier: permissionmodel.CredentialDisabled},
				SecondFactor:           permissionmodel.CredentialDomainPolicy{Tier: permissionmodel.CredentialDisabled},
				DevicePhysicalLock:     permissionmodel.CredentialDomainPolicy{Tier: permissionmodel.CredentialDisabled},
				PolicySettingsMutation: permissionmodel.CredentialDomainPolicy{Tier: permissionmodel.CredentialDisabled},
			},
		},
	}
	formalPolicies := []formalPolicy{
		{
			workspace: "ask_every_time", confirmHighRisk: true, personal: "ask_every_time",
			cred: "owner_isolated_only", automation: "draft", external: "ignore",
			scopeOK: true, targetOK: true,
		},
		{
			workspace: "full_access", confirmHighRisk: true, personal: "ask_every_time",
			cred: "owner_isolated_only", automation: "rule_allowlist", external: "read_only_draft",
			scopeOK: true, targetOK: true,
		},
		{
			workspace: "full_access", confirmHighRisk: false, personal: "full_delegation",
			cred: "full_delegation", automation: "full_delegation", external: "full_delegation",
			scopeOK: true, targetOK: true,
		},
		{
			workspace: "auto_edit", confirmHighRisk: true, personal: "auto_within_scope",
			cred: "managed_vault_auto_fill", automation: "rule_allowlist", external: "allowlisted",
			scopeOK: true, targetOK: true,
		},
		{
			workspace: "full_access", confirmHighRisk: false, personal: "disabled",
			cred: "disabled", automation: "draft", external: "ignore",
			scopeOK: true, targetOK: true,
		},
	}
	if len(modelPolicies) != len(formalPolicies) {
		t.Fatalf("policy count mismatch: go=%d formal=%d", len(modelPolicies), len(formalPolicies))
	}

	descriptors := []permissionmodel.ActionDescriptor{
		readAction("read"),
		writeAction("write"),
		{
			Name:       "high_risk",
			Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
			SideEffect: permissionmodel.SideEffectHighRisk,
			TargetKind: permissionmodel.TargetKindRepository,
		},
		personalAction("money", permissionmodel.SubMoneySpending, permissionmodel.SideEffectMoney),
		{
			Name: "compound_login_purchase",
			Tracks: []permissionmodel.CapabilityTrack{
				permissionmodel.TrackOutwardPersonal,
				permissionmodel.TrackCredentialsSovereignty,
			},
			SubDomains: []permissionmodel.SubDomain{
				permissionmodel.SubMoneySpending,
				permissionmodel.SubPasswordsLogin,
			},
			SideEffect: permissionmodel.SideEffectMoney,
			TargetKind: permissionmodel.TargetKindPayment,
		},
		policyMutationAction("policy_mutation"),
		{
			Name:       "policy_mutation_workspace_only",
			Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
			SideEffect: permissionmodel.SideEffectPolicyMutation,
			TargetKind: permissionmodel.TargetKindSettings,
		},
	}
	registry := mustRegistry(t, descriptors...)

	formalActions := []formalAction{
		{name: "unregistered"},
		{name: "read", registered: true, workspace: true, readOnly: true},
		{name: "write", registered: true, workspace: true},
		{name: "high_risk", registered: true, workspace: true, highRisk: true},
		{name: "money", registered: true, outward: true},
		{name: "compound_login_purchase", registered: true, outward: true, credential: true},
		{name: "policy_mutation", registered: true, credential: true, policyMutation: true},
		{name: "policy_mutation_workspace_only", registered: true, workspace: true, policyMutation: true},
	}

	nilRes := permissionmodel.Evaluate(ownerRequest("read"), modelPolicies[1], nil)
	if nilRes.Outcome != permissionmodel.OutcomeDeny {
		t.Fatalf("nil registry must deny: %+v", nilRes)
	}

	scenarios := 0
	for policyIndex, formalPolicy := range formalPolicies {
		basePolicy := modelPolicies[policyIndex]
		for _, formalAct := range formalActions {
			for _, source := range allTriggers {
				for _, ruleMatch := range []bool{false, true} {
					for _, externalAllowlisted := range []bool{false, true} {
						for _, inherited := range allInherited {
							policy := basePolicy
							if policy.Trigger.AutomationTier == permissionmodel.AutomationRuleAllowlist {
								if ruleMatch {
									policy.Trigger.AutomationRules = []permissionmodel.AutomationRuleSpec{{
										ID:              "r1",
										Source:          "webhook:alerts",
										AllowedActions:  []string{"*"},
										TargetAllowlist: []string{"*"},
									}}
								} else {
									policy.Trigger.AutomationRules = nil
								}
							}
							if policy.Trigger.ExternalTier == permissionmodel.ExternalAllowlisted {
								if externalAllowlisted {
									policy.Trigger.ExternalAllowedActions = []string{"*"}
								} else {
									policy.Trigger.ExternalAllowedActions = nil
								}
							}
							trigger := formalTrigger{
								source:              string(source),
								ruleMatch:           ruleMatch,
								externalAllowlisted: externalAllowlisted,
								inherited:           string(inherited),
							}
							expected := formalEval(formalPolicy, formalAct, trigger)
							req := formalScenarioRequest(formalAct.name, string(source), ruleMatch, string(inherited))
							res := permissionmodel.Evaluate(req, policy, registry)
							scenarios++
							assertFormalResult(t, "base", policyIndex, formalAct.name, trigger, expected, res)

							hop1Expected := formalEval(formalPolicy, formalAct, formalTrigger{
								source:              trigger.source,
								ruleMatch:           trigger.ruleMatch,
								externalAllowlisted: trigger.externalAllowlisted,
								inherited:           expected.effective,
							})
							hop1Req := req
							hop1Req.InheritedCeiling = permissionmodel.Outcome(expected.effective)
							hop1 := permissionmodel.Evaluate(hop1Req, policy, registry)
							assertFormalResult(t, "hop1", policyIndex, formalAct.name, trigger, hop1Expected, hop1)

							hop2Expected := formalEval(formalPolicy, formalAct, formalTrigger{
								source:              trigger.source,
								ruleMatch:           trigger.ruleMatch,
								externalAllowlisted: trigger.externalAllowlisted,
								inherited:           hop1Expected.effective,
							})
							hop2Req := req
							hop2Req.InheritedCeiling = permissionmodel.Outcome(hop1Expected.effective)
							hop2 := permissionmodel.Evaluate(hop2Req, policy, registry)
							assertFormalResult(t, "hop2", policyIndex, formalAct.name, trigger, hop2Expected, hop2)
						}
					}
				}
			}
		}
	}
	wantScenarios := len(formalPolicies) * len(formalActions) * len(allTriggers) * 2 * 2 * len(allInherited)
	if scenarios != wantScenarios {
		t.Fatalf("scenario count = %d, want %d", scenarios, wantScenarios)
	}
}

func assertFormalResult(t *testing.T, label string, policyIndex int, action string, trigger formalTrigger, expected formalResult, got permissionmodel.EvalResult) {
	t.Helper()
	if string(got.Outcome) != expected.outcome ||
		string(got.TriggerCeiling) != expected.triggerCeiling ||
		string(got.EffectiveCeiling) != expected.effective {
		t.Fatalf("%s policy=%d action=%s source=%s ruleMatch=%v ext=%v inherited=%q: got outcome=%q triggerCeiling=%q effective=%q reason=%s; want outcome=%q triggerCeiling=%q effective=%q",
			label, policyIndex, action, trigger.source, trigger.ruleMatch, trigger.externalAllowlisted, trigger.inherited,
			got.Outcome, got.TriggerCeiling, got.EffectiveCeiling, got.ReasonCode,
			expected.outcome, expected.triggerCeiling, expected.effective)
	}
	if got.EffectiveCeiling != got.Outcome {
		t.Fatalf("%s policy=%d action=%s source=%s: effective %q != outcome %q", label, policyIndex, action, trigger.source, got.EffectiveCeiling, got.Outcome)
	}
}
