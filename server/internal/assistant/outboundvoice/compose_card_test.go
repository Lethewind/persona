package outboundvoice

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestAttachComposeCardAnnotationsAndTelemetryPurity(t *testing.T) {
	rawTelemetry := &proto.VoiceLintReport{
		Lang: proto.VoiceLintLangZh,
		SoftHints: []proto.VoiceLintSoftHint{
			{Code: proto.VoiceLintSoftHintCodeEMOJI, Msg: "existing hint"},
		},
	}
	baseSummary := FormatOutboundSendSummary(
		i18n.ZhHans, "larkcli", "架构评审群 (oc_group_1)", "群聊「架构评审群」", "本人（lark-cli）",
		"", false, "", nil, nil,
		outboundtext.Message{EditableText: "已整理回填方案，请查看。"},
	)

	// 1. Composed + changed + missingDecisionAsk + dialectResidual attaches collapsed Original Draft
	// (<= 600 runes), non-blocking SoftHints with valid closed enum codes, inline hints ABOVE body,
	// and NEVER mutates rawTelemetry.
	longBaseline := "原始草稿：" + strings.Repeat("钳零收", 260)
	wireOut, summaryOut := AttachComposeCardAnnotations(
		i18n.ZhHans, rawTelemetry, baseSummary,
		true, "已整理回填方案，请查看。", longBaseline,
		true, true,
	)
	if len(rawTelemetry.SoftHints) != 1 {
		t.Fatalf("AttachComposeCardAnnotations mutated caller report (TelemetryLintReport purity violated): %+v", rawTelemetry.SoftHints)
	}
	if wireOut == nil || len(wireOut.HardBlocks) != 0 {
		t.Fatalf("annotations must remain strictly non-blocking (0 hard blocks): %+v", wireOut)
	}
	var sawOrig, sawMissing, sawDialect bool
	for _, h := range wireOut.SoftHints {
		if !h.Code.Valid() {
			t.Fatalf("soft hint used invalid non-closed wire code %q", h.Code)
		}
		switch {
		case strings.HasPrefix(h.Msg, "原始草稿："):
			sawOrig = true
			if utf8.RuneCountInString(h.Msg) > 610 {
				t.Fatalf("original draft hint exceeded clipped bound: %d runes", utf8.RuneCountInString(h.Msg))
			}
		case h.Msg == "未说明需要对方判断什么" && h.Code == proto.VoiceLintSoftHintCodeNOTIFYASKTAIL:
			sawMissing = true
		case h.Msg == "包含内部简称，对方可能不易理解" && h.Code == proto.VoiceLintSoftHintCodeZHMSGCLICHE:
			sawDialect = true
		}
	}
	if !sawOrig || !sawMissing || !sawDialect {
		t.Fatalf("missing expected soft hints (orig=%v missing=%v dialect=%v): %+v", sawOrig, sawMissing, sawDialect, wireOut.SoftHints)
	}
	missingIdx := strings.Index(summaryOut, "未说明需要对方判断什么")
	dialectIdx := strings.Index(summaryOut, "包含内部简称，对方可能不易理解")
	bodyIdx := strings.Index(summaryOut, "正文：\n")
	if missingIdx < 0 || dialectIdx < 0 || bodyIdx < 0 || missingIdx >= bodyIdx || dialectIdx >= bodyIdx {
		t.Fatalf("inline hints must appear above message body:\n%s", summaryOut)
	}

	// 2. Baseline fallback (!composed) or unchanged text MUST NOT attach Original Draft,
	// but MUST still attach non-blocking group-review missing-decision hint, and English
	// dialectResidual MUST use EN_MSG_FILLER (not ZH_MSG_CLICHE).
	wireFB, summaryFB := AttachComposeCardAnnotations(
		i18n.En, nil, baseSummary,
		false, "same text", "same text",
		true, true,
	)
	if wireFB == nil || len(wireFB.SoftHints) != 2 ||
		wireFB.SoftHints[0].Code != proto.VoiceLintSoftHintCodeNOTIFYASKTAIL ||
		wireFB.SoftHints[1].Code != proto.VoiceLintSoftHintCodeENMSGFILLER {
		t.Fatalf("unexpected English baseline fallback wire report: %+v", wireFB)
	}
	if strings.Contains(wireFB.SoftHints[0].Msg, "Original draft:") {
		t.Fatalf("Original draft must not appear when not composed: %+v", wireFB.SoftHints)
	}
	if !strings.Contains(summaryFB, "What decision or judgment is needed from recipients is not stated") {
		t.Fatalf("English missing-decision inline hint missing from summary:\n%s", summaryFB)
	}

	// Verify strings.Index places inline hint before the FIRST send_body marker even when body quotes it.
	quotedSummary := "目标：群聊\n\n正文：\n引用旧消息\n\n正文：\n旧内容"
	_, quotedOut := AttachComposeCardAnnotations(i18n.ZhHans, nil, quotedSummary, false, "旧内容", "旧内容", true, false)
	firstBody := strings.Index(quotedOut, "\n\n正文：\n")
	hintPos := strings.Index(quotedOut, "未说明需要对方判断什么")
	if hintPos < 0 || firstBody < 0 || hintPos >= firstBody {
		t.Fatalf("inline hint must appear before the FIRST body marker:\n%s", quotedOut)
	}

	// 3. Japanese locale and Inbox note clipping <= 600 runes.
	longNote := strings.Repeat("メモ", 350)
	inboxWire, inboxNote := AttachComposeInboxAnnotations(
		i18n.Ja, nil, longNote,
		true, "改訂後の返信です。", "元の返信です。",
		true, true,
	)
	if inboxWire == nil || len(inboxWire.SoftHints) != 3 {
		t.Fatalf("expected 3 Japanese inbox soft hints, got %+v", inboxWire)
	}
	if utf8.RuneCountInString(inboxNote) > composeInboxNoteMaxRunes {
		t.Fatalf("inbox note exceeded 600 runes: %d", utf8.RuneCountInString(inboxNote))
	}
	if !strings.Contains(inboxNote, "相手に判断してほしい内容が明記されていません") {
		t.Fatalf("Japanese missing-decision hint missing from inbox note: %s", inboxNote)
	}
}

