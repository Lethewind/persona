package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
)

func syntheticVoiceOutboundPermission(id, sessionID string) proto.Interaction {
	botKey := proto.SenderKey("chat:bot")
	userKey := proto.SenderKey("chat:user")
	return proto.Interaction{
		ID:            id,
		MachineID:     "m",
		SessionID:     sessionID,
		Kind:          proto.IxPermission,
		ToolName:      "message_send",
		Summary:       "Confidential draft body for channel alpha",
		EditableText:  "Confidential draft body for channel alpha",
		DefaultSender: botKey,
		SenderOptions: []proto.SenderOption{
			{Key: botKey, Label: "Team Bot", Identity: proto.OutboundIdentityBot, Disabled: true, UnavailableReason: "Bot not in chat"},
			{Key: userKey, Label: "Owner Account", Identity: proto.OutboundIdentityUser},
		},
	}
}

func TestVoiceAnswerableRejectsSenderOptionsAndEditableText(t *testing.T) {
	perm := syntheticVoiceOutboundPermission("p1", "a1")
	if voiceAnswerable(perm) {
		t.Fatal("permission card with SenderOptions/EditableText must never be voiceAnswerable")
	}
	if !requiresScreenConfirm(perm) {
		t.Fatal("expected requiresScreenConfirm=true for outbound permission card")
	}

	qWithSender := dbQuestion("q_sender", "a1")
	qWithSender.SenderOptions = perm.SenderOptions
	if voiceAnswerable(qWithSender) {
		t.Fatal("question carrying SenderOptions must fail closed (not voiceAnswerable)")
	}

	qWithEdit := dbQuestion("q_edit", "a1")
	qWithEdit.EditableText = "draft"
	if voiceAnswerable(qWithEdit) {
		t.Fatal("question carrying EditableText must fail closed (not voiceAnswerable)")
	}

	permHardBlockOnly := proto.Interaction{
		ID:        "p_lint_only",
		MachineID: "m",
		SessionID: "a1",
		Kind:      proto.IxPermission,
		ToolName:  "Bash",
		Summary:   "Run outbound command",
		LintReport: &proto.VoiceLintReport{
			Lang: proto.VoiceLintLangEn,
			HardBlocks: []proto.VoiceLintHardBlock{
				{Code: proto.VoiceLintHardBlockCodePOLARITYFLIP, Msg: "Polarity reversed"},
			},
		},
	}
	if !requiresScreenConfirm(permHardBlockOnly) {
		t.Fatal("permission carrying VoiceLint hard blocks alone must require screen confirmation")
	}
	if voiceAnswerable(permHardBlockOnly) {
		t.Fatal("permission carrying VoiceLint hard blocks must never be voiceAnswerable")
	}

	if !voiceAnswerable(dbQuestion("q_plain", "a1")) {
		t.Fatal("ordinary question without SenderOptions/EditableText must remain voiceAnswerable")
	}
}

func TestVoiceBoundOutboundPermissionBlocksSpokenApproval(t *testing.T) {
	hub := agentHub(t)
	hub.sessions["a1"].status = "working"
	up := boundUpstream(t, false)
	pl := testPlugin(t, liveProvider(up), hub.server(t))
	a := dialApp(t, pl, boundStart("a1", nil))
	a.until(ofType("ready"))
	hub.subscribed("a1")

	hub.raise(syntheticVoiceOutboundPermission("p_out_1", "a1"))
	wantGuidance := i18n.T(i18n.ZhHans, "voice-session.outbound_approval_on_screen")
	announced := content(up.nextMatch(saying(wantGuidance)))
	for _, secret := range []string{"Confidential draft body", "chat:user", "chat:bot", "Owner Account", "Team Bot"} {
		if strings.Contains(announced, secret) {
			t.Fatalf("voice announcement leaked %q: %s", secret, announced)
		}
	}

	// User says an approval word ("批准"): must be refused fail-closed without sending or resolving.
	a.send(map[string]any{"type": "text", "text": "批准"})
	refusedFrame := a.until(runIn(runRefused))
	if refusedFrame["code"] != "on_screen" {
		t.Fatalf("run frame code = %v, want on_screen: %#v", refusedFrame["code"], refusedFrame)
	}
	if msg, _ := refusedFrame["message"].(string); msg != wantGuidance {
		t.Fatalf("run frame message = %q, want %q", msg, wantGuidance)
	}
	told := content(up.nextMatch(on("dlg1")))
	if !strings.Contains(told, wantGuidance) {
		t.Fatalf("model refusal missing localized guidance %q: %s", wantGuidance, told)
	}
	if len(hub.resolutions()) != 0 {
		t.Fatalf("voice must never implicitly resolve outbound permission card: %+v", hub.resolutions())
	}
	if len(hub.messages()) != 0 {
		t.Fatalf("voice must never send spoken approval to conversation while outbound permission waits: %+v", hub.messages())
	}
	a.mu.Lock()
	asked := a.types["ask"]
	a.mu.Unlock()
	if asked {
		t.Fatal("outbound permission card must not open an ask frame")
	}
}

