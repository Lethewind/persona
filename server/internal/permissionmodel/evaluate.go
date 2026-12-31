package permissionmodel

import "strings"

type verdict struct {
	outcome Outcome
	reason  ReasonCode
	stepUp  bool
}

// Evaluate is the pure single-point policy evaluator. It performs no I/O and reads no global
// mutable state. It enforces four invariants:
//  1. default-deny: a nil registry, an unregistered action or an invalid descriptor is denied;
//  2. compound actions evaluate every touched track, take the strictest track verdict, and
//     intersect it with the trigger trust ceiling (including automation rule matching);
//  3. inherited ceilings may only tighten or stay equal, and the returned EffectiveCeiling is
//     what a downstream call inherits;
//  4. policy_settings_mutation always routes through Track 3, is denied for external and
//     automation triggers, and under owner_direct never silently unlocks.
func Evaluate(req EvalRequest, policy Policy, registry *CapabilityRegistry) EvalResult {
	desc, ok := registry.Lookup(req.Action)
	if !ok {
		reason := ReasonDenyUnregisteredAction
		if registry == nil || registry.actions == nil {
			reason = ReasonDenyNilRegistry
		}
		return earlyDeny(reason, "")
	}
	if err := ValidateActionDescriptor(desc); err != nil {
		return earlyDeny(ReasonDenyInvalidDescriptor, "")
	}
	if !validTriggerSource(req.Trigger.Source) {
		return earlyDeny(ReasonDenyInvalidTrigger, "")
	}
	policyMutation := isPolicyMutation(desc)
	if policyMutation && req.Trigger.Source != TriggerOwnerDirect {
		r := earlyDeny(ReasonDenyPolicyMutationTrigger, TrackCredentialsSovereignty)
		r.RequiresAudit = true
		return r
	}
	if !sideEffectTrackConsistent(desc, policyMutation) {
		return earlyDeny(ReasonDenyInvalidDescriptor, "")
	}

	target := extractTarget(desc, req)
	triggerOutcome, triggerReason, matchedID := triggerCeiling(req, policy.Trigger, desc, target)

	trackV, strictestTrack, hasTrack := evaluateTracks(desc, policy, target, policyMutation)
	if !hasTrack {
		return earlyDeny(ReasonDenyInvalidDescriptor, "")
	}

	finalOutcome := trackV.outcome
	finalReason := trackV.reason
	finalStepUp := trackV.stepUp
	if outcomeRank(triggerOutcome) > outcomeRank(finalOutcome) {
		finalOutcome = triggerOutcome
		finalReason = triggerReason
		finalStepUp = false
	}
	if req.InheritedCeiling != "" {
		inheritedOutcome := req.InheritedCeiling
		inheritedReason := ReasonDenyInheritedCeiling
		if !validOutcome(inheritedOutcome) {
			inheritedOutcome = OutcomeDeny
		}
		if outcomeRank(inheritedOutcome) > outcomeRank(finalOutcome) {
			finalOutcome = inheritedOutcome
			finalReason = inheritedReason
			finalStepUp = false
		}
	}
	requiresAudit := finalOutcome != OutcomeAllow ||
		req.Trigger.Source != TriggerOwnerDirect ||
		policyMutation ||
		sensitiveSideEffect(desc.SideEffect)
	return EvalResult{
		Outcome:          finalOutcome,
		ReasonCode:       finalReason,
		StrictestTrack:   strictestTrack,
		TriggerCeiling:   triggerOutcome,
		EffectiveCeiling: finalOutcome,
		RequiresAudit:    requiresAudit,
		StepUpRequired:   finalStepUp,
		MatchedRuleID:    matchedID,
	}
}

func earlyDeny(reason ReasonCode, track CapabilityTrack) EvalResult {
	return EvalResult{
		Outcome:          OutcomeDeny,
		ReasonCode:       reason,
		StrictestTrack:   track,
		TriggerCeiling:   OutcomeDeny,
		EffectiveCeiling: OutcomeDeny,
		RequiresAudit:    true,
	}
}