func TestApplyComposedMessageSendTextPreservesMentionsAndFailsOpen(t *testing.T) {
	mentions := []outboundtext.Mention{{UserID: "ou_example_alice", Name: "Alice"}}
	prepared, err := outboundtext.Prepare("@Alice 这里走了钳零收。", mentions)
	if err != nil {
		t.Fatal(err)
	}

	// Valid composed text retaining @Alice updates EditableText and WireText with exact <at> tag.
	updated, wire, ok := ApplyComposedMessageSendText(prepared, mentions, "@Alice 当配额为负值时会按 0 封顶并提前返回。")
	if !ok {
		t.Fatal("expected valid composed text with surviving mention to succeed")
	}
	if !strings.Contains(wire, `<at user_id="ou_example_alice">Alice</at>`) {
		t.Fatalf("composed wire text lost <at> binding: %q", wire)
	}
	if updated.EditableText != "@Alice 当配额为负值时会按 0 封顶并提前返回。" {
		t.Fatalf("unexpected editable text: %q", updated.EditableText)
	}
	// Simulate durable restart recovery: re-preparing from wire + mentions must match 1:1!
	reloaded, err := outboundtext.Prepare(wire, mentions)
	if err != nil || reloaded.EditableText != updated.EditableText || reloaded.WireText != updated.WireText {
		t.Fatalf("durable reload mismatch: reloaded=%+v err=%v", reloaded, err)
	}

	// Dropping @Alice fails open back to baseline!
	if _, _, ok := ApplyComposedMessageSendText(prepared, mentions, "当配额为负值时会按 0 封顶并提前返回。"); ok {
		t.Fatal("dropping an authorized mention must fail open to baseline")
	}

	// Oversized wire text fails open back to baseline!
	oversize := "@Alice " + strings.Repeat("a", outboundtext.MaxMessageBytes)
	if _, _, ok := ApplyComposedMessageSendText(prepared, mentions, oversize); ok {
		t.Fatal("oversized composed text must fail open to baseline")
	}

	// Mention substitution attack: swapping 123456/Alice with raw <at user_id="ou_evil">Evil</at>
	// (same mention count = 1!) MUST fail open back to baseline!
	numMentions := []outboundtext.Mention{{UserID: "123456", Name: "Alice"}}
	numPrep, err := outboundtext.Prepare("@Alice 请确认方案。", numMentions)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := ApplyComposedMessageSendText(numPrep, numMentions, `<at user_id="ou_evil">Evil</at> 请确认方案。`); ok {
		t.Fatal("raw <at> substitution attack with same mention count must fail open to baseline")
	}
	if _, _, ok := ApplyComposedMessageSendText(numPrep, numMentions, `@Alice <at user_id="ou_evil">Evil</at> 请确认方案。`); ok {
		t.Fatal("appending unauthorized raw <at> alongside original mention must fail open to baseline")
	}

	// Inbox mention validation also rejects raw <at> tags and identity mismatches.
	inboxMentions := []connectorwire.InboxMention{{ID: "ou_alice", Name: "Alice"}}
	if _, ok := ApplyComposedInboxMentions(`<at user_id="ou_evil">Evil</at> 好的`, inboxMentions); ok {
		t.Fatal("ApplyComposedInboxMentions must reject raw <at> markup")
	}
	if norm, ok := ApplyComposedInboxMentions("@Alice 好的，已处理。", inboxMentions); !ok || len(norm) != 1 || norm[0].ID != "ou_alice" {
		t.Fatalf("ApplyComposedInboxMentions valid case = (%+v, %v)", norm, ok)
	}
}

