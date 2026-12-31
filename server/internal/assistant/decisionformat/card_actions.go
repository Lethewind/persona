package decisionformat

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

type confirmInAppOnlyKey struct{}

// ErrConfirmInApp is returned inside an operation lock when a Feishu decision
// callback or OK-reply targets a GrantsExecute option that must be confirmed
// in the Persona app.
var ErrConfirmInApp = i18n.ErrEnglish("assistant-reports.execution_confirm_in_app")

// WithConfirmInAppOnly marks ctx as coming from a channel (such as Feishu) that
// must never record or close a writable-execution decision.
func WithConfirmInAppOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, confirmInAppOnlyKey{}, true)
}

// ConfirmInAppOnly reports whether ctx carries WithConfirmInAppOnly.
func ConfirmInAppOnly(ctx context.Context) bool {
	v, _ := ctx.Value(confirmInAppOnlyKey{}).(bool)
	return v
}

// RoundMatchesAskedAt compares a callback's RFC3339Nano asked_at value against
// the ask's authoritative timestamp using parsed time equality.
func RoundMatchesAskedAt(askedAt string, round time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(askedAt))
	return err == nil && !round.IsZero() && round.Equal(at)
}

// OptionNeedsInAppConfirm reports whether a decision option grants writable
// execution and therefore must be confirmed in the Persona app (#35900, #35967),
// regardless of whether an ExecutionPermission offer is attached.
func OptionNeedsInAppConfirm(option assistantwire.TodoDecisionOption) bool {
	return option.GrantsExecute
}

// RecommendNeedsInAppConfirm reports whether the recommended option requires
// in-app confirmation.
func RecommendNeedsInAppConfirm(recommend string, options []assistantwire.TodoDecisionOption) bool {
	recommend = strings.TrimSpace(recommend)
	if recommend == "" {
		return false
	}
	return slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool {
		return strings.TrimSpace(o.Label) == recommend && OptionNeedsInAppConfirm(o)
	})
}

// ChoiceNeedsInAppConfirm reports whether the selected option (or the
// recommended option when opt is empty) requires in-app confirmation.
func ChoiceNeedsInAppConfirm(opt, recommend string, options []assistantwire.TodoDecisionOption) bool {
	selected := strings.TrimSpace(opt)
	if selected == "" {
		selected = strings.TrimSpace(recommend)
	}
	if selected == "" {
		return false
	}
	return slices.ContainsFunc(options, func(o assistantwire.TodoDecisionOption) bool {
		return strings.TrimSpace(o.Label) == selected && OptionNeedsInAppConfirm(o)
	})
}

// DecisionHintKey returns the footer reply-hint key for an open decision card.
// When the recommended option requires in-app confirmation, no "reply OK" hint
// is returned.
func DecisionHintKey(recommend string, options []assistantwire.TodoDecisionOption) string {
	if strings.TrimSpace(recommend) == "" {
		return "assistant-reports.verdict_decide_hint_none"
	}
	if RecommendNeedsInAppConfirm(recommend, options) {
		return ""
	}
	return "assistant-reports.verdict_decide_hint"
}

func optionListSeparator(l i18n.Lang) string {
	if l == i18n.ZhHans || l == i18n.Ja {
		return "、"
	}
	return ", "
}

// CardActions builds Feishu decision actions using the numbers in the card's
// option list. Callbacks retain the original choice label.
func CardActions(l i18n.Lang, todoID, recommend string, options []assistantwire.TodoDecisionOption, responses []string) []botcard.Button {
	buttons, _, _ := CardActionsWithAppLink(l, todoID, recommend, options, responses, "")
	return buttons
}

