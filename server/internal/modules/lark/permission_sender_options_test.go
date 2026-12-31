package lark

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func parseCardMap(t *testing.T, card *botcard.Card) (string, map[string]any) {
	t.Helper()
	js := card.JSON()
	if err := botcard.ValidateCardNesting(js); err != nil {
		t.Fatalf("ValidateCardNesting failed: %v\ncard=%s", err, js)
	}
	if err := botcard.ValidateOverflowActions(js); err != nil {
		t.Fatalf("ValidateOverflowActions failed: %v\ncard=%s", err, js)
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(js), &root); err != nil {
		t.Fatalf("card JSON invalid: %v", err)
	}
	return js, root
}

func findCardElementsByTag(node any, tag string) []map[string]any {
	var out []map[string]any
	switch v := node.(type) {
	case map[string]any:
		if v["tag"] == tag {
			out = append(out, v)
		}
		for _, child := range v {
			out = append(out, findCardElementsByTag(child, tag)...)
		}
	case []any:
		for _, child := range v {
			out = append(out, findCardElementsByTag(child, tag)...)
		}
	}
	return out
}

func findFormElementByName(root map[string]any, formName, fieldName string) map[string]any {
	for _, f := range findCardElementsByTag(root, "form") {
		if f["name"] != formName {
			continue
		}
		for _, el := range findCardElementsByTag(f, "select_static") {
			if el["name"] == fieldName {
				return el
			}
		}
		for _, el := range findCardElementsByTag(f, "input") {
			if el["name"] == fieldName {
				return el
			}
		}
		for _, el := range findCardElementsByTag(f, "button") {
			if el["name"] == fieldName {
				return el
			}
		}
	}
	return nil
}

func buttonCallbackValue(btn map[string]any) map[string]any {
	behs, _ := btn["behaviors"].([]any)
	for _, raw := range behs {
		b, ok := raw.(map[string]any)
		if ok && b["type"] == "callback" {
			val, _ := b["value"].(map[string]any)
			return val
		}
	}
	return nil
}

func syntheticOutboundPermission(defaultSender proto.SenderKey, opts []proto.SenderOption) proto.Interaction {
	return proto.Interaction{
		ID:            "ix_outbound_1",
		MachineID:     "server",
		SessionID:     "s_main",
		Kind:          proto.IxPermission,
		ToolName:      "message_send",
		Summary:       "Send update to Project Alpha channel: release checklist is ready.",
		EditableText:  "Release checklist is ready for review.",
		DefaultSender: defaultSender,
		SenderOptions: opts,
		CreatedAt:     time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC),
	}
}