func TestVoiceProtocolOneOutboundPermissionBlocksSpokenApproval(t *testing.T) {
	hub := newFakeHub(t)
	hub.manual = true
	hub.cards = []proto.Interaction{syntheticVoiceOutboundPermission("p_main_1", "main1")}
	up := delegatingUpstream(t)
	pl := testPlugin(t, liveProvider(up), hub.server(t))
	a := dialApp(t, pl, map[string]any{"type": "start"})
	a.until(ofType("ready"))

	a.send(map[string]any{"type": "text", "text": "批准"})
	wantGuidance := i18n.T(i18n.ZhHans, "voice-session.outbound_approval_on_screen")
	told := content(up.nextMatch(on("dlg1")))
	if !strings.Contains(told, wantGuidance) {
		t.Fatalf("protocol 1 refusal missing localized guidance %q: %s", wantGuidance, told)
	}
	if len(hub.messages()) != 0 {
		t.Fatalf("protocol 1 must not send spoken approval when outbound permission waits: %+v", hub.messages())
	}
	if len(hub.resolutions()) != 0 {
		t.Fatalf("protocol 1 must not resolve outbound permission card: %+v", hub.resolutions())
	}
}

func TestVoiceSendToAgentBlocksSpokenApprovalForOutboundPermission(t *testing.T) {
	hub := agentHub(t)
	hub.cards = []proto.Interaction{syntheticVoiceOutboundPermission("p_agent_1", "a1")}
	srv := hub.server(t)
	client := newHubClient(srv.URL, "test-token")

	args, _ := json.Marshal(map[string]any{
		"machine_id": "m",
		"session_id": "a1",
		"text":       "allow",
	})
	for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
		out := runTool(context.Background(), client, lang, "send_to_agent", string(args))
		want := i18n.T(lang, "voice-session.outbound_approval_on_screen")
		if !strings.Contains(out, want) {
			t.Fatalf("lang=%s: send_to_agent output missing %q: %s", lang, want, out)
		}
	}
	if len(hub.messages()) != 0 {
		t.Fatalf("send_to_agent must not deliver spoken approval while outbound permission waits: %+v", hub.messages())
	}
}

