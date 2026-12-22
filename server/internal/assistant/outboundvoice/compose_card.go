package outboundvoice

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	composeOriginalDraftMaxRunes = 600
	composeInboxNoteMaxRunes     = 600
)

// ValidateMessageSendPurpose validates the optional purpose field on message_send
// (inform, ask, review, signoff) without accepting arbitrary strings.
func ValidateMessageSendPurpose(raw string) (visiblewrite.IntentPurpose, error) {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return visiblewrite.IntentPurpose{}, errors.New("purpose must be valid UTF-8")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return visiblewrite.IntentPurpose{}, nil
	}
	p, ok := visiblewrite.ParseIntentPurpose(trimmed)
	if !ok || p == visiblewrite.PurposeProposalReview {
		return visiblewrite.IntentPurpose{}, fmt.Errorf("invalid purpose %q: must be one of inform, ask, review, signoff", trimmed)
	}
	return p, nil
}

// ApplyComposedMessageSendText validates a composed IM draft against prepared mentions and wire
// byte bounds via outboundtext.ApplyEdit and outboundtext.Prepare so durable restart recovery
// preserves every <at> binding verbatim. It rejects any newly introduced raw <at> markup and
// requires exact {Ref, Name} mention identity preservation (not merely length equality). Any check
// failure fails open to the prepared baseline.
func ApplyComposedMessageSendText(prepared outboundtext.Message, mentions []outboundtext.Mention, composedText string) (outboundtext.Message, string, bool) {
	if strings.TrimSpace(composedText) == "" || composedText == prepared.EditableText {
		return prepared, "", false
	}
	// Reject any raw <at ...> / </at> markup introduced by composition that was not already present
	// verbatim in prepared.EditableText (prevents spoofing <at user_id="ou_evil">Evil</at>).
	if !slices.Equal(
		outboundtext.RawAtTagRe.FindAllString(composedText, -1),
		outboundtext.RawAtTagRe.FindAllString(prepared.EditableText, -1),
	) {
		return prepared, "", false
	}
	wire, _, err := outboundtext.ApplyEdit(prepared, composedText)
	if err != nil || strings.TrimSpace(wire) == "" || len(wire) > outboundtext.MaxMessageBytes {
		return prepared, "", false
	}
	origMentions := outboundtext.PreparedMentions(prepared.Bindings)
	surviving := outboundtext.SurvivingMentions(composedText, prepared.Bindings)
	if !sameOutboundMentions(surviving, origMentions) {
		return prepared, "", false
	}
	reprepared, err := outboundtext.Prepare(wire, mentions)
	if err != nil || strings.TrimSpace(reprepared.WireText) == "" || len(reprepared.WireText) > outboundtext.MaxMessageBytes {
		return prepared, "", false
	}
	if !sameOutboundMentions(outboundtext.PreparedMentions(reprepared.Bindings), origMentions) {
		return prepared, "", false
	}
	return reprepared, reprepared.WireText, true
}

// ApplyComposedInboxMentions validates composed Inbox reply text against structured mentions,
// rejecting raw <at> markup and verifying exact {ID, Name} preservation via NormalizeReplyMentions.
func ApplyComposedInboxMentions(composedText string, mentions []connectorwire.InboxMention) ([]connectorwire.InboxMention, bool) {
	if strings.TrimSpace(composedText) == "" || outboundtext.RawAtTagRe.MatchString(composedText) {
		return nil, false
	}
	if len(mentions) == 0 {
		return nil, true
	}
	normalized, err := outboundtext.NormalizeReplyMentions(composedText, mentions)
	if err != nil || !sameInboxMentions(normalized, mentions) {
		return nil, false
	}
	return normalized, true
}

func sameOutboundMentions(a, b []connectorwire.OutboundMention) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	sortCopy := func(in []connectorwire.OutboundMention) []connectorwire.OutboundMention {
		cp := slices.Clone(in)
		slices.SortFunc(cp, func(x, y connectorwire.OutboundMention) int {
			if c := strings.Compare(x.Ref, y.Ref); c != 0 {
				return c
			}
			return strings.Compare(x.Name, y.Name)
		})
		return cp
	}
	return slices.Equal(sortCopy(a), sortCopy(b))
}

func sameInboxMentions(a, b []connectorwire.InboxMention) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	sortCopy := func(in []connectorwire.InboxMention) []connectorwire.InboxMention {
		cp := slices.Clone(in)
		slices.SortFunc(cp, func(x, y connectorwire.InboxMention) int {
			if c := strings.Compare(string(x.ID), string(y.ID)); c != 0 {
				return c
			}
			return strings.Compare(x.Name, y.Name)
		})
		return cp
	}
	return slices.Equal(sortCopy(a), sortCopy(b))
}