// CardActionsWithAppLink builds Feishu decision actions using the numbers in
// the card's option list. Options requiring writable execution confirmation are
// never rendered as callback buttons or overflow menu callbacks: when appURL is
// a valid web link to the to-do, at most one open_url link button is emitted
// (and usedAppURL is true so callers can avoid duplicating the same link). When
// multiple options require in-app confirmation or no public address is
// configured, a plain localized note lists the affected option numbers.
func CardActionsWithAppLink(l i18n.Lang, todoID, recommend string, options []assistantwire.TodoDecisionOption, responses []string, appURL string) (buttons []botcard.Button, note string, usedAppURL bool) {
	validURL, hasURL := botcard.NormalizeVisualURL(strings.TrimSpace(appURL))
	recTrim := strings.TrimSpace(recommend)
	recIndex := -1
	recNeedsApp := false
	if recTrim != "" {
		for i, option := range options {
			if strings.TrimSpace(option.Label) == recTrim {
				recIndex = i
				recNeedsApp = OptionNeedsInAppConfirm(option)
				break
			}
		}
	}

	var inAppNums []string
	var menu []botcard.MenuItem
	// Track occupied button slots (including omitted recommended/writable choices)
	// so non-writable options keep predictable button-vs-overflow positions.
	slots := 0

	if recTrim != "" {
		slots = 1
		if recNeedsApp {
			if recIndex >= 0 {
				inAppNums = append(inAppNums, strconv.Itoa(recIndex+1))
			}
			if hasURL {
				btn := botcard.PageBtn(i18n.T(l, "assistant-reports.decision_confirm_in_app_button"), validURL)
				btn["type"] = botcard.Primary
				buttons = append(buttons, btn)
				usedAppURL = true
			}
		} else {
			buttons = append(buttons, botcard.Btn(i18n.T(l, "assistant-reports.verdict_take"), botcard.Primary, map[string]any{"a": "accept", "id": todoID}))
		}
	}

	for i, option := range options {
		if i == 0 && recTrim != "" && strings.TrimSpace(option.Label) == recTrim {
			continue
		}
		if i == recIndex && recNeedsApp {
			continue
		}
		if OptionNeedsInAppConfirm(option) {
			inAppNums = append(inAppNums, strconv.Itoa(i+1))
			slots++
			continue
		}
		label := i18n.T(l, "assistant-reports.decision_pick_option", i18n.Args{"n": i + 1})
		if slots < 3 {
			buttons = append(buttons, botcard.Btn(label, botcard.Default, map[string]any{"a": "accept", "id": todoID, "opt": option.Label}))
		} else {
			menu = append(menu, botcard.MenuItem{Label: label, Value: map[string]any{"opt": option.Label}})
		}
		slots++
	}
	for _, response := range responses {
		menu = append(menu, botcard.MenuItem{Label: i18n.T(l, "assistant-reports.decision_response_"+response), Value: map[string]any{"resp": response}})
	}
	if !usedAppURL && len(inAppNums) > 0 && hasURL {
		btnLabel := i18n.T(l, "assistant-reports.decision_confirm_in_app_button")
		if len(inAppNums) == 1 {
			btnLabel = i18n.T(l, "assistant-reports.decision_option_in_app", i18n.Args{"n": inAppNums[0]})
		}
		buttons = append(buttons, botcard.PageBtn(btnLabel, validURL))
		usedAppURL = true
	}
	buttons = append(buttons, botcard.Overflow(map[string]any{"a": "accept", "id": todoID}, menu...))

	if len(inAppNums) > 0 && (!hasURL || len(inAppNums) > 1) {
		note = i18n.T(l, "assistant-reports.decision_option_in_app_note", i18n.Args{"options": strings.Join(inAppNums, optionListSeparator(l))})
	}
	return buttons, note, usedAppURL
}

// ExplicitOptionMatch distinguishes no match, a unique option match, and an
// ambiguous reply (multiple normalized labels match, or a letter/number/label
// resolves to different options).
type ExplicitOptionMatch struct{ v uint8 }

var (
	MatchNone      = ExplicitOptionMatch{v: 0}
	MatchUnique    = ExplicitOptionMatch{v: 1}
	MatchAmbiguous = ExplicitOptionMatch{v: 2}
)