func TestPermissionCardSenderOptionsRendering(t *testing.T) {
	botKey := proto.SenderKey("chat:bot")
	userKey := proto.SenderKey("chat:user")
	view := assistantwire.AskView{
		Agent:     "Persona",
		Tool:      "Send message",
		OpenLabel: "Open on web",
		OpenURL:   "https://app.example.test/s/server/s_main",
	}

	t.Run("default_available", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Detail: "Project Alpha", Identity: proto.OutboundIdentityBot, ChatScope: proto.OutboundChatScopeGroup, Hint: "Posts via bot"},
			{Key: userKey, Label: "Owner Account", Detail: "Direct identity", Identity: proto.OutboundIdentityUser, ChatScope: proto.OutboundChatScopeOwnerDM},
		})
		js, root := parseCardMap(t, interactionCard(i18n.ZhHans, ix, view))
		sel := findFormElementByName(root, "permission", "sender")
		if sel == nil {
			t.Fatalf("missing sender select_static in permission form: %s", js)
		}
		if got := sel["initial_option"]; got != string(botKey) {
			t.Fatalf("initial_option = %v, want %q", got, botKey)
		}
		if allowBtn := findFormElementByName(root, "permission", "permission_allow"); allowBtn == nil {
			t.Fatalf("missing permission_allow button")
		} else if _, hasConfirm := allowBtn["confirm"]; hasConfirm {
			t.Fatalf("permission_allow should not attach send-as-user confirm when bot identity is also available")
		}
		if findFormElementByName(root, "permission", "permission_always") != nil || strings.Contains(js, `"always":"1"`) {
			t.Fatalf("always allow must never be rendered when SenderOptions is non-empty: %s", js)
		}
		for _, want := range []string{"Team Bot", "Owner Account", "Project Alpha", "Posts via bot", i18n.T(i18n.ZhHans, "assistant-feishu_cards.sender_default_tag"), i18n.T(i18n.ZhHans, "assistant-feishu_cards.sender_as_user_warning")} {
			if !strings.Contains(js, want) {
				t.Errorf("card missing %q", want)
			}
		}
	})

	t.Run("default_disabled_non_auto_promotion", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Detail: "Project Alpha", Identity: proto.OutboundIdentityBot, ChatScope: proto.OutboundChatScopeGroup, Disabled: true, UnavailableReason: "Bot is not a member of this group"},
			{Key: userKey, Label: "Owner Account", Detail: "Personal account", Identity: proto.OutboundIdentityUser, ChatScope: proto.OutboundChatScopeGroup},
		})
		js, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
		sel := findFormElementByName(root, "permission", "sender")
		if sel == nil {
			t.Fatalf("missing sender select_static: %s", js)
		}
		if _, hasInitial := sel["initial_option"]; hasInitial {
			t.Fatalf("non-auto-promotion violation: initial_option must not be set when DefaultSender is disabled: %#v", sel)
		}
		opts, _ := sel["options"].([]any)
		if len(opts) != 1 {
			t.Fatalf("select options count = %d, want 1 (only available user option)", len(opts))
		}
		if optMap, _ := opts[0].(map[string]any); optMap["value"] != string(userKey) {
			t.Fatalf("select option = %#v, want %q", optMap, userKey)
		}
		allowBtn := findFormElementByName(root, "permission", "permission_allow")
		if allowBtn == nil {
			t.Fatalf("missing permission_allow button")
		}
		if _, hasConfirm := allowBtn["confirm"]; !hasConfirm {
			t.Fatalf("permission_allow must attach send-as-user confirmation dialog when only user identity is available")
		}
		if findFormElementByName(root, "permission", "permission_always") != nil {
			t.Fatalf("always allow must be hidden for SenderOptions")
		}
		for _, want := range []string{"Bot is not a member of this group", i18n.T(i18n.En, "assistant-feishu_cards.sender_pick_available"), i18n.T(i18n.En, "assistant-feishu_cards.sender_as_user_warning")} {
			if !strings.Contains(js, want) {
				t.Errorf("card missing %q", want)
			}
		}
	})

	t.Run("default_empty_non_auto_promotion", func(t *testing.T) {
		ix := syntheticOutboundPermission("", []proto.SenderOption{
			{Key: userKey, Label: "Owner Account", Identity: proto.OutboundIdentityUser, ChatScope: proto.OutboundChatScopeOwnerDM},
		})
		js, root := parseCardMap(t, interactionCard(i18n.Ja, ix, view))
		sel := findFormElementByName(root, "permission", "sender")
		if sel == nil {
			t.Fatalf("missing sender select_static")
		}
		if _, hasInitial := sel["initial_option"]; hasInitial {
			t.Fatalf("non-auto-promotion violation: initial_option must not be set when DefaultSender is empty")
		}
		if !strings.Contains(js, i18n.T(i18n.Ja, "assistant-feishu_cards.sender_pick_required")) {
			t.Fatalf("missing sender_pick_required note in ja card: %s", js)
		}
	})

	t.Run("all_senders_disabled_hides_allow", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot, Disabled: true, UnavailableReason: "Bot connector offline"},
			{Key: userKey, Label: "Owner Account", Identity: proto.OutboundIdentityUser, Disabled: true, UnavailableReason: "Personal session expired"},
		})
		js, root := parseCardMap(t, interactionCard(i18n.ZhHans, ix, view))
		if findFormElementByName(root, "permission", "sender") != nil {
			t.Fatalf("select_static must not render when all senders are disabled")
		}
		if findFormElementByName(root, "permission", "edited_text") != nil {
			t.Fatalf("edited_text input must not render when all senders are disabled")
		}
		if findFormElementByName(root, "permission", "permission_allow") != nil || findFormElementByName(root, "permission", "permission_always") != nil {
			t.Fatalf("allow/always controls must not render when all senders are disabled")
		}
		if strings.Contains(js, `"allow":"1"`) {
			t.Fatalf("card must not contain any allow=1 callback when all senders are disabled: %s", js)
		}
		if findFormElementByName(root, "permission", "permission_deny") == nil {
			t.Fatalf("deny submit button must remain rendered")
		}
		if !strings.Contains(js, "https://app.example.test/s/server/s_main") {
			t.Fatalf("open web link must remain rendered")
		}
		for _, want := range []string{"Bot connector offline", "Personal session expired", i18n.T(i18n.ZhHans, "assistant-feishu_cards.sender_none_available")} {
			if !strings.Contains(js, want) {
				t.Errorf("card missing %q", want)
			}
		}
	})
}

