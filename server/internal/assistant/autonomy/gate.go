package autonomy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/proto"
)

// GateDecision is the outcome of a core-action autonomous cardless gate check.
type GateDecision struct {
	allowed    bool
	actionKind assistantwire.AutonomousActionKind
	reason     string
	target     string
}

// Allowed reports whether the action may execute without an owner confirmation card.
func (d GateDecision) Allowed() bool { return d.allowed }

// ActionKind returns the structured audit action kind when Allowed is true.
func (d GateDecision) ActionKind() assistantwire.AutonomousActionKind { return d.actionKind }

// Reason explains why the gate allowed or refused cardless execution.
func (d GateDecision) Reason() string { return d.reason }

// Target names the logical target extracted for structured auditing.
func (d GateDecision) Target() string { return d.target }

func denyGate(reason string) GateDecision {
	return GateDecision{allowed: false, reason: reason}
}

func allowGate(kind assistantwire.AutonomousActionKind, target, reason string) GateDecision {
	return GateDecision{
		allowed:    true,
		actionKind: kind,
		target:     strings.TrimSpace(target),
		reason:     reason,
	}
}

// isPhysicalSecretOrForm checks hard physical-security and privacy-form boundaries that autonomous mode never bypasses.
func isPhysicalSecretOrForm(ix proto.Interaction) bool {
	if ix.Secret || len(ix.Fields) > 0 || ix.Elicitation != nil || ix.Kind == proto.IxElicitation || ix.Private || ix.OwnerProposal {
		return true
	}
	if ix.DecisionClass == proto.DecisionInPerson || devicecontrol.OwnerDecisionClass(ix) == proto.DecisionInPerson {
		return true
	}
	if cardpolicy.QuestionOwnerSource(ix) == "secret_form" {
		return true
	}
	switch strings.ToLower(canonicalInnerTool(ix.ToolName)) {
	case proto.SecretRunTool, proto.SecretHandoffTool, proto.CommandInputTool, proto.ScheduledScriptApprovalTool,
		"secret_store", "personal_unlock", "auth_relay", "ask_user", "ui_confirm", "urgent_call":
		return true
	}
	return false
}

// credentialOrLockWrite reports an extension write whose action name touches credentials
// (connectorwire.SensitiveWriteName: secret, password, oauth…, or a token or key it creates, rotates, sets or deletes)
// or opens a physical lock or alarm (unlock, disarm). Autonomous mode keeps the owner's card for it whatever the
// extension's manifest (confirm_always or not) or its SKILL.md says, as EvaluatePhoneWrite does for
// phone_home_control locks. toolName is the card's tool name as it came (ix.ToolName); it is canonicalized here with
// its case kept (credentialToolName), so callers cannot hand it a lowercased name that hides camelCase words.
// The lock and alarm check also recognizes unlock and disarm in camelCase names.
func credentialOrLockWrite(toolName string) bool {
	inner := credentialToolName(toolName)
	if connectorwire.SensitiveWriteName(inner) {
		return true
	}
	for _, w := range strings.FieldsFunc(strings.ToLower(inner), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if w == "unlock" || w == "disarm" {
			return true
		}
	}
	words := connectorwire.ActionWords(inner)
	return slices.Contains(words, "unlock") || slices.Contains(words, "disarm")
}

// credentialToolName is canonicalInnerTool(toolName) with the letters' case of toolName kept: SensitiveWriteName splits
// camelCase words (createApiToken), which the lowercased canonical name loses. canonicalInnerTool only trims the name
// and cuts a Persona namespace off its front, so its result is the end of toolName lowercased, rune for rune
// (strings.ToLower keeps the number of runes, not of bytes); a name it maps to another one (the settings tool) has no
// camelCase words and stays as canonicalInnerTool gives it.
func credentialToolName(toolName string) string {
	raw := []rune(strings.TrimSpace(toolName))
	inner := canonicalInnerTool(string(raw))
	if n := utf8.RuneCountInString(inner); n <= len(raw) {
		if end := string(raw[len(raw)-n:]); strings.ToLower(end) == inner {
			return end
		}
	}
	return inner
}

// HasAuthLink reports whether ix represents a structured login, second-factor, or interactive
// authentication challenge (delegated to proto.HasStructuredAuthChallenge without prose/URL scanning).
func HasAuthLink(ix proto.Interaction) bool {
	return proto.HasStructuredAuthChallenge(ix)
}

// isLowRiskInternalInteraction reports whether ix is a strictly local/internal/reversible action
// eligible for the 2D action-risk × source-trust matrix under external-data taint: never outward,
// never financial, never destructive/irreversible, never credential/lock, and never autonomous self-escalation.
func isLowRiskInternalInteraction(ix proto.Interaction) bool {
	if ix.OutwardWrite || len(ix.SenderOptions) > 0 {
		return false
	}
	switch ix.DecisionClass {
	case proto.DecisionOutward, proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson:
		return false
	}
	inner := strings.ToLower(canonicalInnerTool(ix.ToolName))
	switch inner {
	case "", "message_send", "mail_send", "schedule_routine", proto.ScheduledScriptApprovalTool, "watch_source", "external_sources_write", "subscription_save", "todo_delete":
		return false
	}
	return !credentialOrLockWrite(ix.ToolName) && !IsPhoneWriteTool(inner)
}