func evaluateTracks(desc ActionDescriptor, policy Policy, target TargetInfo, policyMutation bool) (verdict, CapabilityTrack, bool) {
	tracks := make(map[CapabilityTrack]bool, len(desc.Tracks))
	for _, t := range desc.Tracks {
		tracks[t] = true
	}
	var best verdict
	bestTrack := CapabilityTrack("")
	has := false
	consider := func(track CapabilityTrack, v verdict, preferTie bool) {
		if !has || outcomeRank(v.outcome) > outcomeRank(best.outcome) ||
			(preferTie && outcomeRank(v.outcome) == outcomeRank(best.outcome)) {
			best = v
			bestTrack = track
			has = true
		}
	}
	if tracks[TrackWorkspaceDevice] {
		consider(TrackWorkspaceDevice, evalWorkspaceTrack(desc, policy.Workspace), false)
	}
	if tracks[TrackOutwardPersonal] {
		selected := outwardSelection(desc.SubDomains)
		for _, sub := range []OutwardSubDomain{OutwardMoneySpending, OutwardHealthPrivacy, OutwardSpeakingAsOwner} {
			if !selected[sub] {
				continue
			}
			consider(TrackOutwardPersonal, evalPersonalTrack(sub, personalPolicyFor(policy.Personal, sub), target), false)
		}
	}
	if tracks[TrackCredentialsSovereignty] || policyMutation {
		selected := credentialSelection(desc.SubDomains)
		if policyMutation && !tracks[TrackCredentialsSovereignty] {
			selected = map[CredentialSubDomain]bool{CredentialPolicySettingsMutation: true}
		}
		if policyMutation {
			selected[CredentialPolicySettingsMutation] = true
		}
		for _, sub := range []CredentialSubDomain{
			CredentialPasswordsLogin, CredentialSecondFactor,
			CredentialDevicePhysicalLock, CredentialPolicySettingsMutation,
		} {
			if !selected[sub] {
				continue
			}
			preferTie := policyMutation && sub == CredentialPolicySettingsMutation
			consider(TrackCredentialsSovereignty, evalCredentialTrack(sub, credentialPolicyFor(policy.Credentials, sub), target), preferTie)
		}
	}
	return best, bestTrack, has
}

func evalWorkspaceTrack(desc ActionDescriptor, pol WorkspacePolicy) verdict {
	highRisk := desc.SideEffect == SideEffectHighRisk || desc.HighRiskKind != HighRiskNone
	readOnly := desc.SideEffect == SideEffectRead && desc.HighRiskKind == HighRiskNone
	switch pol.Tier {
	case WorkspaceAskEveryTime:
		switch {
		case readOnly:
			return verdict{outcome: OutcomeAllow, reason: ReasonAllowWorkspaceRead}
		case highRisk:
			return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmHighRisk}
		case desc.SideEffect == SideEffectWrite:
			return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmWorkspaceWrite}
		default:
			return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmWorkspaceAction}
		}
	case WorkspaceAutoEdit:
		switch {
		case readOnly:
			return verdict{outcome: OutcomeAllow, reason: ReasonAllowWorkspaceRead}
		case highRisk:
			return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmHighRisk}
		case desc.SideEffect == SideEffectWrite:
			return verdict{outcome: OutcomeAllowAudit, reason: ReasonAllowWorkspaceAutoEdit}
		default:
			return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmWorkspaceAction}
		}
	case WorkspaceFullAccess:
		switch {
		case readOnly:
			return verdict{outcome: OutcomeAllow, reason: ReasonAllowWorkspaceRead}
		case highRisk && pol.ConfirmHighRiskChanges:
			return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmHighRisk}
		default:
			return verdict{outcome: OutcomeAllowAudit, reason: ReasonAllowWorkspaceFullAccess}
		}
	default:
		return verdict{outcome: OutcomeDeny, reason: ReasonDenyInvalidWorkspaceTier}
	}
}

func evalPersonalTrack(sub OutwardSubDomain, pol PersonalDomainPolicy, target TargetInfo) verdict {
	switch pol.Tier {
	case PersonalDisabled:
		return verdict{outcome: OutcomeDeny, reason: ReasonDenyPersonalDisabled}
	case PersonalAskEveryTime:
		return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmPersonalAsk}
	case PersonalAutoWithinScope:
		if scopeWithin(pol.Scope, sub, target) {
			return verdict{outcome: OutcomeAllowAudit, reason: ReasonAllowScopedAuto}
		}
		return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmScopeExceeded, stepUp: true}
	case PersonalFullDelegation:
		return verdict{outcome: OutcomeAllowAudit, reason: ReasonAllowFullDelegation}
	default:
		return verdict{outcome: OutcomeDeny, reason: ReasonDenyInvalidPersonalTier}
	}
}