// AttachComposeCardAnnotations clones wireReport (NEVER mutating TelemetryLintReport) and attaches:
//  1. An optional collapsed "Original Draft" soft hint (<= 600 runes) ONLY when composed and changed.
//  2. Non-blocking inline hints for missing group-review decision ask and residual internal shorthand
//     in BOTH wireReport.SoftHints (existing closed enum codes, zero wire schema churn) AND inline
//     summary text positioned above the message body.
func AttachComposeCardAnnotations(
	lang i18n.Lang,
	wireReport *proto.VoiceLintReport,
	summary string,
	composed bool,
	finalText, baselineText string,
	missingDecisionAsk, dialectResidual bool,
) (*proto.VoiceLintReport, string) {
	outReport, inlineHints := buildComposeWireAnnotations(lang, wireReport, composed, finalText, baselineText, missingDecisionAsk, dialectResidual)
	if len(inlineHints) == 0 {
		return outReport, summary
	}
	hintBlock := strings.Join(inlineHints, "\n")
	if strings.Contains(summary, hintBlock) {
		return outReport, summary
	}
	bodyMarker := "\n\n" + i18n.T(lang, "assistant-outbound.send_body", i18n.Args{"text": ""})
	if idx := strings.Index(summary, bodyMarker); idx >= 0 {
		return outReport, summary[:idx] + "\n" + hintBlock + summary[idx:]
	}
	if strings.TrimSpace(summary) == "" {
		return outReport, hintBlock
	}
	return outReport, hintBlock + "\n\n" + summary
}

// PrependSummaryHint inserts a single non-blocking hint line into a message_send approval card's
// Summary positioned above the message body without mutating EditableText, WireText,
// ApprovedPayloadHash, or TelemetryLintReport.
func PrependSummaryHint(lang i18n.Lang, summary, hint string) string {
	hint = strings.TrimSpace(hint)
	if hint == "" || strings.Contains(summary, hint) {
		return summary
	}
	bodyMarker := "\n\n" + i18n.T(lang, "assistant-outbound.send_body", i18n.Args{"text": ""})
	if idx := strings.Index(summary, bodyMarker); idx >= 0 {
		return summary[:idx] + "\n" + hint + summary[idx:]
	}
	if strings.TrimSpace(summary) == "" {
		return hint
	}
	return hint + "\n\n" + summary
}

// AttachComposeInboxAnnotations clones wireReport (NEVER mutating TelemetryLintReport) and attaches
// the collapsed Original Draft soft hint (when composed & changed) plus non-blocking inline hints
// to both wireReport.SoftHints and the Inbox suggestion note (bounded to 600 runes).
func AttachComposeInboxAnnotations(
	lang i18n.Lang,
	wireReport *proto.VoiceLintReport,
	note string,
	composed bool,
	finalText, baselineText string,
	missingDecisionAsk, dialectResidual bool,
) (*proto.VoiceLintReport, string) {
	outReport, inlineHints := buildComposeWireAnnotations(lang, wireReport, composed, finalText, baselineText, missingDecisionAsk, dialectResidual)
	if len(inlineHints) == 0 {
		return outReport, note
	}
	joined := strings.Join(inlineHints, "\n")
	trimmed := strings.TrimSpace(note)
	if trimmed == "" {
		return outReport, clipComposeRunes(joined, composeInboxNoteMaxRunes)
	}
	if strings.Contains(trimmed, joined) {
		return outReport, clipComposeRunes(trimmed, composeInboxNoteMaxRunes)
	}
	return outReport, clipComposeRunes(joined+"\n"+trimmed, composeInboxNoteMaxRunes)
}

func buildComposeWireAnnotations(
	lang i18n.Lang,
	wireReport *proto.VoiceLintReport,
	composed bool,
	finalText, baselineText string,
	missingDecisionAsk, dialectResidual bool,
) (*proto.VoiceLintReport, []string) {
	wantOrig := composed && strings.TrimSpace(baselineText) != "" &&
		normalizeLineEndings(finalText) != normalizeLineEndings(baselineText)
	if !wantOrig && !missingDecisionAsk && !dialectResidual {
		return wireReport, nil
	}
	out := CloneLintReport(wireReport)
	if out == nil {
		out = &proto.VoiceLintReport{Lang: detectComposeVoiceLang(finalText)}
	}
	if !out.Lang.Valid() {
		out.Lang = detectComposeVoiceLang(finalText)
	}
	var inlineHints []string
	if missingDecisionAsk {
		msg := i18n.T(lang, "assistant-outbound.group_review_missing_decision")
		out.SoftHints = appendUniqueSoftHint(out.SoftHints, proto.VoiceLintSoftHint{
			Code: proto.VoiceLintSoftHintCodeNOTIFYASKTAIL,
			Msg:  msg,
		})
		inlineHints = append(inlineHints, msg)
	}
	if dialectResidual {
		msg := i18n.T(lang, "assistant-outbound.compose_dialect_residual")
		code := proto.VoiceLintSoftHintCodeENMSGFILLER
		if out.Lang == proto.VoiceLintLangZh {
			code = proto.VoiceLintSoftHintCodeZHMSGCLICHE
		}
		out.SoftHints = appendUniqueSoftHint(out.SoftHints, proto.VoiceLintSoftHint{
			Code: code,
			Msg:  msg,
		})
		inlineHints = append(inlineHints, msg)
	}
	if wantOrig {
		clipped := clipComposeRunes(strings.TrimSpace(baselineText), composeOriginalDraftMaxRunes)
		code := proto.VoiceLintSoftHintCodeENMSGFILLER
		if out.Lang == proto.VoiceLintLangZh {
			code = proto.VoiceLintSoftHintCodeZHMSGCLICHE
		}
		out.SoftHints = appendUniqueSoftHint(out.SoftHints, proto.VoiceLintSoftHint{
			Code: code,
			Msg:  i18n.T(lang, "assistant-outbound.compose_original_draft", i18n.Args{"draft": clipped}),
		})
	}
	return out, inlineHints
}