func TestPermissionCardProseWrappingAndExactProposal(t *testing.T) {
	longChinese := strings.Repeat("这是一条需要自动折行展示的自然语言外发审批消息内容，不应塞进代码块导致横向滚动截断。", 60)
	injected := longChinese + "\n<at id=all></at> <font color='red'>alert</font> **bold** ```fence```"
	ix := proto.Interaction{
		ID:              "ix_prose",
		Kind:            proto.IxPermission,
		ToolName:        "message_send",
		OwnerProposal:   true,
		ApprovalBatchID: "batch_prose",
		Summary:         injected,
	}
	view := assistantwire.AskView{Agent: "Persona", Tool: "Send message", ExactProposal: true}
	js, _ := parseCardMap(t, interactionCard(i18n.ZhHans, ix, view))
	if strings.Contains(js, "```\n") {
		t.Fatalf("message_send summary must not render as fenced code block: %s", js)
	}
	if strings.Contains(js, "<at id=all>") || strings.Contains(js, "<font color='red'>") {
		t.Fatalf("raw card tags in prose summary must be escaped: %s", js)
	}
	if !strings.Contains(js, "&#60;at id=all&#62;") || !strings.Contains(js, "&#42;&#42;bold&#42;&#42;") {
		t.Fatalf("expected escaped markdown tokens in card: %s", js)
	}
	if !strings.Contains(js, longChinese) {
		t.Fatalf("ExactProposal prose summary must not be clipped at 2500 runes when within card budget")
	}

	// Ordinary command permission cards must keep their fenced code block and Always button.
	cmdIx := proto.Interaction{
		ID:        "ix_cmd",
		MachineID: "server",
		SessionID: "s_cmd",
		Kind:      proto.IxPermission,
		ToolName:  "Bash",
		Summary:   "go test ./internal/modules/lark/...",
	}
	cmdJS, _ := parseCardMap(t, interactionCard(i18n.En, cmdIx, assistantwire.AskView{Agent: "Agent", Tool: "Bash"}))
	if !strings.Contains(cmdJS, "```\\ngo test ./internal/modules/lark/...\\n```") {
		t.Fatalf("command permission card should keep fenced code block: %s", cmdJS)
	}
	if !strings.Contains(cmdJS, `"always":"1"`) {
		t.Fatalf("ordinary command permission card should keep Always allow button")
	}
}

func TestPermissionCardEditableTextBoundsAndSafeCardFallback(t *testing.T) {
	botKey := proto.SenderKey("chat:bot")
	view := assistantwire.AskView{
		Agent:         "Persona",
		Tool:          "Send message",
		ExactProposal: true,
		OpenLabel:     "Open on web",
		OpenURL:       "https://app.example.test/s/server/s_main",
	}

	t.Run("editable_within_limit_with_clarify_form", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		ix.CanClarify = true
		ix.EditableText = "Draft body within 1000 runes"
		_, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
		edit := findFormElementByName(root, "permission", "edited_text")
		if edit == nil {
			t.Fatalf("expected edited_text input")
		}
		if edit["default_value"] != ix.EditableText {
			t.Fatalf("default_value = %v, want %q", edit["default_value"], ix.EditableText)
		}
		allowBtn := findFormElementByName(root, "permission", "permission_allow")
		if got := buttonCallbackValue(allowBtn)["edit_input"]; got != "1" {
			t.Fatalf("permission_allow callback edit_input = %v, want \"1\"", got)
		}
		if findFormElementByName(root, "clarify", "question") == nil {
			t.Fatalf("expected second top-level clarify form when CanClarify=true")
		}
	})

	t.Run("editable_over_1000_runes_omits_input_and_hides_allow", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		ix.EditableText = strings.Repeat("长", maxEditInputRunes+50)
		js, root := parseCardMap(t, interactionCard(i18n.ZhHans, ix, view))
		if findFormElementByName(root, "permission", "edited_text") != nil {
			t.Fatalf("edited_text input must be omitted when EditableText exceeds %d runes", maxEditInputRunes)
		}
		if strings.Contains(js, i18n.T(i18n.ZhHans, "assistant-feishu_cards.edit_text_too_long_in_card")) {
			t.Fatalf("the edit-too-long note must not appear when the card blocks approval: %s", js)
		}
		if hasAllowCallback(root) {
			t.Fatalf("overlong editable text with no preview must not offer allow: %s", js)
		}
		if findFormElementByName(root, "permission", "permission_allow") != nil {
			t.Fatalf("permission form must not render its allow submit: %s", js)
		}
	})

	t.Run("long_editable_with_complete_preview_keeps_note_and_allow", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		body := strings.Repeat("c", maxEditInputRunes+1)
		ix.EditableText = body
		ix.MessagePreview = &proto.ApprovalMessagePreview{
			Channel: "message_send", Body: body, OriginalRunes: len([]rune(body)),
		}
		js, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
		if findFormElementByName(root, "permission", "edited_text") != nil {
			t.Fatalf("edited_text input must stay omitted over %d runes: %s", maxEditInputRunes, js)
		}
		if !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.edit_text_too_long_in_card")) {
			t.Fatalf("complete preview must still show the edit-too-long note: %s", js)
		}
		if findFormElementByName(root, "permission", "permission_allow") == nil {
			t.Fatalf("complete preview must keep the allow submit despite the long editable draft: %s", js)
		}
	})

	t.Run("oversized_card_triggers_safeCard_fallback", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		ix.OwnerProposal, ix.ApprovalBatchID = true, "batch_oversize"
		ix.Summary = strings.Repeat("A", maxCardJSONBytes+4000)
		js, root := parseCardMap(t, interactionCard(i18n.En, ix, view))
		if len(js) > maxCardJSONBytes {
			t.Fatalf("fallback card JSON size = %d > %d", len(js), maxCardJSONBytes)
		}
		if strings.Contains(js, `"allow":"1"`) || findFormElementByName(root, "permission", "permission_allow") != nil {
			t.Fatalf("safeCard fallback must drop allow controls: %s", js)
		}
		if !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.too_long_in_app")) {
			t.Fatalf("expected safeCard fallback note, got: %s", js)
		}
		if !strings.Contains(js, "https://app.example.test/s/server/s_main") {
			t.Fatalf("safeCard fallback must preserve Open on web button")
		}
	})
}

