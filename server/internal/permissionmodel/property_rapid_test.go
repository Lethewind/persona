package permissionmodel_test

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/permissionmodel"
)

var (
	allTriggers = []permissionmodel.TriggerSource{
		permissionmodel.TriggerOwnerDirect,
		permissionmodel.TriggerAutomationRule,
		permissionmodel.TriggerExternalUntrusted,
	}
	allWorkspaceTiers = []permissionmodel.WorkspaceTier{
		permissionmodel.WorkspaceAskEveryTime,
		permissionmodel.WorkspaceAutoEdit,
		permissionmodel.WorkspaceFullAccess,
	}
	allPersonalTiers = []permissionmodel.PersonalTier{
		permissionmodel.PersonalDisabled,
		permissionmodel.PersonalAskEveryTime,
		permissionmodel.PersonalAutoWithinScope,
		permissionmodel.PersonalFullDelegation,
	}
	allCredentialTiers = []permissionmodel.CredentialTier{
		permissionmodel.CredentialDisabled,
		permissionmodel.CredentialOwnerIsolatedOnly,
		permissionmodel.CredentialManagedVaultAutoFill,
		permissionmodel.CredentialFullDelegation,
	}
	allAutomationTiers = []permissionmodel.AutomationTier{
		permissionmodel.AutomationDraft,
		permissionmodel.AutomationRuleAllowlist,
		permissionmodel.AutomationFullDelegation,
	}
	allExternalTiers = []permissionmodel.ExternalTriggerTier{
		permissionmodel.ExternalIgnore,
		permissionmodel.ExternalReadOnlyDraft,
		permissionmodel.ExternalAllowlisted,
		permissionmodel.ExternalFullDelegation,
	}
	allSideEffects = []permissionmodel.SideEffectClass{
		permissionmodel.SideEffectRead,
		permissionmodel.SideEffectWrite,
		permissionmodel.SideEffectHighRisk,
		permissionmodel.SideEffectMoney,
		permissionmodel.SideEffectOutward,
		permissionmodel.SideEffectCredential,
		permissionmodel.SideEffectPolicyMutation,
	}
	allHighRisks = []permissionmodel.HighRiskKind{
		permissionmodel.HighRiskNone,
		permissionmodel.HighRiskForcePush,
		permissionmodel.HighRiskProtectedMainMerge,
		permissionmodel.HighRiskProductionDeploy,
		permissionmodel.HighRiskIrreversibleDelete,
	}
	allTargetKinds = []permissionmodel.TargetKind{
		permissionmodel.TargetKindNone,
		permissionmodel.TargetKindWorkspacePath,
		permissionmodel.TargetKindRepository,
		permissionmodel.TargetKindMessage,
		permissionmodel.TargetKindPayment,
		permissionmodel.TargetKindCredential,
		permissionmodel.TargetKindSettings,
		permissionmodel.TargetKindGeneric,
	}
	allInherited = []permissionmodel.Outcome{
		"",
		permissionmodel.OutcomeAllow,
		permissionmodel.OutcomeAllowAudit,
		permissionmodel.OutcomeConfirm,
		permissionmodel.OutcomeIsolate,
		permissionmodel.OutcomeDeny,
	}
)

func genStringList(t *rapid.T, label string, options []string) []string {
	return rapid.SliceOfNDistinct(rapid.SampledFrom(options), 0, len(options), func(s string) string { return s }).Draw(t, label)
}

func genScope(t *rapid.T, label string) permissionmodel.ScopeLimits {
	return permissionmodel.ScopeLimits{
		PerTransactionCapCents: int64(rapid.IntRange(0, 3000).Draw(t, label+"_ptx")),
		DailyCapCents:          int64(rapid.IntRange(0, 6000).Draw(t, label+"_daily")),
		AllowedMerchants:       genStringList(t, label+"_merchants", []string{"shop.example", "grocer.*", "evil.example"}),
		AllowedChannels:        genStringList(t, label+"_channels", []string{"clinic.example", "web.example"}),
		AllowedRecipients:      genStringList(t, label+"_recipients", []string{"me@example.com", "team@example.com"}),
	}
}

func genPersonalPolicy(t *rapid.T, label string) permissionmodel.PersonalDomainPolicy {
	return permissionmodel.PersonalDomainPolicy{
		Tier:  rapid.SampledFrom(allPersonalTiers).Draw(t, label+"_tier"),
		Scope: genScope(t, label+"_scope"),
	}
}

