package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TestOwnerChannelAppTurnOutboundUserConfirm verifies that owner-opened Lark /agent and personal channel
// conversations follow assistant.outbound_user_confirm=false (+ approval_inline_preview=true for extension
// outward writes) strictly when the current turn is server-verified as typed directly by the owner in the
// Persona web/app, while keeping every fail-closed boundary, non-outbound sensitive tool, and outwardReader
// redaction intact.
func TestOwnerChannelAppTurnOutboundUserConfirm(t *testing.T) {
	ctx := context.Background()
	const secretBody = "LARK_APP_TURN_SECRET_REPORT_77"
	now := time.Now().UTC()

	numericUserPrepare := func(assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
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
					Disabled:          true,
					UnavailableReason: "Bot cannot send to numeric feed target.",
				},
				{
					Key:            "lark:acct:1:user",
					Connector:      "lark",
					OptionKey:      "acct:1:user",
					Label:          "Me (Lark)",
					Identity:       connectorwire.OutboundIdentityUser,
					ChatScope:      connectorwire.OutboundChatScopeGroup,
					ResolvedTarget: "7000000000000000096",
					ResolvedName:   "Release Room",
				},
			},
		}, nil
	}

	makeExtCard := func(session, id, body string, edit func(*proto.Interaction)) proto.Interaction {
		ix := proto.Interaction{
			ID:             id,
			MachineID:      "server",
			SessionID:      session,
			Kind:           proto.IxPermission,
			ToolName:       "exampleim_send",
			OutwardWrite:   true,
			RequiresReview: true,
			DecisionClass:  proto.DecisionOutward,
			Summary:        "Example IM: send to team: " + body,
			EditableText:   body,
			ToolInput:      json.RawMessage(`{"to":"team","text":` + string(marshalTestJSON(t, body)) + `}`),
			MessagePreview: extensionOutwardPreview("exampleim_send", body),
			CreatedAt:      now,
			ExpiresAt:      now.Add(15 * time.Minute),
		}
		if edit != nil {
			edit(&ix)
		}
		ix.EnforceMessagePreviewReviewFloor()
		return ix
	}

	// noteOwnerAppTurn records a hub-vouched owner web/app send via SendParams and configures the test
	// hub's session.items transcript response to match that turn.
	noteOwnerAppTurn := func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, session, msgID, text string) {
		t.Helper()
		params, err := svc.SendParams(ctx, assistant.SendParams{
			MachineID: "server",
			SessionID: session,
			Human:     true,
			Params: map[string]any{
				"text":          text,
				"client_msg_id": msgID,
			},
		})
		if err != nil {
			t.Fatalf("SendParams(%s): %v", session, err)
		}
		protectedText, _ := params["text"].(string)
		hub.mu.Lock()
		prev := hub.sessionItems
		hub.sessionItems = func(device, sid string) (proto.TurnOriginPage, error) {
			if sid == session {
				return proto.TurnOriginPage{
					Items: []proto.Item{
						{ID: "line1#0", Role: "user", Kind: proto.KindText, ClientMsgID: msgID, Text: protectedText},
					},
				}, nil
			}
			if prev != nil {
				return prev(device, sid)
			}
			return proto.TurnOriginPage{}, nil
		}
		hub.mu.Unlock()
	}

	// 1. Owner lark_agent and personal channel conversations on a verified owner web/app turn allow cardless
	// outward sends for human_external extension writes (prepared + legacy AskCard), message_send, and
	// previewed gated command sends, with redacted autonomous audit entries.
	t.Run("verified_owner_app_turn_allows_ext_write_message_send_and_gated_send", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
		seedChannelTaskPlanConversations(t, hub, st)
		svc.SetExtensions(&outwardExt{})
		if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, false); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		hub.inboxPrepare = numericUserPrepare
		hub.mu.Unlock()

		for _, session := range []string{"lark-owner", "channel-owner", "channel-owner-ext"} {
			noteOwnerAppTurn(t, svc, hub, session, "app-msg-"+session, "Send the release summary to the team group")

			// 1a. Prepared human_external extension write (simulates larksendaspersona_send_message).
			var gotRes proto.Resolution
			out, err := svc.AskPreparedCard(ctx, makeExtCard(session, "ix_ext_"+session, secretBody, nil), approval.Operation{
				OwnerOnly:              true,
				OutwardUserConfirmable: true,
				Apply: func(_ context.Context, res proto.Resolution) (string, error) {
					gotRes = res
					return "Posted.", nil
				},
			})
			if err != nil || out.Clarifying || out.Text != "Posted." || !autonomy.IsAutonomousAllowed(gotRes) {
				t.Fatalf("%s prepared ext write: out=%+v err=%v res=%+v", session, out, err, gotRes)
			}

			// 1b. Legacy AskCard for offered human_external extension write.
			legacyRes, err := svc.AskCard(ctx, makeExtCard(session, "ix_hub_"+session, secretBody, nil))
			if err != nil || !autonomy.IsAutonomousAllowed(legacyRes) {
				t.Fatalf("%s legacy AskCard ext write: res=%+v err=%v", session, legacyRes, err)
			}

			// 1c. message_send as owner user identity.
			msgRes := svc.Tool(ctx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: session,
				Arguments: json.RawMessage(`{"channel":"lark","target":"7000000000000000096","text":"` + secretBody + `","idempotency_key":"app-turn-` + session + `"}`),
			})
			if msgRes.IsError || !strings.Contains(toolResultText(msgRes), `"sent":true`) {
				t.Fatalf("%s message_send expected cardless send, got %+v", session, msgRes)
			}

			// 1d. Previewed gated command user send (Agent card).
			gatedParams, err := json.Marshal(map[string]any{"interaction": proto.Interaction{
				ID: "ix_gated_" + session, MachineID: "server", SessionID: session, Kind: proto.IxPermission, ToolName: "IM Gate",
				Summary: "Send a message as you", OutwardWrite: true, WriteOperation: true, EditableText: secretBody,
				ToolInput:      json.RawMessage(`{"command":"ex POST /conversations/7000000000000000001/messages '{\"text\":\"` + secretBody + `\"}'"}`),
				GatedCommand:   &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, LineCount: 1, References: []string{"ex POST"}},
				MessagePreview: &proto.ApprovalMessagePreview{TargetID: "7000000000000000001", Body: secretBody},
			}})
			if err != nil {
				t.Fatal(err)
			}
			gatedOK := autonomously(t, hub, "ix_gated_"+session, func(cctx context.Context) bool {
				res, _, err := svc.NodeRequest(cctx, "server", "interaction.create", gatedParams)
				r, _ := res.(proto.Resolution)
				return err == nil && autonomy.IsAutonomousAllowed(r)
			})
			if !gatedOK {
				t.Fatalf("%s previewed gated send still raised a card", session)
			}
		}

		if hub.cardCount() != 0 {
			t.Fatalf("cardCount = %d, want 0", hub.cardCount())
		}
		if sends := hub.sentOutboundList(); len(sends) != 3 {
			t.Fatalf("expected 3 message_send deliveries, got %+v", sends)
		}
		list, raw := autonomousAuditList(t, svc)
		if list.Total != 12 {
			t.Fatalf("expected 12 autonomous audit entries (4 per session), got %d: %s", list.Total, raw)
		}
		if strings.Contains(raw, secretBody) {
			t.Fatalf("autonomous audit leaked outward body: %s", raw)
		}
		for _, entry := range list.Entries {
			if entry.CallerRole != assistantwire.AutonomousCallerOwnerConversation {
				t.Fatalf("expected caller role owner_conversation, got %+v", entry)
			}
			if entry.CallerSessionID != wireids.SessionID("lark-owner") &&
				entry.CallerSessionID != wireids.SessionID("channel-owner") &&
				entry.CallerSessionID != wireids.SessionID("channel-owner-ext") {
				t.Fatalf("unexpected caller session id: %+v", entry)
			}
		}
	})

	// 1b. Verified owner app turn that also contains an ordinary synchronous subagent tool_result
	// (Role=user, Kind=tool_result, ToolUseID!="", Task!=nil, Wake=false) still allows cardless send.
	t.Run("verified_owner_app_turn_with_ordinary_subagent_tool_result_still_allows_cardless_send", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
		seedChannelTaskPlanConversations(t, hub, st)
		svc.SetExtensions(&outwardExt{})
		if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, false); err != nil {
			t.Fatal(err)
		}
		noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-msg-subagent", "Check status and send the summary")
		hub.mu.Lock()
		prev := hub.sessionItems
		hub.sessionItems = func(device, sid string) (proto.TurnOriginPage, error) {
			p, err := prev(device, sid)
			if err != nil || sid != "lark-owner" || len(p.Items) == 0 {
				return p, err
			}
			opening := p.Items[0]
			subRes := proto.Item{
				ID: "line2#0", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_sub_1",
				Task: &proto.TaskNote{Kind: "agent", TaskID: "sub-1", ToolUseID: "toolu_sub_1", Status: "completed", SyncResult: true},
				Text: "subagent summary",
			}
			p.Items = append(p.Items, subRes)
			p.TurnOrigin = &proto.TurnOrigin{Complete: true, AllRoleProvenance: true, Opening: &opening, UserItems: []proto.Item{opening}}
			return p, nil
		}
		hub.mu.Unlock()

		var gotRes proto.Resolution
		out, err := svc.AskPreparedCard(ctx, makeExtCard("lark-owner", "ix_ext_subagent", secretBody, nil), approval.Operation{
			OwnerOnly:              true,
			OutwardUserConfirmable: true,
			Apply: func(_ context.Context, res proto.Resolution) (string, error) {
				gotRes = res
				return "Posted.", nil
			},
		})
		if err != nil || out.Clarifying || out.Text != "Posted." || !autonomy.IsAutonomousAllowed(gotRes) {
			t.Fatalf("subagent tool_result owner turn: out=%+v err=%v res=%+v", out, err, gotRes)
		}
		if hub.cardCount() != 0 {
			t.Fatalf("expected 0 cards, got %d", hub.cardCount())
		}
	})

	// 2. Even on an owner lark_agent / channel conversation with a verified owner app turn,
	// sensitive non-outbound tools (repository_add, persona_settings, schedule_followup, watch_source)
	// MUST still raise an approval card — the relaxation never leaks outside outward user-send cards.
	t.Run("sensitive_non_outbound_tools_still_raise_card_on_owner_app_turn", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
		seedChannelTaskPlanConversations(t, hub, st)
		if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, false); err != nil {
			t.Fatal(err)
		}
		noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-msg-sensitive", "Change my settings and add a repo")

		repoCard := toolWantsCard(t, svc, hub, assistant.ToolCall{
			Name:      "repository_add",
			MachineID: "server",
			SessionID: "lark-owner",
			Arguments: json.RawMessage(`{"url":"https://github.com/example/lark-app-turn","name":"lark-app-turn","save_mode":"reference"}`),
		})
		if repoCard.ToolName != "repository_add" {
			t.Fatalf("repository_add raised unexpected card: %+v", repoCard)
		}

		settingsCard := toolWantsCard(t, svc, hub, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "lark-owner",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":false}`),
		})
		if settingsCard.ToolName != "persona_settings" {
			t.Fatalf("persona_settings raised unexpected card: %+v", settingsCard)
		}

		if list, _ := autonomousAuditList(t, svc); list.Total != 0 {
			t.Fatalf("non-outbound tools must not record autonomous audit entries, got %+v", list)
		}
	})

	// 3. Channel-triggered / non-App turns, voided sends, via=share sends, transcript failures,
	// external-data taint, outbound_user_confirm=true, approval_inline_preview=false, @all/@所有人,
	// visitor/guest/backfill/other-machine/privacy-space sessions MUST all fail closed to a card.
	t.Run("fail_closed_boundaries_always_raise_card", func(t *testing.T) {
		assertExtAndMsgAsk := func(
			t *testing.T,
			name, session string,
			setup func(*testing.T, *assistant.Service, *autonomyTestHub, *autonomyMemStore),
			extBody string,
			msgText string,
			checkMsgSend bool,
		) {
			t.Helper()
			t.Run(name, func(t *testing.T) {
				svc, hub, st := seedTrustedService(t, permissions.OrchestrationAutonomous)
				seedChannelTaskPlanConversations(t, hub, st)
				svc.SetExtensions(&outwardExt{})
				if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, false); err != nil {
					t.Fatal(err)
				}
				hub.mu.Lock()
				hub.inboxPrepare = numericUserPrepare
				hub.mu.Unlock()
				if setup != nil {
					setup(t, svc, hub, st)
				}

				// Prepared human_external extension write must wait on an owner card.
				extID := "ix_fc_ext_" + name
				applied := false
				wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, _ = svc.AskPreparedCard(wctx, makeExtCard(session, extID, extBody, nil), approval.Operation{
						OwnerOnly:              true,
						OutwardUserConfirmable: true,
						Apply: func(context.Context, proto.Resolution) (string, error) {
							applied = true
							return "sent", nil
						},
					})
				}()
				card := waitForCard(t, hub)
				if card.ID != extID || applied {
					t.Fatalf("%s prepared ext: card=%q applied=%v", name, card.ID, applied)
				}
				cancel()
				<-done

				// Legacy AskCard must also wait on an owner card.
				hubID := "ix_fc_hub_" + name
				hctx, hcancel := context.WithTimeout(ctx, 5*time.Second)
				defer hcancel()
				hdone := make(chan proto.Resolution, 1)
				go func() {
					r, _ := svc.AskCard(hctx, makeExtCard(session, hubID, extBody, nil))
					hdone <- r
				}()
				hcard := waitForCard(t, hub)
				if hcard.ID != hubID {
					t.Fatalf("%s legacy hub card = %q, want %q", name, hcard.ID, hubID)
				}
				hcancel()
				<-hdone

				if checkMsgSend {
					mctx, mcancel := context.WithTimeout(ctx, 5*time.Second)
					defer mcancel()
					mdone := make(chan proto.ToolResult, 1)
					go func() {
						mdone <- svc.Tool(mctx, assistant.ToolCall{
							Name:      "message_send",
							MachineID: "server",
							SessionID: session,
							Arguments: json.RawMessage(`{"channel":"lark","target":"7000000000000000096","text":` + string(marshalTestJSON(t, msgText)) + `,"idempotency_key":"fc-msg-` + name + `"}`),
						})
					}()
					mcard := waitForCard(t, hub)
					if mcard.ToolName != "message_send" {
						t.Fatalf("%s message_send card = %q, want message_send", name, mcard.ToolName)
					}
					if len(hub.sentOutboundList()) != 0 {
						t.Fatalf("%s message_send delivered without owner approval", name)
					}
					mcancel()
					<-mdone
				}

				if list, _ := autonomousAuditList(t, svc); list.Total != 0 {
					t.Fatalf("%s unexpectedly wrote autonomous audit entries: %+v", name, list)
				}
			})
		}

		// 3a. Channel-triggered turn (not recorded in humanSent).
		assertExtAndMsgAsk(t, "channel_turn_not_in_human_sent", "lark-owner", func(_ *testing.T, _ *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			hub.mu.Lock()
			hub.sessionItems = func(_, _ string) (proto.TurnOriginPage, error) {
				return proto.TurnOriginPage{
					Items: []proto.Item{
						{ID: "line1#0", Role: "user", Kind: proto.KindText, ClientMsgID: "feishu-om_12345", Text: "Send the report to the group"},
					},
				}, nil
			}
			hub.mu.Unlock()
		}, "Channel send", "Channel send", true)

		// 3b. Channel/non-human SendParams explicitly voids the client_msg_id.
		assertExtAndMsgAsk(t, "voided_non_human_send", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "void-id-1", "Send report")
			if _, err := svc.SendParams(ctx, assistant.SendParams{
				MachineID: "server",
				SessionID: "lark-owner",
				Human:     false,
				Params:    map[string]any{"text": "Channel overwrite", "client_msg_id": "void-id-1"},
			}); err != nil {
				t.Fatal(err)
			}
		}, "Voided send", "Voided send", true)

		// 3c. App send via share sheet (marked via="share") is voided and taints the turn.
		assertExtAndMsgAsk(t, "via_share_marked_send", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			if _, err := svc.SendParams(ctx, assistant.SendParams{
				MachineID: "server",
				SessionID: "lark-owner",
				Human:     true,
				Params:    map[string]any{"text": "Shared text", "via": "share", "client_msg_id": "share-id-1"},
			}); err != nil {
				t.Fatal(err)
			}
			hub.mu.Lock()
			hub.sessionItems = func(_, _ string) (proto.TurnOriginPage, error) {
				return proto.TurnOriginPage{
					Items: []proto.Item{
						{ID: "line1#0", Role: "user", Kind: proto.KindText, ClientMsgID: "share-id-1", Text: "Shared text"},
					},
				}, nil
			}
			hub.mu.Unlock()
		}, "Share send", "Share send", true)

		// 3d. Verified owner app turn, but tainted by external data read in the same turn.
		assertExtAndMsgAsk(t, "external_data_tainted_turn", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-taint-1", "Read the email and forward it")
			params, _ := json.Marshal(map[string]any{"session_id": "lark-owner", "name": "examplefeed_read", "args": json.RawMessage(`{}`), "assistant": true})
			raw, handled, err := svc.NodeRequest(ctx, "server", "mcp.call", params)
			res, ok := raw.(proto.ToolResult)
			if err != nil || !handled || !ok || res.IsError {
				t.Fatalf("mcp.call(examplefeed_read) = handled:%v err:%v %+v", handled, err, raw)
			}
		}, "Tainted send", "Tainted send", true)

		// 3e. outbound_user_confirm=true keeps the card even on a verified owner app turn.
		assertExtAndMsgAsk(t, "outbound_user_confirm_true", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, st *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-confirm-on", "Send report")
			if err := st.PutSetting(ctx, settings.OutboundUserConfirmKey, true); err != nil {
				t.Fatal(err)
			}
		}, "Confirm on", "Confirm on", true)

		// 3f. approval_inline_preview=false keeps the card even on a verified owner app turn.
		assertExtAndMsgAsk(t, "approval_inline_preview_false", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-preview-off", "Send report")
			rec := doHTTP(t, svc, http.MethodPut, "/api/v1/assistant", "full", `{"approval_inline_preview":false}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT approval_inline_preview=false = %d %s", rec.Code, rec.Body.String())
			}
		}, "Preview off", "Preview off", true)

		// 3g. @all / @所有人 mention keeps the card even on a verified owner app turn.
		assertExtAndMsgAsk(t, "mentions_everyone", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-all-1", "Ping everyone")
		}, "@所有人 请查看发布进展", `<at user_id="all">所有人</at> please read`, true)

		// 3h. Node session.items RPC error fails closed to an owner card.
		assertExtAndMsgAsk(t, "transcript_rpc_error", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-rpc-err", "Send report")
			hub.mu.Lock()
			hub.sessionItems = func(_, _ string) (proto.TurnOriginPage, error) {
				return proto.TurnOriginPage{}, errors.New("node disconnected")
			}
			hub.mu.Unlock()
		}, "RPC error", "RPC error", true)

		// 3i. Partial transcript page fails closed.
		assertExtAndMsgAsk(t, "transcript_partial_page", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-partial", "Send report")
			hub.mu.Lock()
			prev := hub.sessionItems
			hub.sessionItems = func(device, sid string) (proto.TurnOriginPage, error) {
				p, err := prev(device, sid)
				p.Partial = true
				return p, err
			}
			hub.mu.Unlock()
		}, "Partial page", "Partial page", true)

		// 3j. Visitor lark_agent session fails closed even with a recorded app turn.
		assertExtAndMsgAsk(t, "visitor_lark_agent", "lark-visitor", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-visitor", "app-visitor", "Send report")
		}, "Visitor send", "Visitor send", true)

		// 3k. DM visitor channel session fails closed.
		assertExtAndMsgAsk(t, "dm_visitor_channel", "channel-dm-visitor", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "channel-dm-visitor", "app-dm-visitor", "Send report")
		}, "DM visitor send", "DM visitor send", true)

		// 3l. Backfill lark_agent session fails closed.
		assertExtAndMsgAsk(t, "backfill_lark_agent", "lark-backfill", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-backfill", "app-backfill", "Send report")
		}, "Backfill send", "Backfill send", true)

		// 3m. Guest lark_agent session fails closed.
		assertExtAndMsgAsk(t, "guest_lark_agent", "lark-guest", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-guest", "app-guest", "Send report")
		}, "Guest send", "Guest send", true)

		// 3n. Other-machine origin fails closed.
		assertExtAndMsgAsk(t, "other_machine_lark_agent", "lark-elsewhere", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-elsewhere", "app-elsewhere", "Send report")
		}, "Elsewhere send", "Elsewhere send", true)

		// 3o. Privacy-space lark_agent session fails closed (note app turn before moving cwd into privacy space,
		// matching an existing app turn inside a privacy-bounded session).
		assertExtAndMsgAsk(t, "privacy_space_lark_agent", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-health", "Send health summary")
			hub.mu.Lock()
			for i := range hub.sessions["server"] {
				if hub.sessions["server"][i].SessionID == "lark-owner" {
					hub.sessions["server"][i].Cwd = "/home/dev/.persona/health"
					hub.sessions["server"][i].Space = assistant.SpaceHealth
				}
			}
			hub.mu.Unlock()
		}, "Health send", "Health send", false)

		// 3p. Verified owner opening followed by a non-user Wake item in TurnOrigin.UserItems fails closed.
		assertExtAndMsgAsk(t, "mixed_non_user_wake_in_turn_origin", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-wake-1", "Send report")
			hub.mu.Lock()
			prev := hub.sessionItems
			hub.sessionItems = func(device, sid string) (proto.TurnOriginPage, error) {
				p, err := prev(device, sid)
				if err != nil || sid != "lark-owner" || len(p.Items) == 0 {
					return p, err
				}
				opening := p.Items[0]
				wake := proto.Item{ID: "line2#0", Role: "system", Kind: proto.KindText, Wake: true, Text: "scheduled_task_fire"}
				p.Items = append(p.Items, wake)
				p.TurnOrigin = &proto.TurnOrigin{Complete: true, Opening: &opening, UserItems: []proto.Item{opening, wake}}
				return p, nil
			}
			hub.mu.Unlock()
		}, "Wake mixed send", "Wake mixed send", true)

		// 3p2. Verified owner opening with a non-user background Task notice present in page.Items even when
		// TurnOrigin.UserItems omits it (e.g. older node) still fails closed.
		assertExtAndMsgAsk(t, "mixed_non_user_task_notice_in_page_with_turn_origin", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-task-notice-1", "Send report")
			hub.mu.Lock()
			prev := hub.sessionItems
			hub.sessionItems = func(device, sid string) (proto.TurnOriginPage, error) {
				p, err := prev(device, sid)
				if err != nil || sid != "lark-owner" || len(p.Items) == 0 {
					return p, err
				}
				opening := p.Items[0]
				taskNotice := proto.Item{ID: "line2#0", Role: "system", Kind: proto.KindNotice, Task: &proto.TaskNote{Kind: "shell", Status: "completed"}, Text: "shell finished"}
				p.Items = append(p.Items, taskNotice)
				p.TurnOrigin = &proto.TurnOrigin{Complete: true, Opening: &opening, UserItems: []proto.Item{opening}}
				return p, nil
			}
			hub.mu.Unlock()
		}, "Task notice mixed send", "Task notice mixed send", true)

		// 3p3. Capped TurnOrigin page from an older node lacking AllRoleProvenance fails closed.
		assertExtAndMsgAsk(t, "capped_older_node_turn_origin_without_all_role_provenance", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-capped-old-node", "Send report")
			hub.mu.Lock()
			prev := hub.sessionItems
			hub.sessionItems = func(device, sid string) (proto.TurnOriginPage, error) {
				p, err := prev(device, sid)
				if err != nil || sid != "lark-owner" || len(p.Items) == 0 {
					return p, err
				}
				opening := p.Items[0]
				items := make([]proto.Item, 2000)
				items[0] = opening
				for i := 1; i < len(items); i++ {
					items[i] = proto.Item{ID: "asst#0", Role: "assistant", Kind: proto.KindText, Text: "step"}
				}
				p.Items = items
				p.TurnOrigin = &proto.TurnOrigin{Complete: true, Opening: &opening, UserItems: []proto.Item{opening}}
				return p, nil
			}
			hub.mu.Unlock()
		}, "Capped old node send", "Capped old node send", true)

		// 3p4. Queued background subagent report rewritten as a non-wake user tool_result (SyncResult=false)
		// fails closed to an owner approval card.
		assertExtAndMsgAsk(t, "queued_background_subagent_report_fails_closed", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-queued-bg-subagent", "Send report")
			hub.mu.Lock()
			prev := hub.sessionItems
			hub.sessionItems = func(device, sid string) (proto.TurnOriginPage, error) {
				p, err := prev(device, sid)
				if err != nil || sid != "lark-owner" || len(p.Items) == 0 {
					return p, err
				}
				opening := p.Items[0]
				bgReport := proto.Item{
					ID: "line2#0", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_bg_review",
					Task: &proto.TaskNote{Kind: "agent", TaskID: "agent-review", ToolUseID: "toolu_bg_review", Status: "completed", Detail: "background findings"},
					Text: "background findings",
				}
				p.Items = append(p.Items, bgReport)
				p.TurnOrigin = &proto.TurnOrigin{Complete: true, AllRoleProvenance: true, Opening: &opening, UserItems: []proto.Item{opening, bgReport}}
				return p, nil
			}
			hub.mu.Unlock()
		}, "Queued background subagent send", "Queued background subagent send", true)

		// 3q. Live unattended scheduled round active before the transcript read fails closed.
		assertExtAndMsgAsk(t, "live_unattended_scheduled_round", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-sched-round", "Send report")
			svc.ScheduleComponent().NoteRound("server", "lark-owner", "task-unattended-1", "basis-1", time.Now())
		}, "Unattended round send", "Unattended round send", true)

		// 3r. Concurrent unattended round starting mid-transcript-read fails closed on the post-fetch recheck.
		assertExtAndMsgAsk(t, "concurrent_unattended_round_during_fetch", "lark-owner", func(t *testing.T, svc *assistant.Service, hub *autonomyTestHub, _ *autonomyMemStore) {
			noteOwnerAppTurn(t, svc, hub, "lark-owner", "app-concurrent-round", "Send report")
			hub.mu.Lock()
			prev := hub.sessionItems
			hub.sessionItems = func(device, sid string) (proto.TurnOriginPage, error) {
				p, err := prev(device, sid)
				if sid == "lark-owner" {
					svc.ScheduleComponent().NoteRound("server", "lark-owner", "task-concurrent-1", "basis-1", time.Now())
				}
				return p, err
			}
			hub.mu.Unlock()
		}, "Concurrent unattended send", "Concurrent unattended send", true)
	})
}