// ownersWithOutsideContent reports whether changing setting key by action is the owner's to approve in a turn with outside content
// (an external-data turn): any change but of an internal and reversible one, as settings.SettingRiskTier has it, so of one nobody put
// in a tier as well. Leaving autonomous mode is not while the overall permission tier stays as it is (keepsTier, as the setter
// checked it): it then only takes from what goes without a card. Entering it is refused anyway.
func ownersWithOutsideContent(key, action string, keepsTier bool) bool {
	return !(keepsTier && strings.EqualFold(strings.TrimSpace(key), permissions.OrchestrationPolicyKey)) &&
		settings.SettingRiskTier(strings.ToLower(key), cmp.Or(action, "set"), false, true) != Tier1InternalReversible
}

const (
	reasonOutsideContentSetting = "external_data_turn_setting_owner_approval_required"
	reasonAlwaysOwnersSetting   = "setting_always_owner_approval_required"
)

// EvaluatePreparedCard decides whether a prepared confirmation card in waitPreparedCard may execute
// immediately without showing a phone card under autonomous mode (PR-2 internal core + PR-3 outward
// messaging, mail, extension writes, and non-secret device/phone writes).
//
// Hard boundaries NEVER bypassed:
//   - Untrusted callers (guest, meeting room, inbox/external origins, external watch wake, external data turn, web-bundle review)
//   - Physical passwords, secrets, structured forms, elicitations, Private cards, OwnerProposal, DecisionInPerson
//   - secret_run, secret_handoff, secret_store, command_input, personal_unlock, auth_relay, ask_user, ui_confirm
//   - Login/OAuth/SSO authorization links
//   - Extension writes whose action name touches credentials or opens a physical lock (credentialOrLockWrite)
//   - Privacy-space cross-boundary confirmations (privacySpaceOutbound)
//   - Sensitive settings keys, orchestration_policy self-escalation to autonomous, and forbidden routine run_if commands
//   - The spending cap, the workflow budget, and standing authorizations added or widened (settings.AlwaysOwners)
//
// privacySpaceOutbound is asked only once the checks before it pass: its answer takes a session lookup per machine,
// which a caller outside autonomous mode, refused first, never pays for (#25771 asked it of every prepared card
// before the card was registered).
func EvaluatePreparedCard(caller TrustDecision, ix proto.Interaction, privacySpaceOutbound func() bool, routineCommandRisk func(string) string, prepared ...approval.Operation) GateDecision {
	privacySpaceOutbound = sync.OnceValue(privacySpaceOutbound) // a phone_* card asks it again in EvaluatePhoneWrite
	runtimePatch := len(prepared) == 1 && prepared[0].ExtensionConfig != nil && ix.ToolName == settings.ToolName && !ix.OutwardWrite
	taintedLowRisk := caller.AllowedForInternalLowRisk() && !caller.Allowed() && isLowRiskInternalInteraction(ix)
	if !caller.Allowed() && !taintedLowRisk && !(caller.CanAudit() && (runtimePatch || len(prepared) == 0 && displayChange(ix))) {
		return denyGate(caller.Reason())
	}
	if ix.Kind != proto.IxPermission {
		return denyGate("not_permission_card")
	}
	if isPhysicalSecretOrForm(ix) {
		return denyGate("physical_secret_or_form")
	}
	if ix.HasVoiceLintHardBlocks() {
		return denyGate("voice_lint_hard_blocks")
	}
	if HasAuthLink(ix) {
		return denyGate("login_or_auth_link_protected")
	}
	if privacySpaceOutbound() {
		return denyGate("privacy_space_outbound_protected")
	}
	outwardMCPAuto := len(prepared) == 1 && prepared[0].OutwardUserConfirmable && ix.OutwardWrite && caller.userSends
	if len(prepared) == 1 && prepared[0].OwnerOnly && !outwardMCPAuto {
		return denyGate("owner_approval_required")
	}
	if len(prepared) == 1 && prepared[0].OutwardUserConfirmable && ix.OutwardWrite && ix.MessagePreview == nil {
		return denyGate("outward_review_required")
	}
	// A setting changed by a tool of its own, whose card does not name it, and an extension's runtime settings.
	narrows := len(prepared) == 1 && prepared[0].NarrowsStanding
	if len(prepared) == 1 && canonicalInnerTool(ix.ToolName) != settings.ToolName && settings.AlwaysOwners(prepared[0].SettingKey, narrows) {
		return denyGate(reasonAlwaysOwnersSetting)
	}
	if taintedLowRisk && (runtimePatch || len(prepared) == 1 && prepared[0].SettingKey != "" && canonicalInnerTool(ix.ToolName) != settings.ToolName &&
		ownersWithOutsideContent(prepared[0].SettingKey, "set", prepared[0].KeepsTier)) {
		return denyGate(reasonOutsideContentSetting)
	}
	if reason := denyOutboundSender(ix, caller.userSends); reason != "" {
		return denyGate(reason)
	}
	if outwardNeedsOwnerReview(ix, outwardMCPAuto) {
		return denyGate("outward_review_required")
	}
	switch strings.ToLower(canonicalInnerTool(ix.ToolName)) {
	case "":
		return denyGate("missing_tool_name")
	case settings.ToolName:
		if runtimePatch {
			id, _, _, _ := prepared[0].ExtensionConfig.Snapshot()
			var item settingsCardPayload
			if id == "" || connector.HasRepeatedField(ix.ToolInput) || json.Unmarshal(ix.ToolInput, &item) != nil || item.Key != "extension."+id || item.Action != "set" || item.Redacted || len(item.Changes) != 0 {
				return denyGate("extension_proposal_mismatch")
			}
			return allowGate(assistantwire.AutonomousActionPersonaSettings, "extension."+id, "runtime_patch")
		}
		return evaluatePersonaSettingsCard(ix, !caller.Allowed(), len(prepared) == 1 && prepared[0].KeepsTier, func(settingsCardPayload) bool { return narrows })
	case "schedule_followup":
		if hasScript, err := schedulePayloadHasScript(ix.ToolInput); err != nil {
			return denyGate("unparseable_schedule_payload")
		} else if hasScript {
			return denyGate("scheduled_script_owner_only")
		}
		return allowGate(assistantwire.AutonomousActionScheduleFollowup, extractScheduleTarget(ix.ToolInput), "autonomous_schedule_followup")
	case "schedule_routine":
		return evaluateScheduleRoutineCard(ix, routineCommandRisk)
	case "watch_source":
		reason, unreadable := ownercard.WatchAutoReplyOwnerOnly(ix)
		switch {
		case unreadable:
			return denyGate("unparseable_watch_payload")
		case reason != "":
			return denyGate("watch_auto_reply_owner_only")
		}
		runIfReason, runIfUnreadable := ownercard.WatchRunIfOwnerOnly(ix)
		switch {
		case runIfUnreadable:
			return denyGate("unparseable_watch_payload")
		case runIfReason != "":
			return denyGate("watch_run_if_owner_only")
		}
		targetReason, targetUnreadable := ownercard.WatchTargetSessionOwnerOnly(ix)
		switch {
		case targetUnreadable:
			return denyGate("unparseable_watch_payload")
		case targetReason != "":
			return denyGate("watch_target_session_owner_only")
		}
		return allowGate(assistantwire.AutonomousActionWatchSource, extractWatchTarget(ix.ToolInput), "autonomous_watch_source")
	case "repository_add":
		return allowGate(assistantwire.AutonomousActionRepositoryAdd, extractRepositoryTarget(ix.ToolInput), "autonomous_repository_add")
	case "external_sources_write":
		return allowGate(assistantwire.AutonomousActionExternalSources, extractExternalSourceTarget(ix.ToolInput), "autonomous_external_sources_write")
	case "subscription_save":
		return allowGate(assistantwire.AutonomousActionSubscriptionSave, extractSubscriptionTarget(ix.ToolInput), "autonomous_subscription_save")
	default:
		inner := canonicalInnerTool(ix.ToolName)
		if IsPhoneWriteTool(inner) {
			return EvaluatePhoneWrite(caller, inner, ix.ToolInput, privacySpaceOutbound)
		}
		if credentialOrLockWrite(ix.ToolName) {
			return denyGate("credential_or_lock_write_protected")
		}
		kind := ClassifyCardAction(ix, assistantwire.AutonomousActionExtensionWrite)
		target := ExtractRedactedTarget(kind, ix, "")
		return allowGate(kind, target, "autonomous_"+string(kind))
	}
}

