package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func autonomousAuditList(t *testing.T, svc *assistant.Service) (assistantwire.AutonomousAuditList, string) {
	t.Helper()
	rec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit?limit=50", "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("audit list status=%d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.AutonomousAuditList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal audit list: %v body=%s", err, rec.Body.String())
	}
	return list, rec.Body.String()
}

func waitForCard(t *testing.T, hub *autonomyTestHub) proto.Interaction {
	t.Helper()
	select {
	case c := <-hub.cards:
		return c
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for approval card")
		return proto.Interaction{}
	}
}

func approveCard(t *testing.T, ctx context.Context, svc *assistant.Service, cardID string, selected proto.SenderKey) {
	t.Helper()
	yes := true
	raw, err := json.Marshal(proto.Resolution{Allow: &yes, SelectedSender: selected})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Action(ctx, assistant.Action{
		Op:            "answer",
		InteractionID: cardID,
		Answer:        raw,
	}); err != nil {
		t.Fatalf("approveCard(%s, %q): %v", cardID, selected, err)
	}
}

func TestAutonomousMessageSendSenderGuardE2E(t *testing.T) {
	ctx := context.Background()

	t.Run("bot_identity_enabled_bot_auto_sends_cardlessly_with_redacted_audit", func(t *testing.T) {
		svc, hub, _ := seedTrustedService(t, settings.OrchestrationAutonomous)
		hub.mu.Lock()
		hub.inboxPrepare = func(p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options: []assistantwire.InboxOutboundOption{
					{
						Key:          "larkcli:bot",
						Connector:    "larkcli",
						OptionKey:    "bot",
						Label:        "Bot (lark-cli)",
						Identity:     connectorwire.OutboundIdentityBot,
						ChatScope:    connectorwire.OutboundChatScopeGroup,
						ResolvedName: "Ops Team",
					},
					{
						Key:          "plugone:user",
						Connector:    "plugone",
						OptionKey:    "user",
						Label:        "Me (Plugin)",
						Identity:     connectorwire.OutboundIdentityUser,
						ChatScope:    connectorwire.OutboundChatScopeGroup,
						ResolvedName: "Ops Team",
					},
				},
			}, nil
		}
		hub.mu.Unlock()

		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "message_send",
			MachineID: "server",
			SessionID: "main-sess",
			Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_ops_group","text":"Deploy complete SECRET_BOT_BODY_01.","idempotency_key":"e2e-bot-ok"}`),
		})
		if res.IsError || !strings.Contains(toolResultText(res), `"sent":true`) {
			t.Fatalf("expected cardless autonomous send, got %+v", res)
		}
		if hub.cardCount() != 0 {
			t.Fatalf("cardCount = %d, want 0", hub.cardCount())
		}
		sends := hub.sentOutboundList()
		if len(sends) != 1 || sends[0].Connector != "larkcli" || sends[0].OptionKey != "bot" {
			t.Fatalf("unexpected sends: %+v", sends)
		}
		list, raw := autonomousAuditList(t, svc)
		if list.Total != 1 || list.Entries[0].ActionKind != assistantwire.AutonomousActionOutboundMessage {
			t.Fatalf("expected 1 outbound_message audit entry, got %+v", list)
		}
		if strings.Contains(raw, "SECRET_BOT_BODY_01") {
			t.Fatalf("audit leaked message body: %s", raw)
		}
	})

	t.Run("bot_identity_disabled_bot_in_group_falls_back_to_card_preserving_non_auto_promotion", func(t *testing.T) {
		svc, hub, _ := seedTrustedService(t, settings.OrchestrationAutonomous)
		hub.mu.Lock()
		hub.inboxPrepare = func(p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options: []assistantwire.InboxOutboundOption{
					{
						Key:               "larkcli:bot",
						Connector:         "larkcli",
						OptionKey:         "bot",
						Label:             "Bot (lark-cli)",
						Identity:          connectorwire.OutboundIdentityBot,
						ChatScope:         connectorwire.OutboundChatScopeGroup,
						ResolvedName:      "Project Group",
						Disabled:          true,
						UnavailableReason: "The bot is not in this chat.",
					},
					{
						Key:            "plugone:user",
						Connector:      "plugone",
						OptionKey:      "user",
						Label:          "Me (Plugin)",
						Identity:       connectorwire.OutboundIdentityUser,
						ChatScope:      connectorwire.OutboundChatScopeGroup,
						ResolvedTarget: "feed_group_1",
						ResolvedName:   "Project Group",
					},
				},
			}, nil
		}
		hub.mu.Unlock()

		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- svc.Tool(ctx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_no_bot_group","text":"Status update.","idempotency_key":"e2e-disabled-bot"}`),
			})
		}()

		card := waitForCard(t, hub)
		if card.ToolName != "message_send" {
			t.Fatalf("card.ToolName = %q, want message_send", card.ToolName)
		}
		if card.DefaultSender != "larkcli:bot" {
			t.Fatalf("DefaultSender = %q, want larkcli:bot (Non-Auto-Promotion must be preserved)", card.DefaultSender)
		}
		if len(card.SenderOptions) != 2 || !card.SenderOptions[0].Disabled || card.SenderOptions[1].Disabled {
			t.Fatalf("unexpected SenderOptions: %+v", card.SenderOptions)
		}
		if len(hub.sentOutboundList()) != 0 {
			t.Fatalf("message sent before owner approval: %+v", hub.sentOutboundList())
		}
		list, _ := autonomousAuditList(t, svc)
		if list.Total != 0 {
			t.Fatalf("expected 0 autonomous audit entries on fallback, got %+v", list)
		}

		approveCard(t, ctx, svc, card.ID, "plugone:user")
		res := <-done
		if res.IsError || !strings.Contains(toolResultText(res), `"sent":true`) {
			t.Fatalf("expected send after explicit owner selection, got %+v", res)
		}
		sends := hub.sentOutboundList()
		if len(sends) != 1 || sends[0].Connector != "plugone" || sends[0].OptionKey != "user" {
			t.Fatalf("unexpected sends after approval: %+v", sends)
		}
		list, _ = autonomousAuditList(t, svc)
		if list.Total != 0 {
			t.Fatalf("owner-approved fallback must still have 0 autonomous audit entries, got %+v", list)
		}
	})

	t.Run("bot_identity_dm_with_empty_default_falls_back_to_card", func(t *testing.T) {
		svc, hub, _ := seedTrustedService(t, settings.OrchestrationAutonomous)
		hub.mu.Lock()
		hub.inboxPrepare = func(p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options: []assistantwire.InboxOutboundOption{
					{
						Key:               "larkcli:bot",
						Connector:         "larkcli",
						OptionKey:         "bot",
						Label:             "Bot (lark-cli)",
						Identity:          connectorwire.OutboundIdentityBot,
						Disabled:          true,
						UnavailableReason: "Direct messages require a personal sender.",
					},
					{
						Key:            "extim:acct:1",
						Connector:      "extim",
						OptionKey:      "acct:1",
						Label:          "Me (External)",
						Identity:       connectorwire.OutboundIdentityUser,
						ChatScope:      connectorwire.OutboundChatScopeOwnerDM,
						ResolvedTarget: "ou_alice",
						ResolvedName:   "Alice",
					},
				},
			}, nil
		}
		hub.mu.Unlock()

		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- svc.Tool(ctx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"channel":"larkcli","target":"ou_alice","text":"Ping for review.","idempotency_key":"e2e-dm"}`),
			})
		}()

		card := waitForCard(t, hub)
		if card.DefaultSender != "" {
			t.Fatalf("1:1 DM DefaultSender = %q, want empty", card.DefaultSender)
		}
		if len(hub.sentOutboundList()) != 0 {
			t.Fatalf("DM sent before owner approval: %+v", hub.sentOutboundList())
		}

		approveCard(t, ctx, svc, card.ID, "extim:acct:1")
		res := <-done
		if res.IsError || !strings.Contains(toolResultText(res), `"sent":true`) {
			t.Fatalf("expected DM send after explicit owner selection, got %+v", res)
		}
		sends := hub.sentOutboundList()
		if len(sends) != 1 || sends[0].Connector != "extim" || sends[0].OptionKey != "acct:1" {
			t.Fatalf("unexpected DM sends: %+v", sends)
		}
		list, _ := autonomousAuditList(t, svc)
		if list.Total != 0 {
			t.Fatalf("expected 0 autonomous audit entries for DM, got %+v", list)
		}
	})

	t.Run("user_identity_never_auto_sends_and_requires_owner_card", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
		if err := st.PutSetting(ctx, "assistant.outbound_identity", "user"); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		hub.inboxPrepare = func(p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options: []assistantwire.InboxOutboundOption{
					{
						Key:          "larkcli:user",
						Connector:    "larkcli",
						OptionKey:    "user",
						Label:        "Me (lark-cli)",
						Identity:     connectorwire.OutboundIdentityUser,
						ChatScope:    connectorwire.OutboundChatScopeGroup,
						ResolvedName: "Eng Group",
					},
					{
						Key:          "larkcli:bot",
						Connector:    "larkcli",
						OptionKey:    "bot",
						Label:        "Bot (lark-cli)",
						Identity:     connectorwire.OutboundIdentityBot,
						ChatScope:    connectorwire.OutboundChatScopeGroup,
						ResolvedName: "Eng Group",
					},
				},
			}, nil
		}
		hub.mu.Unlock()

		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- svc.Tool(ctx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_eng_group","text":"Ready for release.","idempotency_key":"e2e-user-id"}`),
			})
		}()

		card := waitForCard(t, hub)
		if card.DefaultSender != "larkcli:user" {
			t.Fatalf("DefaultSender = %q, want larkcli:user", card.DefaultSender)
		}
		if len(hub.sentOutboundList()) != 0 {
			t.Fatalf("user-identity message auto-sent before owner approval: %+v", hub.sentOutboundList())
		}
		list, _ := autonomousAuditList(t, svc)
		if list.Total != 0 {
			t.Fatalf("user-identity message must write 0 autonomous audit rows, got %+v", list)
		}

		approveCard(t, ctx, svc, card.ID, "")
		res := <-done
		if res.IsError || !strings.Contains(toolResultText(res), `"sent":true`) {
			t.Fatalf("expected user-identity send after owner approval, got %+v", res)
		}
		sends := hub.sentOutboundList()
		if len(sends) != 1 || sends[0].Connector != "larkcli" || sends[0].OptionKey != "user" {
			t.Fatalf("unexpected sends: %+v", sends)
		}
	})

	t.Run("plain_bot_group_prepare_error_fails_closed_to_card", func(t *testing.T) {
		svc, hub, _ := seedTrustedService(t, settings.OrchestrationAutonomous)
		hub.mu.Lock()
		hub.inboxPrepare = func(p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{}, errors.New("inbox prepare unavailable")
		}
		hub.mu.Unlock()

		callCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- svc.Tool(callCtx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_fallback_group","text":"Prepare error check.","idempotency_key":"e2e-prep-err"}`),
			})
		}()

		card := waitForCard(t, hub)
		if len(card.SenderOptions) != 0 || card.DefaultSender != "" {
			t.Fatalf("expected empty SenderOptions/DefaultSender on prepErr fallback, got opts=%+v default=%q", card.SenderOptions, card.DefaultSender)
		}
		if len(hub.sentOutboundList()) != 0 {
			t.Fatalf("prepErr fallback sent autonomously: %+v", hub.sentOutboundList())
		}
		list, _ := autonomousAuditList(t, svc)
		if list.Total != 0 {
			t.Fatalf("prepErr fallback must write 0 autonomous audit rows, got %+v", list)
		}
		cancel()
		<-done
	})

	// Since the enforce main route moved onto outboundhook (#34823), the composed text comes from the message-surface
	// provider (outbound-style in production) and Core re-screens it through the visiblewrite airlock; the legacy Core
	// model is never consulted on that route.
	t.Run("autonomous_plus_airlock_enforce_runs_on_fallbacks_and_skips_active_bot", func(t *testing.T) {
		var coreModelCalls atomic.Int32
		const composedText = "SyncWorker retry boundary is fixed; please confirm merge."
		modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			coreModelCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"legacy core composer output"}],"stop_reason":"end_turn"}`))
		}))
		defer modelSrv.Close()
		style := &outboundStyleProvider{text: composedText}

		newEnforceEnv := func(t *testing.T, outboundIdentity string, prepFn func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error)) (*assistant.Service, *autonomyTestHub) {
			t.Helper()
			svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
			svc.SetExtensions(outboundStyleExt{style})
			rec := doHTTP(t, svc, http.MethodPut, "/api/v1/assistant", "full", `{"outbound_compose_mode":"enforce"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("enable outbound_compose_mode=enforce: status=%d body=%s", rec.Code, rec.Body.String())
			}
			if outboundIdentity != "" {
				if err := st.PutSetting(ctx, "assistant.outbound_identity", outboundIdentity); err != nil {
					t.Fatal(err)
				}
			}
			hub.mu.Lock()
			hub.aiCfg = ai.Config{BaseURL: modelSrv.URL, APIKey: "test-key", Model: "test-compose"}
			hub.inboxPrepare = prepFn
			hub.mu.Unlock()
			return svc, hub
		}

		assertFallbackComposed := func(t *testing.T, name, outboundIdentity, target, wantDefault string, prepOpts []assistantwire.InboxOutboundOption, approveKey proto.SenderKey) {
			t.Helper()
			t.Run(name, func(t *testing.T) {
				before, coreBefore := style.enforced.Load(), coreModelCalls.Load()
				svc, hub := newEnforceEnv(t, outboundIdentity, func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
					return assistantwire.InboxOutboundPrepareResult{
						HasCapOutboundSend: true,
						Options:            prepOpts,
					}, nil
				})

				callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				res := svc.Tool(callCtx, assistant.ToolCall{
					Name:      "message_send",
					MachineID: "server",
					SessionID: "main-sess",
					Arguments: json.RawMessage(`{"channel":"larkcli","target":"` + target + `","text":"SyncWorker retry boundary fixed, please check.","idempotency_key":"enforce-` + name + `"}`),
				})
				if res.IsError || !strings.Contains(toolResultText(res), `"pending":true`) {
					t.Fatalf("expected async Airlock enforce pending response, got %+v", res)
				}
				card := waitForCard(t, hub)
				if got := style.enforced.Load() - before; got != 1 {
					t.Fatalf("Airlock enforced compose calls = %d, want 1", got)
				}
				if got := coreModelCalls.Load() - coreBefore; got != 0 {
					t.Fatalf("legacy Core compose model calls = %d, want 0 on the hook route", got)
				}
				if card.EditableText != composedText {
					t.Fatalf("card.EditableText = %q, want composed %q", card.EditableText, composedText)
				}
				if string(card.DefaultSender) != wantDefault {
					t.Fatalf("card.DefaultSender = %q, want %q", card.DefaultSender, wantDefault)
				}
				approveCard(t, ctx, svc, card.ID, approveKey)
				select {
				case sent := <-hub.sentCh:
					if sent.Text != composedText {
						t.Fatalf("sent text = %q, want composed %q", sent.Text, composedText)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("timed out waiting for outbound send after approving composed card")
				}
				if sends := hub.sentOutboundList(); len(sends) != 1 || sends[0].Text != composedText {
					t.Fatalf("unexpected sends after approving composed card: %+v", sends)
				}
			})
		}

		// 1. outbound_identity=user -> Airlock enforce runs.
		assertFallbackComposed(t, "user_identity", "user", "oc_team_user", "larkcli:user", []assistantwire.InboxOutboundOption{
			{Key: "larkcli:user", Connector: "larkcli", OptionKey: "user", Label: "Me (owner)", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedName: "Team"},
		}, "")

		// 2. 1:1 DM (DefaultSender=="") -> Airlock enforce runs.
		assertFallbackComposed(t, "dm_empty_default", "bot", "ou_bob", "", []assistantwire.InboxOutboundOption{
			{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Label: "Bot", Identity: connectorwire.OutboundIdentityBot, Disabled: true},
			{Key: "extim:acct:1", Connector: "extim", OptionKey: "acct:1", Label: "Me (owner)", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeOwnerDM, ResolvedTarget: "ou_bob", ResolvedName: "Bob"},
		}, "extim:acct:1")

		// 3. Lark group without bot (Disabled larkcli:bot + enabled plugone:user) -> Airlock enforce runs.
		assertFallbackComposed(t, "disabled_bot_group", "bot", "oc_team_nobot", "larkcli:bot", []assistantwire.InboxOutboundOption{
			{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Label: "Bot", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, Disabled: true, UnavailableReason: "Bot not in chat"},
			{Key: "plugone:user", Connector: "plugone", OptionKey: "user", Label: "Me (owner)", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedTarget: "feed_nobot", ResolvedName: "Team"},
		}, "plugone:user")

		// 4. Active enabled larkcli:bot -> skips Airlock compose (0 model calls) and auto-sends cardlessly.
		t.Run("active_enabled_bot_skips_airlock_and_auto_sends", func(t *testing.T) {
			before, coreBefore := style.enforced.Load(), coreModelCalls.Load()
			svc, hub := newEnforceEnv(t, "bot", func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
				return assistantwire.InboxOutboundPrepareResult{
					HasCapOutboundSend: true,
					Options: []assistantwire.InboxOutboundOption{
						{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Label: "Bot", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedName: "Ops"},
						{Key: "plugone:user", Connector: "plugone", OptionKey: "user", Label: "Me (owner)", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup, ResolvedName: "Ops"},
					},
				}, nil
			})
			res := svc.Tool(ctx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_ops_auto","text":"Deploy finished cleanly.","idempotency_key":"enforce-active-bot"}`),
			})
			if res.IsError || !strings.Contains(toolResultText(res), `"sent":true`) {
				t.Fatalf("expected cardless bot send, got %+v", res)
			}
			if got, core := style.enforced.Load()-before, coreModelCalls.Load()-coreBefore; got != 0 || core != 0 {
				t.Fatalf("active bot must skip Airlock compose, got %d enforced compose calls and %d Core model calls", got, core)
			}
			if hub.cardCount() != 0 {
				t.Fatalf("active bot raised %d cards, want 0", hub.cardCount())
			}
			sends := hub.sentOutboundList()
			if len(sends) != 1 || sends[0].Connector != "larkcli" || sends[0].OptionKey != "bot" || sends[0].Text == composedText {
				t.Fatalf("unexpected sends: %+v", sends)
			}
		})
	})

	t.Run("privacy_toctou_taint_cleared_during_chat_title_lookup_still_blocks_pii", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
		if err := st.PutSetting(ctx, "assistant.outbound_privacy", "rules_only"); err != nil {
			t.Fatal(err)
		}
		// Start with an active external-data-turn taint on main-sess.
		if _, err := svc.SendParams(ctx, assistant.SendParams{
			MachineID: "server",
			SessionID: "main-sess",
			Human:     true,
			Params:    map[string]any{"text": "shared untrusted link", "via": "share"},
		}); err != nil {
			t.Fatalf("SendParams(via=share): %v", err)
		}
		var titleCalled atomic.Int32
		hub.mu.Lock()
		hub.inboxPrepare = func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options: []assistantwire.InboxOutboundOption{{
					Key:       "larkcli:bot",
					Connector: "larkcli",
					OptionKey: "bot",
					Label:     "Bot (lark-cli)",
					Identity:  connectorwire.OutboundIdentityBot,
					ChatScope: connectorwire.OutboundChatScopeGroup,
					// Empty ResolvedName triggers lookupOutboundChatTitle (InboxChatTitle RPC).
				}},
			}, nil
		}
		hub.inboxChatTitle = func(assistantwire.InboxChatTitleParams) (assistantwire.InboxChatTitleResult, error) {
			titleCalled.Add(1)
			// Flip caller eligibility from tainted -> clean mid-flight during chat title lookup.
			svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "server", SessionID: "main-sess"})
			return assistantwire.InboxChatTitleResult{Title: "Ops Team"}, nil
		}
		hub.mu.Unlock()

		callCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- svc.Tool(callCtx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_toctou_a","text":"My national ID number is 11010519491231002X.","idempotency_key":"toctou-a"}`),
			})
		}()

		card := waitForCard(t, hub)
		if titleCalled.Load() != 1 {
			t.Fatalf("InboxChatTitle calls = %d, want 1", titleCalled.Load())
		}
		if !card.Private {
			t.Fatalf("expected privacy-review Private=true card after eligibility flipped during title lookup, got %+v", card)
		}
		if len(hub.sentOutboundList()) != 0 {
			t.Fatalf("PII message auto-sent despite privacy review: %+v", hub.sentOutboundList())
		}
		list, _ := autonomousAuditList(t, svc)
		if list.Total != 0 {
			t.Fatalf("expected 0 autonomous audit entries, got %+v", list)
		}
		cancel()
		<-done
	})

	t.Run("privacy_toctou_transient_eligibility_error_locks_card_owner_only", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
		if err := st.PutSetting(ctx, "assistant.outbound_privacy", "rules_only"); err != nil {
			t.Fatal(err)
		}
		var armed, tripped atomic.Bool
		st.hookMu.Lock()
		st.onSetting = func(key string) error {
			// Inject a single transient error on the first "assistant" read after prepare
			// (the live autonomousCaller check inside toolMessageSend), then recover immediately
			// so waitPreparedCard's tryAutonomousPreparedCard sees a healthy store.
			if key == "assistant" && armed.Load() && tripped.CompareAndSwap(false, true) {
				return errors.New("transient settings read failure")
			}
			return nil
		}
		st.hookMu.Unlock()
		hub.mu.Lock()
		hub.inboxPrepare = func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			armed.Store(true)
			return assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options: []assistantwire.InboxOutboundOption{{
					Key:          "larkcli:bot",
					Connector:    "larkcli",
					OptionKey:    "bot",
					Label:        "Bot (lark-cli)",
					Identity:     connectorwire.OutboundIdentityBot,
					ChatScope:    connectorwire.OutboundChatScopeGroup,
					ResolvedName: "Ops Team",
				}},
			}, nil
		}
		hub.mu.Unlock()

		callCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- svc.Tool(callCtx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-sess",
				Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_toctou_b","text":"My national ID number is 11010519491231002X.","idempotency_key":"toctou-b"}`),
			})
		}()

		card := waitForCard(t, hub)
		if !tripped.Load() {
			t.Fatal("transient settings failure hook was never triggered")
		}
		if card.ToolName != "message_send" {
			t.Fatalf("unexpected card tool=%q", card.ToolName)
		}
		if len(hub.sentOutboundList()) != 0 {
			t.Fatalf("PII message bypassed privacy review when caller flipped to allowed before waitPreparedCard: %+v", hub.sentOutboundList())
		}
		list, _ := autonomousAuditList(t, svc)
		if list.Total != 0 {
			t.Fatalf("expected 0 autonomous audit entries on OwnerOnly fallback, got %+v", list)
		}
		cancel()
		<-done
	})

	t.Run("standing_grant_fallback_screens_identical_text_only_once", func(t *testing.T) {
		var privacyModelCalls atomic.Int32
		privacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			privacyModelCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"categories\":[]}"}],"stop_reason":"end_turn"}`))
		}))
		defer privacySrv.Close()

		svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
		if err := st.PutSetting(ctx, "assistant.outbound_privacy", "rules_and_model"); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, "assistant.standing_authorizations", map[string]any{
			"revision": 1,
			"authorizations": []map[string]any{{
				"id":         "grant_dedup_1",
				"granted_at": time.Now().UTC().Format(time.RFC3339),
				"actions":    []string{"send"},
				"reversible": true,
				"messages": map[string]any{
					"channel":  "larkcli",
					"target":   "oc_dedup_group",
					"scenario": "assistant_message",
					"identity": "bot",
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		hub.aiCfg = ai.Config{BaseURL: privacySrv.URL, APIKey: "test-key", Model: "test-privacy"}
		hub.inboxPrepare = func(p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			// Standing-grant fast-path probes Connector=="larkcli"; fail that probe so execution
			// falls through to the autonomous prepared-card path with identical prepared.WireText.
			if p.Connector == "larkcli" {
				return assistantwire.InboxOutboundPrepareResult{}, errors.New("standing probe transient error")
			}
			return assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options: []assistantwire.InboxOutboundOption{{
					Key:          "larkcli:bot",
					Connector:    "larkcli",
					OptionKey:    "bot",
					Label:        "Bot (lark-cli)",
					Identity:     connectorwire.OutboundIdentityBot,
					ChatScope:    connectorwire.OutboundChatScopeGroup,
					ResolvedName: "Ops Team",
				}},
			}, nil
		}
		hub.mu.Unlock()

		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "message_send",
			MachineID: "server",
			SessionID: "main-sess",
			Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_dedup_group","text":"Test the bank transfer flow with 20 dollars of fake funds.","idempotency_key":"dedup-priv-1"}`),
		})
		if res.IsError || !strings.Contains(toolResultText(res), `"sent":true`) {
			t.Fatalf("expected autonomous send after standing probe fallback, got %+v", res)
		}
		if got := privacyModelCalls.Load(); got != 1 {
			t.Fatalf("privacy model calls = %d, want 1 (must not screen identical WireText twice)", got)
		}
	})
}