func parseUnsignedOptionIndex(text string, n int) (int, bool) {
	trimmed := strings.TrimRight(strings.TrimSpace(text), ".)、。")
	if len(trimmed) == 0 {
		return -1, false
	}
	val := 0
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c < '0' || c > '9' {
			return -1, false
		}
		val = val*10 + int(c-'0')
		if val > n {
			return -1, false
		}
	}
	if val < 1 {
		return -1, false
	}
	return val - 1, true
}

// MatchExplicitOptionStatus matches an owner's chat reply against a decision's
// options by letter ("A", "B", "B."), strict unsigned 1-based option number
// ("1", "2", "2."), or normalized full label, explicitly separating MatchNone,
// MatchUnique, and MatchAmbiguous.
func MatchExplicitOptionStatus(text string, options []assistantwire.TodoDecisionOption) (int, ExplicitOptionMatch) {
	if len(options) == 0 {
		return -1, MatchNone
	}
	normalize := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) || unicode.IsPunct(r) {
				return -1
			}
			return r
		}, s)
	}
	answer := normalize(text)
	if answer == "" {
		return -1, MatchNone
	}
	chosen := -1
	matches := 0
	addCandidate := func(idx int) {
		if chosen == idx {
			return
		}
		chosen = idx
		matches++
	}
	if len(answer) == 1 {
		c := answer[0]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c >= 'A' && int(c-'A') < len(options) {
			addCandidate(int(c - 'A'))
		}
	}
	for i, o := range options {
		if normalize(o.Label) == answer {
			addCandidate(i)
		}
	}
	if idx, ok := parseUnsignedOptionIndex(text, len(options)); ok {
		addCandidate(idx)
	}
	switch {
	case matches == 0:
		return -1, MatchNone
	case matches == 1:
		return chosen, MatchUnique
	default:
		return -1, MatchAmbiguous
	}
}

// MatchExplicitOption returns the uniquely matched option index, or -1 if none
// matched or the reply is ambiguous.
func MatchExplicitOption(text string, options []assistantwire.TodoDecisionOption) int {
	if idx, status := MatchExplicitOptionStatus(text, options); status == MatchUnique {
		return idx
	}
	return -1
}

// ExplicitOptionLabel returns the uniquely matched option's label, or "" if
// none matched or the reply is ambiguous.
func ExplicitOptionLabel(text string, options []assistantwire.TodoDecisionOption) string {
	if idx, status := MatchExplicitOptionStatus(text, options); status == MatchUnique {
		return options[idx].Label
	}
	return ""
}

// ReplyMatchesInAppOption reports whether an owner's chat reply uniquely picks
// a GrantsExecute option.
func ReplyMatchesInAppOption(text string, options []assistantwire.TodoDecisionOption) bool {
	idx, status := MatchExplicitOptionStatus(text, options)
	return status == MatchUnique && OptionNeedsInAppConfirm(options[idx])
}

// ResolveCardReply evaluates a chat reply against a decision's options inside
// the operation lock. It returns refuseMsg when the reply is ambiguous or picks
// a GrantsExecute option, resolvedText when it uniquely picks a non-writable
// option, or matched=false for free-text replies.
func ResolveCardReply(l i18n.Lang, text string, options []assistantwire.TodoDecisionOption) (resolvedText, refuseMsg string, matched bool) {
	idx, status := MatchExplicitOptionStatus(text, options)
	switch status {
	case MatchAmbiguous:
		return "", i18n.T(l, "assistant-reports.verdict_decide_hint_none"), true
	case MatchUnique:
		if OptionNeedsInAppConfirm(options[idx]) {
			return "", i18n.T(l, "assistant-reports.execution_confirm_in_app"), true
		}
		return options[idx].Label, "", true
	default:
		return "", "", false
	}
}