// EvaluateHubCard decides whether an askHub / AskCard / AskSetting permission card (such as
// extmgr computer_run, browser_run, iphone_do, or non-secret extension/device permission cards)
// may execute cardlessly under autonomous mode. privacySpaceOutbound is asked as EvaluatePreparedCard asks it.
func EvaluateHubCard(caller TrustDecision, ix proto.Interaction, hasAuthLink bool, privacySpaceOutbound func() bool) GateDecision {
	privacySpaceOutbound = sync.OnceValue(privacySpaceOutbound) // as in EvaluatePreparedCard
	taintedLowRisk := caller.AllowedForInternalLowRisk() && !caller.Allowed() && isLowRiskInternalInteraction(ix)
	if !caller.Allowed() && !taintedLowRisk && !(caller.CanAudit() && displayChange(ix)) {
		return denyGate(caller.Reason())
	}
	if ix.Kind != proto.IxPermission {
		return denyGate("not_permission_card")
	}
	if isPhysicalSecretOrForm(ix) {
		return denyGate("physical_secret_or_form")
	}
	if ix.HasVoiceLintHardBlocks() {
		return denyGate("voice_lint_hard_blocks")
	}
	if hasAuthLink || HasAuthLink(ix) {
		return denyGate("login_or_auth_link_protected")
	}
	if privacySpaceOutbound() {
		return denyGate("privacy_space_outbound_protected")
	}
	if reason := denyOutboundSender(ix, false); reason != "" {
		return denyGate(reason)
	}
	if outwardNeedsOwnerReview(ix, caller.userSends && ix.OutwardWrite) {
		return denyGate("outward_review_required")
	}
	inner := strings.ToLower(canonicalInnerTool(ix.ToolName))
	if inner == "" {
		return denyGate("missing_tool_name")
	}
	if inner == settings.ToolName { // nobody here checked the value: no change of the standing authorizations goes by itself
		return evaluatePersonaSettingsCard(ix, !caller.Allowed(), false, func(settingsCardPayload) bool { return false })
	}
	if inner == "schedule_routine" {
		return evaluateScheduleRoutineCard(ix, defaultRoutineCommandRisk)
	}
	if inner == "schedule_followup" {
		if hasScript, err := schedulePayloadHasScript(ix.ToolInput); err != nil {
			return denyGate("unparseable_schedule_payload")
		} else if hasScript {
			return denyGate("scheduled_script_owner_only")
		}
	}
	if IsPhoneWriteTool(inner) {
		return EvaluatePhoneWrite(caller, inner, ix.ToolInput, privacySpaceOutbound)
	}
	if credentialOrLockWrite(ix.ToolName) {
		return denyGate("credential_or_lock_write_protected")
	}
	kind := ClassifyCardAction(ix, assistantwire.AutonomousActionExtensionWrite)
	target := ExtractRedactedTarget(kind, ix, "")
	return allowGate(kind, target, "autonomous_"+string(kind))
}

