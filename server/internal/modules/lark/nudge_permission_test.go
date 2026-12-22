package lark

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func setupOutboundNudgeTest(t *testing.T, ix proto.Interaction, view assistantwire.AskView) (*Service, *fakeHub, *time.Time, *[]map[string]any, *[]map[string]any) {
	t.Helper()
	f := newFakeHub()
	s := newTestService(t, f)
	s.lang = string(i18n.En)
	now := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	s.ch().now = func() time.Time { return now }
	s.ch().view = func(proto.Interaction) assistantwire.AskView { return view }
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{
			Ready:    true,
			Enabled:  true,
			Owner:    "ou_owner",
			PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true},
		}, nil
	})
	f.answerApp(assistantwire.AppNotify, NotifyQuietGet, func(json.RawMessage) (any, error) {
		return map[string]bool{"quiet": false}, nil
	})
	live := ix
	liveOpen := true
	f.answerApp(assistantwire.AppInteractions, InteractionsGet, func(raw json.RawMessage) (any, error) {
		var req struct {
			ID string `json:"interaction_id"`
		}
		_ = json.Unmarshal(raw, &req)
		if req.ID == live.ID && liveOpen {
			return map[string]any{"ok": true, "interaction": live}, nil
		}
		return map[string]any{"ok": false, "status": "resolved"}, nil
	})
	var posts []map[string]any
	f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		posts = append(posts, m)
		return map[string]any{"message_id": "om_nudge_card"}, nil
	})
	var updates []map[string]any
	f.answerApp(AppFeishu, FeishuUpdateCard, func(raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		updates = append(updates, m)
		return map[string]any{}, nil
	})
	s.ch().answer = func(id string, r proto.Resolution) (bool, error) {
		if !liveOpen || id != live.ID {
			return false, nil
		}
		liveOpen = false
		return true, nil
	}
	s.chat().book(context.Background(), func(b chatBook) {
		b.KeepCard(ix.ID, &botCard{
			MessageID: "om_orig_" + ix.ID,
			Ix:        ix,
			At:        now,
		})
	})
	return s, f, &now, &posts, &updates
}

func TestOutboundPermissionNudgeIncludesContextAndActionCard(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID:           "ix_out_1",
		MachineID:    "server",
		SessionID:    "conv-sched-1",
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		OutwardWrite: true,
		Summary:      "Send this message?\nChannel: feishu\nChat: Engineering (oc_eng)\nSender: Bot\n\nMessage text:\nWeekly status update ready for review.",
		EditableText: "Weekly status update ready for review.",
		SenderOptions: []proto.SenderOption{
			{Key: "bot", Label: "Bot"},
			{Key: "user", Label: "Me"},
		},
		DefaultSender: "bot",
		CreatedAt:     created,
	}
	view := assistantwire.AskView{
		Agent:     "Weekly patrol",
		Task:      "Weekly patrol",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://hub.example/persona/conv-sched-1",
	}
	s, _, now, posts, _ := setupOutboundNudgeTest(t, ix, view)
	ctx := context.Background()

	// Enriched nudgeText names the task, tool, target chat, and short message preview.
	line := s.chat().nudgeText(ctx, ix)
	for _, want := range []string{"Weekly patrol", "Send message", "Engineering", "Weekly status update ready"} {
		if !strings.Contains(line, want) {
			t.Fatalf("outbound permission nudgeText %q lacks %q", line, want)
		}
	}

	// After nudge_after (60m), NudgeTick posts an interactive reminder card under the original card.
	*now = now.Add(61 * time.Minute)
	s.layer.NudgeTick(ctx)

	if len(*posts) != 1 {
		t.Fatalf("posted %d nudge cards, want 1", len(*posts))
	}
	post := (*posts)[0]
	if post["reply_to"] != "om_orig_ix_out_1" {
		t.Errorf("reply_to = %v, want om_orig_ix_out_1", post["reply_to"])
	}
	if post["no_detour"] != true {
		t.Errorf("no_detour = %v, want true", post["no_detour"])
	}
	if post["uuid"] != nudgeKey("ix_out_1", ordinaryNudge) {
		t.Errorf("uuid = %v, want %q", post["uuid"], nudgeKey("ix_out_1", ordinaryNudge))
	}
	cardJSON, _ := post["card"].(string)
	for _, want := range []string{
		"Engineering",
		"Weekly status update ready for review.",
		"https://hub.example/persona/conv-sched-1",
		`"id":"ix_out_1"`,
		`"allow":"1"`,
		`"allow":"0"`,
		`"sender":"bot"`,
		"open_url",
	} {
		if !strings.Contains(cardJSON, want) {
			t.Errorf("nudge card JSON missing %q:\n%s", want, cardJSON)
		}
	}
}

