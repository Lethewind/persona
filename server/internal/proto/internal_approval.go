package proto

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// InternalMaintenanceApproval identifies the explicit local maintenance operation,
// not an extension-name prefix or a standing authorization. Force remains part of
// the original input; the supervisor must approve each requested rerun.
func InternalMaintenanceApproval(ix Interaction) bool {
	if ix.Kind != IxPermission || ix.ToolName != "enkeep_rerun" || ix.Secret || ix.Private || len(ix.Fields) != 0 || ix.Elicitation != nil || ix.OutwardWrite || ix.DecisionClass.Valid() || ix.OwnerProposal || ix.ApprovalBatchID != "" {
		return false
	}
	var input struct {
		Force bool `json:"force"`
	}
	return bytes.HasPrefix(bytes.TrimSpace(ix.ToolInput), []byte("{")) && json.Unmarshal(ix.ToolInput, &input) == nil
}

// MaintenanceAllowed accepts a fresh explicit supervisor answer only for the
// recognized maintenance operation. Cancellation, expiry and late answers never
// authorize execution. It does not change UserAllowed's owner-only contract.
func MaintenanceAllowed(ix Interaction, r Resolution, now time.Time) bool {
	return InternalMaintenanceApproval(ix) && now.Before(ix.ExpiresAt) && r.AnsweredBy == AnsweredByAssistant &&
		r.Allow != nil && *r.Allow && !r.Cancel && !r.Dismiss && !r.Late && !r.Remembered
}

// IsBotInviteSenderKey reports whether key identifies an explicit bot-invite
// sender option (for example "larkcli:bot_invite"). Bot-invite options mutate
// chat membership and must always require explicit user confirmation — never
// autonomous approval.
func IsBotInviteSenderKey(key SenderKey) bool {
	trimmed := strings.ToLower(strings.TrimSpace(string(key)))
	if trimmed == "" {
		return false
	}
	if trimmed == "bot_invite" {
		return true
	}
	parts := strings.Split(trimmed, ":")
	return len(parts) >= 2 && parts[1] == "bot_invite"
}

// HasStructuredAuthChallenge reports whether ix represents an explicit structured login,
// second-factor, or interactive authentication challenge, without scanning free-text
// summaries or document/message payloads for URL or prose substrings.
func HasStructuredAuthChallenge(ix Interaction) bool {
	if ix.Kind == IxElicitation || ix.Elicitation != nil {
		return true
	}
	tool := strings.ToLower(strings.TrimSpace(ix.ToolName))
	for _, prefix := range []string{"mcp__persona__", "mcp__" + legacyMCPServer + "__", "persona.", legacyMCPServer + "."} {
		if rest, ok := strings.CutPrefix(tool, prefix); ok {
			tool = strings.TrimSpace(rest)
			break
		}
	}
	switch tool {
	case "auth_relay", "personal_unlock":
		return true
	}
	if len(ix.ToolInput) > 0 {
		var payload struct {
			OwnerAction   string `json:"owner_action"`
			AuthChallenge bool   `json:"auth_challenge"`
		}
		if json.Unmarshal(ix.ToolInput, &payload) == nil {
			if payload.AuthChallenge {
				return true
			}
			switch strings.ToLower(strings.TrimSpace(payload.OwnerAction)) {
			case "personal_unlock", "login", "second_factor":
				return true
			}
		}
	}
	return false
}

// AutonomousApprovalEligible reports whether ix satisfies hard physical-security and
// privacy boundaries required before an autonomous manager-attributed Allow may apply.
func AutonomousApprovalEligible(ix Interaction) bool {
	if ix.Kind != IxPermission || ix.Secret || ix.Private || len(ix.Fields) > 0 || ix.Elicitation != nil ||
		ix.OwnerProposal || ix.DecisionClass == DecisionInPerson || ix.HasVoiceLintHardBlocks() {
		return false
	}
	tool := strings.ToLower(strings.TrimSpace(ix.ToolName))
	for _, prefix := range []string{"mcp__persona__", "mcp__" + legacyMCPServer + "__", "persona.", legacyMCPServer + "."} {
		if rest, ok := strings.CutPrefix(tool, prefix); ok {
			tool = strings.TrimSpace(rest)
			break
		}
	}
	switch tool {
	case "", SecretRunTool, SecretHandoffTool, CommandInputTool,
		"secret_store", "personal_unlock", "auth_relay", "ask_user", "ui_confirm", "urgent_call":
		return false
	}
	if tool == "message_send" || len(ix.SenderOptions) > 0 {
		if len(ix.SenderOptions) == 0 || strings.TrimSpace(string(ix.DefaultSender)) == "" {
			return false
		}
		matches := 0
		var matched *SenderOption
		for i := range ix.SenderOptions {
			if ix.SenderOptions[i].Key == ix.DefaultSender {
				matches++
				matched = &ix.SenderOptions[i]
			}
		}
		if matches != 1 || matched.Disabled || matched.Identity != OutboundIdentityBot || IsBotInviteSenderKey(matched.Key) {
			return false
		}
	}
	return true
}

// AutonomousAllowed accepts a fresh manager-attributed autonomous approval only for
// interactions that pass AutonomousApprovalEligible and have not expired. It never
// waives physical secret forms, elicitations, Private cards, OwnerProposal, or
// DecisionInPerson, and never alters UserAllowed's owner-only contract.
func AutonomousAllowed(ix Interaction, r Resolution, now time.Time) bool {
	if !AutonomousApprovalEligible(ix) {
		return false
	}
	if IsBotInviteSenderKey(ix.DefaultSender) || IsBotInviteSenderKey(r.SelectedSender) {
		return false
	}
	if !ix.ExpiresAt.IsZero() && !now.Before(ix.ExpiresAt) {
		return false
	}
	return r.AnsweredBy == AnsweredByAssistant && r.Reason == "autonomous" &&
		r.Allow != nil && *r.Allow && !r.Cancel && !r.Dismiss && !r.Late && !r.Remembered
}