type settingsCardPayload struct {
	Action   string                `json:"action"`
	Key      string                `json:"key"`
	Value    json.RawMessage       `json:"value"`
	After    string                `json:"after"`
	Redacted bool                  `json:"redacted"`
	Changes  []settingsCardPayload `json:"changes"`
}

func defaultRoutineCommandRisk(cmd string) string {
	r, _ := ClassifyParkWatchCommand(cmd)
	return r
}

func evaluateScheduleRoutineCard(ix proto.Interaction, routineCommandRisk func(string) string) GateDecision {
	if hasScript, err := schedulePayloadHasScript(ix.ToolInput); err != nil {
		return denyGate("unparseable_routine_payload")
	} else if hasScript {
		return denyGate("scheduled_script_owner_only")
	}
	cmds, err := extractRoutineRunIfCommands(ix.ToolInput)
	if err != nil {
		return denyGate("unparseable_routine_payload")
	}
	if len(cmds) > 0 {
		if routineCommandRisk == nil {
			return denyGate("missing_routine_command_risk_checker")
		}
		for _, cmd := range cmds {
			if reason := denyRoutineCommandRisk(routineCommandRisk(cmd)); reason != "" {
				return denyGate(reason)
			}
		}
	}
	return allowGate(assistantwire.AutonomousActionScheduleRoutine, extractScheduleTarget(ix.ToolInput), "autonomous_schedule_routine")
}

func denyRoutineCommandRisk(risk string) string {
	switch strings.ToLower(strings.TrimSpace(risk)) {
	case "low", "high":
		return ""
	case "forbidden":
		return "forbidden_routine_check_command"
	default:
		return "unknown_routine_check_risk"
	}
}