func genCredentialPolicy(t *rapid.T, label string) permissionmodel.CredentialDomainPolicy {
	return permissionmodel.CredentialDomainPolicy{
		Tier:                rapid.SampledFrom(allCredentialTiers).Draw(t, label+"_tier"),
		AllowedVaultTargets: genStringList(t, label+"_vaults", []string{"vault://login/*", "vault://bank/*", "other"}),
	}
}

func genPolicy(t *rapid.T) permissionmodel.Policy {
	rules := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) permissionmodel.AutomationRuleSpec {
		return permissionmodel.AutomationRuleSpec{
			ID:              permissionmodel.RuleID(rapid.SampledFrom([]string{"", "r1", "r2"}).Draw(t, "rule_id")),
			Source:          rapid.SampledFrom([]string{"", "webhook:alerts", "schedule:daily", "*"}).Draw(t, "rule_source"),
			AllowedActions:  genStringList(t, "rule_actions", []string{"action_1", "action_2", "read", "deploy", "*"}),
			TargetAllowlist: genStringList(t, "rule_targets", []string{"repo/*", "repo/example", "vault://login/*", "*"}),
		}
	}), 0, 2).Draw(t, "rules")
	return permissionmodel.Policy{
		Trigger: permissionmodel.TriggerPolicy{
			AutomationTier:         rapid.SampledFrom(allAutomationTiers).Draw(t, "automation"),
			ExternalTier:           rapid.SampledFrom(allExternalTiers).Draw(t, "external"),
			AutomationRules:        rules,
			ExternalAllowedActions: genStringList(t, "external_actions", []string{"action_1", "action_2", "send_message", "*"}),
		},
		Workspace: permissionmodel.WorkspacePolicy{
			Tier:                   rapid.SampledFrom(allWorkspaceTiers).Draw(t, "workspace"),
			ConfirmHighRiskChanges: rapid.Bool().Draw(t, "confirm_high_risk"),
		},
		Personal: permissionmodel.PersonalPolicies{
			MoneySpending:   genPersonalPolicy(t, "money"),
			HealthPrivacy:   genPersonalPolicy(t, "health"),
			SpeakingAsOwner: genPersonalPolicy(t, "speaking"),
		},
		Credentials: permissionmodel.CredentialPolicies{
			PasswordsLogin:         genCredentialPolicy(t, "passwords"),
			SecondFactor:           genCredentialPolicy(t, "second_factor"),
			DevicePhysicalLock:     genCredentialPolicy(t, "device_lock"),
			PolicySettingsMutation: genCredentialPolicy(t, "policy_settings"),
		},
	}
}

func genDescriptor(t *rapid.T) permissionmodel.ActionDescriptor {
	includeWorkspace := rapid.Bool().Draw(t, "has_workspace")
	includeOutward := rapid.Bool().Draw(t, "has_outward")
	includeCredential := rapid.Bool().Draw(t, "has_credential")
	sideEffect := rapid.SampledFrom(allSideEffects).Draw(t, "side_effect")
	if sideEffect == permissionmodel.SideEffectMoney || sideEffect == permissionmodel.SideEffectOutward {
		includeOutward = true
	}
	if sideEffect == permissionmodel.SideEffectCredential {
		includeCredential = true
	}
	if !includeWorkspace && !includeOutward && !includeCredential {
		includeWorkspace = true
	}
	var tracks []permissionmodel.CapabilityTrack
	if includeWorkspace {
		tracks = append(tracks, permissionmodel.TrackWorkspaceDevice)
	}
	if includeOutward {
		tracks = append(tracks, permissionmodel.TrackOutwardPersonal)
	}
	if includeCredential {
		tracks = append(tracks, permissionmodel.TrackCredentialsSovereignty)
	}
	var subs []permissionmodel.SubDomain
	if includeOutward {
		outwardSubs := []permissionmodel.SubDomain{
			permissionmodel.SubMoneySpending, permissionmodel.SubHealthPrivacy, permissionmodel.SubSpeakingAsOwner,
		}
		subs = append(subs, rapid.SliceOfNDistinct(rapid.SampledFrom(outwardSubs), 0, len(outwardSubs),
			func(s permissionmodel.SubDomain) permissionmodel.SubDomain { return s }).Draw(t, "outward_subs")...)
	}
	if includeCredential {
		credSubs := []permissionmodel.SubDomain{
			permissionmodel.SubPasswordsLogin, permissionmodel.SubSecondFactor,
			permissionmodel.SubDevicePhysicalLock, permissionmodel.SubPolicySettingsMutation,
		}
		subs = append(subs, rapid.SliceOfNDistinct(rapid.SampledFrom(credSubs), 0, len(credSubs),
			func(s permissionmodel.SubDomain) permissionmodel.SubDomain { return s }).Draw(t, "cred_subs")...)
	}
	return permissionmodel.ActionDescriptor{
		Name:         "action_1",
		Tracks:       tracks,
		SubDomains:   subs,
		SideEffect:   sideEffect,
		HighRiskKind: rapid.SampledFrom(allHighRisks).Draw(t, "high_risk"),
		TargetKind:   rapid.SampledFrom(allTargetKinds).Draw(t, "target_kind"),
	}
}