func TestOutboundPermissionNudgeVoiceLintHardBlockOmitsAllow(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID:           "ix_lint_1",
		MachineID:    "server",
		SessionID:    "conv-sched-2",
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		OutwardWrite: true,
		Summary:      "Send this message?\nChannel: feishu\nChat: Release Group (oc_rel)\nSender: Bot\n\nMessage text:\nWe promise zero downtime.",
		EditableText: "We promise zero downtime.",
		LintReport: &proto.VoiceLintReport{
			HardBlocks: []proto.VoiceLintHardBlock{{Code: proto.VoiceLintHardBlockCodePOLARITYFLIP}},
		},
		CreatedAt: created,
	}
	view := assistantwire.AskView{
		Task:      "Release monitor",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://hub.example/persona/conv-sched-2",
	}
	s, _, now, posts, _ := setupOutboundNudgeTest(t, ix, view)
	*now = now.Add(61 * time.Minute)
	s.layer.NudgeTick(context.Background())

	if len(*posts) != 1 {
		t.Fatalf("posted %d nudge cards, want 1", len(*posts))
	}
	cardJSON, _ := (*posts)[0]["card"].(string)
	if strings.Contains(cardJSON, `"allow":"1"`) {
		t.Fatalf("hard-blocked nudge card must not offer one-click allow:\n%s", cardJSON)
	}
	for _, want := range []string{"Release Group", `"allow":"0"`, "https://hub.example/persona/conv-sched-2"} {
		if !strings.Contains(cardJSON, want) {
			t.Errorf("hard-blocked nudge card missing %q:\n%s", want, cardJSON)
		}
	}
}

func TestOutboundPermissionNudgeSensitiveOmitsTargetAndPreview(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID:           "ix_sens_1",
		MachineID:    "server",
		SessionID:    "conv-sched-sens",
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		OutwardWrite: true,
		Summary:      "Send this message?\nChannel: feishu\nChat: SENSITIVE-CHAT\nSender: Bot\n\nMessage text:\nSENSITIVE-MEDICAL-BODY",
		EditableText: "SENSITIVE-MEDICAL-BODY",
		CreatedAt:    created,
	}
	view := assistantwire.AskView{
		Task:      "Health check",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://hub.example/persona/conv-sched-sens",
	}
	s, _, now, posts, _ := setupOutboundNudgeTest(t, ix, view)
	s.ch().sensitive = func(proto.Interaction) bool { return true }
	ctx := context.Background()

	line := s.chat().nudgeText(ctx, ix)
	for _, secret := range []string{"SENSITIVE-CHAT", "SENSITIVE-MEDICAL-BODY"} {
		if strings.Contains(line, secret) {
			t.Fatalf("sensitive nudgeText leaked %q: %q", secret, line)
		}
	}

	*now = now.Add(61 * time.Minute)
	s.layer.NudgeTick(ctx)
	if len(*posts) != 1 {
		t.Fatalf("posted %d nudge cards, want 1", len(*posts))
	}
	cardJSON, _ := (*posts)[0]["card"].(string)
	for _, secret := range []string{"SENSITIVE-CHAT", "SENSITIVE-MEDICAL-BODY"} {
		if strings.Contains(cardJSON, secret) {
			t.Fatalf("sensitive nudge card leaked %q:\n%s", secret, cardJSON)
		}
	}
	if !strings.Contains(cardJSON, `"allow":"0"`) || !strings.Contains(cardJSON, "https://hub.example/persona/conv-sched-sens") {
		t.Errorf("sensitive nudge card still needs deny and direct open link:\n%s", cardJSON)
	}
}