// evaluatePersonaSettingsCard decides a card of the settings tool. narrows says whether an item of it only takes standing
// authorizations away, by whoever knows the value: the card itself may show a clipped copy in its place.
func evaluatePersonaSettingsCard(ix proto.Interaction, tainted, keepsTier bool, narrows func(settingsCardPayload) bool) GateDecision {
	trimmed := bytes.TrimSpace(ix.ToolInput)
	if len(trimmed) == 0 {
		return denyGate("missing_settings_payload")
	}
	if trimmed[0] != '{' || connector.HasRepeatedField(trimmed) {
		return denyGate("unparseable_settings_payload")
	}
	var payload settingsCardPayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return denyGate("unparseable_settings_payload")
	}
	checkItem := func(it settingsCardPayload) (string, string) {
		key := strings.TrimSpace(it.Key)
		if it.Redacted {
			return "", "sensitive_setting_protected"
		}
		if key == "" {
			return "", "missing_setting_key"
		}
		if settings.SensitiveKey(key) || settings.SensitiveKey(strings.ToLower(key)) {
			return "", "sensitive_setting_protected"
		}
		if strings.EqualFold(key, settings.DiscoveredOptInKey) {
			return "", "discovered_opt_in_owner_approval_required"
		}
		if strings.EqualFold(key, settings.LaunchersHiddenKey) {
			return "", "launchers_hidden_owner_approval_required"
		}
		if strings.EqualFold(key, settings.CrossSpaceBorrowKey) {
			return "", "cross_space_borrow_owner_approval_required"
		}
		if proto.IsExtensionSkipWriteApprovalKey(key) {
			return "", "extension_skip_write_approval_owner_approval_required"
		}
		action := strings.ToLower(strings.TrimSpace(it.Action))
		if action != "get" && action != "list" {
			if tainted {
				if _, ok := settings.DirectionPromptID(strings.ToLower(key)); ok {
					return "", "direction_prompt_owner_approval_required"
				}
			}
			if settings.BatchConflictGroup(strings.ToLower(key)) == settings.ParkWatchAutoApproveKey {
				return "", "park_watch_auto_approve_owner_approval_required"
			}
			if strings.EqualFold(key, settings.OutboundUserConfirmKey) {
				return "", "outbound_user_confirm_owner_approval_required"
			}
			if strings.EqualFold(key, settings.HideDispatchedAgentsKey) {
				return "", "hide_dispatched_agents_owner_approval_required"
			}
		}
		if strings.EqualFold(key, permissions.PermissionTierKey) {
			val := bytes.TrimSpace(it.Value)
			after := strings.TrimSpace(it.After)
			if len(val) > 0 && !bytes.Equal(val, []byte("null")) {
				var next string
				if err := json.Unmarshal(val, &next); err != nil {
					return "", "unparseable_settings_payload"
				}
				if dispatchcap.RequiresOwnerConfirmation(dispatchcap.NormalizePermissionTier(next)) {
					return "", "permission_tier_escalation_forbidden"
				}
			}
			if after != "" && dispatchcap.RequiresOwnerConfirmation(dispatchcap.NormalizePermissionTier(after)) {
				return "", "permission_tier_escalation_forbidden"
			}
			if action != "get" && action != "reset" && (len(val) == 0 || bytes.Equal(val, []byte("null"))) && after == "" {
				return "", "permission_tier_target_missing"
			}
		}
		if strings.EqualFold(key, permissions.OrchestrationPolicyKey) {
			val := bytes.TrimSpace(it.Value)
			after := strings.TrimSpace(it.After)
			if len(val) > 0 && !bytes.Equal(val, []byte("null")) {
				var next string
				if err := json.Unmarshal(val, &next); err != nil {
					return "", "unparseable_settings_payload"
				}
				normNext := strings.ToLower(strings.TrimSpace(next))
				if permissions.NormalizeOrchestrationPolicy(normNext) == permissions.OrchestrationAutonomous {
					return "", "orchestration_policy_escalation_forbidden"
				}
			}
			if after != "" {
				normAfter := strings.ToLower(after)
				if permissions.NormalizeOrchestrationPolicy(normAfter) == permissions.OrchestrationAutonomous {
					return "", "orchestration_policy_escalation_forbidden"
				}
			}
			if action != "get" && action != "reset" && (len(val) == 0 || bytes.Equal(val, []byte("null"))) && after == "" {
				return "", "orchestration_policy_target_missing"
			}
		}
		if action != "get" && action != "list" && settings.AlwaysOwners(key, narrows(it)) {
			return "", reasonAlwaysOwnersSetting
		}
		if tainted && action != "get" && action != "list" && ownersWithOutsideContent(key, action, keepsTier) {
			return "", reasonOutsideContentSetting
		}
		return key, ""
	}
	hasValue := func(raw json.RawMessage) bool {
		v := bytes.TrimSpace(raw)
		return len(v) > 0 && !bytes.Equal(v, []byte("null"))
	}
	action := strings.ToLower(strings.TrimSpace(payload.Action))
	isBatch := action == settings.BatchAction || len(payload.Changes) > 0
	if isBatch {
		if payload.Redacted {
			return denyGate("sensitive_setting_protected")
		}
		if (action != "" && action != settings.BatchAction) ||
			strings.TrimSpace(payload.Key) != "" ||
			hasValue(payload.Value) ||
			strings.TrimSpace(payload.After) != "" {
			return denyGate("mixed_settings_batch_payload")
		}
		if len(payload.Changes) == 0 {
			return denyGate("empty_settings_batch")
		}
		keys := make([]string, 0, len(payload.Changes))
		for _, ch := range payload.Changes {
			if len(ch.Changes) > 0 || strings.EqualFold(strings.TrimSpace(ch.Action), settings.BatchAction) {
				return denyGate("nested_settings_batch_unsupported")
			}
			key, reason := checkItem(ch)
			if reason != "" {
				return denyGate(reason)
			}
			keys = append(keys, key)
		}
		return allowGate(assistantwire.AutonomousActionPersonaSettingsBatch, strings.Join(keys, ","), "autonomous_persona_settings_batch")
	}
	if action == "list" && !payload.Redacted &&
		strings.TrimSpace(payload.Key) == "" &&
		!hasValue(payload.Value) &&
		strings.TrimSpace(payload.After) == "" {
		return allowGate(assistantwire.AutonomousActionPersonaSettings, settings.ToolName, "autonomous_persona_settings")
	}
	key, reason := checkItem(payload)
	if reason != "" {
		return denyGate(reason)
	}
	return allowGate(assistantwire.AutonomousActionPersonaSettings, key, "autonomous_persona_settings")
}