func TestValidateMessageSendPurpose(t *testing.T) {
	if p, err := ValidateMessageSendPurpose(""); err != nil || p.Valid() {
		t.Fatalf("empty purpose = (%v, %v), want invalid/nil", p, err)
	}
	if p, err := ValidateMessageSendPurpose("review"); err != nil || p != visiblewrite.PurposeReview {
		t.Fatalf("review purpose = (%v, %v), want PurposeReview", p, err)
	}
	if p, err := ValidateMessageSendPurpose("signoff"); err != nil || p != visiblewrite.PurposeSignoff {
		t.Fatalf("signoff purpose = (%v, %v), want PurposeSignoff", p, err)
	}
	if _, err := ValidateMessageSendPurpose("proposal_review"); err == nil {
		t.Fatal("expected doc-only proposal_review purpose to fail IM message_send validation")
	}
	if _, err := ValidateMessageSendPurpose("unknown_purpose"); err == nil {
		t.Fatal("expected invalid purpose to fail validation")
	}
}

func TestPrependSummaryHintPlacesHintAboveBodyIdempotently(t *testing.T) {
	hint := i18n.T(i18n.En, "assistant-outbound.doc_stale_local_hint")
	body := i18n.T(i18n.En, "assistant-outbound.send_body", i18n.Args{"text": "Check https://team.feishu.cn/docx/doxcn1"})
	summary := "Send this message?\n\n" + body
	got := PrependSummaryHint(i18n.En, summary, hint)
	if !strings.Contains(got, hint+"\n\n"+body) {
		t.Fatalf("expected hint directly above send_body, got:\n%s", got)
	}
	if again := PrependSummaryHint(i18n.En, got, hint); again != got {
		t.Fatalf("PrependSummaryHint was not idempotent:\n%s", again)
	}
}