func TestVoiceResolveCardLocalizesRawHubErrorsAndReleases(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		code    string
		rawErr  string
		wantKey string
	}{
		{"invalid_sender", http.StatusBadRequest, "", "selected_sender is invalid or unavailable for this card", "voice-session.sender_invalid"},
		{"unavailable_sender", http.StatusBadRequest, "", "selected sender is unavailable", "voice-session.sender_invalid"},
		{"invalid_edited", http.StatusBadRequest, "", "edited_text requires an editable permission card and a plain allow", "voice-session.edited_text_invalid"},
		{"invalid_mention", http.StatusBadRequest, "", "invalid mention in message_send", "voice-session.edited_text_invalid"},
		{"edited_limit", http.StatusBadRequest, "", "edited message text exceeds the 16000 UTF-8 byte limit", "voice-session.edited_text_invalid"},
		{"missing_allow", http.StatusBadRequest, "", "permission resolution requires allow", "voice-session.outbound_approval_on_screen"},
		{"voice_lint_ack_400", http.StatusBadRequest, "voice_lint_ack_required", i18n.T(i18n.En, "assistant-outbound.voice_lint_ack_required"), "voice-session.outbound_approval_on_screen"},
		{"voice_lint_mismatch_409", http.StatusConflict, "approved_text_mismatch", i18n.T(i18n.En, "assistant-outbound.approved_text_mismatch"), "voice-session.outbound_approval_on_screen"},
		{"voice_lint_reason_400", http.StatusBadRequest, "invalid_edit_reason", i18n.T(i18n.En, "assistant-outbound.invalid_edit_reason"), "voice-session.outbound_approval_on_screen"},
	}

	for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
		for _, tc := range cases {
			t.Run(string(lang)+"/"+tc.name, func(t *testing.T) {
				hub := agentHub(t)
				hub.onResolve = func(string) (int, string) {
					payload := map[string]string{"error": tc.rawErr}
					if tc.code != "" {
						payload["code"] = tc.code
					}
					body, _ := json.Marshal(payload)
					return tc.status, string(body)
				}
				srv := hub.server(t)
				client := newHubClient(srv.URL, "test-token")
				out := resolveCard(context.Background(), client, lang, "p1", proto.Resolution{})
				want := i18n.T(lang, tc.wantKey)
				if out.said != saidFailed || !out.release || out.reason != want {
					t.Fatalf("resolveCard = %+v, want said=failed release=true reason=%q", out, want)
				}
				for _, raw := range []string{"selected_sender", "edited_text", "16000 UTF-8", "invalid mention", "permission resolution requires allow"} {
					if strings.Contains(out.reason, raw) {
						t.Fatalf("localized reason leaked raw Go error %q: %q", raw, out.reason)
					}
				}
			})
		}
	}
}

func assertNoRetryPrompt(t *testing.T, text string) {
	t.Helper()
	for _, bad := range []string{"再说一遍", "say it again", "もう一度言う"} {
		if strings.Contains(text, bad) {
			t.Fatalf("released screen-only reply must not contradictorily ask user to retry (%q): %s", bad, text)
		}
	}
}

func TestVoiceAskerAnswerDefenseInDepthGuard(t *testing.T) {
	hub := agentHub(t)
	srv := hub.server(t)

	for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
		t.Run("outbound/"+string(lang), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := &conversation{
				ctx:    ctx,
				pl:     &Plugin{hub: newHubClient(srv.URL, "test-token")},
				lang:   lang,
				target: &boundTarget{MachineID: "m", SessionID: "a1", Kind: "agent", Label: "Claude Code"},
			}
			tr := newTracker(c, &linkListener{})
			k := tr.asks
			perm := syntheticVoiceOutboundPermission("p_guard", "a1")
			k.cur = &askState{ix: perm}

			k.answer(perm.ID, "allow", "dlg_guard", 0)
			if k.cur != nil {
				t.Fatal("defense-in-depth guard must release permission card from asker.cur")
			}
			if len(hub.resolutions()) != 0 {
				t.Fatalf("defense-in-depth guard must never call hub.resolve: %+v", hub.resolutions())
			}
			c.mu.Lock()
			queued := append([]*sentWords(nil), c.queue...)
			c.mu.Unlock()
			if len(queued) != 1 {
				t.Fatalf("expected 1 localized reply queued, got %d", len(queued))
			}
			want := i18n.T(lang, "voice-session.outbound_approval_on_screen")
			if !strings.Contains(queued[0].words.text, want) {
				t.Fatalf("queued reply missing localized guidance %q: %s", want, queued[0].words.text)
			}
			assertNoRetryPrompt(t, queued[0].words.text)
		})

		t.Run("ordinary_permission/"+string(lang), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := &conversation{
				ctx:    ctx,
				pl:     &Plugin{hub: newHubClient(srv.URL, "test-token")},
				lang:   lang,
				target: &boundTarget{MachineID: "m", SessionID: "a1", Kind: "agent", Label: "Claude Code"},
			}
			tr := newTracker(c, &linkListener{})
			k := tr.asks
			ordinary := proto.Interaction{ID: "p_plain", MachineID: "m", SessionID: "a1", Kind: proto.IxPermission, ToolName: "Bash"}
			k.cur = &askState{ix: ordinary}

			k.answer(ordinary.ID, "allow", "dlg_plain", 0)
			if k.cur != nil {
				t.Fatal("ordinary permission card must be released")
			}
			c.mu.Lock()
			queued := append([]*sentWords(nil), c.queue...)
			c.mu.Unlock()
			if len(queued) != 1 {
				t.Fatalf("expected 1 reply queued, got %d", len(queued))
			}
			outboundCopy := i18n.T(lang, "voice-session.outbound_approval_on_screen")
			if strings.Contains(queued[0].words.text, outboundCopy) {
				t.Fatalf("ordinary permission should use standard on_screen prompt, not outbound copy: %s", queued[0].words.text)
			}
			assertNoRetryPrompt(t, queued[0].words.text)
		})
	}
}