func makeCardActionEvent(t *testing.T, value, form map[string]any) json.RawMessage {
	t.Helper()
	payload := map[string]any{
		"operator": map[string]any{"open_id": "ou_owner"},
		"token":    "tok_test",
		"action": map[string]any{
			"value":      value,
			"form_value": form,
			"tag":        "button",
		},
		"context": map[string]any{
			"open_message_id": "om_card_1",
			"open_chat_id":    "oc_owner_dm",
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func setupCardActionTest(t *testing.T, lang i18n.Lang, ix proto.Interaction) (*Service, core) {
	t.Helper()
	f := newFakeHub()
	f.answerApp(assistantwire.AppInteractions, InteractionsGet, func(json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "interaction": ix}, nil
	})
	s := newTestService(t, f)
	s.lang = string(lang)
	c := s.chat()
	b := c.fbot()
	b.mu.Lock()
	c.loadBotLocked(context.Background())
	c.keepBotCardLocked(ix.ID, &botCard{MessageID: "om_card_1", Ix: ix})
	b.mu.Unlock()
	return s, c
}

func TestPermissionCardActionsSenderEditDenyAndLocalizedToasts(t *testing.T) {
	botKey := proto.SenderKey("chat:bot")
	userKey := proto.SenderKey("chat:user")

	t.Run("allow_with_explicit_sender_and_closed_card_echo", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
			{Key: userKey, Label: "Owner Account", Identity: proto.OutboundIdentityUser},
		})
		s, c := setupCardActionTest(t, i18n.En, ix)
		s.ch().resolutionText = func(l i18n.Lang, _ proto.Interaction, r proto.Resolution) string {
			if r.SelectedSender == userKey {
				return i18n.T(l, "assistant-feishu_cards.allowed") + " · Owner Account"
			}
			return i18n.T(l, "assistant-feishu_cards.allowed")
		}
		ev := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1", "created_at": ix.CreatedAt.Format(time.RFC3339Nano)},
			map[string]any{"sender": string(userKey), "edited_text": ix.EditableText, "deny_reason": ""},
		)
		resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_1"})
		if err != nil {
			t.Fatalf("FeishuAction error: %v", err)
		}
		if len(s.ch().resolved) != 1 {
			t.Fatalf("resolved count = %d, want 1", len(s.ch().resolved))
		}
		got := s.ch().resolved[0].r
		if got.Allow == nil || !*got.Allow || got.SelectedSender != userKey || got.EditedText != "" || got.Always {
			t.Fatalf("unexpected resolution: %+v", got)
		}
		if resp == nil || resp.Toast == nil || resp.Toast.Type != "success" || !strings.Contains(resp.Toast.Content, "Owner Account") {
			t.Fatalf("unexpected toast: %+v", resp)
		}
		if resp.Card == nil {
			t.Fatalf("expected closed answeredCard in response")
		}
		closed, ok := resp.Card.Data.(*botcard.Card)
		if !ok {
			t.Fatalf("unexpected card payload type %T", resp.Card.Data)
		}
		if !strings.Contains(closed.JSON(), "Owner Account") {
			t.Fatalf("closed card did not echo selected sender: %s", closed.JSON())
		}
	})

	t.Run("allow_omitted_sender_uses_available_default", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
			{Key: userKey, Label: "Owner Account", Identity: proto.OutboundIdentityUser},
		})
		s, c := setupCardActionTest(t, i18n.ZhHans, ix)
		ev := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
			map[string]any{},
		)
		if _, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_def"}); err != nil {
			t.Fatal(err)
		}
		if len(s.ch().resolved) != 1 || s.ch().resolved[0].r.SelectedSender != botKey {
			t.Fatalf("expected default bot sender, got %+v", s.ch().resolved)
		}
	})

	t.Run("allow_missing_sender_with_disabled_default_localized_all_langs", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot, Disabled: true, UnavailableReason: "offline"},
			{Key: userKey, Label: "Owner Account", Identity: proto.OutboundIdentityUser},
		})
		for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
			s, c := setupCardActionTest(t, lang, ix)
			ev := makeCardActionEvent(t,
				map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
				map[string]any{},
			)
			resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_nopick"})
			if err != nil {
				t.Fatal(err)
			}
			if len(s.ch().resolved) != 0 {
				t.Fatalf("lang=%s: must not resolve when default is disabled and sender is empty", lang)
			}
			want := i18n.T(lang, "assistant-feishu_cards.sender_pick_first")
			if resp == nil || resp.Toast == nil || resp.Toast.Type != "warning" || resp.Toast.Content != want {
				t.Fatalf("lang=%s: toast = %+v, want warning %q", lang, resp, want)
			}
			b := c.fbot()
			b.mu.Lock()
			_, stillPending := b.cards[ix.ID]
			b.mu.Unlock()
			if !stillPending {
				t.Fatalf("lang=%s: card must remain pending in ledger after validation warning", lang)
			}
		}
	})

	t.Run("allow_disabled_or_unknown_sender_blocked", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot, Disabled: true},
			{Key: userKey, Label: "Owner Account", Identity: proto.OutboundIdentityUser},
		})
		for _, badKey := range []string{string(botKey), "chat:unknown"} {
			s, c := setupCardActionTest(t, i18n.ZhHans, ix)
			ev := makeCardActionEvent(t,
				map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
				map[string]any{"sender": badKey},
			)
			resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_bad"})
			if err != nil {
				t.Fatal(err)
			}
			if len(s.ch().resolved) != 0 {
				t.Fatalf("sender=%q: must not resolve invalid/disabled sender", badKey)
			}
			if resp == nil || resp.Toast == nil || resp.Toast.Type != "error" || resp.Toast.Content != i18n.T(i18n.ZhHans, "assistant-feishu_cards.sender_invalid") {
				t.Fatalf("sender=%q: unexpected toast %+v", badKey, resp)
			}
		}
	})

	t.Run("allow_always_blocked_when_sender_options_present", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		s, c := setupCardActionTest(t, i18n.En, ix)
		ev := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1", "always": "1"},
			map[string]any{"sender": string(botKey)},
		)
		resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_always"})
		if err != nil {
			t.Fatal(err)
		}
		if len(s.ch().resolved) != 0 {
			t.Fatalf("must not resolve always=1 on SenderOptions card")
		}
		if resp == nil || resp.Toast == nil || resp.Toast.Content != i18n.T(i18n.En, "assistant-feishu_cards.sender_no_always") {
			t.Fatalf("unexpected toast: %+v", resp)
		}
	})

	t.Run("allow_forged_sender_on_non_sender_card_blocked", func(t *testing.T) {
		ix := proto.Interaction{ID: "ix_plain", Kind: proto.IxPermission, ToolName: "Bash", Summary: "ls"}
		s, c := setupCardActionTest(t, i18n.En, ix)
		ev := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
			map[string]any{"sender": "chat:user"},
		)
		resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_forged"})
		if err != nil {
			t.Fatal(err)
		}
		if len(s.ch().resolved) != 0 {
			t.Fatalf("must not resolve forged sender on card without SenderOptions")
		}
		if resp == nil || resp.Toast == nil || resp.Toast.Content != i18n.T(i18n.En, "assistant-feishu_cards.sender_invalid") {
			t.Fatalf("unexpected toast: %+v", resp)
		}
	})

	t.Run("edited_text_unmodified_crlf_omitted_and_modified_forwarded", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
			{Key: userKey, Label: "Owner Account", Identity: proto.OutboundIdentityUser},
		})
		ix.EditableText = "Line one\nLine two"

		// Unmodified except CRLF normalization -> EditedText must be "".
		s1, c1 := setupCardActionTest(t, i18n.En, ix)
		ev1 := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
			map[string]any{"sender": string(botKey), "edited_text": "Line one\r\nLine two"},
		)
		if _, err := c1.FeishuAction(context.Background(), FeishuAction{Event: ev1, Action: "act_same"}); err != nil {
			t.Fatal(err)
		}
		if len(s1.ch().resolved) != 1 || s1.ch().resolved[0].r.EditedText != "" {
			t.Fatalf("unchanged text must omit EditedText, got %+v", s1.ch().resolved)
		}

		// Modified text -> EditedText forwarded with PlainAllowWithEditedText() == true.
		s2, c2 := setupCardActionTest(t, i18n.En, ix)
		ev2 := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
			map[string]any{"sender": string(userKey), "edited_text": "Updated line one\nLine two"},
		)
		if _, err := c2.FeishuAction(context.Background(), FeishuAction{Event: ev2, Action: "act_mod"}); err != nil {
			t.Fatal(err)
		}
		if len(s2.ch().resolved) != 1 {
			t.Fatalf("expected 1 resolution, got %d", len(s2.ch().resolved))
		}
		r := s2.ch().resolved[0].r
		if r.SelectedSender != userKey || r.EditedText != "Updated line one\nLine two" || !r.PlainAllowWithEditedText() {
			t.Fatalf("unexpected edited resolution: %+v", r)
		}
	})

	t.Run("edited_text_blank_oversize_and_always_rejected", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		// Blank edited text.
		s1, c1 := setupCardActionTest(t, i18n.ZhHans, ix)
		evBlank := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
			map[string]any{"sender": string(botKey), "edited_text": "   \t  "},
		)
		resp1, _ := c1.FeishuAction(context.Background(), FeishuAction{Event: evBlank, Action: "act_blank"})
		if len(s1.ch().resolved) != 0 || resp1.Toast.Content != i18n.T(i18n.ZhHans, "assistant-feishu_cards.edited_text_empty") {
			t.Fatalf("blank edit: resolved=%d toast=%+v", len(s1.ch().resolved), resp1.Toast)
		}

		// Oversize edited text (> 16000 bytes).
		s2, c2 := setupCardActionTest(t, i18n.ZhHans, ix)
		evBig := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
			map[string]any{"sender": string(botKey), "edited_text": strings.Repeat("a", maxCardOutboundMessageBytes+1)},
		)
		resp2, _ := c2.FeishuAction(context.Background(), FeishuAction{Event: evBig, Action: "act_big"})
		if len(s2.ch().resolved) != 0 || resp2.Toast.Content != i18n.T(i18n.ZhHans, "assistant-feishu_cards.edited_text_too_long") {
			t.Fatalf("oversize edit: resolved=%d toast=%+v", len(s2.ch().resolved), resp2.Toast)
		}

		// Always + modified text on editable card without SenderOptions.
		editableOnly := proto.Interaction{ID: "ix_edit_only", Kind: proto.IxPermission, ToolName: "custom_post", EditableText: "hello"}
		s3, c3 := setupCardActionTest(t, i18n.En, editableOnly)
		evAlways := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": editableOnly.ID, "allow": "1", "always": "1", "edit_input": "1"},
			map[string]any{"edited_text": "hello modified"},
		)
		resp3, _ := c3.FeishuAction(context.Background(), FeishuAction{Event: evAlways, Action: "act_alw"})
		if len(s3.ch().resolved) != 0 || resp3.Toast.Content != i18n.T(i18n.En, "assistant-feishu_cards.edited_no_always") {
			t.Fatalf("always+edit: resolved=%d toast=%+v", len(s3.ch().resolved), resp3.Toast)
		}
	})

	t.Run("edit_input_marker_distinguishes_omitted_vs_cleared", func(t *testing.T) {
		// 1) >1000 runes editable text without a complete preview cannot be
		// approved in Feishu: the callback gate blocks the old allow button and
		// leaves the card pending (covered in depth by TestOutwardPermissionReviewGate).
		longIx := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		longIx.EditableText = strings.Repeat("长", maxEditInputRunes+50)
		sLong, cLong := setupCardActionTest(t, i18n.ZhHans, longIx)
		evLong := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": longIx.ID, "allow": "1"},
			map[string]any{"sender": string(botKey)},
		)
		respLong, err := cLong.FeishuAction(context.Background(), FeishuAction{Event: evLong, Action: "act_long_allow"})
		if err != nil {
			t.Fatal(err)
		}
		if len(sLong.ch().resolved) != 0 {
			t.Fatalf(">1000 runes editable text without preview must not resolve: %+v", sLong.ch().resolved)
		}
		if respLong == nil || respLong.Toast == nil ||
			respLong.Toast.Content != i18n.T(i18n.ZhHans, "assistant-feishu_cards.outward_body_in_app") {
			t.Fatalf("long editable allow toast = %+v", respLong)
		}
		bLong := cLong.fbot()
		bLong.mu.Lock()
		_, stillPending := bLong.cards[longIx.ID]
		bLong.mu.Unlock()
		if !stillPending {
			t.Fatal("blocked long-editable allow must leave the card pending")
		}

		// 2-4) <=1000 runes card carries edit_input="1": empty string, null, or missing edited_text key must all be rejected.
		shortIx := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		clearedForms := []struct {
			name string
			form map[string]any
		}{
			{"empty_string", map[string]any{"sender": string(botKey), "edited_text": ""}},
			{"null_value", map[string]any{"sender": string(botKey), "edited_text": nil}},
			{"missing_key", map[string]any{"sender": string(botKey)}},
		}
		for _, tc := range clearedForms {
			t.Run(tc.name, func(t *testing.T) {
				s, c := setupCardActionTest(t, i18n.ZhHans, shortIx)
				ev := makeCardActionEvent(t,
					map[string]any{"a": "ix", "id": shortIx.ID, "allow": "1", "edit_input": "1"},
					tc.form,
				)
				resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_cleared"})
				if err != nil {
					t.Fatal(err)
				}
				if len(s.ch().resolved) != 0 {
					t.Fatalf("%s: cleared edit input must not resolve with original draft", tc.name)
				}
				want := i18n.T(i18n.ZhHans, "assistant-feishu_cards.edited_text_empty")
				if resp == nil || resp.Toast == nil || resp.Toast.Type != "warning" || resp.Toast.Content != want {
					t.Fatalf("%s: toast = %+v, want warning %q", tc.name, resp, want)
				}
			})
		}
	})

	t.Run("allow_blocked_when_deny_reason_filled", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		s, c := setupCardActionTest(t, i18n.ZhHans, ix)
		ev := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
			map[string]any{"sender": string(botKey), "deny_reason": "目标群不对"},
		)
		resp, _ := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_conflict"})
		if len(s.ch().resolved) != 0 || resp.Toast.Content != i18n.T(i18n.ZhHans, "assistant-feishu_cards.deny_reason_blocks_allow") {
			t.Fatalf("allow with deny_reason: resolved=%d toast=%+v", len(s.ch().resolved), resp.Toast)
		}
	})

	t.Run("deny_forwards_reason_and_strips_sender_and_edited_text", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
			{Key: userKey, Label: "Owner Account", Identity: proto.OutboundIdentityUser},
		})
		s, c := setupCardActionTest(t, i18n.ZhHans, ix)
		ev := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "0"},
			map[string]any{
				"sender":      string(userKey),
				"edited_text": "modified text that must never be sent on deny",
				"deny_reason": "  Please revise the tone first  ",
			},
		)
		if _, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_deny"}); err != nil {
			t.Fatal(err)
		}
		if len(s.ch().resolved) != 1 {
			t.Fatalf("resolved count = %d, want 1", len(s.ch().resolved))
		}
		got := s.ch().resolved[0].r
		if got.Allow == nil || *got.Allow {
			t.Fatalf("expected Allow=false, got %+v", got)
		}
		if got.Message != "Please revise the tone first" {
			t.Fatalf("Message = %q, want %q", got.Message, "Please revise the tone first")
		}
		if got.SelectedSender != "" || got.EditedText != "" || got.Always {
			t.Fatalf("deny must never carry SelectedSender, EditedText, or Always: %+v", got)
		}
	})

	t.Run("backend_raw_go_errors_are_localized_and_restore_card", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		cases := []struct {
			rawErr  string
			wantKey string
		}{
			{"selected_sender is invalid or unavailable for this card", "assistant-feishu_cards.sender_invalid"},
			{"selected sender is unavailable", "assistant-feishu_cards.sender_invalid"},
			{"edited_text requires an editable permission card and a plain allow", "assistant-feishu_cards.edited_text_invalid"},
			{"invalid mention in message_send", "assistant-feishu_cards.edited_text_invalid"},
			{"edited message text exceeds the 16000 UTF-8 byte limit", "assistant-feishu_cards.edited_text_too_long"},
			{"edited message text must not be blank", "assistant-feishu_cards.edited_text_empty"},
		}
		for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
			for _, tc := range cases {
				s, c := setupCardActionTest(t, lang, ix)
				s.ch().answer = func(string, proto.Resolution) (bool, error) {
					return false, errors.New(tc.rawErr)
				}
				ev := makeCardActionEvent(t,
					map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
					map[string]any{"sender": string(botKey)},
				)
				resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_err"})
				if err != nil {
					t.Fatal(err)
				}
				want := i18n.T(lang, tc.wantKey)
				if resp == nil || resp.Toast == nil || resp.Toast.Type != "error" || resp.Toast.Content != want {
					t.Fatalf("lang=%s raw=%q: toast=%+v, want %q", lang, tc.rawErr, resp, want)
				}
				if strings.Contains(resp.Toast.Content, "selected_sender") || strings.Contains(resp.Toast.Content, "edited_text") || strings.Contains(resp.Toast.Content, "16000 UTF-8") || strings.Contains(resp.Toast.Content, "invalid mention") {
					t.Fatalf("lang=%s leaked raw Go error string: %q", lang, resp.Toast.Content)
				}
				b := c.fbot()
				b.mu.Lock()
				_, restored := b.cards[ix.ID]
				b.mu.Unlock()
				if !restored {
					t.Fatalf("lang=%s raw=%q: card must be restored to ledger after backend error", lang, tc.rawErr)
				}
			}
		}
	})

	t.Run("slow_path_backend_error_posts_localized_bot_note", func(t *testing.T) {
		ix := syntheticOutboundPermission(botKey, []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot},
		})
		f := newFakeHub()
		f.answerApp(assistantwire.AppInteractions, InteractionsGet, func(json.RawMessage) (any, error) {
			return map[string]any{"ok": true, "interaction": ix}, nil
		})
		noteCh := make(chan string, 1)
		f.answerApp(AppFeishu, FeishuText, func(raw json.RawMessage) (any, error) {
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(raw, &p)
			select {
			case noteCh <- p.Text:
			default:
			}
			return map[string]any{"message_id": "om_note_1"}, nil
		})
		s := newTestService(t, f)
		s.lang = string(i18n.ZhHans)
		s.setLarkTiming("card_answer_wait", 10*time.Millisecond)
		c := s.chat()
		b := c.fbot()
		b.mu.Lock()
		c.loadBotLocked(context.Background())
		c.keepBotCardLocked(ix.ID, &botCard{MessageID: "om_card_1", Ix: ix})
		b.mu.Unlock()

		entered := make(chan struct{})
		release := make(chan struct{})
		s.ch().answer = func(string, proto.Resolution) (bool, error) {
			close(entered)
			<-release
			return false, errors.New("selected_sender is invalid or unavailable for this card")
		}
		ev := makeCardActionEvent(t,
			map[string]any{"a": "ix", "id": ix.ID, "allow": "1"},
			map[string]any{"sender": string(botKey)},
		)
		resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: ev, Action: "act_slow_err"})
		if err != nil {
			t.Fatal(err)
		}
		wantWorking := i18n.T(i18n.ZhHans, "assistant-feishu_cards.working_on_it")
		if resp == nil || resp.Toast == nil || resp.Toast.Content != wantWorking {
			t.Fatalf("slow path initial toast = %+v, want %q", resp, wantWorking)
		}
		<-entered
		close(release)

		var note string
		select {
		case note = <-noteCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for slow-path localized botNote")
		}
		wantErr := i18n.T(i18n.ZhHans, "assistant-feishu_cards.sender_invalid")
		if !strings.Contains(note, wantErr) {
			t.Fatalf("slow-path botNote = %q, want localized %q", note, wantErr)
		}
		if strings.Contains(note, "selected_sender") {
			t.Fatalf("slow-path botNote leaked raw Go error: %q", note)
		}
		b.mu.Lock()
		_, restored := b.cards[ix.ID]
		b.mu.Unlock()
		if !restored {
			t.Fatal("slow-path failure must restore card in ledger")
		}
	})
}

func TestAnsweredCardEchoesSenderAndEscapesMarkdown(t *testing.T) {
	ix := proto.Interaction{
		ID:       "ix_done",
		Kind:     proto.IxPermission,
		ToolName: "message_send",
		Summary:  "Send release note",
	}
	view := assistantwire.AskView{Agent: "Persona", Tool: "Send message"}
	how := "Allowed (edited) · Bot <alpha> *v2*"
	js, root := parseCardMap(t, answeredCardOf(i18n.En, ix, view, how))
	var mdContents []string
	for _, el := range findCardElementsByTag(root["body"], "markdown") {
		if s, ok := el["content"].(string); ok {
			mdContents = append(mdContents, s)
		}
	}
	joined := strings.Join(mdContents, "\n")
	if strings.Contains(joined, "<alpha>") {
		t.Fatalf("answered card markdown must escape raw angle brackets in how: %s", joined)
	}
	if !strings.Contains(js, "✓ Allowed (edited) · Bot &#60;alpha&#62; &#42;v2&#42;") {
		t.Fatalf("answered card missing escaped sender/edited summary: %s", js)
	}
}