func appendUniqueSoftHint(hints []proto.VoiceLintSoftHint, next proto.VoiceLintSoftHint) []proto.VoiceLintSoftHint {
	for _, h := range hints {
		if h.Code == next.Code && h.Msg == next.Msg {
			return hints
		}
	}
	return append(hints, next)
}

func detectComposeVoiceLang(text string) proto.VoiceLintLang {
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			return proto.VoiceLintLangZh
		}
	}
	return proto.VoiceLintLangEn
}

func clipComposeRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	runes := []rune(s)
	return strings.TrimRightFunc(string(runes[:maxRunes-1]), unicode.IsSpace) + "…"
}

// FormatAsyncPendingMessageSendJSON builds the immediate non-blocking JSON response returned by
// message_send when background async compose & approval-card publication is dispatched.
func FormatAsyncPendingMessageSendJSON(cardID string) string {
	raw, _ := json.Marshal(struct {
		Pending         bool   `json:"pending"`
		InteractionID   string `json:"interaction_id"`
		PendingActionID string `json:"pending_action_id"`
		Status          string `json:"status"`
		Message         string `json:"message"`
	}{
		Pending:         true,
		InteractionID:   cardID,
		PendingActionID: cardID,
		Status:          "pending_approval",
		Message:         "Approval card is being prepared and will be posted for owner confirmation. Do not retry message_send; a later message will report the owner's decision, or withdraw it with ask_user_withdraw if obsolete.",
	})
	return string(raw)
}

// FormatCoalescedPendingMessageSendJSON builds the coalesced non-blocking JSON response when
// a same-origin active message_send card with identical target and payload already exists.
func FormatCoalescedPendingMessageSendJSON(cardID string) string {
	raw, _ := json.Marshal(struct {
		Pending         bool   `json:"pending"`
		InteractionID   string `json:"interaction_id"`
		PendingActionID string `json:"pending_action_id"`
		Status          string `json:"status"`
		Coalesced       bool   `json:"coalesced"`
		Message         string `json:"message"`
	}{
		Pending:         true,
		InteractionID:   cardID,
		PendingActionID: cardID,
		Status:          "pending_approval",
		Coalesced:       true,
		Message:         "An identical message_send approval card is already pending for owner confirmation. Do not retry message_send; wait for the owner's decision or withdraw it with ask_user_withdraw if obsolete.",
	})
	return string(raw)
}

// FormatMessageScopeText formats the localized standing-authorization confirmation summary for a
// non-delegation message scope.
func FormatMessageScopeText(l i18n.Lang, channel, target, scenario, identity string) string {
	if target == "" {
		target = i18n.T(l, "assistant-outbound.all_chats")
	}
	return i18n.T(l, "assistant-outbound.scope_confirm", i18n.Args{
		"channel":  channel,
		"target":   target,
		"scenario": i18n.T(l, "assistant-outbound."+scenario),
		"identity": i18n.T(l, "assistant-outbound."+identity),
	})
}

// CheckBasicMessageAuthorization validates a non-delegation standing message grant.
func CheckBasicMessageAuthorization(channel, target, scenario, identity, machineID, directory string, actions, conditions []string, reversible bool) error {
	validID := identity == "bot" || identity == "user"
	if channel != "larkcli" || !validID ||
		!slices.Contains([]string{"inbox_reply", "assistant_message"}, scenario) ||
		(target != "" && !ValidMessageChat(target)) {
		return errors.New("message scope needs channel larkcli, an exact oc_ chat (or empty for all chats), scenario inbox_reply or assistant_message, and identity bot or user")
	}
	if machineID != "" || directory != "" || len(actions) != 1 || actions[0] != "send" ||
		len(conditions) != 0 || !reversible {
		return errors.New("message grants must be reversible, contain only send, and have no computer, directory or unverified conditions")
	}
	return nil
}

