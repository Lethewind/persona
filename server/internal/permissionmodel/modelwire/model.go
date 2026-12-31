// Package modelwire holds the plain data types and closed sets of Persona's 3+1 permission model:
// the trigger trust axis, the three capability tracks, the three preset profiles' data shapes,
// the declarative action descriptor, the evaluation request and result, and the legacy snapshot
// the lossless migration mapper reads. The pure policy engine lives in the parent package.
//
//persona:layer contract
package modelwire

// OptionalBool is a closed three-state value for legacy settings that may be unset.
type OptionalBool string

// OptionalBool states.
const (
	OptionalBoolUnset OptionalBool = "unset"
	OptionalBoolTrue  OptionalBool = "true"
	OptionalBoolFalse OptionalBool = "false"
)

// PresetName identifies one of the three preset profiles.
type PresetName string

// Preset profile names.
const (
	PresetStrictControl     PresetName = "strict_control"
	PresetDeveloperVelocity PresetName = "developer_velocity"
	PresetFullCustody       PresetName = "full_custody"
)

// TriggerSource names where one wake or request came from (Axis 1).
type TriggerSource string

// Trigger sources partition every wake MECE.
const (
	TriggerOwnerDirect       TriggerSource = "owner_direct"
	TriggerAutomationRule    TriggerSource = "automation_rule"
	TriggerExternalUntrusted TriggerSource = "external_untrusted"
)

// AutomationTier bounds what an owner-configured automation rule may do.
type AutomationTier string

// Automation tiers in ascending authority.
const (
	AutomationDraft          AutomationTier = "draft"
	AutomationRuleAllowlist  AutomationTier = "rule_allowlist"
	AutomationFullDelegation AutomationTier = "full_delegation"
)

// ExternalTriggerTier bounds what an untrusted external input may do.
type ExternalTriggerTier string

// External trigger tiers in ascending authority.
const (
	ExternalIgnore         ExternalTriggerTier = "ignore"
	ExternalReadOnlyDraft  ExternalTriggerTier = "read_only_draft"
	ExternalAllowlisted    ExternalTriggerTier = "allowlisted"
	ExternalFullDelegation ExternalTriggerTier = "full_delegation"
)

// RuleID identifies one automation rule.
type RuleID string

// AutomationRuleSpec is one explicit automation allowlist: a declared source, the actions it may
// run, and the targets it may reach. An empty list matches nothing.
type AutomationRuleSpec struct {
	ID              RuleID
	Source          string
	AllowedActions  []string
	TargetAllowlist []string
}

// TriggerPolicy is Axis 1's configuration.
type TriggerPolicy struct {
	AutomationTier         AutomationTier
	ExternalTier           ExternalTriggerTier
	AutomationRules        []AutomationRuleSpec
	ExternalAllowedActions []string
}

// TriggerContext describes one request's origin for rule matching.
type TriggerContext struct {
	Source TriggerSource
	RuleID RuleID
	Origin string
}

// WorkspaceTier is Track 1's three-tier workspace and device authority.
type WorkspaceTier string

// Workspace tiers in ascending authority.
const (
	WorkspaceAskEveryTime WorkspaceTier = "ask_every_time"
	WorkspaceAutoEdit     WorkspaceTier = "auto_edit"
	WorkspaceFullAccess   WorkspaceTier = "full_access"
)

// HighRiskKind names the high-risk changes the companion toggle governs.
type HighRiskKind string

// High-risk change kinds covered by ConfirmHighRiskChanges.
const (
	HighRiskNone               HighRiskKind = ""
	HighRiskForcePush          HighRiskKind = "force_push"
	HighRiskProtectedMainMerge HighRiskKind = "protected_main_merge"
	HighRiskProductionDeploy   HighRiskKind = "production_deploy"
	HighRiskIrreversibleDelete HighRiskKind = "irreversible_delete"
)

// WorkspacePolicy is Track 1's configuration. ConfirmHighRiskChanges is on in DefaultPolicy,
// StrictControl, and DeveloperVelocity; FullCustody turns it off by design, and turning it off
// is only meaningful under Full access.
type WorkspacePolicy struct {
	Tier                   WorkspaceTier
	ConfirmHighRiskChanges bool
}