func genTriggerContext(t *rapid.T) permissionmodel.TriggerContext {
	return permissionmodel.TriggerContext{
		Source: rapid.SampledFrom(allTriggers).Draw(t, "trigger_source"),
		RuleID: permissionmodel.RuleID(rapid.SampledFrom([]string{"", "r1", "r2"}).Draw(t, "trigger_rule")),
		Origin: rapid.SampledFrom([]string{"", "webhook:alerts", "schedule:daily", "dm"}).Draw(t, "trigger_origin"),
	}
}

func genRequest(t *rapid.T, action string) permissionmodel.EvalRequest {
	return permissionmodel.EvalRequest{
		Trigger:          genTriggerContext(t),
		Action:           action,
		Target:           rapid.SampledFrom([]string{"", "repo/example", "repo/other", "vault://login/example", "clinic/records"}).Draw(t, "target"),
		Merchant:         rapid.SampledFrom([]string{"", "shop.example", "grocer.example", "evil.example"}).Draw(t, "merchant"),
		Channel:          rapid.SampledFrom([]string{"", "clinic.example", "web.example"}).Draw(t, "channel"),
		Recipient:        rapid.SampledFrom([]string{"", "me@example.com", "other@example.com"}).Draw(t, "recipient"),
		AmountCents:      int64(rapid.IntRange(0, 2000).Draw(t, "amount")),
		DailySpentCents:  int64(rapid.IntRange(0, 5000).Draw(t, "daily_spent")),
		InheritedCeiling: rapid.SampledFrom(allInherited).Draw(t, "inherited"),
	}
}

func TestRapidDefaultDenyUnregisteredAndNilRegistry(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		policy := genPolicy(t)
		name := rapid.SampledFrom([]string{"", "missing", "action_1"}).Draw(t, "action")
		req := permissionmodel.EvalRequest{Trigger: genTriggerContext(t), Action: name, Target: "repo/example"}
		res := permissionmodel.Evaluate(req, policy, nil)
		if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyNilRegistry ||
			res.EffectiveCeiling != permissionmodel.OutcomeDeny || !res.RequiresAudit {
			t.Fatalf("nil registry result = %+v", res)
		}
		empty, err := permissionmodel.NewCapabilityRegistry()
		if err != nil {
			t.Fatalf("empty registry: %v", err)
		}
		res = permissionmodel.Evaluate(req, policy, empty)
		if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyUnregisteredAction {
			t.Fatalf("unregistered result = %+v", res)
		}
		descriptor := genDescriptor(t)
		registry := mustRegistry(t, descriptor)
		bad := req
		bad.Action = descriptor.Name
		bad.Trigger.Source = permissionmodel.TriggerSource(rapid.SampledFrom([]string{"", "unknown", "OWNER_DIRECT"}).Draw(t, "bad_source"))
		res = permissionmodel.Evaluate(bad, policy, registry)
		if res.Outcome != permissionmodel.OutcomeDeny {
			t.Fatalf("invalid trigger accepted: %+v", res)
		}
	})
}