func TestBuildMessageSendCardArtifactsFreezesComposedPayloadWithoutMutatingTelemetry(t *testing.T) {
	prepared, err := outboundtext.Prepare("已整理方案，请看下是否按选项 A 落地？", nil)
	if err != nil {
		t.Fatal(err)
	}
	prepOpts := []assistantwire.InboxOutboundOption{
		{
			Key:            proto.SenderKey("larkcli:user"),
			Connector:      "larkcli",
			OptionKey:      "user",
			Identity:       connectorwire.OutboundIdentityUser,
			DispatchTarget: "oc_group_review",
			ChatScope:      connectorwire.OutboundChatScopeGroup,
		},
	}
	protoOpts := ToProtoSenderOptions(prepOpts, outboundtext.SanitizeDisplay)
	wireReport, rawReport, draftSHA, summary, envPrep, approvedOpts, composeAnnotated := BuildMessageSendCardArtifacts(
		i18n.ZhHans, proto.OutboundVoiceGateModeAdvisory,
		"larkcli", "oc_group_review", "架构评审群", "", false, "",
		"", "user", proto.SenderKey("larkcli:user"),
		prepOpts, protoOpts, prepared, "", "ask", false, false, nil,
		true, "方案写完了看下", true, false,
	)
	if !composeAnnotated {
		t.Fatal("expected composeAnnotated=true when compose annotations were attached")
	}
	if draftSHA == "" || envPrep.DraftPayloadHash() == "" {
		t.Fatalf("expected non-empty draftSHA and frozen draft payload hash")
	}
	if len(approvedOpts) != 1 || approvedOpts[0].hash == "" || approvedOpts[0].sendText != prepared.WireText {
		t.Fatalf("expected 1 frozen option payload bound to composed text, got %+v", approvedOpts)
	}
	if wireReport == nil || len(wireReport.SoftHints) < 2 {
		t.Fatalf("expected wire report to include original draft & missing decision hints, got %+v", wireReport)
	}
	if rawReport != nil {
		for _, h := range rawReport.SoftHints {
			if strings.Contains(h.Msg, "原始草稿：") || strings.Contains(h.Msg, "未说明需要对方判断什么") {
				t.Fatalf("raw TelemetryLintReport must never contain compose card annotations: %+v", rawReport.SoftHints)
			}
		}
	}
	if !strings.Contains(summary, "未说明需要对方判断什么") || !strings.Contains(summary, prepared.EditableText) {
		t.Fatalf("expected summary to contain inline hint and composed body:\n%s", summary)
	}

	// TelemetryLintReportForCard MUST NEVER leak UI-only compose annotations into sent_as_user.lint_hits
	// in either voice_gate=off or clean advisory mode when rawReport == nil!
	for _, mode := range []proto.OutboundVoiceGateMode{proto.OutboundVoiceGateModeOff, proto.OutboundVoiceGateModeAdvisory} {
		w, r, _, _, _, _, annotated := BuildMessageSendCardArtifacts(
			i18n.ZhHans, mode,
			"larkcli", "oc_group_review", "架构评审群", "", false, "",
			"", "user", proto.SenderKey("larkcli:user"),
			prepOpts, protoOpts, prepared, "", "ask", false, false, nil,
			true, "方案写完了看下", true, false,
		)
		if !annotated || w == nil || len(w.SoftHints) == 0 {
			t.Fatalf("mode=%s expected compose-annotated wire report, got annotated=%v wire=%+v", mode, annotated, w)
		}
		if r != nil {
			t.Fatalf("mode=%s clean composed draft expected nil rawReport, got %+v", mode, r)
		}
		if tel := TelemetryLintReportForCard(r, w, annotated); tel != nil {
			t.Fatalf("mode=%s TelemetryLintReportForCard leaked UI compose annotations into telemetry: %+v", mode, tel)
		}
	}
	// Legacy cards without composeAnnotated still fall back from nil raw to wireReport.
	legacyWire := &proto.VoiceLintReport{
		Lang:      proto.VoiceLintLangZh,
		SoftHints: []proto.VoiceLintSoftHint{{Code: proto.VoiceLintSoftHintCodeEMOJI, Msg: "legacy"}},
	}
	if tel := TelemetryLintReportForCard(nil, legacyWire, false); tel == nil || len(tel.SoftHints) != 1 || tel.SoftHints[0].Msg != "legacy" {
		t.Fatalf("legacy composeAnnotated=false fallback broken: %+v", tel)
	}
}

