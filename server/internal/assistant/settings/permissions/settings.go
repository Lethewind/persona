// Package permissions keeps what the owner lets Agents and the assistant do unasked: the permission tier and the settings
// it drives. A tier, once set, decides the others; a profile from before the tier is read from them.
//
//persona:layer library
package permissions

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// How read-only tasks are kept read-only: by the runtime, or by their prompt alone.
const (
	ReadonlySandbox = "sandbox"
	ReadonlyPrompt  = "prompt"
)

// ErrConfirmRequired refuses a write that would reach full access without the owner's confirmation.
var ErrConfirmRequired = i18n.Err("assistant-profile.full_access_confirmation_required")

// Settings is a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	// DefaultPermissionMode applies to new non-guest conversations and stopped Claude Code resumes without a mode.
	DefaultPermissionMode string `json:"default_permission_mode,omitempty"`
	PermissionTier        string `json:"permission_tier,omitempty"`
	// ReadonlyMode leaves runtime protection unchanged unless the owner opts into prompt-only task constraints.
	ReadonlyMode        string `json:"readonly_mode,omitempty"`
	OrchestrationPolicy string `json:"orchestration_policy,omitempty"`
	// AutoApproveReversibleSettings: nil follows the manager's configuration.
	AutoApproveReversibleSettings *bool `json:"auto_approve_reversible_settings,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// SavedTier is the tier the owner set, "" when they never did.
func (s Settings) SavedTier() string { return s.v.PermissionTier }

// Tier is the tier in force.
func (s Settings) Tier() string {
	return dispatchcap.ResolveGlobalTier(s.v.PermissionTier, s.v.DefaultPermissionMode, s.v.OrchestrationPolicy)
}

// SavedPolicy is the stored orchestration policy, without what the tier makes of it (Policy).
func (s Settings) SavedPolicy() string { return s.v.OrchestrationPolicy }

// SavedAutonomous reports whether SavedPolicy is autonomous.
func (s Settings) SavedAutonomous() bool { return s.v.OrchestrationPolicy == OrchestrationAutonomous }

// Policy is the orchestration policy in force.
func (s Settings) Policy() string {
	return dispatchcap.EffectiveOrchestrationPolicy(s.v.PermissionTier, s.v.OrchestrationPolicy)
}

// Autonomous reports whether Policy is autonomous.
func (s Settings) Autonomous() bool { return s.Policy() == OrchestrationAutonomous }

// DefaultMode is the stored permission mode of new conversations, "" when none is set.
func (s Settings) DefaultMode() string { return s.v.DefaultPermissionMode }

// Readonly is how read-only tasks are kept so, in force. Unset or unknown values keep the guard.
func (s Settings) Readonly() string {
	if s.v.ReadonlyMode == ReadonlyPrompt {
		return ReadonlyPrompt
	}
	return ReadonlySandbox
}

// ReadReadonly reads a new assistant.readonly_mode into mode.
func ReadReadonly(raw json.RawMessage, mode *string) error {
	if err := json.Unmarshal(raw, mode); err != nil || *mode != ReadonlySandbox && *mode != ReadonlyPrompt {
		return i18n.Err("assistant-profile.bad_readonly_mode")
	}
	return nil
}

// SetReadonly saves a mode ReadReadonly accepts.
func (s *Settings) SetReadonly(mode string) { s.v.ReadonlyMode = mode }

// ApprovesReversible reports whether low-risk reversible settings are approved unasked; configured is the manager's own
// configuration, for a profile that says nothing.
func (s Settings) ApprovesReversible(configured bool) bool {
	return dispatchcap.EffectiveReversibleSettings(s.v.PermissionTier, s.v.AutoApproveReversibleSettings, configured)
}

// SavedReversible is a copy of the stored switch, nil when it was never set.
func (s Settings) SavedReversible() *bool {
	if s.v.AutoApproveReversibleSettings == nil {
		return nil
	}
	return new(*s.v.AutoApproveReversibleSettings)
}

// SaveReversible stores the switch.
func (s *Settings) SaveReversible(on *bool) { s.v.AutoApproveReversibleSettings = on }

// Projected is s as the running manager reads it: a set tier replaces the stored mode and policy.
func (s Settings) Projected() Settings {
	if s.v.PermissionTier != "" {
		s.v.DefaultPermissionMode = dispatchcap.EffectiveDefaultPermissionMode(s.v.PermissionTier, s.v.DefaultPermissionMode)
		s.v.OrchestrationPolicy = s.Policy()
	}
	return s
}

// KeepsTier reports whether changing setting key by action to value is a change of the orchestration policy after which
// Tier is what it was before. With a stored tier, leaving autonomous moves it down (SetPolicy).
func (s Settings) KeepsTier(key, action string, value json.RawMessage) bool {
	var next string
	if !strings.EqualFold(strings.TrimSpace(key), OrchestrationPolicyKey) || !strings.EqualFold(action, "set") || json.Unmarshal(value, &next) != nil {
		return false
	}
	before := s.Tier()
	var watch *bool
	s.SetPolicy(NormalizeOrchestrationPolicy(next), &watch)
	return s.Tier() == before
}

// InSync reports whether the tier and everything it drives are stored as it drives them. watch is the switch that
// approves command watches, which the tier drives too and the profile keeps elsewhere.
func (s Settings) InSync(watch *bool) bool {
	tier, ok := dispatchcap.ParsePermissionTier(s.v.PermissionTier)
	if !ok {
		return false
	}
	eff, reversible := dispatchcap.DeriveGlobalEffects(tier), s.v.AutoApproveReversibleSettings
	return strings.TrimSpace(s.v.DefaultPermissionMode) == eff.DefaultPermissionMode() &&
		s.SavedAutonomous() == (eff.OrchestrationPolicy() == OrchestrationAutonomous) &&
		reversible != nil && *reversible == eff.AutoApproveReversibleSettings() && watch != nil && *watch == eff.ParkWatchAutoApprove()
}

// SetTier saves tier and everything it drives, so an older manager never reads a mixed state after a rollback.
func (s *Settings) SetTier(tier string, watch **bool) {
	eff := dispatchcap.DeriveGlobalEffects(tier)
	s.v.PermissionTier, s.v.DefaultPermissionMode, s.v.OrchestrationPolicy = eff.Tier(), eff.DefaultPermissionMode(), eff.OrchestrationPolicy()
	s.v.AutoApproveReversibleSettings, *watch = new(eff.AutoApproveReversibleSettings()), new(eff.ParkWatchAutoApprove())
}

// SetPolicy saves a policy and moves the tier with it: autonomous is full access, and guided ends full access.
func (s *Settings) SetPolicy(policy string, watch **bool) {
	s.v.OrchestrationPolicy = policy
	switch {
	case policy == OrchestrationAutonomous:
		s.SetTier(dispatchcap.TierFullAccess, watch)
	case s.v.PermissionTier == dispatchcap.TierFullAccess:
		s.SetTier(dispatchcap.TierDefault, watch)
	}
}

// SetDefaultMode saves the mode of an older client. With a tier set it is a tier change, and reaching full access that
// way needs confirmed. Without a tier, a legacy autonomous policy already resolves to full access; otherwise a new
// escalation to full access needs the owner's confirmation. A stored full-access value (an old archive included) can
// be saved again unchanged, and the mode-only write never derives orchestration or auto-approval fields.
func (s *Settings) SetDefaultMode(mode string, confirmed bool, watch **bool) error {
	if s.v.PermissionTier == "" {
		if dispatchcap.RequiresOwnerConfirmation(dispatchcap.NormalizePermissionTier(mode)) &&
			!s.Autonomous() && !s.storedModeIsFullAccess() && !confirmed {
			return ErrConfirmRequired
		}
		s.v.DefaultPermissionMode = mode
		return nil
	}
	tier := dispatchcap.NormalizePermissionTier(mode)
	if dispatchcap.RequiresOwnerConfirmation(tier) && s.v.PermissionTier != dispatchcap.TierFullAccess && !confirmed {
		return ErrConfirmRequired
	}
	s.SetTier(tier, watch)
	return nil
}

// storedModeIsFullAccess reports whether the persisted default mode already represents full access, so re-saving the
// same legacy value is not a new escalation.
func (s Settings) storedModeIsFullAccess() bool {
	return dispatchcap.NormalizePermissionTier(s.v.DefaultPermissionMode) == dispatchcap.TierFullAccess
}

// Patch applies what a settings request sends; nil is not sent. A tier decides alone. confirmed is the owner's
// confirmation of full access.
func (s *Settings) Patch(tier, policy, mode *string, confirmed bool, watch **bool) error {
	if tier != nil {
		s.SetTier(*tier, watch)
		return nil
	}
	if policy != nil {
		s.SetPolicy(*policy, watch)
	}
	if mode != nil && *mode != "" {
		return s.SetDefaultMode(*mode, confirmed, watch)
	}
	return nil
}