// ResolveMessageSendOption selects and validates the target InboxOutboundOption from prepOptions.
func ResolveMessageSendOption(prepOptions []assistantwire.InboxOutboundOption, selectedSender, defaultSender proto.SenderKey, errInvalidSender error) (*assistantwire.InboxOutboundOption, error) {
	if len(prepOptions) == 0 {
		if selectedSender != "" {
			return nil, errInvalidSender
		}
		return nil, nil
	}
	selectedKey := selectedSender
	if selectedKey == "" {
		selectedKey = defaultSender
	}
	for i := range prepOptions {
		if prepOptions[i].Key == selectedKey {
			if prepOptions[i].Disabled {
				return nil, errInvalidSender
			}
			return &prepOptions[i], nil
		}
	}
	return nil, errInvalidSender
}

// MessageSendAutonomousInteraction constructs the proto.Interaction verified by
// proto.AutonomousAllowed during message_send execution, carrying SenderOptions and
// DefaultSender so proto-level defense-in-depth requires a unique enabled bot sender.
func MessageSendAutonomousInteraction(needsPrivacyReview bool, prepOptions []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey) proto.Interaction {
	return proto.Interaction{
		Kind:          proto.IxPermission,
		ToolName:      "message_send",
		Private:       needsPrivacyReview,
		SenderOptions: ToProtoSenderOptions(prepOptions, outboundtext.SanitizeDisplay),
		DefaultSender: defaultSender,
	}
}

// ResolveMessageSendOptionForApproval selects and validates the target InboxOutboundOption from
// prepOptions and enforces the autonomous-send guardrail: autonomous delivery never proceeds
// without a unique resolved, enabled bot option (never nil/unverified options, never duplicate
// keys, never user identity).
func ResolveMessageSendOptionForApproval(prepOptions []assistantwire.InboxOutboundOption, selectedSender, defaultSender proto.SenderKey, autonomousSend bool, errInvalidSender error) (*assistantwire.InboxOutboundOption, error) {
	chosen, err := ResolveMessageSendOption(prepOptions, selectedSender, defaultSender, errInvalidSender)
	if err != nil {
		return nil, err
	}
	if autonomousSend {
		selectedKey := selectedSender
		if selectedKey == "" {
			selectedKey = defaultSender
		}
		matches := 0
		for i := range prepOptions {
			if prepOptions[i].Key == selectedKey {
				matches++
			}
		}
		if chosen == nil || chosen.Disabled || chosen.Identity != connectorwire.OutboundIdentityBot || IsBotInviteOption(*chosen) || IsGroupBotKey(chosen.Key) || matches != 1 {
			return nil, errInvalidSender
		}
	}
	return chosen, nil
}

// ApplyFrozenMessageSendText applies a composed rewrite when frozen changed the baseline editable text,
// returning the updated wire text, prepared message, and whether the compose rewrite applied.
func ApplyFrozenMessageSendText(
	prepared outboundtext.Message,
	mentions []outboundtext.Mention,
	origText string,
	composed bool,
	finalText string,
) (string, outboundtext.Message, bool) {
	if composed && finalText != prepared.EditableText {
		if updatedPrep, wire, ok := ApplyComposedMessageSendText(prepared, mentions, finalText); ok {
			return wire, updatedPrep, true
		}
	}
	return origText, prepared, false
}

// PrepareMessageSendValidated validates message_send basics, brief fields, purpose, and text/mentions,
// returning normalized brief values, lintSource, prepared text, and bot-group standing-grant flags.
func PrepareMessageSendValidated(
	channel, target, text, key, replyTo string,
	replyInThread bool,
	sourceAccount, msgType, singleAsk string,
	sourceFacts []string,
	priorThreadRef, purposeRaw string,
	mentions []outboundtext.Mention,
) (
	normMsgType, normSingleAsk string,
	normFacts []string,
	normPriorRef string,
	purpose visiblewrite.IntentPurpose,
	lintSource string,
	prepared outboundtext.Message,
	plainBotGroup, standingBotGroup bool,
	err error,
) {
	if err = ValidateMessageSendBasics(channel, target, text, key, replyTo, replyInThread, sourceAccount); err != nil {
		return
	}
	if normMsgType, normSingleAsk, normFacts, normPriorRef, err = ValidateAndNormalizeBrief(msgType, singleAsk, sourceFacts, priorThreadRef); err != nil {
		return
	}
	if purpose, err = ValidateMessageSendPurpose(purposeRaw); err != nil {
		return
	}
	lintSource = BuildLintSource(normFacts)
	if prepared, err = outboundtext.Prepare(text, mentions); err != nil {
		return
	}
	if strings.TrimSpace(prepared.WireText) == "" || len(prepared.WireText) > outboundtext.MaxMessageBytes {
		err = errors.New("a valid channel, target, text (1–16000 bytes), and stable idempotency_key are required")
		return
	}
	plainBotGroup = channel == "larkcli" && ValidMessageChat(target) && replyTo == "" && !replyInThread && sourceAccount == ""
	standingBotGroup = channel == "larkcli" && GroupBotRequest(channel, target, sourceAccount, replyTo, replyInThread)
	return
}

