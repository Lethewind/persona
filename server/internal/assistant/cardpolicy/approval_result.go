package cardpolicy

import (
	"cmp"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Approval result wording and the small status/notice decisions around a
// prepared approval's terminal outcome. These rules read only the interaction
// and the caller-supplied text: the Service owns the journal, the fleet book
// and delivery. They live here so the root package's white-box wording tests
// and the rules compile and run without the whole assistant test binary.

// InvalidationsSummaryRunes bounds the safe context line quoted in a terminal or
// restart-invalidation notice.
const InvalidationsSummaryRunes = 200

// InvalidationsLabelRunes bounds the fallback tool label.
const InvalidationsLabelRunes = 80

// ClarifyQuestionRunes is the maximum accepted length of an owner clarification
// question; the same bound also caps an owner deny note's sanitized length.
const ClarifyQuestionRunes = 1000

// DraftAgeAfter is how old a drafted prepared approval card must be before its
// drafted-age notice is shown. The root's stale timer uses the same duration.
const DraftAgeAfter = time.Hour

// ApprovalResultText always names the literal interaction ID and says that the
// original card is no longer waiting, including when execution is uncertain.
func ApprovalResultText(id, status, text string) string {
	return ApprovalResultTextWithSummary(id, status, "", text)
}

// ApprovalResultTextWithSummary builds the terminal result sentence. status is
// the journal/history status; summary is the safe one-line request context.
func ApprovalResultTextWithSummary(id, status, summary, text string) string {
	word := map[string]string{
		"resolved": "applied", "approved": "approved", "covered": "covered by a newer Always allow", "denied": "denied", "expired": "expired",
		"replaced": "replaced", "stale": "stale and cancelled", "cancelled": "cancelled", "dismissed": "dismissed",
		"failed": "left with an uncertain execution outcome",
	}[status]
	if word == "" {
		word = "finished"
	}
	if summary != "" {
		return fmt.Sprintf("Approval %s is %s and is no longer pending. Original request: %s. %s", id, word, summary, text)
	}
	return fmt.Sprintf("Approval %s is %s and is no longer pending. %s", id, word, text)
}

// QuestionInvalidationText builds the restart/upgrade cancellation notice for a
// question card, which asks for a fresh ask_user card rather than an approval.
func QuestionInvalidationText(id, summary string) string {
	if summary != "" {
		return fmt.Sprintf("Question %s was cancelled by a restart or upgrade and is no longer pending. Original question: %s. Nothing was applied. Create a fresh ask_user card if you still need the user's answer.", id, summary)
	}
	return fmt.Sprintf("Question %s was cancelled by a restart or upgrade and is no longer pending. Nothing was applied. Create a fresh ask_user card if you still need the user's answer.", id)
}

// ConsumedContinuationText tells the owner that a detached command's one-time
// continuation grant is already spent or unavailable.
func ConsumedContinuationText(id string) string {
	return fmt.Sprintf("Approval %s is no longer pending. Its one-time continuation was already consumed or is no longer available. Do not retry it automatically; check whether the exact call already ran.", id)
}

// RecoveredTerminalStatus maps a live interaction's status plus its resolution to
// the journal status a restart recovery should keep. A detachable owner Allow
// with Remembered is covered by a newer Always rule; a plain Allow is approved.
func RecoveredTerminalStatus(ix proto.Interaction, status string, resolution *proto.Resolution) string {
	if status != "resolved" {
		return status
	}
	if resolution != nil {
		switch {
		case ix.Detachable && resolution.UserAllowed() && resolution.Remembered:
			return "covered"
		case ix.Detachable && resolution.UserAllowed():
			return "approved"
		case resolution.UserDenied():
			return "denied"
		}
	}
	return "resolved"
}

// RestartInvalidationNotified reports whether a non-resumable interaction
// cancelled by startup reconciliation belongs to an assistant conversation that
// needs a safe invalidation notice to issue a fresh card. Resumable cards keep
// their existing restart behavior, and coding-agent / one-shot cards are
// untouched.
func RestartInvalidationNotified(ix proto.Interaction) bool {
	if ix.Resumable || ix.MachineID == "" || ix.SessionID == "" {
		return false
	}
	return ix.ToolName == "ask_user" || ix.CanClarify
}

// SafeInteractionSummary extracts only the minimum safe human-readable context
// needed for a terminal or invalidation notice. It never reads ToolInput,
// EditableText, Screen, full Plan text, or secret prompt/field content.
func SafeInteractionSummary(ix proto.Interaction) string {
	if ix.Secret || HasSecretField(ix) {
		return textfmt.Clip(textfmt.OneLine(cmp.Or(ix.ToolTitle, ix.ToolName, "secret confirmation")), InvalidationsLabelRunes)
	}
	if ix.Kind == proto.IxQuestion && len(ix.Questions) > 0 {
		if line := strings.TrimSpace(prompts.QuestionLine(ix)); line != "" {
			return textfmt.Clip(textfmt.OneLine(line), InvalidationsSummaryRunes)
		}
	}
	if summary := strings.TrimSpace(ix.Summary); summary != "" {
		return textfmt.Clip(textfmt.OneLine(summary), InvalidationsSummaryRunes)
	}
	if ix.Kind == proto.IxPlan && strings.TrimSpace(ix.Plan) != "" {
		if title := strings.TrimSpace(textfmt.PlanTitle(ix.Plan)); title != "" {
			return textfmt.Clip(textfmt.OneLine(title), InvalidationsSummaryRunes)
		}
	}
	if ix.Kind == proto.IxElicitation && ix.Elicitation != nil && strings.TrimSpace(ix.Elicitation.Message) != "" {
		return textfmt.Clip(textfmt.OneLine(ix.Elicitation.Message), InvalidationsSummaryRunes)
	}
	return textfmt.Clip(textfmt.OneLine(cmp.Or(ix.ToolTitle, ix.ToolName)), InvalidationsLabelRunes)
}

// HasSecretField reports whether the interaction carries a secret field value.
func HasSecretField(ix proto.Interaction) bool {
	for _, f := range ix.Fields {
		if f.Secret {
			return true
		}
	}
	return false
}

// ValidateClarifyQuestion validates owner text sent to an approval's originating
// conversation. Validation has no side effects.
func ValidateClarifyQuestion(text string) error {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return fmt.Errorf("question must not be blank")
	}
	if utf8.RuneCountInString(trimmed) > ClarifyQuestionRunes {
		return fmt.Errorf("question is too long (at most %d characters)", ClarifyQuestionRunes)
	}
	return nil
}