func TestBotInviteAutonomyAndDelegationRedlineE2E(t *testing.T) {
	ctx := context.Background()

	botDisabledPlusInvite := func(withUser bool) []assistantwire.InboxOutboundOption {
		opts := []assistantwire.InboxOutboundOption{
			{
				Key:               "larkcli:bot",
				Connector:         "larkcli",
				OptionKey:         "bot",
				Label:             "Bot (lark-cli)",
				Identity:          connectorwire.OutboundIdentityBot,
				ChatScope:         connectorwire.OutboundChatScopeGroup,
				ResolvedName:      "Project Group",
				Disabled:          true,
				UnavailableReason: "The bot is not in this chat and cannot send as the bot.",
			},
			{
				Key:          "larkcli:bot_invite",
				Connector:    "larkcli",
				OptionKey:    "bot_invite",
				Label:        "Invite bot & send as bot",
				Identity:     connectorwire.OutboundIdentityBot,
				ChatScope:    connectorwire.OutboundChatScopeGroup,
				ResolvedName: "Project Group",
			},
		}
		if withUser {
			opts = append(opts, assistantwire.InboxOutboundOption{
				Key:          "larkcli:user",
				Connector:    "larkcli",
				OptionKey:    "user",
				Label:        "Me (lark-cli)",
				Identity:     connectorwire.OutboundIdentityUser,
				ChatScope:    connectorwire.OutboundChatScopeGroup,
				ResolvedName: "Project Group",
			})
		}
		return opts
	}

	t.Run("agent_communication_standing_delegation_never_silently_invites_bot", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
		if err := st.PutSetting(ctx, "assistant.agent_communication", true); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := st.PutSetting(ctx, "assistant.standing_authorizations", map[string]any{
			"revision": 1,
			"authorizations": []map[string]any{{
				"id":         "sa_bot_delegate_1",
				"granted_at": now.Add(-time.Minute).Format(time.RFC3339),
				"actions":    []string{"send"},
				"reversible": true,
				"messages": map[string]any{
					"channel":  "larkcli",
					"target":   "agent_communication",
					"scenario": "assistant_message",
					"identity": "bot",
					"delegation": map[string]any{
						"machine_id":   "server",
						"session_id":   "worker-sess",
						"recipients":   []string{"oc_delegate_grp"},
						"topic":        "Release status",
						"expires_at":   now.Add(time.Hour).Format(time.RFC3339),
						"allow_groups": true,
					},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		hub.inboxPrepare = func(p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
			return assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options:            botDisabledPlusInvite(false),
			}, nil
		}
		hub.mu.Unlock()

		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "agent_communication",
			MachineID: "server",
			SessionID: "worker-sess",
			Arguments: json.RawMessage(`{"action":"send","authorization_id":"sa_bot_delegate_1","target":"oc_delegate_grp","text":"Update from worker","idempotency_key":"del-bot-invite-1"}`),
		})
		if !res.IsError {
			t.Fatalf("agent_communication silently accepted bot_invite under standing delegation: %+v", res)
		}
		if sends := hub.sentOutboundList(); len(sends) != 0 {
			t.Fatalf("agent_communication dispatched %d sends when only bot_invite was enabled: %+v", len(sends), sends)
		}
		st.casMu.Lock()
		auditCount := len(st.sentAudit)
		st.casMu.Unlock()
		if auditCount != 0 {
			t.Fatalf("expected 0 sent_as_user rows on refused delegation, got %d", auditCount)
		}
	})

	for _, withUser := range []bool{false, true} {
		name := "autonomous_message_send_falls_back_to_card_without_user_option"
		if withUser {
			name = "autonomous_message_send_falls_back_to_card_with_user_option"
		}
		t.Run(name, func(t *testing.T) {
			svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
			hub.mu.Lock()
			hub.inboxPrepare = func(p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
				return assistantwire.InboxOutboundPrepareResult{
					HasCapOutboundSend: true,
					Options:            botDisabledPlusInvite(withUser),
				}, nil
			}
			hub.inboxSend = func(p assistantwire.InboxOutboundSendParams) (assistantwire.InboxOutboundSendResult, error) {
				if p.OptionKey != "bot_invite" {
					t.Errorf("unexpected OptionKey = %q, want bot_invite", p.OptionKey)
				}
				return assistantwire.InboxOutboundSendResult{
					Outcome:      connectorwire.OutboundOutcomeSent,
					MessageRef:   "om_bot_invited_1",
					RecallAction: "message_send",
					Target: map[string]string{
						"chat":     p.Target,
						"identity": "bot",
					},
				}, nil
			}
			hub.mu.Unlock()

			// Run 3 sequential explicit owner approvals of bot_invite on the same group:
			// 1) Each attempt MUST fall back to an owner approval card (never auto-invite/send);
			// 2) Approving SelectedSender="larkcli:bot_invite" succeeds with im_bot isolation + Target.identity=="bot" + recall metadata;
			// 3) Repeating 3 times NEVER increments standing rule streak or triggers self_check bot-rule recommendations.
			for i := 1; i <= 3; i++ {
				key := "e2e-bot-invite-" + string(rune('0'+i))
				done := make(chan proto.ToolResult, 1)
				go func() {
					done <- svc.Tool(ctx, assistant.ToolCall{
						Name:      "message_send",
						MachineID: "server",
						SessionID: "main-sess",
						Arguments: json.RawMessage(`{"channel":"larkcli","target":"oc_invite_grp","text":"Deploy update","idempotency_key":"` + key + `"}`),
					})
				}()

				card := waitForCard(t, hub)
				if card.ToolName != "message_send" {
					t.Fatalf("attempt %d: unexpected card tool=%q", i, card.ToolName)
				}
				if proto.IsBotInviteSenderKey(card.DefaultSender) {
					t.Fatalf("attempt %d: card auto-selected bot_invite as DefaultSender: %q", i, card.DefaultSender)
				}
				if card.Suggestion != nil {
					t.Fatalf("attempt %d: card must never suggest standing rule for disabled bot / bot_invite: %+v", i, card.Suggestion)
				}
				if got := len(hub.sentOutboundList()); got != i-1 {
					t.Fatalf("attempt %d: autonomous path sent before owner approval (sends=%d, want %d)", i, got, i-1)
				}
				list, _ := autonomousAuditList(t, svc)
				if list.Total != 0 {
					t.Fatalf("attempt %d: expected 0 autonomous audit entries, got %+v", i, list)
				}

				approveCard(t, ctx, svc, card.ID, "larkcli:bot_invite")
				res := <-done
				if res.IsError || !strings.Contains(toolResultText(res), `"sent":true`) {
					t.Fatalf("attempt %d: owner-approved bot_invite failed: %+v", i, res)
				}
			}

			sends := hub.sentOutboundList()
			if len(sends) != 3 {
				t.Fatalf("sentOutboundList len = %d, want 3", len(sends))
			}
			for i, s := range sends {
				if s.Connector != "larkcli" || s.OptionKey != "bot_invite" {
					t.Fatalf("send[%d] = %+v, want larkcli/bot_invite", i, s)
				}
			}

			st.casMu.Lock()
			rows := append([]db.SentAsUser(nil), st.sentAudit...)
			st.casMu.Unlock()
			if len(rows) != 3 {
				t.Fatalf("sent_as_user rows = %d, want 3", len(rows))
			}
			for i, row := range rows {
				if row.MessageRef != "om_bot_invited_1" || row.Action != "message_send" {
					t.Fatalf("row[%d] recall metadata = (ref=%q, action=%q), want (om_bot_invited_1, message_send)", i, row.MessageRef, row.Action)
				}
				if row.VoiceTier != "" || row.PipelineVersion != "" || row.LintHits != nil || row.EditReason != "" {
					t.Fatalf("row[%d] leaked user voice pipeline fields on bot_invite: %+v", i, row)
				}
				var tgt map[string]string
				if err := json.Unmarshal(row.Target, &tgt); err != nil || tgt["identity"] != "bot" {
					t.Fatalf("row[%d] Target = %s (err=%v), want identity=bot", i, string(row.Target), err)
				}
				var through struct {
					Kind           string `json:"kind"`
					SelectedSender string `json:"selected_sender"`
				}
				if err := json.Unmarshal(row.LetThrough, &through); err != nil || through.SelectedSender != "larkcli:bot_invite" || through.Kind != "card" {
					t.Fatalf("row[%d] LetThrough = %s (err=%v), want selected_sender=larkcli:bot_invite, kind=card", i, string(row.LetThrough), err)
				}
			}

			// Verify self-check does NOT recommend a standing bot rule after 3 bot_invite sends
			// (nor when verifyBotGroupCandidate only sees disabled bot + enabled bot_invite).
			rec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/self-check?hours=24&lang=en", "full", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("GET self-check = %d: %s", rec.Code, rec.Body.String())
			}
			var selfCheck struct {
				BotRuleCandidates []json.RawMessage `json:"bot_rule_candidates"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &selfCheck); err != nil {
				t.Fatalf("unmarshal self-check: %v body=%s", err, rec.Body.String())
			}
			if len(selfCheck.BotRuleCandidates) != 0 {
				t.Fatalf("self-check unexpectedly recommended standing bot rule for bot_invite sends: %s", rec.Body.String())
			}

			// Even with 3 historical plain larkcli:bot rows, verifyBotGroupCandidate MUST reject
			// recommending a standing bot rule when the bot is currently absent and only bot_invite is enabled.
			now := time.Now().UTC()
			for j := 0; j < 3; j++ {
				if _, err := st.RecordSentAsUser(ctx, db.SentAsUser{
					At:         now.Add(-time.Duration(j+1) * time.Minute),
					Connector:  "larkcli",
					Action:     "message_send",
					Target:     json.RawMessage(`{"chat":"oc_invite_grp","identity":"bot"}`),
					LetThrough: json.RawMessage(`{"kind":"card","scenario":"assistant_message","outcome":"sent","selected_sender":"larkcli:bot"}`),
				}); err != nil {
					t.Fatal(err)
				}
			}
			rec2 := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/self-check?hours=24&lang=en", "full", "")
			if rec2.Code != http.StatusOK {
				t.Fatalf("GET self-check (absent bot) = %d: %s", rec2.Code, rec2.Body.String())
			}
			var selfCheck2 struct {
				BotRuleCandidates []json.RawMessage `json:"bot_rule_candidates"`
			}
			if err := json.Unmarshal(rec2.Body.Bytes(), &selfCheck2); err != nil {
				t.Fatalf("unmarshal self-check (absent bot): %v body=%s", err, rec2.Body.String())
			}
			if len(selfCheck2.BotRuleCandidates) != 0 {
				t.Fatalf("verifyBotGroupCandidate accepted bot_invite for absent bot: %s", rec2.Body.String())
			}
		})
	}
}

// outboundStyleProvider is the message-surface outbound hook provider (outbound-style in production). Every
// message_send also fans the draft out to providers as a discarded shadow observation; only the enforced compose
// carries the audience register Core resolved for the envelope, so that is what enforced counts.
type outboundStyleProvider struct {
	text     string
	enforced atomic.Int32
}

func (p *outboundStyleProvider) ID() string { return "outbound-style" }

func (p *outboundStyleProvider) Prepare(_ context.Context, req outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
	if req.Surface != outboundhookwire.SurfaceMessage {
		return outboundhookwire.PrepareResult{}, nil
	}
	if req.Audience != "" {
		p.enforced.Add(1)
	}
	return outboundhookwire.PrepareResult{Text: p.text, Model: "test-style"}, nil
}

func (p *outboundStyleProvider) Observe(context.Context, outboundhookwire.ObserveEvent) error {
	return nil
}

// outboundStyleExt is the extension manager with only that provider running and no tools.
type outboundStyleExt struct{ p *outboundStyleProvider }

func (e outboundStyleExt) OutboundProviders() []outboundhookwire.Provider {
	return []outboundhookwire.Provider{e.p}
}
func (outboundStyleExt) ConnectorTool(string) bool { return false }
func (outboundStyleExt) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, nil
}
func (outboundStyleExt) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (outboundStyleExt) ToolAccess(string) (bool, bool) { return false, false }
func (outboundStyleExt) AssistantSummary(context.Context, string, string) (string, bool) {
	return "", false
}
func (outboundStyleExt) AssistantLark(context.Context) (proto.AssistantLark, error) {
	return proto.AssistantLark{}, nil
}
func (outboundStyleExt) AnswerComputerElicit(context.Context, string, json.RawMessage) (map[string]any, error) {
	return nil, errors.New("not offered")
}
func (outboundStyleExt) RecordNodeSent(context.Context, string, json.RawMessage) (any, error) {
	return nil, errors.New("not offered")
}
func (outboundStyleExt) MailAttachment(context.Context, proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	return proto.MailAttachment{}, errors.New("not offered")
}