// MessageSendExcludedNow reports whether the current visibility settings exclude a prepared send.
func MessageSendExcludedNow(
	vis *assistantwire.InboxVisibilityConfig,
	channel, target string,
	canonicalTargets []string,
	prepOptions []assistantwire.InboxOutboundOption,
	chosen *assistantwire.InboxOutboundOption,
) bool {
	if AnyAliasExcludedByChats(vis, channel, target, canonicalTargets, prepOptions) ||
		AnyOptionReportsDM(vis, channel, prepOptions) {
		return true
	}
	if chosen != nil {
		return TargetExcludedByVisibility(vis, channel, chosen.Connector, target, chosen.DispatchTarget, chosen.ResolvedTarget, chosen.ChatScope)
	}
	return TargetExcludedByVisibility(vis, channel, channel, target, target, "", connectorwire.OutboundChatScopeUnknown)
}

// FilterAndCheckMessageSendOptions applies visibility exclusion, option filtering, and enabled-sender
// availability checks to prepared message_send options, returning suppressReplyPreview and any refusal.
func FilterAndCheckMessageSendOptions(
	vis *assistantwire.InboxVisibilityConfig,
	channel, target, replyTo string,
	replyInThread bool,
	lang i18n.Lang,
	plainBotGroupRequest bool,
	canonicalTargets []string,
	prepOptions []assistantwire.InboxOutboundOption,
) (bool, error) {
	if AnyAliasExcludedByChats(vis, channel, target, canonicalTargets, prepOptions) {
		return false, i18n.Err("assistant-outbound.larkcli_chat_excluded")
	}
	if len(prepOptions) == 0 && TargetExcludedByVisibility(vis, channel, channel, target, target, "", connectorwire.OutboundChatScopeUnknown) {
		return false, i18n.Err("assistant-outbound.larkcli_chat_excluded")
	}
	suppressReplyPreview, err := FilterMessageSendOptions(vis, channel, target, replyTo, replyInThread, lang, prepOptions)
	if err != nil {
		return false, err
	}
	if !plainBotGroupRequest && len(prepOptions) == 0 {
		return false, i18n.Err("assistant-outbound.no_sender_available")
	}
	if len(prepOptions) > 0 && !HasEnabledOption(prepOptions) {
		if reason := FirstDisabledReason(prepOptions, channel, outboundtext.SanitizeDisplay); reason != "" {
			return false, errors.New(reason)
		}
		return false, i18n.Err("assistant-outbound.no_sender_available")
	}
	return suppressReplyPreview, nil
}

// ApplyMessageSendEdit validates an owner's EditedText resolution for a prepared message_send card
// and returns the final editable text, wire text, surviving mentions, and whether the draft changed.
func ApplyMessageSendEdit(
	prepared outboundtext.Message,
	baselineEditable string,
	initialMentions []connectorwire.OutboundMention,
	chosen *assistantwire.InboxOutboundOption,
	editedText string,
	remembered, plainAllowWithEdited bool,
	errInvalidEdited error,
) (finalEditable, finalWire string, surviving []connectorwire.OutboundMention, edited bool, err error) {
	finalWire = prepared.WireText
	finalEditable = baselineEditable
	surviving = initialMentions
	if editedText == "" {
		return finalEditable, finalWire, surviving, false, nil
	}
	if remembered || !plainAllowWithEdited {
		return "", "", nil, false, errInvalidEdited
	}
	if chosen != nil && chosen.Connector != "larkcli" {
		if !utf8.ValidString(editedText) {
			return "", "", nil, false, outboundtext.ErrEditedUTF8
		}
		if strings.TrimSpace(editedText) == "" {
			return "", "", nil, false, outboundtext.ErrEditedEmpty
		}
		if len(editedText) > outboundtext.MaxMessageBytes {
			return "", "", nil, false, outboundtext.ErrEditedLimit
		}
		finalEditable = editedText
		edited = finalEditable != baselineEditable
		if edited {
			surviving = outboundtext.SurvivingMentions(editedText, prepared.Bindings)
		}
		return finalEditable, finalWire, surviving, edited, nil
	}
	wire, changed, editErr := outboundtext.ApplyEdit(prepared, editedText)
	if editErr != nil {
		return "", "", nil, false, editErr
	}
	finalWire = wire
	finalEditable = editedText
	if editedText != baselineEditable {
		surviving = outboundtext.SurvivingMentions(editedText, prepared.Bindings)
	}
	edited = changed || finalEditable != baselineEditable
	return finalEditable, finalWire, surviving, edited, nil
}

