package permissionmodel

import "github.com/nwverse/persona/server/internal/permissionmodel/modelwire"

// Data types re-exported from the modelwire contract package so callers use one package.
type (
	OptionalBool           = modelwire.OptionalBool
	PresetName             = modelwire.PresetName
	TriggerSource          = modelwire.TriggerSource
	AutomationTier         = modelwire.AutomationTier
	ExternalTriggerTier    = modelwire.ExternalTriggerTier
	RuleID                 = modelwire.RuleID
	AutomationRuleSpec     = modelwire.AutomationRuleSpec
	TriggerPolicy          = modelwire.TriggerPolicy
	TriggerContext         = modelwire.TriggerContext
	WorkspaceTier          = modelwire.WorkspaceTier
	HighRiskKind           = modelwire.HighRiskKind
	WorkspacePolicy        = modelwire.WorkspacePolicy
	OutwardSubDomain       = modelwire.OutwardSubDomain
	PersonalTier           = modelwire.PersonalTier
	ScopeLimits            = modelwire.ScopeLimits
	PersonalDomainPolicy   = modelwire.PersonalDomainPolicy
	PersonalPolicies       = modelwire.PersonalPolicies
	CredentialSubDomain    = modelwire.CredentialSubDomain
	CredentialTier         = modelwire.CredentialTier
	CredentialDomainPolicy = modelwire.CredentialDomainPolicy
	CredentialPolicies     = modelwire.CredentialPolicies
	Policy                 = modelwire.Policy
	CapabilityTrack        = modelwire.CapabilityTrack
	SubDomain              = modelwire.SubDomain
	SideEffectClass        = modelwire.SideEffectClass
	TargetKind             = modelwire.TargetKind
	TargetInfo             = modelwire.TargetInfo
	TargetExtractor        = modelwire.TargetExtractor
	ActionDescriptor       = modelwire.ActionDescriptor
	Outcome                = modelwire.Outcome
	ReasonCode             = modelwire.ReasonCode
	EvalRequest            = modelwire.EvalRequest
	EvalResult             = modelwire.EvalResult
	LegacySnapshot         = modelwire.LegacySnapshot
	MigrationResult        = modelwire.MigrationResult
)

// Legacy optional boolean values.
const (
	OptionalBoolUnset = modelwire.OptionalBoolUnset
	OptionalBoolTrue  = modelwire.OptionalBoolTrue
	OptionalBoolFalse = modelwire.OptionalBoolFalse
)

// Trigger source values.
const (
	TriggerOwnerDirect       = modelwire.TriggerOwnerDirect
	TriggerAutomationRule    = modelwire.TriggerAutomationRule
	TriggerExternalUntrusted = modelwire.TriggerExternalUntrusted
)

// Automation tier values.
const (
	AutomationDraft          = modelwire.AutomationDraft
	AutomationRuleAllowlist  = modelwire.AutomationRuleAllowlist
	AutomationFullDelegation = modelwire.AutomationFullDelegation
)

// External trigger tier values.
const (
	ExternalIgnore         = modelwire.ExternalIgnore
	ExternalReadOnlyDraft  = modelwire.ExternalReadOnlyDraft
	ExternalAllowlisted    = modelwire.ExternalAllowlisted
	ExternalFullDelegation = modelwire.ExternalFullDelegation
)

// Workspace tier values.
const (
	WorkspaceAskEveryTime = modelwire.WorkspaceAskEveryTime
	WorkspaceAutoEdit     = modelwire.WorkspaceAutoEdit
	WorkspaceFullAccess   = modelwire.WorkspaceFullAccess
)

// High-risk change kinds.
const (
	HighRiskNone               = modelwire.HighRiskNone
	HighRiskForcePush          = modelwire.HighRiskForcePush
	HighRiskProtectedMainMerge = modelwire.HighRiskProtectedMainMerge
	HighRiskProductionDeploy   = modelwire.HighRiskProductionDeploy
	HighRiskIrreversibleDelete = modelwire.HighRiskIrreversibleDelete
)