func TestVoiceAskerResolvedReleaseUsesRefusedPrompt(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			hub := agentHub(t)
			hub.onResolve = func(string) (int, string) {
				return http.StatusBadRequest, `{"error":"selected_sender is invalid or unavailable for this card"}`
			}
			srv := hub.server(t)
			client := newHubClient(srv.URL, "test-token")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			c := &conversation{
				ctx:    ctx,
				pl:     &Plugin{hub: client},
				lang:   lang,
				target: &boundTarget{MachineID: "m", SessionID: "a1", Kind: "agent", Label: "Claude Code"},
			}
			tr := newTracker(c, &linkListener{})
			k := tr.asks
			cur := &askState{
				ix:        dbQuestion("q_rel", "a1"),
				lastText:  "allow",
				resolving: true,
			}
			k.cur = cur

			out := resolveCard(ctx, client, lang, cur.ix.ID, proto.Resolution{})
			if !out.release {
				t.Fatalf("expected out.release=true, got %+v", out)
			}
			k.resolved(cur, out, "dlg_rel", 0)
			if k.cur != nil {
				t.Fatal("asker.resolved with out.release=true must release asker.cur")
			}
			c.mu.Lock()
			queued := append([]*sentWords(nil), c.queue...)
			c.mu.Unlock()
			if len(queued) != 1 {
				t.Fatalf("expected 1 refused reply queued, got %d", len(queued))
			}
			want := i18n.T(lang, "voice-session.sender_invalid")
			if !strings.Contains(queued[0].words.text, want) {
				t.Fatalf("released reply missing localized %q: %s", want, queued[0].words.text)
			}
			if strings.Contains(queued[0].words.text, "selected_sender") {
				t.Fatalf("released reply leaked raw Go error: %s", queued[0].words.text)
			}
			assertNoRetryPrompt(t, queued[0].words.text)
		})
	}
}