// ValidatePreparedMessageSendResolution verifies the frozen durable payload hash snapshot (unless
// legacyNoHash) and enforces the outbound voice-gate resolution check before sending.
func ValidatePreparedMessageSendResolution(
	legacyNoHash bool,
	channel, target, replyTo string,
	replyInThread bool,
	defaultSender, accountScope string,
	draftSHA256, preparedEditableText string,
	draftRendererVersion, frozenEditableText string,
	frozenDraftMentions []connectorwire.OutboundMention,
	approvedPayloadHash string,
	lintReport *proto.VoiceLintReport,
	sourceFacts string,
	res proto.Resolution,
) (baselineEditable string, err error) {
	baselineEditable = preparedEditableText
	if !legacyNoHash {
		if err := VerifyMessageSendDurableSnapshot(
			channel, target, replyTo, replyInThread, defaultSender, accountScope,
			draftSHA256, preparedEditableText, draftRendererVersion, frozenEditableText,
			frozenDraftMentions, approvedPayloadHash,
		); err != nil {
			return "", err
		}
		baselineEditable = frozenEditableText
	}
	if err := ValidateVoiceGateResolution(proto.Interaction{
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		EditableText: baselineEditable,
		LintReport:   lintReport,
		DraftSHA256:  draftSHA256,
	}, res, sourceFacts); err != nil {
		return "", err
	}
	return baselineEditable, nil
}

// ResolvePreparedMessageSendDelivery computes the transport-ready reply flags, payload text,
// audit text, mentions, and frozen-hash approval fields for a selected prepared option.
func ResolvePreparedMessageSendDelivery(
	legacyNoHash bool,
	channel, target, replyTo string,
	replyInThread bool,
	identity, accountScope string,
	chosen *assistantwire.InboxOutboundOption,
	prepared outboundtext.Message,
	baselineEditable, finalEditableText, finalWireText string,
	survivingMentions []connectorwire.OutboundMention,
	edited bool,
	approvedOptions []FrozenOptionPayload,
) (sendReplyTo string, sendReplyInThread bool, dispatchTarget, sendText, auditText, editedFrom string, sendMentions []connectorwire.OutboundMention, rendererVer, approvedHash string, editedUnresolved int, err error) {
	if replyTo != "" {
		if OptionSupportsNativeReply(*chosen, target, replyTo) {
			sendReplyTo = replyTo
			sendReplyInThread = replyInThread
		} else if replyInThread {
			return "", false, "", "", "", "", nil, "", "", 0, i18n.Err("assistant-outbound.larkcli_cross_channel_thread_unsupported")
		}
	}
	sendText = finalEditableText
	auditText = finalEditableText
	editedFrom = baselineEditable
	sendMentions = survivingMentions
	if chosen.Connector == "larkcli" {
		sendText = finalWireText
		auditText = finalWireText
		editedFrom = prepared.WireText
	}
	dispatchTarget = chosen.DispatchTarget
	if dispatchTarget == "" {
		dispatchTarget = target
	}
	if !legacyNoHash {
		resolvedText, resolvedMentions, rv, ah, eu, hErr := ResolveMessageSendApproval(
			channel, target, sendReplyTo, sendReplyInThread, identity, accountScope,
			chosen, finalEditableText, finalWireText, survivingMentions, edited, approvedOptions,
		)
		if hErr != nil {
			return "", false, "", "", "", "", nil, "", "", 0, hErr
		}
		sendText, auditText, sendMentions = resolvedText, resolvedText, resolvedMentions
		rendererVer, approvedHash, editedUnresolved = rv, ah, eu
	}
	return sendReplyTo, sendReplyInThread, dispatchTarget, sendText, auditText, editedFrom, sendMentions, rendererVer, approvedHash, editedUnresolved, nil
}