func TestOutboundPermissionNudgeIdempotentDualCardSettlement(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	makeIx := func(id string) proto.Interaction {
		return proto.Interaction{
			ID:           id,
			MachineID:    "server",
			SessionID:    "conv-sched-dual",
			Kind:         proto.IxPermission,
			ToolName:     "message_send",
			OutwardWrite: true,
			Summary:      "Send this message?\nChannel: feishu\nChat: Ops Room (oc_ops)\nSender: Bot\n\nMessage text:\nAlert acknowledged.",
			EditableText: "Alert acknowledged.",
			CreatedAt:    created,
		}
	}
	view := assistantwire.AskView{
		Task:      "Ops patrol",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://hub.example/persona/conv-sched-dual",
	}

	t.Run("clicking deny on nudge card settles original card too and second click is idempotent", func(t *testing.T) {
		ix := makeIx("ix_dual_nudge")
		s, _, now, posts, updates := setupOutboundNudgeTest(t, ix, view)
		ctx := context.Background()

		*now = now.Add(61 * time.Minute)
		s.layer.NudgeTick(ctx)
		if len(*posts) != 1 {
			t.Fatalf("posted %d nudge cards, want 1", len(*posts))
		}

		action := &botcard.CardAction{}
		action.Context.MessageID = "om_nudge_card"
		action.Action.Value = map[string]any{
			"a":          "ix",
			"id":         ix.ID,
			"created_at": created.Format(time.RFC3339Nano),
			"allow":      "0",
		}
		resp := s.chat().botCardAction(ctx, action, "act_1")
		if resp == nil || resp.Toast == nil || resp.Toast.Type != "success" || resp.Card == nil {
			t.Fatalf("deny on nudge card = %+v, want success toast and closed card", resp)
		}
		s.layer.Wait(ctx)

		if len(s.ch().resolved) != 1 || s.ch().resolved[0].r.Allow == nil || *s.ch().resolved[0].r.Allow {
			t.Fatalf("resolved = %+v, want single deny", s.ch().resolved)
		}
		updatedOrig := false
		for _, u := range *updates {
			if u["message_id"] == "om_orig_ix_dual_nudge" {
				updatedOrig = true
			}
		}
		if !updatedOrig {
			t.Fatalf("original card om_orig_ix_dual_nudge was not updated after denying on nudge card; updates=%v", *updates)
		}

		// Late click on the original card is idempotent and does not resolve twice.
		late := &botcard.CardAction{}
		late.Context.MessageID = "om_orig_ix_dual_nudge"
		late.Action.Value = map[string]any{
			"a":          "ix",
			"id":         ix.ID,
			"created_at": created.Format(time.RFC3339Nano),
			"allow":      "1",
		}
		resp2 := s.chat().botCardAction(ctx, late, "act_2")
		if resp2 == nil || resp2.Toast == nil || resp2.Toast.Type != "info" {
			t.Fatalf("second click = %+v, want info already-handled toast", resp2)
		}
		if len(s.ch().resolved) != 1 {
			t.Fatalf("resolved count = %d after second click, want 1", len(s.ch().resolved))
		}
	})

	t.Run("clicking allow on original card settles nudge card too", func(t *testing.T) {
		ix := makeIx("ix_dual_orig")
		s, _, now, posts, updates := setupOutboundNudgeTest(t, ix, view)
		ctx := context.Background()

		*now = now.Add(61 * time.Minute)
		s.layer.NudgeTick(ctx)
		if len(*posts) != 1 {
			t.Fatalf("posted %d nudge cards, want 1", len(*posts))
		}

		action := &botcard.CardAction{}
		action.Context.MessageID = "om_orig_ix_dual_orig"
		action.Action.Value = map[string]any{
			"a":          "ix",
			"id":         ix.ID,
			"created_at": created.Format(time.RFC3339Nano),
			"allow":      "1",
		}
		resp := s.chat().botCardAction(ctx, action, "act_orig")
		if resp == nil || resp.Toast == nil || resp.Toast.Type != "success" {
			t.Fatalf("allow on original card = %+v, want success", resp)
		}
		s.layer.Wait(ctx)

		updatedNudge := false
		for _, u := range *updates {
			if u["message_id"] == "om_nudge_card" {
				updatedNudge = true
			}
		}
		if !updatedNudge {
			t.Fatalf("nudge card om_nudge_card was not updated after allowing on original card; updates=%v", *updates)
		}
	})

	t.Run("ending interaction elsewhere settles both original and nudge cards even after restart", func(t *testing.T) {
		ix := makeIx("ix_dual_restart")
		s, f, now, posts, updates := setupOutboundNudgeTest(t, ix, view)
		ctx := context.Background()

		*now = now.Add(61 * time.Minute)
		s.layer.NudgeTick(ctx)
		if len(*posts) != 1 {
			t.Fatalf("posted %d nudge cards, want 1", len(*posts))
		}

		// Simulate a process restart by constructing a new Service that reloads botState from settings.
		s2 := newTestService(t, f)
		s2.lang = string(i18n.En)
		s2.ch().settings[botStateKey] = append([]byte(nil), s.ch().settings[botStateKey]...)
		s2.ch().now = func() time.Time { return *now }
		s2.ch().view = func(proto.Interaction) assistantwire.AskView { return view }

		s2.layer.AskEnded(ix, "Denied", false)
		s2.layer.Wait(ctx)

		got := map[string]bool{}
		for _, u := range *updates {
			if mid, ok := u["message_id"].(string); ok {
				got[mid] = true
			}
		}
		if !got["om_orig_ix_dual_restart"] || !got["om_nudge_card"] {
			t.Fatalf("expected both original and nudge cards updated after restart, got updates=%v", *updates)
		}
	})
}