// DraftAgeNotice returns the localized "drafted N hours ago" notice once the
// card is old enough; an empty string means no notice.
func DraftAgeNotice(lang i18n.Lang, createdAt, now time.Time) string {
	if createdAt.IsZero() || DraftAgeAfter <= 0 {
		return ""
	}
	age := now.Sub(createdAt)
	if age < DraftAgeAfter {
		return ""
	}
	hours := max(1, int(age/time.Hour))
	return i18n.T(lang, "assistant-outbound.drafted_hours_ago", i18n.Args{"count": hours})
}

// WaitingResolution is the non-final dismissal returned while a detached
// command's card is still waiting for the owner.
func WaitingResolution(id string) proto.Resolution {
	return proto.Resolution{Dismiss: true, Pending: true, ApprovalID: id, Message: approvalops.WaitingText + " The command was not executed."}
}

// DetachedContinuationText is the exact retry instruction for a detached command
// after the owner allowed one retry with optional edited text. The approval
// journal adds display metadata at relay delivery, outside these model-facing words.
func DetachedContinuationText(ix proto.Interaction, r proto.Resolution) string {
	if r.EditedText != "" {
		if displayInput, _, ok := commandgate.EditedToolInput(ix.ToolInput, ix.EditableText, r.EditedText); ok {
			return fmt.Sprintf("The owner approved one retry of this exact tool call with edited text: %s. Nothing has run yet. Retry the same tool now with exactly this input: %s. The one-time grant is consumed by that retry; do not repeat the call after it.", r.EditedText, displayInput)
		}
		return fmt.Sprintf("The owner approved one retry of this exact tool call with edited text: %s. Nothing has run yet. Retry the same tool now with exactly the original unmodified input so the approval gate applies the edited text automatically: %s. The one-time grant is consumed by that retry; do not repeat the call after it.", r.EditedText, ix.ToolInput)
	}
	return fmt.Sprintf("The owner approved one retry of this exact tool call. Nothing has run yet. Retry the same tool now with exactly this input: %s. The one-time grant is consumed by that retry; do not repeat the call after it.", ix.ToolInput)
}