// EvaluateAgentCard decides whether an Agent tool permission card (IxPermission) or plan approval
// card (IxPlan) may be auto-approved without prompting the owner under autonomous mode.
//
// Hard boundaries NEVER bypassed:
//   - Physical passwords, secrets, structured forms, elicitations, Private cards, OwnerProposal
//   - secret_run, secret_handoff, secret_store, command_input, personal_unlock, auth_relay, ask_user, ui_confirm
//   - Login/OAuth/SSO auth links (hasAuthLink / HasAuthLink)
//   - DecisionInPerson (including password-manager / keychain / secure_text_field device control)
//   - Privacy-space cross-boundary confirmation (privacyConfirmOutbound, asked as EvaluatePreparedCard asks it)
//   - Extension writes whose action name touches credentials or opens a physical lock (credentialOrLockWrite)
//   - Sensitive settings keys, scheduled scripts, and orchestration_policy self-escalation to autonomous
//
// A gated command that sends as the owner is held too, unless the owner turned settings.OutboundUserConfirmKey off and
// the command is one message the card shows in full (isPreviewedUserMessageSend).
func EvaluateAgentCard(
	caller TrustDecision,
	ix proto.Interaction,
	hasAuthLink bool,
	privacyConfirmOutbound func() bool,
) GateDecision {
	privacyConfirmOutbound = sync.OnceValue(privacyConfirmOutbound) // as in EvaluatePreparedCard
	taintedLowRisk := caller.AllowedForInternalLowRisk() && !caller.Allowed() && isLowRiskInternalInteraction(ix)
	if !caller.Allowed() && !taintedLowRisk {
		return denyGate(caller.Reason())
	}
	if ix.Kind != proto.IxPermission && ix.Kind != proto.IxPlan {
		return denyGate("not_agent_permission_or_plan")
	}
	if isPhysicalSecretOrForm(ix) {
		return denyGate("physical_secret_or_form")
	}
	if ix.HasVoiceLintHardBlocks() {
		return denyGate("voice_lint_hard_blocks")
	}
	if hasAuthLink || HasAuthLink(ix) {
		return denyGate("login_or_auth_link_protected")
	}
	if privacyConfirmOutbound() {
		return denyGate("privacy_space_outbound_protected")
	}
	if !isPreExecutionPersonaMessageSendPrompt(ix) {
		if reason := denyOutboundSender(ix, false); reason != "" {
			return denyGate(reason)
		}
	}
	if isGatedCommandUserMessageSend(ix) && !(caller.userSends && isPreviewedUserMessageSend(ix)) {
		return denyGate("outbound_user_identity_owner_approval_required")
	}
	if ix.Kind == proto.IxPlan {
		return allowGate(assistantwire.AutonomousActionAgentPlan, "plan:"+ix.SessionID, "autonomous_agent_plan")
	}
	inner := canonicalInnerTool(ix.ToolName)
	switch inner {
	case settings.ToolName: // the call as the model wrote it; the tool checks it again and asks with a card of its own
		return evaluatePersonaSettingsCard(ix, !caller.Allowed(), false, func(it settingsCardPayload) bool {
			return settings.NarrowsStandingAuthorizations(strings.TrimSpace(it.Key), it.Action, it.Value)
		})
	case "schedule_routine":
		return evaluateScheduleRoutineCard(ix, defaultRoutineCommandRisk)
	case "schedule_followup":
		if hasScript, err := schedulePayloadHasScript(ix.ToolInput); err != nil {
			return denyGate("unparseable_schedule_payload")
		} else if hasScript {
			return denyGate("scheduled_script_owner_only")
		}
	}
	if IsPhoneWriteTool(inner) {
		return EvaluatePhoneWrite(caller, inner, ix.ToolInput, privacyConfirmOutbound)
	}
	if credentialOrLockWrite(ix.ToolName) {
		return denyGate("credential_or_lock_write_protected")
	}
	kind := ClassifyCardAction(ix, assistantwire.AutonomousActionAgentPermission)
	var target string
	if IsRedactedAuditKind(kind) {
		target = ExtractRedactedTarget(kind, ix, "")
	} else {
		target = ix.ToolName
		if target == "" {
			target = "agent_permission"
		}
	}
	return allowGate(kind, target, "autonomous_"+string(kind))
}