func TestRapidIntersectionCompoundAndMonotonicDelegation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		policy := genPolicy(t)
		desc := genDescriptor(t)
		registry := mustRegistry(t, desc)
		req := genRequest(t, desc.Name)
		res := permissionmodel.Evaluate(req, policy, registry)
		if res.EffectiveCeiling != res.Outcome {
			t.Fatalf("effective ceiling %q != outcome %q", res.EffectiveCeiling, res.Outcome)
		}
		ownerReq := req
		ownerReq.Trigger = permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect}
		ownerReq.InheritedCeiling = ""
		ownerRes := permissionmodel.Evaluate(ownerReq, policy, registry)
		expectedRank := testRank(ownerRes.Outcome)
		if testRank(res.TriggerCeiling) > expectedRank {
			expectedRank = testRank(res.TriggerCeiling)
		}
		if req.InheritedCeiling != "" && testRank(req.InheritedCeiling) > expectedRank {
			expectedRank = testRank(req.InheritedCeiling)
		}
		if testRank(res.Outcome) != expectedRank {
			t.Fatalf("outcome %q (rank %d) != max(track %q, trigger %q, inherited %q): %+v",
				res.Outcome, testRank(res.Outcome), ownerRes.Outcome, res.TriggerCeiling, req.InheritedCeiling, res)
		}
		if req.InheritedCeiling != "" && testRank(res.Outcome) < testRank(req.InheritedCeiling) {
			t.Fatalf("inherited ceiling loosened: %q -> %q", req.InheritedCeiling, res.Outcome)
		}

		childPolicy := genPolicy(t)
		childDesc := genDescriptor(t)
		childRegistry := mustRegistry(t, childDesc)
		childReq := genRequest(t, childDesc.Name)
		childReq.InheritedCeiling = res.EffectiveCeiling
		childRes := permissionmodel.Evaluate(childReq, childPolicy, childRegistry)
		if testRank(childRes.EffectiveCeiling) < testRank(res.EffectiveCeiling) {
			t.Fatalf("hop1 loosened ceiling: %q -> %q", res.EffectiveCeiling, childRes.EffectiveCeiling)
		}
		grandReq := genRequest(t, childDesc.Name)
		grandReq.InheritedCeiling = childRes.EffectiveCeiling
		grandRes := permissionmodel.Evaluate(grandReq, childPolicy, childRegistry)
		if testRank(grandRes.EffectiveCeiling) < testRank(childRes.EffectiveCeiling) {
			t.Fatalf("hop2 loosened ceiling: %q -> %q", childRes.EffectiveCeiling, grandRes.EffectiveCeiling)
		}
	})
}

func TestRapidCompoundStrictestTrackEqualsMaxSingleTrack(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		policy := genPolicy(t)
		desc := genDescriptor(t)
		if desc.SideEffect == permissionmodel.SideEffectPolicyMutation || desc.SideEffect == permissionmodel.SideEffectMoney ||
			desc.SideEffect == permissionmodel.SideEffectOutward || desc.SideEffect == permissionmodel.SideEffectCredential {
			return
		}
		for _, sub := range desc.SubDomains {
			if sub == permissionmodel.SubPolicySettingsMutation {
				return
			}
		}
		descriptors := []permissionmodel.ActionDescriptor{desc}
		singles := map[permissionmodel.CapabilityTrack]string{}
		for _, track := range desc.Tracks {
			name := desc.Name + "_" + string(track)
			var subdomains []permissionmodel.SubDomain
			for _, sub := range desc.SubDomains {
				if (track == permissionmodel.TrackOutwardPersonal &&
					(sub == permissionmodel.SubMoneySpending || sub == permissionmodel.SubHealthPrivacy || sub == permissionmodel.SubSpeakingAsOwner)) ||
					(track == permissionmodel.TrackCredentialsSovereignty &&
						(sub == permissionmodel.SubPasswordsLogin || sub == permissionmodel.SubSecondFactor ||
							sub == permissionmodel.SubDevicePhysicalLock || sub == permissionmodel.SubPolicySettingsMutation)) {
					subdomains = append(subdomains, sub)
				}
			}
			descriptors = append(descriptors, permissionmodel.ActionDescriptor{
				Name: name, Tracks: []permissionmodel.CapabilityTrack{track}, SubDomains: subdomains,
				SideEffect: desc.SideEffect, HighRiskKind: desc.HighRiskKind, TargetKind: desc.TargetKind,
			})
			singles[track] = name
		}
		registry := mustRegistry(t, descriptors...)
		base := genRequest(t, desc.Name)
		base.Trigger = permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect}
		base.InheritedCeiling = ""
		compound := permissionmodel.Evaluate(base, policy, registry)
		maxRank := 0
		for _, singleName := range singles {
			req := base
			req.Action = singleName
			res := permissionmodel.Evaluate(req, policy, registry)
			if testRank(res.Outcome) > maxRank {
				maxRank = testRank(res.Outcome)
			}
		}
		if testRank(compound.Outcome) != maxRank {
			t.Fatalf("compound outcome %q (rank %d) != strictest single track rank %d", compound.Outcome, testRank(compound.Outcome), maxRank)
		}
	})
}