// scopeWithin reports whether target is within scope for sub. Scope field ownership is
// explicit per sub-domain:
//   - money_spending uses amount caps, Merchant vs AllowedMerchants, and Recipient vs
//     AllowedRecipients; Channel and AllowedChannels do not participate.
//   - health_privacy and speaking_as_owner use Channel vs AllowedChannels and Recipient vs
//     AllowedRecipients; Merchant and amount caps do not participate.
//
// Every present applicable field must have a non-empty matching allowlist, and a configured
// applicable allowlist requires its field to be present (fail closed). When no applicable field
// is present, Target must match the union of applicable allowlists. At least one applicable
// allowlist must be configured; otherwise the action steps up.
func scopeWithin(scope ScopeLimits, sub OutwardSubDomain, target TargetInfo) bool {
	if target.AmountCents < 0 || target.DailySpentCents < 0 {
		return false
	}
	if sub == OutwardMoneySpending {
		if target.AmountCents > 0 || target.DailySpentCents > 0 ||
			scope.PerTransactionCapCents > 0 || scope.DailyCapCents > 0 {
			if scope.PerTransactionCapCents <= 0 || target.AmountCents > scope.PerTransactionCapCents {
				return false
			}
			if scope.DailyCapCents <= 0 || target.DailySpentCents > scope.DailyCapCents {
				return false
			}
			if target.AmountCents > scope.DailyCapCents-target.DailySpentCents {
				return false
			}
		}
	}
	type dimension struct {
		value   string
		allowed []string
	}
	var dims []dimension
	switch sub {
	case OutwardMoneySpending:
		dims = []dimension{
			{target.Merchant, scope.AllowedMerchants},
			{target.Recipient, scope.AllowedRecipients},
		}
	case OutwardHealthPrivacy, OutwardSpeakingAsOwner:
		dims = []dimension{
			{target.Channel, scope.AllowedChannels},
			{target.Recipient, scope.AllowedRecipients},
		}
	default:
		return false
	}
	configured := false
	present := false
	var union []string
	for _, d := range dims {
		if len(d.allowed) > 0 {
			configured = true
			union = append(union, d.allowed...)
		}
		if strings.TrimSpace(d.value) != "" {
			present = true
		}
	}
	if !configured {
		return false
	}
	if !present {
		if target.Target == "" {
			return false
		}
		return matchesTargetAllowlist(target.Target, union)
	}
	for _, d := range dims {
		value := strings.TrimSpace(d.value) != ""
		if value {
			if len(d.allowed) == 0 || !matchesTargetAllowlist(d.value, d.allowed) {
				return false
			}
		} else if len(d.allowed) > 0 {
			return false
		}
	}
	return true
}

func evalCredentialTrack(sub CredentialSubDomain, pol CredentialDomainPolicy, target TargetInfo) verdict {
	if sub == CredentialPolicySettingsMutation {
		switch pol.Tier {
		case CredentialDisabled:
			return verdict{outcome: OutcomeDeny, reason: ReasonDenyPolicyMutationDisabled}
		case CredentialOwnerIsolatedOnly:
			return verdict{outcome: OutcomeIsolate, reason: ReasonIsolatePolicyOwnerIsolated}
		case CredentialManagedVaultAutoFill:
			return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmPolicyMutationEdit}
		case CredentialFullDelegation:
			return verdict{outcome: OutcomeAllowAudit, reason: ReasonAllowPolicyFullDelegationAudited}
		default:
			return verdict{outcome: OutcomeDeny, reason: ReasonDenyInvalidCredentialTier}
		}
	}
	switch pol.Tier {
	case CredentialDisabled:
		return verdict{outcome: OutcomeDeny, reason: ReasonDenyCredentialDisabled}
	case CredentialOwnerIsolatedOnly:
		return verdict{outcome: OutcomeIsolate, reason: ReasonIsolateCredentialOwnerIsolated}
	case CredentialManagedVaultAutoFill:
		if len(pol.AllowedVaultTargets) > 0 && matchesTargetAllowlist(target.Target, pol.AllowedVaultTargets) {
			return verdict{outcome: OutcomeAllowAudit, reason: ReasonAllowVaultAutoFill}
		}
		return verdict{outcome: OutcomeConfirm, reason: ReasonConfirmVaultNotAllowlisted, stepUp: true}
	case CredentialFullDelegation:
		return verdict{outcome: OutcomeAllowAudit, reason: ReasonAllowFullDelegation}
	default:
		return verdict{outcome: OutcomeDeny, reason: ReasonDenyInvalidCredentialTier}
	}
}