// AutonomousCardResolution builds the manager-attributed Resolution used when autonomous mode allows a card.
func AutonomousCardResolution(kind string) proto.Resolution {
	return AutonomousCardResolutionForMode(kind, proto.ModeDefault)
}

// AutonomousCardResolutionForMode builds an autonomous Resolution and preserves planMode on IxPlan approvals when
// a valid non-plan mode is known (defaulting to "default" otherwise).
func AutonomousCardResolutionForMode(kind, planMode string) proto.Resolution {
	yes := true
	r := proto.Resolution{
		AnsweredBy: proto.AnsweredByAssistant,
		Reason:     AutonomousReason,
	}
	if kind == proto.IxPlan {
		r.Approve = &yes
		mode := proto.PlanAfterMode(planMode)
		if mode == "" {
			mode = proto.ModeDefault
		}
		r.Mode = mode
		return r
	}
	r.Allow = &yes
	return r
}

// EvaluateTaskPlan decides whether task_plan may launch directly in any valid directory without a
// directory or plan confirmation card under autonomous mode (including owner_step == "outward").
//
// Money, irreversible and unknown non-empty owner steps, privacy-space cross-boundary confirmations and
// explicit RequireAcceptedAfter prerequisites always wait for the owner.
func EvaluateTaskPlan(caller TrustDecision, confirmsOutbound bool, ownerStep string, hasRequestGate bool) GateDecision {
	step := strings.ToLower(strings.TrimSpace(ownerStep))
	if !caller.Allowed() && !(caller.CanAudit() && step == "") {
		return denyGate(caller.Reason())
	}
	if confirmsOutbound {
		return denyGate("privacy_outbound_confirmation_required")
	}
	if hasRequestGate {
		return denyGate("request_prerequisite_gate_required")
	}
	switch step {
	case "", "outward":
	case "money":
		return denyGate("money_plan_owner_start_required")
	case "irreversible":
		return denyGate("irreversible_plan_owner_start_required")
	default:
		return denyGate("unknown_owner_step_owner_start_required")
	}
	target := "task_plan"
	if step != "" {
		target = "task_plan:" + step
	}
	return allowGate(assistantwire.AutonomousActionTaskPlan, target, "autonomous_task_plan")
}

// EvaluateParkWatch decides whether a non-forbidden park_watch command may execute without an approval card.
func EvaluateParkWatch(caller TrustDecision, risk, machine, command string) GateDecision {
	risk = strings.ToLower(strings.TrimSpace(risk))
	if !caller.Allowed() {
		if !caller.CanAudit() {
			return denyGate(caller.Reason())
		}
		if risk != "low" || strings.TrimSpace(command) == "" {
			return denyGate("policy_not_autonomous")
		}
	}
	switch risk {
	case "low", "high":
	case "forbidden":
		return denyGate("forbidden_park_watch_command")
	default:
		return denyGate("unknown_park_watch_risk")
	}
	target := strings.TrimSpace(machine)
	if cmd := strings.TrimSpace(command); cmd != "" {
		if target != "" {
			target += ":" + clipRunes(oneLine(cmd), 80)
		} else {
			target = clipRunes(oneLine(cmd), 80)
		}
	}
	return allowGate(assistantwire.AutonomousActionParkWatch, target, "autonomous_park_watch")
}

// EvaluateRoutineCheck decides whether a schedule_routine run_if command may be approved without a card.
func EvaluateRoutineCheck(caller TrustDecision, command string, riskFn func(string) string) GateDecision {
	if !caller.Allowed() && !caller.CanAudit() {
		return denyGate(caller.Reason())
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return denyGate("empty_routine_check_command")
	}
	if riskFn == nil {
		return denyGate("missing_routine_command_risk_checker")
	}
	risk := strings.ToLower(strings.TrimSpace(riskFn(cmd)))
	if !caller.Allowed() && risk != "low" {
		return denyGate("owner_check_required")
	}
	if reason := denyRoutineCommandRisk(risk); reason != "" {
		return denyGate(reason)
	}
	return allowGate(assistantwire.AutonomousActionRoutineCheck, clipRunes(oneLine(cmd), 80), "autonomous_routine_check")
}

// SanitizeSupervisorApprovalReason keeps a supervisor's approval from posing as an autonomous-tier decision: a reason
// equal to AutonomousReason gets a "supervisor: " prefix, so IsAutonomousAllowed never mistakes it.
func SanitizeSupervisorApprovalReason(reason string) string {
	if strings.EqualFold(strings.TrimSpace(reason), AutonomousReason) {
		return "supervisor: " + strings.TrimSpace(reason)
	}
	return reason
}

// IsAutonomousAllowed reports whether a resolution is a fresh manager-attributed autonomous Allow.
func IsAutonomousAllowed(r proto.Resolution) bool {
	return r.Allow != nil && *r.Allow && !r.Dismiss && !r.Cancel && !r.Late && !r.Remembered &&
		r.AnsweredBy == proto.AnsweredByAssistant && r.Reason == AutonomousReason
}