func TestRapidScopeStepUp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sub := rapid.SampledFrom([]permissionmodel.OutwardSubDomain{
			permissionmodel.OutwardMoneySpending, permissionmodel.OutwardHealthPrivacy, permissionmodel.OutwardSpeakingAsOwner,
		}).Draw(t, "sub")
		var subDomain permissionmodel.SubDomain
		switch sub {
		case permissionmodel.OutwardMoneySpending:
			subDomain = permissionmodel.SubMoneySpending
		case permissionmodel.OutwardHealthPrivacy:
			subDomain = permissionmodel.SubHealthPrivacy
		default:
			subDomain = permissionmodel.SubSpeakingAsOwner
		}
		policy := permissionmodel.DeveloperVelocityPreset()
		policy = setPersonalTier(policy, sub, permissionmodel.PersonalAutoWithinScope)
		descriptor := personalAction("scoped", subDomain, permissionmodel.SideEffectRead)
		registry := mustRegistry(t, descriptor)
		req := permissionmodel.EvalRequest{
			Trigger: permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect},
			Action:  "scoped",
		}
		var violation func(*permissionmodel.EvalRequest)
		switch sub {
		case permissionmodel.OutwardMoneySpending:
			perCap := int64(rapid.IntRange(1, 2000).Draw(t, "per_cap"))
			dailyCap := int64(rapid.IntRange(int(perCap), int(perCap)+4000).Draw(t, "daily_cap"))
			amount := int64(rapid.IntRange(0, int(perCap)).Draw(t, "amount"))
			spent := int64(rapid.IntRange(0, int(dailyCap-amount)).Draw(t, "spent"))
			scope := permissionmodel.ScopeLimits{
				PerTransactionCapCents: perCap, DailyCapCents: dailyCap,
				AllowedMerchants: []string{"shop.example"},
			}
			policy.Personal.MoneySpending.Scope = scope
			req.Merchant, req.AmountCents, req.DailySpentCents = "shop.example", amount, spent
			violation = func(r *permissionmodel.EvalRequest) {
				switch rapid.IntRange(0, 3).Draw(t, "violation") {
				case 0:
					r.AmountCents = perCap + 1
				case 1:
					r.Merchant = "evil.example"
				case 2:
					r.DailySpentCents = dailyCap - amount + 1
				default:
					policy.Personal.MoneySpending.Scope = permissionmodel.ScopeLimits{}
				}
			}
		case permissionmodel.OutwardHealthPrivacy:
			policy.Personal.HealthPrivacy.Scope = permissionmodel.ScopeLimits{AllowedChannels: []string{"clinic.example"}}
			req.Channel = "clinic.example"
			violation = func(r *permissionmodel.EvalRequest) {
				if rapid.Bool().Draw(t, "empty_scope") {
					policy.Personal.HealthPrivacy.Scope = permissionmodel.ScopeLimits{}
				} else {
					r.Channel = "web.example"
				}
			}
		default:
			policy.Personal.SpeakingAsOwner.Scope = permissionmodel.ScopeLimits{AllowedRecipients: []string{"me@example.com"}}
			req.Recipient = "me@example.com"
			violation = func(r *permissionmodel.EvalRequest) {
				if rapid.Bool().Draw(t, "empty_scope") {
					policy.Personal.SpeakingAsOwner.Scope = permissionmodel.ScopeLimits{}
				} else {
					r.Recipient = "other@example.com"
				}
			}
		}
		res := permissionmodel.Evaluate(req, policy, registry)
		if res.Outcome != permissionmodel.OutcomeAllowAudit || res.StepUpRequired {
			t.Fatalf("in-scope %s = %+v", sub, res)
		}
		badReq := req
		savedScope := policy
		violation(&badReq)
		bad := permissionmodel.Evaluate(badReq, policy, registry)
		if bad.Outcome != permissionmodel.OutcomeConfirm || !bad.StepUpRequired ||
			bad.ReasonCode != permissionmodel.ReasonConfirmScopeExceeded {
			t.Fatalf("out-of-scope %s = %+v (saved %+v)", sub, bad, savedScope.Personal)
		}
	})
}