// Outward and personal sub-domain values.
const (
	OutwardMoneySpending   = modelwire.OutwardMoneySpending
	OutwardHealthPrivacy   = modelwire.OutwardHealthPrivacy
	OutwardSpeakingAsOwner = modelwire.OutwardSpeakingAsOwner
)

// Personal tier values.
const (
	PersonalDisabled        = modelwire.PersonalDisabled
	PersonalAskEveryTime    = modelwire.PersonalAskEveryTime
	PersonalAutoWithinScope = modelwire.PersonalAutoWithinScope
	PersonalFullDelegation  = modelwire.PersonalFullDelegation
)

// Credential sub-domain values.
const (
	CredentialPasswordsLogin         = modelwire.CredentialPasswordsLogin
	CredentialSecondFactor           = modelwire.CredentialSecondFactor
	CredentialDevicePhysicalLock     = modelwire.CredentialDevicePhysicalLock
	CredentialPolicySettingsMutation = modelwire.CredentialPolicySettingsMutation
)

// Credential tier values.
const (
	CredentialDisabled             = modelwire.CredentialDisabled
	CredentialOwnerIsolatedOnly    = modelwire.CredentialOwnerIsolatedOnly
	CredentialManagedVaultAutoFill = modelwire.CredentialManagedVaultAutoFill
	CredentialFullDelegation       = modelwire.CredentialFullDelegation
)

// Capability track values.
const (
	TrackWorkspaceDevice        = modelwire.TrackWorkspaceDevice
	TrackOutwardPersonal        = modelwire.TrackOutwardPersonal
	TrackCredentialsSovereignty = modelwire.TrackCredentialsSovereignty
)

// Action descriptor sub-domain values.
const (
	SubMoneySpending          = modelwire.SubMoneySpending
	SubHealthPrivacy          = modelwire.SubHealthPrivacy
	SubSpeakingAsOwner        = modelwire.SubSpeakingAsOwner
	SubPasswordsLogin         = modelwire.SubPasswordsLogin
	SubSecondFactor           = modelwire.SubSecondFactor
	SubDevicePhysicalLock     = modelwire.SubDevicePhysicalLock
	SubPolicySettingsMutation = modelwire.SubPolicySettingsMutation
)

// Side-effect classes.
const (
	SideEffectRead           = modelwire.SideEffectRead
	SideEffectWrite          = modelwire.SideEffectWrite
	SideEffectHighRisk       = modelwire.SideEffectHighRisk
	SideEffectMoney          = modelwire.SideEffectMoney
	SideEffectOutward        = modelwire.SideEffectOutward
	SideEffectCredential     = modelwire.SideEffectCredential
	SideEffectPolicyMutation = modelwire.SideEffectPolicyMutation
)

// Target metadata kinds.
const (
	TargetKindNone          = modelwire.TargetKindNone
	TargetKindWorkspacePath = modelwire.TargetKindWorkspacePath
	TargetKindRepository    = modelwire.TargetKindRepository
	TargetKindMessage       = modelwire.TargetKindMessage
	TargetKindPayment       = modelwire.TargetKindPayment
	TargetKindCredential    = modelwire.TargetKindCredential
	TargetKindSettings      = modelwire.TargetKindSettings
	TargetKindGeneric       = modelwire.TargetKindGeneric
)

// Evaluator outcomes.
const (
	OutcomeAllow      = modelwire.OutcomeAllow
	OutcomeAllowAudit = modelwire.OutcomeAllowAudit
	OutcomeConfirm    = modelwire.OutcomeConfirm
	OutcomeIsolate    = modelwire.OutcomeIsolate
	OutcomeDeny       = modelwire.OutcomeDeny
)