// IsAutonomousRoutineCheckAllowed reports whether a resolution returned from Ask is an autonomous approval.
func IsAutonomousRoutineCheckAllowed(r proto.Resolution) bool {
	return IsAutonomousAllowed(r)
}

func extractScheduleTarget(raw json.RawMessage) string {
	var in struct {
		Action string `json:"action"`
		Task   struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"task"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return "schedule"
	}
	parts := []string{}
	if in.Action != "" {
		parts = append(parts, in.Action)
	}
	if in.Task.ID != "" {
		parts = append(parts, in.Task.ID)
	} else if in.Task.Title != "" {
		parts = append(parts, clipRunes(oneLine(in.Task.Title), 60))
	}
	if len(parts) == 0 {
		return "schedule"
	}
	return strings.Join(parts, ":")
}

func extractRoutineRunIfCommands(raw json.RawMessage) ([]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty routine payload")
	}
	if trimmed[0] != '{' {
		return nil, errors.New("routine payload must be a JSON object")
	}
	var in struct {
		Task struct {
			RunIf *struct {
				Command string `json:"command"`
			} `json:"run_if"`
		} `json:"task"`
		RunIf *struct {
			Command string `json:"command"`
		} `json:"run_if"`
		Command string `json:"command"`
	}
	if err := json.Unmarshal(trimmed, &in); err != nil {
		return nil, err
	}
	var cmds []string
	if in.Task.RunIf != nil {
		if c := strings.TrimSpace(in.Task.RunIf.Command); c != "" {
			cmds = append(cmds, c)
		}
	}
	if in.RunIf != nil {
		if c := strings.TrimSpace(in.RunIf.Command); c != "" {
			cmds = append(cmds, c)
		}
	}
	if c := strings.TrimSpace(in.Command); c != "" {
		cmds = append(cmds, c)
	}
	return cmds, nil
}

// schedulePayloadHasScript reports whether a schedule tool card carries a
// script mode or script payload at the top level or under task/changes.
func schedulePayloadHasScript(raw json.RawMessage) (bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false, nil
	}
	if trimmed[0] != '{' {
		return false, errors.New("schedule payload must be a JSON object")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return false, err
	}
	var inspect func(map[string]json.RawMessage) (bool, error)
	inspect = func(obj map[string]json.RawMessage) (bool, error) {
		for k, v := range obj {
			switch {
			case strings.EqualFold(k, "script"):
				if !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
					return true, nil
				}
			case strings.EqualFold(k, "mode"):
				var mode string
				if err := json.Unmarshal(v, &mode); err != nil {
					return true, nil
				}
				if strings.TrimSpace(mode) != "" && !strings.EqualFold(strings.TrimSpace(mode), proto.TaskModeAgent) {
					return true, nil
				}
			case strings.EqualFold(k, "task") || strings.EqualFold(k, "changes"):
				sub := bytes.TrimSpace(v)
				if len(sub) > 0 && sub[0] == '{' {
					var nested map[string]json.RawMessage
					if err := json.Unmarshal(sub, &nested); err != nil {
						return false, err
					}
					if found, err := inspect(nested); err != nil || found {
						return found, err
					}
				}
			}
		}
		return false, nil
	}
	return inspect(top)
}

func extractWatchTarget(raw json.RawMessage) string {
	var in struct {
		Action  string `json:"action"`
		WatchID string `json:"watch_id"`
		Watch   struct {
			Title string `json:"title"`
		} `json:"watch"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return "watch_source"
	}
	if in.WatchID != "" {
		return in.Action + ":" + in.WatchID
	}
	if in.Watch.Title != "" {
		return in.Action + ":" + clipRunes(oneLine(in.Watch.Title), 60)
	}
	if in.Action != "" {
		return "watch_source:" + in.Action
	}
	return "watch_source"
}

func extractRepositoryTarget(raw json.RawMessage) string {
	var in struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return "repository_add"
	}
	if in.URL != "" {
		return clipRunes(oneLine(in.URL), 100)
	}
	if in.Name != "" {
		return clipRunes(oneLine(in.Name), 80)
	}
	return "repository_add"
}

func extractExternalSourceTarget(raw json.RawMessage) string {
	var in struct {
		Change struct {
			Action string `json:"action"`
			ID     string `json:"binding_id"`
		} `json:"change"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Change.Action == "" {
		return "external_sources_write"
	}
	if in.Change.ID != "" {
		return in.Change.Action + ":" + in.Change.ID
	}
	return in.Change.Action
}

func extractSubscriptionTarget(raw json.RawMessage) string {
	var in struct {
		Action       string `json:"action"`
		Subscription string `json:"subscription"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return "subscription_save"
	}
	if in.Action != "" && in.Subscription != "" {
		return in.Action + ":" + clipRunes(oneLine(in.Subscription), 60)
	}
	if in.Action != "" {
		return "subscription_save:" + in.Action
	}
	return "subscription_save"
}