func TestOutboundPermissionNudgeToolInputFallbackRedactsSecrets(t *testing.T) {
	s := newTestService(t, newFakeHub())
	s.lang = string(i18n.En)
	s.ch().view = func(proto.Interaction) assistantwire.AskView {
		return assistantwire.AskView{Task: "Mail digest", Tool: "Send email"}
	}
	ix := proto.Interaction{
		ID:           "ix_mail_1",
		Kind:         proto.IxPermission,
		ToolName:     "mcp__gmail__send_email",
		OutwardWrite: true,
		ToolInput:    json.RawMessage(`{"to":["alice@example.com"],"subject":"Quarterly review","api_token":"SECRET-TOKEN-999"}`),
	}
	got := s.chat().nudgeText(context.Background(), ix)
	for _, want := range []string{"Mail digest", "Send email", "alice@example.com", "Quarterly review"} {
		if !strings.Contains(got, want) {
			t.Errorf("nudge %q lacks %q", got, want)
		}
	}
	if strings.Contains(got, "SECRET-TOKEN-999") {
		t.Errorf("nudge leaked secret token: %q", got)
	}
}

func TestOutboundPermissionNudgeLocalizedSummaryParsing(t *testing.T) {
	s := newTestService(t, newFakeHub())
	s.ch().view = func(proto.Interaction) assistantwire.AskView {
		return assistantwire.AskView{Task: "Daily sync", Tool: "Send message"}
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			s.lang = string(lang)
			summary := i18n.T(lang, "assistant-outbound.send_confirm", i18n.Args{
				"channel":  "feishu",
				"target":   "Platform Team (oc_plat)",
				"identity": "Bot",
			}) + "\n\n" + i18n.T(lang, "assistant-outbound.send_body", i18n.Args{
				"text": "Deploy completed cleanly.",
			})
			ix := proto.Interaction{
				ID:           "ix_loc_" + string(lang),
				Kind:         proto.IxPermission,
				ToolName:     "message_send",
				OutwardWrite: true,
				Summary:      summary,
			}
			got := s.chat().nudgeText(context.Background(), ix)
			for _, want := range []string{"Platform Team (oc_plat)", "Deploy completed cleanly"} {
				if !strings.Contains(got, want) {
					t.Errorf("%s nudgeText %q lacks %q", lang, got, want)
				}
			}
		})
	}
}