// ApplyStalenessNotice prepends the drafted-age notice to a card's summary,
// idempotently. A card with no summary gets the notice as its summary.
func ApplyStalenessNotice(ix proto.Interaction, lang i18n.Lang, now time.Time) proto.Interaction {
	notice := DraftAgeNotice(lang, ix.CreatedAt, now)
	if notice == "" {
		return ix
	}
	if ix.Summary == "" {
		ix.Summary = notice
		return ix
	}
	if ix.Summary == notice || strings.HasPrefix(ix.Summary, notice+"\n") {
		return ix
	}
	ix.Summary = notice + "\n\n" + ix.Summary
	return ix
}

// ApplyCoordinationNotice idempotently attaches a non-blocking coordination notice to a
// message_send approval card's Summary without mutating EditableText, DraftSHA256, ToolInput,
// or any W0 frozen payload hash input.
func ApplyCoordinationNotice(ix proto.Interaction, lang i18n.Lang, notice string) proto.Interaction {
	notice = strings.TrimSpace(notice)
	if notice == "" {
		return ix
	}
	if ix.Summary == "" {
		ix.Summary = notice
		return ix
	}
	if ix.Summary == notice || strings.Contains(ix.Summary, notice) {
		return ix
	}
	bodyMarker := "\n\n" + i18n.T(lang, "assistant-outbound.send_body", i18n.Args{"text": ""})
	if idx := strings.Index(ix.Summary, bodyMarker); idx >= 0 {
		ix.Summary = ix.Summary[:idx] + "\n" + notice + ix.Summary[idx:]
		return ix
	}
	ix.Summary = notice + "\n\n" + ix.Summary
	return ix
}

// OriginSendWakeText builds the silent relay text delivered to an originating conversation when
// another conversation sends to the same chat while this conversation still holds a waiting
// message_send approval card. It carries only metadata and reminds the origin that it may
// self-withdraw its own card with ask_user_withdraw if the pending send is now obsolete.
func OriginSendWakeText(cardID, notice string) string {
	id := strings.TrimSpace(cardID)
	line := textfmt.Clip(textfmt.OneLine(notice), InvalidationsSummaryRunes)
	if line != "" {
		return fmt.Sprintf("Update for pending outbound approval %s: %s. Your approval card %s is still pending review; if it is now obsolete, you may withdraw it yourself via ask_user_withdraw.", id, line, id)
	}
	return fmt.Sprintf("Update for pending outbound approval %s: another message was just sent to the same chat. Your approval card %s is still pending review; if it is now obsolete, you may withdraw it yourself via ask_user_withdraw.", id, id)
}

// UserHandledResult is the owner's decision on a resolved permission or plan card.
func UserHandledResult(res proto.Resolution) string {
	switch {
	case res.Allow != nil && *res.Allow:
		return "allowed"
	case res.Allow != nil:
		return "denied"
	case res.Approve != nil && *res.Approve:
		return "approved"
	case res.Approve != nil:
		return "rejected"
	default:
		return "answered"
	}
}

// InteractionEnded says how an interaction that is no longer pending ended (status, from the hub's history), or that
// there is none.
func InteractionEnded(id, status string) error {
	switch status {
	case "resolved":
		return fmt.Errorf("interaction %s was already answered", id)
	case "dismissed":
		return fmt.Errorf("interaction %s was dismissed", id)
	case "expired":
		return fmt.Errorf("interaction %s expired", id)
	case "cancelled":
		return fmt.Errorf("interaction %s was cancelled", id)
	}
	return fmt.Errorf("no pending interaction %s (use agents_list)", id)
}