// OutwardSubDomain is one independent Track 2 personal domain.
type OutwardSubDomain string

// The three Track 2 sub-domains.
const (
	OutwardMoneySpending   OutwardSubDomain = "money_spending"
	OutwardHealthPrivacy   OutwardSubDomain = "health_privacy"
	OutwardSpeakingAsOwner OutwardSubDomain = "speaking_as_owner"
)

// PersonalTier is Track 2's uniform four-tier authority.
type PersonalTier string

// Personal tiers in ascending authority.
const (
	PersonalDisabled        PersonalTier = "disabled"
	PersonalAskEveryTime    PersonalTier = "ask_every_time"
	PersonalAutoWithinScope PersonalTier = "auto_within_scope"
	PersonalFullDelegation  PersonalTier = "full_delegation"
)

// ScopeLimits bounds one auto-within-scope personal domain. Amounts are in minor currency units.
type ScopeLimits struct {
	PerTransactionCapCents int64
	DailyCapCents          int64
	AllowedMerchants       []string
	AllowedChannels        []string
	AllowedRecipients      []string
}

// PersonalDomainPolicy is one Track 2 sub-domain's tier and scope.
type PersonalDomainPolicy struct {
	Tier  PersonalTier
	Scope ScopeLimits
}

// PersonalPolicies holds the three independent Track 2 sub-domains.
type PersonalPolicies struct {
	MoneySpending   PersonalDomainPolicy
	HealthPrivacy   PersonalDomainPolicy
	SpeakingAsOwner PersonalDomainPolicy
}

// CredentialSubDomain is one Track 3 credentials and sovereignty domain.
type CredentialSubDomain string

// The four Track 3 sub-domains.
const (
	CredentialPasswordsLogin         CredentialSubDomain = "passwords_login"
	CredentialSecondFactor           CredentialSubDomain = "second_factor"
	CredentialDevicePhysicalLock     CredentialSubDomain = "device_physical_lock"
	CredentialPolicySettingsMutation CredentialSubDomain = "policy_settings_mutation"
)

// CredentialTier is Track 3's uniform four-tier authority.
type CredentialTier string

// Credential tiers in ascending authority.
const (
	CredentialDisabled             CredentialTier = "disabled"
	CredentialOwnerIsolatedOnly    CredentialTier = "owner_isolated_only"
	CredentialManagedVaultAutoFill CredentialTier = "managed_vault_auto_fill"
	CredentialFullDelegation       CredentialTier = "full_delegation"
)

// CredentialDomainPolicy is one Track 3 sub-domain's tier and allowed vault targets.
type CredentialDomainPolicy struct {
	Tier                CredentialTier
	AllowedVaultTargets []string
}

// CredentialPolicies holds the four independent Track 3 sub-domains.
type CredentialPolicies struct {
	PasswordsLogin         CredentialDomainPolicy
	SecondFactor           CredentialDomainPolicy
	DevicePhysicalLock     CredentialDomainPolicy
	PolicySettingsMutation CredentialDomainPolicy
}

// Policy is the complete canonical 3+1 permission policy.
type Policy struct {
	Trigger     TriggerPolicy
	Workspace   WorkspacePolicy
	Personal    PersonalPolicies
	Credentials CredentialPolicies
}

// CapabilityTrack is one of the three orthogonal capability tracks.
type CapabilityTrack string

// The three capability tracks. Compound actions name every track they touch.
const (
	TrackWorkspaceDevice        CapabilityTrack = "workspace_device"
	TrackOutwardPersonal        CapabilityTrack = "outward_personal"
	TrackCredentialsSovereignty CapabilityTrack = "credentials_sovereignty"
)

// SubDomain is the union of Track 2 and Track 3 sub-domain names used by action descriptors.
type SubDomain string