func triggerCeiling(req EvalRequest, tp TriggerPolicy, desc ActionDescriptor, target TargetInfo) (Outcome, ReasonCode, RuleID) {
	readOnly := desc.SideEffect == SideEffectRead && desc.HighRiskKind == HighRiskNone
	switch req.Trigger.Source {
	case TriggerOwnerDirect:
		return OutcomeAllow, ReasonAllowOwnerDirect, ""
	case TriggerAutomationRule:
		switch tp.AutomationTier {
		case AutomationDraft:
			if readOnly {
				return OutcomeAllow, ReasonAllowAutomationDraftRead, ""
			}
			return OutcomeConfirm, ReasonConfirmAutomationDraft, ""
		case AutomationRuleAllowlist:
			rule, ok := matchAutomationRule(tp.AutomationRules, req, target)
			if !ok {
				return OutcomeDeny, ReasonDenyAutomationRuleNotMatched, ""
			}
			return OutcomeAllow, ReasonAllowAutomationRuleMatched, rule.ID
		case AutomationFullDelegation:
			return OutcomeAllow, ReasonAllowAutomationFullDelegation, ""
		default:
			return OutcomeDeny, ReasonDenyInvalidAutomationTier, ""
		}
	case TriggerExternalUntrusted:
		switch tp.ExternalTier {
		case ExternalIgnore:
			return OutcomeDeny, ReasonDenyExternalIgnored, ""
		case ExternalReadOnlyDraft:
			if readOnly {
				return OutcomeAllow, ReasonAllowExternalReadOnly, ""
			}
			return OutcomeDeny, ReasonDenyExternalReadOnlyDraft, ""
		case ExternalAllowlisted:
			if readOnly {
				return OutcomeAllow, ReasonAllowExternalReadOnly, ""
			}
			if matchesList(req.Action, tp.ExternalAllowedActions) {
				return OutcomeAllow, ReasonAllowExternalAllowlisted, ""
			}
			return OutcomeDeny, ReasonDenyExternalNotAllowlisted, ""
		case ExternalFullDelegation:
			return OutcomeAllow, ReasonAllowExternalFullDelegation, ""
		default:
			return OutcomeDeny, ReasonDenyInvalidExternalTier, ""
		}
	default:
		return OutcomeDeny, ReasonDenyInvalidTrigger, ""
	}
}

func matchAutomationRule(rules []AutomationRuleSpec, req EvalRequest, target TargetInfo) (AutomationRuleSpec, bool) {
	for _, rule := range rules {
		if req.Trigger.RuleID != "" && rule.ID != req.Trigger.RuleID {
			continue
		}
		if rule.Source != "*" && (rule.Source == "" || rule.Source != req.Trigger.Origin) {
			continue
		}
		if !matchesList(req.Action, rule.AllowedActions) {
			continue
		}
		if len(rule.TargetAllowlist) == 0 || !matchesTargetAllowlist(target.Target, rule.TargetAllowlist) {
			continue
		}
		return rule, true
	}
	return AutomationRuleSpec{}, false
}

// matchesTargetAllowlist never matches an empty or whitespace-only target, even against "*".
func matchesTargetAllowlist(value string, patterns []string) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}
	return matchesList(value, patterns)
}

func matchesList(value string, patterns []string) bool {
	for _, pattern := range patterns {
		if pattern == "*" {
			return true
		}
		if strings.HasSuffix(pattern, "*") {
			if strings.HasPrefix(value, strings.TrimSuffix(pattern, "*")) {
				return true
			}
			continue
		}
		if pattern != "" && pattern == value {
			return true
		}
	}
	return false
}

func extractTarget(desc ActionDescriptor, req EvalRequest) TargetInfo {
	if desc.TargetExtractor != nil {
		return desc.TargetExtractor(req)
	}
	return TargetInfo{
		Target:          req.Target,
		Merchant:        req.Merchant,
		Channel:         req.Channel,
		Recipient:       req.Recipient,
		AmountCents:     req.AmountCents,
		DailySpentCents: req.DailySpentCents,
	}
}