// Evaluator reason codes.
const (
	ReasonAllowRead                        = modelwire.ReasonAllowRead
	ReasonAllowOwnerDirect                 = modelwire.ReasonAllowOwnerDirect
	ReasonAllowWorkspaceRead               = modelwire.ReasonAllowWorkspaceRead
	ReasonAllowWorkspaceAutoEdit           = modelwire.ReasonAllowWorkspaceAutoEdit
	ReasonAllowWorkspaceFullAccess         = modelwire.ReasonAllowWorkspaceFullAccess
	ReasonAllowScopedAuto                  = modelwire.ReasonAllowScopedAuto
	ReasonAllowFullDelegation              = modelwire.ReasonAllowFullDelegation
	ReasonAllowPolicyFullDelegationAudited = modelwire.ReasonAllowPolicyFullDelegationAudited
	ReasonAllowAutomationDraftRead         = modelwire.ReasonAllowAutomationDraftRead
	ReasonAllowAutomationRuleMatched       = modelwire.ReasonAllowAutomationRuleMatched
	ReasonAllowAutomationFullDelegation    = modelwire.ReasonAllowAutomationFullDelegation
	ReasonAllowExternalReadOnly            = modelwire.ReasonAllowExternalReadOnly
	ReasonAllowExternalAllowlisted         = modelwire.ReasonAllowExternalAllowlisted
	ReasonAllowExternalFullDelegation      = modelwire.ReasonAllowExternalFullDelegation
	ReasonAllowVaultAutoFill               = modelwire.ReasonAllowVaultAutoFill
	ReasonConfirmWorkspaceWrite            = modelwire.ReasonConfirmWorkspaceWrite
	ReasonConfirmWorkspaceAction           = modelwire.ReasonConfirmWorkspaceAction
	ReasonConfirmHighRisk                  = modelwire.ReasonConfirmHighRisk
	ReasonConfirmPersonalAsk               = modelwire.ReasonConfirmPersonalAsk
	ReasonConfirmScopeExceeded             = modelwire.ReasonConfirmScopeExceeded
	ReasonConfirmAutomationDraft           = modelwire.ReasonConfirmAutomationDraft
	ReasonConfirmVaultNotAllowlisted       = modelwire.ReasonConfirmVaultNotAllowlisted
	ReasonConfirmPolicyMutationEdit        = modelwire.ReasonConfirmPolicyMutationEdit
	ReasonIsolateCredentialOwnerIsolated   = modelwire.ReasonIsolateCredentialOwnerIsolated
	ReasonIsolatePolicyOwnerIsolated       = modelwire.ReasonIsolatePolicyOwnerIsolated
	ReasonDenyNilRegistry                  = modelwire.ReasonDenyNilRegistry
	ReasonDenyUnregisteredAction           = modelwire.ReasonDenyUnregisteredAction
	ReasonDenyInvalidDescriptor            = modelwire.ReasonDenyInvalidDescriptor
	ReasonDenyInvalidTrigger               = modelwire.ReasonDenyInvalidTrigger
	ReasonDenyPolicyMutationTrigger        = modelwire.ReasonDenyPolicyMutationTrigger
	ReasonDenyPolicyMutationDisabled       = modelwire.ReasonDenyPolicyMutationDisabled
	ReasonDenyAutomationRuleNotMatched     = modelwire.ReasonDenyAutomationRuleNotMatched
	ReasonDenyExternalIgnored              = modelwire.ReasonDenyExternalIgnored
	ReasonDenyExternalReadOnlyDraft        = modelwire.ReasonDenyExternalReadOnlyDraft
	ReasonDenyExternalNotAllowlisted       = modelwire.ReasonDenyExternalNotAllowlisted
	ReasonDenyInvalidAutomationTier        = modelwire.ReasonDenyInvalidAutomationTier
	ReasonDenyInvalidExternalTier          = modelwire.ReasonDenyInvalidExternalTier
	ReasonDenyInvalidWorkspaceTier         = modelwire.ReasonDenyInvalidWorkspaceTier
	ReasonDenyInvalidPersonalTier          = modelwire.ReasonDenyInvalidPersonalTier
	ReasonDenyInvalidCredentialTier        = modelwire.ReasonDenyInvalidCredentialTier
	ReasonDenyPersonalDisabled             = modelwire.ReasonDenyPersonalDisabled
	ReasonDenyCredentialDisabled           = modelwire.ReasonDenyCredentialDisabled
	ReasonDenyInheritedCeiling             = modelwire.ReasonDenyInheritedCeiling
)