// Sub-domain values for action descriptors.
const (
	SubMoneySpending          SubDomain = "money_spending"
	SubHealthPrivacy          SubDomain = "health_privacy"
	SubSpeakingAsOwner        SubDomain = "speaking_as_owner"
	SubPasswordsLogin         SubDomain = "passwords_login"
	SubSecondFactor           SubDomain = "second_factor"
	SubDevicePhysicalLock     SubDomain = "device_physical_lock"
	SubPolicySettingsMutation SubDomain = "policy_settings_mutation"
)

// SideEffectClass classifies an action's side effect.
type SideEffectClass string

// The seven side-effect classes.
const (
	SideEffectRead           SideEffectClass = "read"
	SideEffectWrite          SideEffectClass = "write"
	SideEffectHighRisk       SideEffectClass = "high_risk"
	SideEffectMoney          SideEffectClass = "money"
	SideEffectOutward        SideEffectClass = "outward"
	SideEffectCredential     SideEffectClass = "credential"
	SideEffectPolicyMutation SideEffectClass = "policy_mutation"
)

// TargetKind names the metadata shape an action's target carries.
type TargetKind string

// The recognized target metadata kinds.
const (
	TargetKindNone          TargetKind = ""
	TargetKindWorkspacePath TargetKind = "workspace_path"
	TargetKindRepository    TargetKind = "repository"
	TargetKindMessage       TargetKind = "message"
	TargetKindPayment       TargetKind = "payment"
	TargetKindCredential    TargetKind = "credential"
	TargetKindSettings      TargetKind = "settings"
	TargetKindGeneric       TargetKind = "generic"
)

// TargetInfo is the normalized target metadata an action carries or an extractor returns.
type TargetInfo struct {
	Target          string
	Merchant        string
	Channel         string
	Recipient       string
	AmountCents     int64
	DailySpentCents int64
}

// TargetExtractor is an optional pure function that extracts a request's target metadata.
type TargetExtractor func(EvalRequest) TargetInfo

// ActionDescriptor is the declarative registration of one action or tool.
type ActionDescriptor struct {
	Name            string
	Tracks          []CapabilityTrack
	SubDomains      []SubDomain
	SideEffect      SideEffectClass
	HighRiskKind    HighRiskKind
	TargetKind      TargetKind
	TargetMetadata  string
	TargetExtractor TargetExtractor
}

// Outcome is one evaluator verdict, ordered from least to most restrictive.
type Outcome string

// The five evaluator outcomes.
const (
	OutcomeAllow      Outcome = "allow"
	OutcomeAllowAudit Outcome = "allow_audit"
	OutcomeConfirm    Outcome = "confirm"
	OutcomeIsolate    Outcome = "isolate"
	OutcomeDeny       Outcome = "deny"
)

// ReasonCode is the deterministic reason the evaluator produced its outcome.
type ReasonCode string