// BuildMessageSendCardArtifacts computes the wire/raw VoiceLintReports, DraftSHA256, localized
// approval summary (with optional privacy review, hard-block banner, and compose annotations),
// deterministic visiblewrite preparation, and frozen option payloads for a message_send card.
func BuildMessageSendCardArtifacts(
	lang i18n.Lang,
	gateMode proto.OutboundVoiceGateMode,
	channel, target, chatTitle, replyTo string,
	replyInThread bool,
	replyPreview string,
	sourceAccount, identity string,
	defaultSender proto.SenderKey,
	prepOptions []assistantwire.InboxOutboundOption,
	protoOpts []proto.SenderOption,
	prepared outboundtext.Message,
	lintSource, msgType string,
	allowLong, needsPrivacyReview bool,
	autoFixes []proto.VoiceAutoFixCode,
	composed bool,
	baselineText string,
	missingDecisionAsk, dialectResidual bool,
) (
	wireReport, rawReport *proto.VoiceLintReport,
	draftSHA, summary string,
	envPrep visiblewrite.PreparedWrite,
	approvedOptions []FrozenOptionPayload,
	composeAnnotated bool,
) {
	wireReport, rawReport, draftSHA = LintMessageSendBrief(gateMode, prepared.EditableText, lintSource, msgType, allowLong, identity, protoOpts, autoFixes)
	targetDisplay := outboundtext.FormatTarget(lang, target, chatTitle)
	scopeDisplay := ScopeDisplay(lang, prepOptions, defaultSender, chatTitle, outboundtext.SanitizeDisplay)
	senderDisplay := SenderDisplay(lang, prepOptions, defaultSender, identity, outboundtext.SanitizeDisplay)
	boundMentions, plainMentions := outboundtext.EffectivePreviewMentions(channel, prepOptions, defaultSender, prepared.Bindings)
	summary = FormatOutboundSendSummary(lang, channel, targetDisplay, scopeDisplay, senderDisplay, replyTo, replyInThread, replyPreview, boundMentions, plainMentions, prepared)
	if needsPrivacyReview {
		summary = i18n.T(lang, "assistant-outbound.privacy_review") + "\n\n" + summary
	}
	summary = PrependHardBlockSummary(lang, summary, wireReport)
	if composed || missingDecisionAsk || dialectResidual {
		wantOrig := composed && strings.TrimSpace(baselineText) != "" &&
			normalizeLineEndings(prepared.EditableText) != normalizeLineEndings(baselineText)
		composeAnnotated = wantOrig || missingDecisionAsk || dialectResidual
		wireReport, summary = AttachComposeCardAnnotations(lang, wireReport, summary, composed, prepared.EditableText, baselineText, missingDecisionAsk, dialectResidual)
	}
	mentions := outboundtext.PreparedMentions(prepared.Bindings)
	envPrep = PrepareMessageSendEnvelope(channel, target, replyTo, replyInThread, string(defaultSender), sourceAccount, prepared.EditableText, mentions, nil, nil)
	approvedOptions = FreezeMessageSendOptionPayloads(channel, target, replyTo, replyInThread, identity, sourceAccount, prepOptions, prepared)
	return wireReport, rawReport, draftSHA, summary, envPrep, approvedOptions, composeAnnotated
}

// BuildMessageSendDurable packages canonical JSON args and metadata into a durable prepared
// message_send descriptor bound to ix's occurrence and sendID.
func BuildMessageSendDurable(
	machine, session string,
	rawArgs, rawMeta []byte,
	sendID string,
	needsPrivacyReview bool,
	ix proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(json.RawMessage(rawMeta))
	if err != nil {
		return nil
	}
	d = d.WithOrigin(machine, session).
		WithPolicy(ix.DecisionClass, ix.Private || needsPrivacyReview, false).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithIdempotencyToken(sendID+":"+ix.ID).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

// BuildMessageSendInteraction constructs the proto.Interaction for a prepared message_send card.
func BuildMessageSendInteraction(
	cardID, machine, session, summary, editableText, draftSHA string,
	needsPrivacyReview bool,
	protoOpts []proto.SenderOption,
	defaultSender proto.SenderKey,
	lintReport *proto.VoiceLintReport,
	suggestion *proto.RuleSuggestion,
	createdAt, expiresAt time.Time,
) proto.Interaction {
	return proto.Interaction{
		ID:            cardID,
		MachineID:     machine,
		SessionID:     session,
		Kind:          proto.IxPermission,
		ToolName:      "message_send",
		SessionTitle:  "Persona",
		OutwardWrite:  true,
		Private:       needsPrivacyReview,
		DecisionClass: proto.DecisionOutward,
		Summary:       summary,
		EditableText:  editableText,
		SenderOptions: protoOpts,
		DefaultSender: defaultSender,
		LintReport:    lintReport,
		DraftSHA256:   draftSHA,
		Suggestion:    suggestion,
		CreatedAt:     createdAt,
		ExpiresAt:     expiresAt,
	}
}

// NormalizeCompositeMessageText normalizes line endings and surrounding whitespace for composite
// one-shot message matching.
func NormalizeCompositeMessageText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

// ValidateCompositeBotMessageFields enforces the P0 composite one-shot boundary: strictly
// channel="larkcli", identity="bot", exact oc_ group chat target, and valid non-empty UTF-8 text.
func ValidateCompositeBotMessageFields(channel, identity, target, text string) (normTarget, wireText string, plainLabels []string, err error) {
	ch := strings.TrimSpace(channel)
	id := strings.TrimSpace(identity)
	tgt := strings.TrimSpace(target)
	if ch != "larkcli" {
		return "", "", nil, errors.New("follow_up_message only supports channel \"larkcli\"")
	}
	if id != "bot" {
		return "", "", nil, errors.New("follow_up_message only supports identity \"bot\" (never \"user\" or send-as-user)")
	}
	if !ValidMessageChat(tgt) {
		return "", "", nil, errors.New("follow_up_message requires an exact oc_ group chat target (never empty, wildcard, or DM)")
	}
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" || len(text) > outboundtext.MaxMessageBytes {
		return "", "", nil, errors.New("follow_up_message requires valid UTF-8 text (1–16000 bytes)")
	}
	prepared, err := outboundtext.Prepare(text, nil)
	if err != nil {
		return "", "", nil, fmt.Errorf("follow_up_message: %w", err)
	}
	if strings.TrimSpace(prepared.WireText) == "" || len(prepared.WireText) > outboundtext.MaxMessageBytes {
		return "", "", nil, errors.New("follow_up_message requires valid UTF-8 text (1–16000 bytes)")
	}
	_, plainLabels = outboundtext.PreviewLabels(prepared.Bindings, true)
	return tgt, prepared.WireText, plainLabels, nil
}