// BatchOutcomeToast chooses the toast kind and text for a Feishu batch confirm
// response. When every item fails with the in-app confirmation message, that
// exact localized message is returned rather than a generic count.
func BatchOutcomeToast(l i18n.Lang, succeeded, failed int, statuses []int, errTexts []string) (kind, text string) {
	switch {
	case succeeded > 0 && failed == 0:
		return "success", i18n.T(l, "assistant-reports.batch_result_all_ok", i18n.Args{"count": succeeded})
	case succeeded > 0 && failed > 0:
		return "warning", i18n.T(l, "assistant-reports.batch_result_partial", i18n.Args{"ok": succeeded, "failed": failed})
	default:
		allStale := len(statuses) > 0
		for _, st := range statuses {
			if st != 409 && st != 404 {
				allStale = false
				break
			}
		}
		if allStale {
			return "info", i18n.T(l, "assistant-feishu_cards.already_handled")
		}
		confirmMsg := i18n.T(l, "assistant-reports.execution_confirm_in_app")
		allConfirmInApp := len(errTexts) > 0
		for _, msg := range errTexts {
			if msg != confirmMsg {
				allConfirmInApp = false
				break
			}
		}
		if allConfirmInApp {
			return "warning", confirmMsg
		}
		return "warning", i18n.T(l, "assistant-reports.batch_result_none_ok", i18n.Args{"failed": failed})
	}
}

// BatchIneligibleReasonKey chooses the localized explanation key for why an
// open decision is excluded from one-click batch confirmation. Options whose
// recommendation grants writable execution take priority over other reasons so
// the owner is always directed to confirm in the Persona app.
func BatchIneligibleReasonKey(whyOwner, recommend string, options []assistantwire.TodoDecisionOption, reversible, hasVisual, manualTerminal bool) string {
	why := strings.TrimSpace(whyOwner)
	switch {
	case RecommendNeedsInAppConfirm(recommend, options):
		return "assistant-reports.execution_confirm_in_app"
	case why == "irreversible":
		return "assistant-reports.batch_reason_irreversible"
	case why == "visible_to_others":
		return "assistant-reports.batch_reason_visible"
	case why == "only_owner_knows":
		return "assistant-reports.batch_reason_owner_knows"
	case why == "acceptance":
		return "assistant-reports.batch_reason_acceptance"
	case strings.TrimSpace(recommend) == "":
		return "assistant-reports.batch_reason_no_recommend"
	case !reversible:
		return "assistant-reports.batch_reason_not_reversible"
	case hasVisual:
		return "assistant-reports.batch_reason_visual_evidence"
	case manualTerminal:
		return "assistant-reports.batch_reason_manual"
	default:
		return "assistant-reports.batch_reason_manual"
	}
}

// BatchItemLinks picks the summary-row link for an individual-review batch item
// (preferring the to-do page for writable in-app confirmation items) and omits
// that same URL from the collapsible detail when the item is already shown inline.
func BatchItemLinks(reasonKey, taskLink, evidenceLink string, inlineShown bool) (rowLink, detailTaskLink, detailEvidenceLink string) {
	rowLink = evidenceLink
	if rowLink == "" || (reasonKey == "assistant-reports.execution_confirm_in_app" && taskLink != "") {
		rowLink = taskLink
	}
	detailTaskLink, detailEvidenceLink = taskLink, evidenceLink
	if inlineShown {
		if detailTaskLink == rowLink {
			detailTaskLink = ""
		}
		if detailEvidenceLink == rowLink {
			detailEvidenceLink = ""
		}
	}
	return rowLink, detailTaskLink, detailEvidenceLink
}

// BatchResultReason formats a failed batch decision item's reason, preserving
// the localized in-app confirmation message over generic status buckets.
func BatchResultReason(l i18n.Lang, status int, errText string, clipFn func(string, int) string) string {
	if msg := i18n.T(l, "assistant-reports.execution_confirm_in_app"); errText == msg {
		return msg
	}
	switch status {
	case 409, 404:
		return i18n.T(l, "assistant-reports.batch_item_stale")
	case 403:
		return i18n.T(l, "assistant-reports.batch_item_ineligible")
	default:
		if s := clipFn(errText, 120); s != "" {
			return s
		}
		return i18n.T(l, "http-status.unavailable")
	}
}