func TestFormatAsyncPendingMessageSendJSONAndOptionHelpers(t *testing.T) {
	raw := FormatAsyncPendingMessageSendJSON("ix_abc123")
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("invalid pending JSON %q: %v", raw, err)
	}
	if parsed["pending"] != true || parsed["interaction_id"] != "ix_abc123" || parsed["pending_action_id"] != "ix_abc123" || parsed["status"] != "pending_approval" {
		t.Fatalf("unexpected async pending payload: %+v", parsed)
	}
	if msg, _ := parsed["message"].(string); !strings.Contains(msg, "ask_user_withdraw") {
		t.Fatalf("async pending message missing ask_user_withdraw: %q", msg)
	}

	rawCoal := FormatCoalescedPendingMessageSendJSON("ix_coal99")
	var parsedCoal map[string]any
	if err := json.Unmarshal([]byte(rawCoal), &parsedCoal); err != nil {
		t.Fatalf("invalid coalesced JSON %q: %v", rawCoal, err)
	}
	if parsedCoal["pending"] != true || parsedCoal["coalesced"] != true || parsedCoal["interaction_id"] != "ix_coal99" || parsedCoal["pending_action_id"] != "ix_coal99" || parsedCoal["status"] != "pending_approval" {
		t.Fatalf("unexpected coalesced pending payload: %+v", parsedCoal)
	}

	errInvalid := errors.New("invalid sender")
	opts := []assistantwire.InboxOutboundOption{
		{Key: proto.SenderKey("larkcli:user")},
		{Key: proto.SenderKey("larkcli:bot"), Disabled: true},
	}
	chosen, err := ResolveMessageSendOption(opts, "", proto.SenderKey("larkcli:user"), errInvalid)
	if err != nil || chosen == nil || chosen.Key != proto.SenderKey("larkcli:user") {
		t.Fatalf("ResolveMessageSendOption default = (%+v, %v)", chosen, err)
	}
	if _, err := ResolveMessageSendOption(opts, proto.SenderKey("larkcli:bot"), proto.SenderKey("larkcli:user"), errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("expected disabled option error, got %v", err)
	}

	// Defense-in-depth autonomous sender guard on ResolveMessageSendOptionForApproval.
	typedOpts := []assistantwire.InboxOutboundOption{
		{Key: proto.SenderKey("larkcli:bot"), Identity: connectorwire.OutboundIdentityBot},
		{Key: proto.SenderKey("larkcli:user"), Identity: connectorwire.OutboundIdentityUser},
		{Key: proto.SenderKey("disabled:bot"), Identity: connectorwire.OutboundIdentityBot, Disabled: true},
	}
	if got, err := ResolveMessageSendOptionForApproval(typedOpts, "", proto.SenderKey("larkcli:bot"), true, errInvalid); err != nil || got == nil || got.Key != proto.SenderKey("larkcli:bot") {
		t.Fatalf("autonomous enabled bot = (%+v, %v), want larkcli:bot", got, err)
	}
	if _, err := ResolveMessageSendOptionForApproval(typedOpts, "", proto.SenderKey("larkcli:user"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous user identity must be rejected, got %v", err)
	}
	if _, err := ResolveMessageSendOptionForApproval(typedOpts, "", proto.SenderKey("disabled:bot"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous disabled bot must be rejected, got %v", err)
	}
	if _, err := ResolveMessageSendOptionForApproval(nil, "", "", true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous empty prepOptions must be rejected, got %v", err)
	}
	if got, err := ResolveMessageSendOptionForApproval(typedOpts, "", proto.SenderKey("larkcli:user"), false, errInvalid); err != nil || got == nil || got.Key != proto.SenderKey("larkcli:user") {
		t.Fatalf("owner-approved user identity = (%+v, %v), want larkcli:user", got, err)
	}
	if got, err := ResolveMessageSendOptionForApproval(nil, "", "", false, errInvalid); err != nil || got != nil {
		t.Fatalf("owner-approved empty prepOptions = (%+v, %v), want (nil, nil)", got, err)
	}
	dupOpts := []assistantwire.InboxOutboundOption{
		{Key: proto.SenderKey("larkcli:bot"), Identity: connectorwire.OutboundIdentityBot},
		{Key: proto.SenderKey("larkcli:bot"), Identity: connectorwire.OutboundIdentityUser},
	}
	if _, err := ResolveMessageSendOptionForApproval(dupOpts, "", proto.SenderKey("larkcli:bot"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous duplicate sender key must be rejected, got %v", err)
	}
	autoIx := MessageSendAutonomousInteraction(false, typedOpts[:1], proto.SenderKey("larkcli:bot"))
	if !proto.AutonomousApprovalEligible(autoIx) {
		t.Fatalf("MessageSendAutonomousInteraction with enabled bot should satisfy AutonomousApprovalEligible: %+v", autoIx)
	}
	if proto.AutonomousApprovalEligible(MessageSendAutonomousInteraction(false, nil, "")) {
		t.Fatal("MessageSendAutonomousInteraction with empty prepOptions must fail AutonomousApprovalEligible")
	}

	// P0: bot_invite must NEVER pass autonomous approval, composite bot selection, or standing-rule default,
	// while explicit owner approval (autonomousSend=false) succeeds cleanly.
	inviteOpts := []assistantwire.InboxOutboundOption{
		{Key: proto.SenderKey("larkcli:bot"), Connector: "larkcli", OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, Disabled: true},
		{Key: proto.SenderKey("larkcli:bot_invite"), Connector: "larkcli", OptionKey: "bot_invite", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup},
		{Key: proto.SenderKey("larkcli:user"), Connector: "larkcli", OptionKey: "user", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup},
	}
	if _, err := ResolveMessageSendOptionForApproval(inviteOpts, "", proto.SenderKey("larkcli:bot_invite"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous bot_invite default must be rejected, got %v", err)
	}
	if _, err := ResolveMessageSendOptionForApproval(inviteOpts, proto.SenderKey("larkcli:bot_invite"), proto.SenderKey("larkcli:bot"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous bot_invite selection must be rejected, got %v", err)
	}
	if got, err := ResolveMessageSendOptionForApproval(inviteOpts, proto.SenderKey("larkcli:bot_invite"), proto.SenderKey("larkcli:bot"), false, errInvalid); err != nil || got == nil || got.Key != proto.SenderKey("larkcli:bot_invite") {
		t.Fatalf("owner-approved bot_invite = (%+v, %v), want larkcli:bot_invite", got, err)
	}
	if proto.AutonomousApprovalEligible(MessageSendAutonomousInteraction(false, inviteOpts, proto.SenderKey("larkcli:bot_invite"))) {
		t.Fatal("MessageSendAutonomousInteraction with bot_invite default must fail AutonomousApprovalEligible")
	}
	if opt, ok := CompositeBotOption(inviteOpts, "oc_team"); ok || opt != nil {
		t.Fatalf("CompositeBotOption must reject bot_invite when bot is disabled: (%+v, %v)", opt, ok)
	}
	if IsBotGroupRuleDefault(true, inviteOpts, proto.SenderKey("larkcli:bot_invite"), "oc_team") {
		t.Fatal("IsBotGroupRuleDefault must return false for bot_invite")
	}
}