func expectedPolicyMutationOutcome(policy permissionmodel.Policy) permissionmodel.Outcome {
	switch policy.Credentials.PolicySettingsMutation.Tier {
	case permissionmodel.CredentialDisabled:
		return permissionmodel.OutcomeDeny
	case permissionmodel.CredentialOwnerIsolatedOnly:
		return permissionmodel.OutcomeIsolate
	case permissionmodel.CredentialManagedVaultAutoFill:
		return permissionmodel.OutcomeConfirm
	case permissionmodel.CredentialFullDelegation:
		return permissionmodel.OutcomeAllowAudit
	default:
		return permissionmodel.OutcomeDeny
	}
}

func TestRapidPolicyMutationSelfProtection(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		policy := genPolicy(t)
		workspaceOnly := permissionmodel.ActionDescriptor{
			Name:       "workspace_policy_edit",
			Tracks:     []permissionmodel.CapabilityTrack{permissionmodel.TrackWorkspaceDevice},
			SideEffect: permissionmodel.SideEffectPolicyMutation,
			TargetKind: permissionmodel.TargetKindSettings,
		}
		compound := permissionmodel.ActionDescriptor{
			Name: "compound_policy_edit",
			Tracks: []permissionmodel.CapabilityTrack{
				permissionmodel.TrackWorkspaceDevice, permissionmodel.TrackCredentialsSovereignty,
			},
			SubDomains: []permissionmodel.SubDomain{permissionmodel.SubPolicySettingsMutation},
			SideEffect: permissionmodel.SideEffectPolicyMutation,
			TargetKind: permissionmodel.TargetKindSettings,
		}
		registry := mustRegistry(t, workspaceOnly, compound, policyMutationAction("policy_edit"))
		expected := expectedPolicyMutationOutcome(policy)
		for _, action := range []string{"workspace_policy_edit", "compound_policy_edit", "policy_edit"} {
			for _, source := range allTriggers {
				req := permissionmodel.EvalRequest{
					Trigger:          permissionmodel.TriggerContext{Source: source, Origin: "webhook:alerts", RuleID: "r1"},
					Action:           action,
					Target:           "settings/permissions",
					InheritedCeiling: rapid.SampledFrom(allInherited).Draw(t, "inherited"),
				}
				res := permissionmodel.Evaluate(req, policy, registry)
				if source != permissionmodel.TriggerOwnerDirect {
					if res.Outcome != permissionmodel.OutcomeDeny || res.ReasonCode != permissionmodel.ReasonDenyPolicyMutationTrigger {
						t.Fatalf("%s policy mutation under %s = %+v, must always deny", action, source, res)
					}
					continue
				}
				if res.Outcome == permissionmodel.OutcomeAllow {
					t.Fatalf("%s policy mutation was silently allowed: %+v", action, res)
				}
				if testRank(res.Outcome) < testRank(expected) {
					t.Fatalf("%s policy mutation outcome %q looser than credential verdict %q", action, res.Outcome, expected)
				}
				full := policy
				full.Workspace = permissionmodel.WorkspacePolicy{Tier: permissionmodel.WorkspaceFullAccess, ConfirmHighRiskChanges: false}
				req.InheritedCeiling = ""
				fullRes := permissionmodel.Evaluate(req, full, registry)
				if fullRes.Outcome != expected {
					t.Fatalf("%s workspace full_access policy mutation = %q, want %q", action, fullRes.Outcome, expected)
				}
				if fullRes.Outcome == permissionmodel.OutcomeAllow {
					t.Fatalf("%s workspace full_access unlocked policy mutation: %+v", action, fullRes)
				}
			}
		}
	})
}

var legacyStringPool = []string{
	"", "default", "plan", "acceptEdits", "acceptEdits", "auto", "bypassPermissions",
	"bypass", "danger", "full", "autonomous", "guided", "model_led", "weird", "BYPASSPERMISSIONS",
}