// MergeUniqueMentionLabels deduplicates non-empty trimmed mention preview labels in order.
func MergeUniqueMentionLabels(groups ...[]string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, g := range groups {
		for _, label := range g {
			label = strings.TrimSpace(label)
			if label == "" {
				continue
			}
			if _, dup := seen[label]; dup {
				continue
			}
			seen[label] = struct{}{}
			out = append(out, label)
		}
	}
	return out
}

// CompositePreviewMessage renders preview text and mention labels for a composite bot follow-up.
func CompositePreviewMessage(wireText string, storedPlain []string) (editable string, boundMentions, plainMentions []string) {
	if prepared, err := outboundtext.Prepare(wireText, nil); err == nil {
		bound, plain := outboundtext.PreviewLabels(prepared.Bindings, true)
		return prepared.EditableText, bound, MergeUniqueMentionLabels(storedPlain, plain)
	}
	return wireText, nil, MergeUniqueMentionLabels(storedPlain)
}

// CompositeBotOption selects the exact larkcli bot sender option from prepared outbound options
// and strictly requires an enabled bot option targeting target with verified group ChatScope.
func CompositeBotOption(options []assistantwire.InboxOutboundOption, target string) (*assistantwire.InboxOutboundOption, bool) {
	for i := range options {
		opt := &options[i]
		if opt.Connector != "larkcli" || opt.OptionKey != "bot" || opt.Identity != connectorwire.OutboundIdentityBot {
			continue
		}
		if opt.Disabled {
			return nil, false
		}
		if opt.DispatchTarget != "" && opt.DispatchTarget != target {
			return nil, false
		}
		if opt.ChatScope != connectorwire.OutboundChatScopeGroup {
			return nil, false
		}
		return opt, true
	}
	return nil, false
}

// FormatCompositeFollowUpPreview renders the previewed downstream bot message for a decision card.
// When escape is non-nil (e.g. botcard.EscapeMarkdown), display lines are escaped for markdown.
func FormatCompositeFollowUpPreview(
	l i18n.Lang,
	idx int,
	label, channel, identity, target, wireText string,
	storedPlain []string,
	targetDisplay string,
	escape func(string) string,
) string {
	if targetDisplay == "" {
		targetDisplay = target
	}
	editable, boundMentions, plainMentions := CompositePreviewMessage(wireText, storedPlain)
	esc := func(s string) string {
		if escape != nil {
			return escape(s)
		}
		return s
	}
	header := esc(i18n.T(l, "assistant-reports.decision_follow_up_item", i18n.Args{
		"n": idx + 1, "label": label, "channel": channel,
		"identity": i18n.T(l, "assistant-outbound."+identity), "target": targetDisplay,
	}))
	body := esc(i18n.T(l, "assistant-outbound.send_body", i18n.Args{"text": editable}))
	scopeNote := esc(i18n.T(l, "assistant-reports.decision_follow_up_scope_note"))
	lines := []string{header}
	if len(boundMentions) > 0 {
		lines = append(lines, esc(i18n.T(l, "assistant-outbound.send_mentions", i18n.Args{"mentions": strings.Join(boundMentions, ", ")})))
	}
	if len(plainMentions) > 0 {
		lines = append(lines, esc(i18n.T(l, "assistant-outbound.send_mentions_plain_text", i18n.Args{"mentions": strings.Join(plainMentions, ", ")})))
	}
	lines = append(lines, body, scopeNote)
	return strings.Join(lines, "\n")
}

// FormatCompositeFollowUpPlainLine renders a single-line summary of a composite follow-up message.
func FormatCompositeFollowUpPlainLine(l i18n.Lang, channel, identity, target, wireText string, storedPlain []string) string {
	editable, _, _ := CompositePreviewMessage(wireText, storedPlain)
	return i18n.T(l, "assistant-reports.decision_follow_up_plain", i18n.Args{
		"channel": channel, "identity": i18n.T(l, "assistant-outbound."+identity), "target": target, "text": editable,
	})
}