func TestVoiceOutboundPermissionAllowsUnrelatedSpeechAndBlocksDenialWords(t *testing.T) {
	t.Run("protocol2_unrelated_passes_and_denial_blocked", func(t *testing.T) {
		hub := agentHub(t)
		hub.sessions["a1"].status = "working"
		hub.cards = []proto.Interaction{syntheticVoiceOutboundPermission("p_p2", "a1")}
		up := boundUpstream(t, false)
		pl := testPlugin(t, liveProvider(up), hub.server(t))
		a := dialApp(t, pl, boundStart("a1", nil))
		a.until(ofType("ready"))
		wantGuidance := i18n.T(i18n.ZhHans, "voice-session.outbound_approval_on_screen")
		up.nextMatch(saying(wantGuidance))

		// Unrelated request must NOT be blocked by the waiting outbound approval card.
		a.send(map[string]any{"type": "text", "text": "帮我查一下构建日志"})
		hub.waitSent(1)
		if msgs := hub.messages(); len(msgs) != 1 || !strings.Contains(msgs[0].Text, "帮我查一下构建日志") {
			t.Fatalf("unrelated speech should pass through: %+v", msgs)
		}

		// Spoken denial word ("拒绝") must be blocked with neutral two-way screen guidance.
		a.send(map[string]any{"type": "text", "text": "拒绝"})
		refused := a.until(runIn(runRefused))
		if refused["code"] != "on_screen" || refused["message"] != wantGuidance {
			t.Fatalf("denial run frame = %#v, want code=on_screen message=%q", refused, wantGuidance)
		}
		if len(hub.messages()) != 1 || len(hub.resolutions()) != 0 {
			t.Fatalf("denial must not send message or resolve: msgs=%d res=%d", len(hub.messages()), len(hub.resolutions()))
		}
	})

	t.Run("protocol1_unrelated_passes_and_prefixed_or_denial_blocked", func(t *testing.T) {
		hub := newFakeHub(t)
		hub.manual = true
		hub.cards = []proto.Interaction{syntheticVoiceOutboundPermission("p_p1", "main1")}
		up := delegatingUpstream(t)
		pl := testPlugin(t, liveProvider(up), hub.server(t))
		a := dialApp(t, pl, map[string]any{"type": "start"})
		a.until(ofType("ready"))

		// Unrelated request passes through normally.
		a.send(map[string]any{"type": "text", "text": "今天构建状态怎么样"})
		hub.waitSent(1)

		// Prefixed approval word ("回答：批准") and bare denial ("拒绝") are both blocked.
		wantGuidance := i18n.T(i18n.ZhHans, "voice-session.outbound_approval_on_screen")
		a.send(map[string]any{"type": "text", "text": "回答：批准"})
		if got := content(up.nextMatch(on("dlg2"))); !strings.Contains(got, wantGuidance) {
			t.Fatalf("prefixed approval refusal missing guidance %q: %s", wantGuidance, got)
		}
		a.send(map[string]any{"type": "text", "text": "拒绝"})
		if got := content(up.nextMatch(on("dlg3"))); !strings.Contains(got, wantGuidance) {
			t.Fatalf("denial refusal missing guidance %q: %s", wantGuidance, got)
		}
		if len(hub.messages()) != 1 || len(hub.resolutions()) != 0 {
			t.Fatalf("only unrelated message should be sent: msgs=%d res=%d", len(hub.messages()), len(hub.resolutions()))
		}
	})

	t.Run("send_to_agent_unrelated_passes_and_denial_blocked", func(t *testing.T) {
		hub := agentHub(t)
		hub.cards = []proto.Interaction{syntheticVoiceOutboundPermission("p_tool", "a1")}
		srv := hub.server(t)
		client := newHubClient(srv.URL, "test-token")

		// Unrelated instruction passes through to hub.send.
		unrelatedArgs, _ := json.Marshal(map[string]any{
			"machine_id": "m",
			"session_id": "a1",
			"text":       "show git status",
		})
		_ = runTool(context.Background(), client, i18n.En, "send_to_agent", string(unrelatedArgs))
		if msgs := hub.messages(); len(msgs) != 1 || msgs[0].Text != "show git status" {
			t.Fatalf("unrelated send_to_agent should pass through: %+v", msgs)
		}

		// Denial word ("deny") and prefixed approval ("answer: approve") are blocked.
		want := i18n.T(i18n.En, "voice-session.outbound_approval_on_screen")
		for _, blockedText := range []string{"deny", "answer: approve"} {
			args, _ := json.Marshal(map[string]any{
				"machine_id": "m",
				"session_id": "a1",
				"text":       blockedText,
			})
			out := runTool(context.Background(), client, i18n.En, "send_to_agent", string(args))
			if !strings.Contains(out, want) {
				t.Fatalf("text=%q: missing guidance %q in %s", blockedText, want, out)
			}
		}
		if len(hub.messages()) != 1 {
			t.Fatalf("blocked words must not send messages: %+v", hub.messages())
		}
	})
}