func TestOutboundPermissionNudgeDisabledDefaultSenderOmitsAllow(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID:           "ix_nosender",
		MachineID:    "server",
		SessionID:    "conv-nosender",
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		OutwardWrite: true,
		Summary:      "Send this message?\nChannel: feishu\nChat: Team Chat (oc_team)\nSender: Bot\n\nMessage text:\nNeed sign-off.",
		EditableText: "Need sign-off.",
		SenderOptions: []proto.SenderOption{
			{Key: "bot", Label: "Bot", Disabled: true},
			{Key: "user", Label: "Me"},
		},
		DefaultSender: "bot",
		CreatedAt:     created,
	}
	view := assistantwire.AskView{
		Task:      "Sign-off patrol",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://hub.example/persona/conv-nosender",
	}
	s, _, now, posts, _ := setupOutboundNudgeTest(t, ix, view)
	*now = now.Add(61 * time.Minute)
	s.layer.NudgeTick(context.Background())

	if len(*posts) != 1 {
		t.Fatalf("posted %d nudge cards, want 1", len(*posts))
	}
	cardJSON, _ := (*posts)[0]["card"].(string)
	if strings.Contains(cardJSON, `"allow":"1"`) {
		t.Fatalf("disabled default sender must not render one-click allow:\n%s", cardJSON)
	}
	if !strings.Contains(cardJSON, `"allow":"0"`) || !strings.Contains(cardJSON, "https://hub.example/persona/conv-nosender") {
		t.Errorf("card missing deny or open link:\n%s", cardJSON)
	}
}

func TestOutboundPermissionNudgeInTopicGroupMentionsOwner(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID:           "ix_topic_out",
		MachineID:    "server",
		SessionID:    "conv-topic",
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		OutwardWrite: true,
		Summary:      "Send this message?\nChannel: feishu\nChat: Ops (oc_ops)\nSender: Bot\n\nMessage text:\nStatus green.",
		EditableText: "Status green.",
		CreatedAt:    created,
	}
	view := assistantwire.AskView{
		Task:      "Topic patrol",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://hub.example/persona/conv-topic",
	}
	s, _, now, posts, _ := setupOutboundNudgeTest(t, ix, view)
	s.chat().book(context.Background(), func(b chatBook) {
		b.KeepCard(ix.ID, &botCard{
			MessageID: "om_orig_" + ix.ID,
			ChatID:    "oc_topic_group",
			Ix:        ix,
			At:        *now,
		})
	})

	*now = now.Add(61 * time.Minute)
	s.layer.NudgeTick(context.Background())

	if len(*posts) != 1 {
		t.Fatalf("posted %d nudge cards, want 1", len(*posts))
	}
	post := (*posts)[0]
	if post["chat_id"] != "oc_topic_group" || post["in_thread"] != true || post["no_detour"] != true {
		t.Errorf("topic post routing = %v", post)
	}
	cardJSON, _ := post["card"].(string)
	if !strings.Contains(cardJSON, `<at id=ou_owner></at>`) {
		t.Errorf("topic nudge card missing owner mention:\n%s", cardJSON)
	}
}

func TestOutboundPermissionNudgeEndsInFlightClosesPostedCard(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID:           "ix_inflight",
		MachineID:    "server",
		SessionID:    "conv-inflight",
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		OutwardWrite: true,
		Summary:      "Send this message?\nChannel: feishu\nChat: Ops (oc_ops)\nSender: Bot\n\nMessage text:\nRace check.",
		EditableText: "Race check.",
		CreatedAt:    created,
	}
	view := assistantwire.AskView{
		Task:      "Race patrol",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://hub.example/persona/conv-inflight",
	}
	s, f, now, _, updates := setupOutboundNudgeTest(t, ix, view)
	ctx := context.Background()
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		// Interaction ends while the nudge card post is in flight.
		s.ch().state = func(string) (bool, bool) { return true, false }
		return map[string]any{"message_id": "om_nudge_raced"}, nil
	})

	*now = now.Add(61 * time.Minute)
	s.layer.NudgeTick(ctx)

	closed := false
	for _, u := range *updates {
		if u["message_id"] == "om_nudge_raced" {
			closed = true
		}
	}
	if !closed {
		t.Fatalf("raced nudge card om_nudge_raced was not immediately closed; updates=%v", *updates)
	}
}