func TestRapidMigrateLegacyNeverEscalates(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		optional := rapid.SampledFrom([]permissionmodel.OptionalBool{
			permissionmodel.OptionalBoolUnset,
			permissionmodel.OptionalBoolTrue,
			permissionmodel.OptionalBoolFalse,
		})
		snapshot := permissionmodel.LegacySnapshot{
			DefaultPermissionMode: rapid.SampledFrom(legacyStringPool).Draw(t, "mode"),
			OrchestrationPolicy:   rapid.SampledFrom(legacyStringPool).Draw(t, "orchestration"),
			PermissionTier:        rapid.SampledFrom(legacyStringPool).Draw(t, "tier"),
			OutboundUserConfirm:   optional.Draw(t, "outbound"),
			AutoReversible:        optional.Draw(t, "reversible"),
		}
		got := permissionmodel.MigrateLegacy(snapshot)
		assertMigrationSafetyInvariants(t, got)
		if !reflect.DeepEqual(got, permissionmodel.MigrateLegacy(snapshot)) {
			t.Fatalf("migration not deterministic")
		}
		orchTrim := strings.ToLower(strings.TrimSpace(snapshot.OrchestrationPolicy))
		autonomous := orchTrim == "autonomous"
		claimsFull := false
		for _, raw := range []string{snapshot.PermissionTier, snapshot.DefaultPermissionMode} {
			switch strings.ToLower(strings.TrimSpace(raw)) {
			case "bypasspermissions", "bypass", "danger", "full", "autonomous":
				claimsFull = true
			}
		}
		if !autonomous && got.Policy.Workspace.Tier == permissionmodel.WorkspaceFullAccess {
			t.Fatalf("workspace elevated to full_access without autonomous orchestration: %+v -> %+v", snapshot, got.Policy.Workspace)
		}
		if claimsFull && !autonomous {
			if got.Policy.Workspace.Tier == permissionmodel.WorkspaceFullAccess {
				t.Fatalf("mixed full claim migrated to full_access: %+v", snapshot)
			}
			if !got.LegacyMixed || !got.ReconciliationRequired {
				t.Fatalf("mixed full claim flags = mixed:%v reconcile:%v for %+v",
					got.LegacyMixed, got.ReconciliationRequired, snapshot)
			}
		}
		if got.Policy.Workspace.Tier == permissionmodel.WorkspaceFullAccess && !autonomous && !(claimsFull && !autonomous) {
			t.Fatalf("unexpected full access: %+v", got.Policy.Workspace)
		}
	})
}

var namePool = []string{"", "read", "write", "spend", "login", "edit_permissions"}

func TestRapidAssertAllRegistered(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		registered := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"read", "write", "spend", "login"}), 0, 4,
			func(s string) string { return s }).Draw(t, "registered")
		registry, err := permissionmodel.NewCapabilityRegistry()
		if err != nil {
			t.Fatalf("registry: %v", err)
		}
		for _, name := range registered {
			if err := registry.Register(readAction(name)); err != nil {
				t.Fatalf("register %q: %v", name, err)
			}
		}
		names := rapid.SliceOfN(rapid.SampledFrom(namePool), 0, 6).Draw(t, "names")
		err = registry.AssertAllRegistered(names)
		present := map[string]bool{}
		for _, name := range registered {
			present[name] = true
		}
		missingSet := map[string]bool{}
		for _, name := range names {
			if !present[name] {
				missingSet[name] = true
			}
		}
		if len(missingSet) == 0 {
			if err != nil {
				t.Fatalf("AssertAllRegistered unexpected error: %v", err)
			}
			return
		}
		if err == nil {
			t.Fatalf("AssertAllRegistered missed %v", missingSet)
		}
		var missing []string
		for name := range missingSet {
			missing = append(missing, name)
		}
		sort.Strings(missing)
		want := strings.Join(missing, ", ")
		if !strings.Contains(err.Error(), fmt.Sprintf("%d action(s) missing a capability registration", len(missing))) {
			t.Fatalf("error %q does not report count %d", err.Error(), len(missing))
		}
		if want != "" && !strings.Contains(err.Error(), ": "+want) {
			t.Fatalf("error %q does not list sorted missing %q", err.Error(), want)
		}
	})
}