// Evaluator reason codes.
const (
	ReasonAllowRead                        ReasonCode = "allow_read"
	ReasonAllowOwnerDirect                 ReasonCode = "allow_owner_direct"
	ReasonAllowWorkspaceRead               ReasonCode = "allow_workspace_read"
	ReasonAllowWorkspaceAutoEdit           ReasonCode = "allow_workspace_auto_edit"
	ReasonAllowWorkspaceFullAccess         ReasonCode = "allow_workspace_full_access"
	ReasonAllowScopedAuto                  ReasonCode = "allow_scoped_auto"
	ReasonAllowFullDelegation              ReasonCode = "allow_full_delegation"
	ReasonAllowPolicyFullDelegationAudited ReasonCode = "allow_policy_full_delegation_audited"
	ReasonAllowAutomationDraftRead         ReasonCode = "allow_automation_draft_read"
	ReasonAllowAutomationRuleMatched       ReasonCode = "allow_automation_rule_matched"
	ReasonAllowAutomationFullDelegation    ReasonCode = "allow_automation_full_delegation"
	ReasonAllowExternalReadOnly            ReasonCode = "allow_external_read_only"
	ReasonAllowExternalAllowlisted         ReasonCode = "allow_external_allowlisted"
	ReasonAllowExternalFullDelegation      ReasonCode = "allow_external_full_delegation"
	ReasonAllowVaultAutoFill               ReasonCode = "allow_vault_auto_fill"
	ReasonConfirmWorkspaceWrite            ReasonCode = "confirm_workspace_write"
	ReasonConfirmWorkspaceAction           ReasonCode = "confirm_workspace_action"
	ReasonConfirmHighRisk                  ReasonCode = "confirm_high_risk"
	ReasonConfirmPersonalAsk               ReasonCode = "confirm_personal_ask"
	ReasonConfirmScopeExceeded             ReasonCode = "confirm_scope_exceeded"
	ReasonConfirmAutomationDraft           ReasonCode = "confirm_automation_draft"
	ReasonConfirmVaultNotAllowlisted       ReasonCode = "confirm_vault_not_allowlisted"
	ReasonConfirmPolicyMutationEdit        ReasonCode = "confirm_policy_mutation_edit"
	ReasonIsolateCredentialOwnerIsolated   ReasonCode = "isolate_credential_owner_isolated"
	ReasonIsolatePolicyOwnerIsolated       ReasonCode = "isolate_policy_owner_isolated"
	ReasonDenyNilRegistry                  ReasonCode = "deny_nil_registry"
	ReasonDenyUnregisteredAction           ReasonCode = "deny_unregistered_action"
	ReasonDenyInvalidDescriptor            ReasonCode = "deny_invalid_descriptor"
	ReasonDenyInvalidTrigger               ReasonCode = "deny_invalid_trigger"
	ReasonDenyPolicyMutationTrigger        ReasonCode = "deny_policy_mutation_trigger"
	ReasonDenyPolicyMutationDisabled       ReasonCode = "deny_policy_mutation_disabled"
	ReasonDenyAutomationRuleNotMatched     ReasonCode = "deny_automation_rule_not_matched"
	ReasonDenyExternalIgnored              ReasonCode = "deny_external_ignored"
	ReasonDenyExternalReadOnlyDraft        ReasonCode = "deny_external_read_only_draft"
	ReasonDenyExternalNotAllowlisted       ReasonCode = "deny_external_not_allowlisted"
	ReasonDenyInvalidAutomationTier        ReasonCode = "deny_invalid_automation_tier"
	ReasonDenyInvalidExternalTier          ReasonCode = "deny_invalid_external_tier"
	ReasonDenyInvalidWorkspaceTier         ReasonCode = "deny_invalid_workspace_tier"
	ReasonDenyInvalidPersonalTier          ReasonCode = "deny_invalid_personal_tier"
	ReasonDenyInvalidCredentialTier        ReasonCode = "deny_invalid_credential_tier"
	ReasonDenyPersonalDisabled             ReasonCode = "deny_personal_disabled"
	ReasonDenyCredentialDisabled           ReasonCode = "deny_credential_disabled"
	ReasonDenyInheritedCeiling             ReasonCode = "deny_inherited_ceiling_clamped"
)

// EvalRequest is one deterministic evaluation request.
type EvalRequest struct {
	Trigger          TriggerContext
	Action           string
	Target           string
	Merchant         string
	Channel          string
	Recipient        string
	AmountCents      int64
	DailySpentCents  int64
	InheritedCeiling Outcome
}

// EvalResult is the evaluator's deterministic verdict.
type EvalResult struct {
	Outcome          Outcome
	ReasonCode       ReasonCode
	StrictestTrack   CapabilityTrack
	TriggerCeiling   Outcome
	EffectiveCeiling Outcome
	RequiresAudit    bool
	StepUpRequired   bool
	MatchedRuleID    RuleID
}

// LegacySnapshot is the legacy split permission configuration a profile may carry.
type LegacySnapshot struct {
	DefaultPermissionMode string
	OrchestrationPolicy   string
	PermissionTier        string
	OutboundUserConfirm   OptionalBool
	AutoReversible        OptionalBool
}

// MigrationResult is the canonical policy a legacy snapshot maps to, with its reconciliation state.
type MigrationResult struct {
	Policy                 Policy
	LegacyMixed            bool
	ReconciliationRequired bool
	Reasons                []string
	Warnings               []string
}