func TestOutboundPermissionOrdinaryAndDeadlineNudgesAllSettle(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID:           "ix_both_cards",
		MachineID:    "server",
		SessionID:    "conv-both",
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		OutwardWrite: true,
		Summary:      "Send this message?\nChannel: feishu\nChat: Ops (oc_ops)\nSender: Bot\n\nMessage text:\nExpiring message.",
		EditableText: "Expiring message.",
		CreatedAt:    created,
		ExpiresAt:    created.Add(15 * time.Minute),
	}
	view := assistantwire.AskView{
		Task:      "Expiring patrol",
		Tool:      "Send message",
		OpenLabel: "Open Persona",
		OpenURL:   "https://hub.example/persona/conv-both",
	}
	s, f, now, _, updates := setupOutboundNudgeTest(t, ix, view)
	ctx := context.Background()
	oneMin := 1
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{
			Ready: true, Enabled: true, Owner: "ou_owner", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true}, NudgeAfter: &oneMin,
		}, nil
	})
	postSeq := 0
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		postSeq++
		if postSeq == 1 {
			return map[string]any{"message_id": "om_nudge_ordinary"}, nil
		}
		return map[string]any{"message_id": "om_nudge_deadline"}, nil
	})

	*now = now.Add(2 * time.Minute)
	s.layer.NudgeTick(ctx)
	*now = now.Add(6 * time.Minute)
	s.layer.NudgeTick(ctx)
	if postSeq != 2 {
		t.Fatalf("posted %d nudge cards (ordinary + deadline), want 2", postSeq)
	}

	s.layer.AskEnded(ix, "Denied", false)
	s.layer.Wait(ctx)

	got := map[string]bool{}
	for _, u := range *updates {
		if mid, ok := u["message_id"].(string); ok {
			got[mid] = true
		}
	}
	for _, want := range []string{"om_orig_ix_both_cards", "om_nudge_ordinary", "om_nudge_deadline"} {
		if !got[want] {
			t.Errorf("card %s was not settled when interaction ended; updates=%v", want, *updates)
		}
	}
}