func outwardSelection(subs []SubDomain) map[OutwardSubDomain]bool {
	out := map[OutwardSubDomain]bool{}
	for _, s := range subs {
		switch s {
		case SubMoneySpending:
			out[OutwardMoneySpending] = true
		case SubHealthPrivacy:
			out[OutwardHealthPrivacy] = true
		case SubSpeakingAsOwner:
			out[OutwardSpeakingAsOwner] = true
		}
	}
	if len(out) == 0 {
		out[OutwardMoneySpending] = true
		out[OutwardHealthPrivacy] = true
		out[OutwardSpeakingAsOwner] = true
	}
	return out
}

func credentialSelection(subs []SubDomain) map[CredentialSubDomain]bool {
	out := map[CredentialSubDomain]bool{}
	for _, s := range subs {
		switch s {
		case SubPasswordsLogin:
			out[CredentialPasswordsLogin] = true
		case SubSecondFactor:
			out[CredentialSecondFactor] = true
		case SubDevicePhysicalLock:
			out[CredentialDevicePhysicalLock] = true
		case SubPolicySettingsMutation:
			out[CredentialPolicySettingsMutation] = true
		}
	}
	if len(out) == 0 {
		out[CredentialPasswordsLogin] = true
		out[CredentialSecondFactor] = true
		out[CredentialDevicePhysicalLock] = true
		out[CredentialPolicySettingsMutation] = true
	}
	return out
}

func personalPolicyFor(p PersonalPolicies, sub OutwardSubDomain) PersonalDomainPolicy {
	switch sub {
	case OutwardMoneySpending:
		return p.MoneySpending
	case OutwardHealthPrivacy:
		return p.HealthPrivacy
	case OutwardSpeakingAsOwner:
		return p.SpeakingAsOwner
	default:
		return PersonalDomainPolicy{}
	}
}

func credentialPolicyFor(p CredentialPolicies, sub CredentialSubDomain) CredentialDomainPolicy {
	switch sub {
	case CredentialPasswordsLogin:
		return p.PasswordsLogin
	case CredentialSecondFactor:
		return p.SecondFactor
	case CredentialDevicePhysicalLock:
		return p.DevicePhysicalLock
	case CredentialPolicySettingsMutation:
		return p.PolicySettingsMutation
	default:
		return CredentialDomainPolicy{}
	}
}

func isPolicyMutation(desc ActionDescriptor) bool {
	if desc.SideEffect == SideEffectPolicyMutation {
		return true
	}
	for _, sub := range desc.SubDomains {
		if sub == SubPolicySettingsMutation {
			return true
		}
	}
	return false
}

func sideEffectTrackConsistent(desc ActionDescriptor, policyMutation bool) bool {
	hasOutward := false
	hasCredential := false
	for _, t := range desc.Tracks {
		switch t {
		case TrackOutwardPersonal:
			hasOutward = true
		case TrackCredentialsSovereignty:
			hasCredential = true
		}
	}
	switch desc.SideEffect {
	case SideEffectMoney, SideEffectOutward:
		return hasOutward
	case SideEffectCredential:
		return hasCredential
	case SideEffectPolicyMutation:
		return hasCredential || policyMutation
	default:
		return true
	}
}

func sensitiveSideEffect(s SideEffectClass) bool {
	switch s {
	case SideEffectHighRisk, SideEffectMoney, SideEffectOutward,
		SideEffectCredential, SideEffectPolicyMutation:
		return true
	}
	return false
}

func validTriggerSource(s TriggerSource) bool {
	switch s {
	case TriggerOwnerDirect, TriggerAutomationRule, TriggerExternalUntrusted:
		return true
	}
	return false
}

func validOutcome(o Outcome) bool {
	switch o {
	case OutcomeAllow, OutcomeAllowAudit, OutcomeConfirm, OutcomeIsolate, OutcomeDeny:
		return true
	}
	return false
}

func outcomeRank(o Outcome) int {
	switch o {
	case OutcomeAllow:
		return 0
	case OutcomeAllowAudit:
		return 1
	case OutcomeConfirm:
		return 2
	case OutcomeIsolate:
		return 3
	case OutcomeDeny:
		return 4
	default:
		return 5
	}
}