func TestNudgeCardSkipsMismatchedOccurrence(t *testing.T) {
	created := time.Date(2027, time.January, 2, 10, 0, 0, 0, time.UTC)

	t.Run("outbound_permission_different_created_at", func(t *testing.T) {
		oldIx := proto.Interaction{
			ID:           "ix_reused_perm",
			MachineID:    "server",
			SessionID:    "conv-old",
			Kind:         proto.IxPermission,
			ToolName:     "message_send",
			OutwardWrite: true,
			Summary:      "Send this message?\nChannel: feishu\nChat: Old Group (oc_old)\nSender: Bot\n\nMessage text:\nOld draft.",
			EditableText: "Old draft.",
			CreatedAt:    created,
		}
		newIx := oldIx
		newIx.SessionID = "conv-new"
		newIx.CreatedAt = created.Add(5 * time.Minute)
		newIx.Summary = "Send this message?\nChannel: feishu\nChat: Executive (oc_exec)\nSender: Bot\n\nMessage text:\nNew occurrence draft."
		newIx.EditableText = "New occurrence draft."

		view := assistantwire.AskView{
			Task:      "New session patrol",
			Tool:      "Send message",
			OpenLabel: "Open Persona",
			OpenURL:   "https://hub.example/persona/conv-new",
		}
		s, _, now, posts, _ := setupOutboundNudgeTest(t, newIx, view)
		ctx := context.Background()
		s.chat().book(ctx, func(b chatBook) {
			b.KeepCard(oldIx.ID, &botCard{
				MessageID: "om_old_perm",
				ChatID:    "oc_old_group",
				Ix:        oldIx,
				At:        *now,
			})
		})

		*now = now.Add(61 * time.Minute)
		s.layer.NudgeTick(ctx)

		if len(*posts) != 0 {
			t.Fatalf("posted %d nudge cards for mismatched occurrence, want 0; posts=%v", len(*posts), *posts)
		}
		var kept botCard
		s.chat().book(ctx, func(b chatBook) {
			kept, _ = b.Card(oldIx.ID)
		})
		if !kept.NudgedAt.IsZero() || kept.Tries != 0 || kept.NudgeMessageID != "" {
			t.Errorf("stale ledger entry was mutated by newer occurrence: %+v", kept)
		}
	})

	t.Run("question_ordinary_and_deadline_different_created_at", func(t *testing.T) {
		oldIx := proto.Interaction{
			ID:        "ix_reused_q",
			MachineID: "server",
			SessionID: "conv-old",
			Kind:      proto.IxQuestion,
			Questions: []proto.Question{{Question: "Old question?"}},
			CreatedAt: created,
			ExpiresAt: created.Add(15 * time.Minute),
		}
		newIx := proto.Interaction{
			ID:        "ix_reused_q",
			MachineID: "server",
			SessionID: "conv-new",
			Kind:      proto.IxQuestion,
			Questions: []proto.Question{{Question: "New occurrence question?"}},
			CreatedAt: created.Add(5 * time.Minute),
			ExpiresAt: created.Add(90 * time.Minute),
		}

		s, f, now, posts, _ := setupOutboundNudgeTest(t, newIx, assistantwire.AskView{Task: "New session"})
		ctx := context.Background()
		var texts []map[string]any
		f.answerApp(AppFeishu, FeishuText, func(raw json.RawMessage) (any, error) {
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			texts = append(texts, m)
			return map[string]any{}, nil
		})
		s.chat().book(ctx, func(b chatBook) {
			b.KeepCard(oldIx.ID, &botCard{
				MessageID: "om_old_q",
				ChatID:    "oc_old_group",
				Ix:        oldIx,
				At:        *now,
			})
		})

		*now = now.Add(61 * time.Minute)
		s.layer.NudgeTick(ctx)

		if len(texts) != 0 || len(*posts) != 0 {
			t.Fatalf("sent %d text nudges and %d card nudges for mismatched occurrence, want 0; texts=%v", len(texts), len(*posts), texts)
		}
		var kept botCard
		s.chat().book(ctx, func(b chatBook) {
			kept, _ = b.Card(oldIx.ID)
		})
		if !kept.NudgedAt.IsZero() || !kept.DeadlineNudge.NudgedAt.IsZero() || kept.Tries != 0 || kept.DeadlineNudge.Tries != 0 {
			t.Errorf("stale ledger entry was mutated by newer occurrence: %+v", kept)
		}
	})

	t.Run("same_created_at_different_session", func(t *testing.T) {
		oldIx := proto.Interaction{
			ID:           "ix_reused_sess",
			MachineID:    "server",
			SessionID:    "conv-old",
			Kind:         proto.IxPermission,
			ToolName:     "message_send",
			OutwardWrite: true,
			Summary:      "Send this message?\nChannel: feishu\nChat: Old (oc_old)\nSender: Bot\n\nMessage text:\nOld.",
			EditableText: "Old.",
			CreatedAt:    created,
		}
		newIx := oldIx
		newIx.SessionID = "conv-new"
		newIx.EditableText = "Different session."

		s, _, now, posts, _ := setupOutboundNudgeTest(t, newIx, assistantwire.AskView{Task: "Different session", Tool: "Send message"})
		ctx := context.Background()
		s.chat().book(ctx, func(b chatBook) {
			b.KeepCard(oldIx.ID, &botCard{
				MessageID: "om_old_sess",
				ChatID:    "oc_old_group",
				Ix:        oldIx,
				At:        *now,
			})
		})

		*now = now.Add(61 * time.Minute)
		s.layer.NudgeTick(ctx)

		if len(*posts) != 0 {
			t.Fatalf("posted %d nudge cards across sessions with same ID, want 0; posts=%v", len(*posts), *posts)
		}
		var kept botCard
		s.chat().book(ctx, func(b chatBook) {
			kept, _ = b.Card(oldIx.ID)
		})
		if !kept.NudgedAt.IsZero() || kept.Tries != 0 || kept.NudgeMessageID != "" {
			t.Errorf("stale ledger entry was mutated by different session occurrence: %+v", kept)
		}
	})
}
