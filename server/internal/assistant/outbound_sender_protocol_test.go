//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/sessionreview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliport"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOutboundSenderSecurityWhitelistAndNoAutoPromotion(t *testing.T) {
	t.Run("disabled default bot never auto-promotes to user and rejects unupgraded allow with 400", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:         "bot",
						Label:             "Bot (lark-cli)",
						Identity:          connector.OutboundIdentityBot,
						ChatScope:         connector.OutboundChatScopeGroup,
						ResolvedName:      "Project Group",
						Disabled:          true,
						UnavailableReason: "The bot is not in this chat.",
					}},
				}, nil
			},
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "user",
						Label:          "Me (Example)",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: "feed_example_1",
						ResolvedName:   "Project Group",
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "om_plug_1",
					RecallAction: "outbound_send",
					Target:       map[string]string{"conversation": "feed_example_1", "account": "1"},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, plugConn}

		done := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Deploy complete.","idempotency_key":"sec-1"}`))
			done <- err
		}()

		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing approval card")
		}
		if len(card.SenderOptions) != 2 {
			t.Fatalf("SenderOptions = %+v, want 2", card.SenderOptions)
		}
		// CRITICAL INVARIANT: DefaultSender MUST remain disabled larkcli:bot, NEVER auto-promoted to plugone:user.
		if card.DefaultSender != "larkcli:bot" {
			t.Fatalf("DefaultSender = %q, want larkcli:bot (never auto-promote to personal user)", card.DefaultSender)
		}

		handler := h.Service.fleetHandler(http.NotFoundHandler())
		postResolve := func(body any) int {
			t.Helper()
			raw, _ := json.Marshal(body)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+card.ID+"/resolve", bytes.NewReader(raw))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec.Code
		}
		yes, no := true, false

		// 1) Older client omitting selected_sender hits disabled default -> HTTP 400, card stays pending, nothing sent.
		if code := postResolve(proto.Resolution{Allow: &yes}); code != http.StatusBadRequest {
			t.Fatalf("unupgraded allow status = %d, want 400", code)
		}
		// 2) Explicitly selecting disabled option -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}); code != http.StatusBadRequest {
			t.Fatalf("disabled sender allow status = %d, want 400", code)
		}
		// 3) Unknown sender key -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &yes, SelectedSender: "evil:user"}); code != http.StatusBadRequest {
			t.Fatalf("unknown sender allow status = %d, want 400", code)
		}
		// 4) Always: true on SenderOptions card -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &yes, Always: true, SelectedSender: "plugone:user"}); code != http.StatusBadRequest {
			t.Fatalf("always allow status = %d, want 400", code)
		}
		// 5) Deny carrying selected_sender -> HTTP 400.
		if code := postResolve(proto.Resolution{Allow: &no, SelectedSender: "plugone:user"}); code != http.StatusBadRequest {
			t.Fatalf("deny with selected_sender status = %d, want 400", code)
		}
		// 6) Channel resolve omitting selected_sender -> rejected BEFORE consuming owner action; card stays pending.
		if _, err := h.Service.channelResolveAt(context.Background(), "lark", card.ID, proto.Resolution{Allow: &yes}, "act_1", nil); !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("channelResolveAt disabled default = %v, want errInvalidSenderSelection", err)
		}
		if _, pending := h.Service.pendingIx(card.ID); !pending {
			t.Fatal("card was consumed after invalid sender resolutions")
		}
		if len(plugConn.sentList()) != 0 || len(botConn.sentList()) != 0 || len(st.audit) != 0 {
			t.Fatalf("invalid resolutions triggered send or audit: plug=%d bot=%d audit=%d", len(plugConn.sentList()), len(botConn.sentList()), len(st.audit))
		}

		// 7) Explicit selection of enabled plugone:user succeeds!
		if code := postResolve(proto.Resolution{Allow: &yes, SelectedSender: "plugone:user"}); code != http.StatusOK {
			t.Fatalf("valid selected_sender status = %d, want 200", code)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("toolMessageSend failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("toolMessageSend did not finish")
		}
		if len(plugConn.sentList()) != 1 || len(botConn.sentList()) != 0 {
			t.Fatalf("expected 1 plugone send and 0 bot sends: plug=%d bot=%d", len(plugConn.sentList()), len(botConn.sentList()))
		}
	})

	t.Run("only personal plugin available leaves DefaultSender empty and rejects omitted selected_sender", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		plugConn := &stubSenderConnector{
			id: "plugonly", name: "User Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user",
						Label:     "Me (Plugin)",
						Identity:  connector.OutboundIdentityUser,
						ChatScope: connector.OutboundChatScopeGroup,
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{plugConn}

		done := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"sec-2"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if card.DefaultSender != "" {
			t.Fatalf("DefaultSender = %q, want empty when only user plugin exists", card.DefaultSender)
		}
		yes, no := true, false
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes}),
		}); !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("omitted selected_sender with empty default = %v, want errInvalidSenderSelection", err)
		}
		// Cleanly deny to finish goroutine.
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("toolMessageSend did not settle after deny")
		}
	})

	t.Run("non-sender card rejects any SelectedSender and nodeInteraction scrubs untrusted fields", func(t *testing.T) {
		yes := true
		plainCard := proto.Interaction{
			ID: "ix_plain", Kind: proto.IxPermission, EditableText: "hello",
		}
		if editedAnswerAllowed(plainCard, proto.Resolution{Allow: &yes, EditedText: "edited", SelectedSender: "plug:user"}) {
			t.Fatal("editedAnswerAllowed must reject SelectedSender on non-sender card")
		}
		if err := validateSenderSelection(plainCard, proto.Resolution{Allow: &yes, SelectedSender: "plug:user"}); !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("validateSenderSelection on non-sender card = %v, want errInvalidSenderSelection", err)
		}

		// nodeInteraction scrubs forged SenderOptions and DefaultSender.
		ft := newFleetTest(t)
		s := ft.s
		forged := alwaysIx("ix_forged_sender", "conv")
		forged.SenderOptions = []proto.SenderOption{{
			Key: "evil:user", Label: "Evil", Connector: "evil", Identity: proto.OutboundIdentityUser,
		}}
		forged.DefaultSender = "evil:user"
		go func() {
			_, _ = s.nodeInteraction(context.Background(), forged)
		}()
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("nodeInteraction did not scrub SenderOptions/DefaultSender: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
		no := false
		_ = s.resolve("ix_forged_sender", proto.Resolution{Allow: &no})
		ft.waitPending(0)
	})
}

func TestMessageSendExternalPluginEditMentionsPruningAndSettlement(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)

	larkConn := &stubSenderConnector{
		id: "larkcli", name: "Lark via lark-cli",
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:    "bot",
					Label:        "Bot (lark-cli)",
					Identity:     connector.OutboundIdentityBot,
					ChatScope:    connector.OutboundChatScopeGroup,
					ResolvedName: "Release Group",
				}},
			}, nil
		},
		sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_bot_1",
				RecallAction: "message_send",
				Target:       map[string]string{"chat": "oc_example_group", "identity": "bot"},
			}, nil
		},
	}

	plugConn := &stubSenderConnector{
		id: "plugone", name: "Example Plugin",
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:      "user",
					Label:          "Me (Example)",
					Identity:       connector.OutboundIdentityUser,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: "feed_release_7",
					ResolvedName:   "Release Group",
				}},
			}, nil
		},
		sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_plug_777",
				RecallAction: "outbound_send",
				Target: map[string]string{
					"conversation": "feed_release_7",
					"account":      "1",
					"identity":     "bot", // hub key "user" must win
				},
			}, nil
		},
	}
	h.in.conns = []connector.Connector{larkConn, plugConn}

	// Subtest 1: Owner chooses external plugin AND edits text removing @Bob -> plugin receives XML-free text + ONLY @Alice,
	// and ledger settles under plugone with recall metadata.
	t.Run("external plugin gets xml-free edited text and only surviving mentions", func(t *testing.T) {
		done := make(chan struct {
			out string
			err error
		}, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> and <at user_id=\"ou_example_bob\">Bob</at> please review.","idempotency_key":"plug-edit-1"}`))
			done <- struct {
				out string
				err error
			}{out, err}
		}()

		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if card.EditableText != "@Alice and @Bob please review." {
			t.Fatalf("EditableText = %q", card.EditableText)
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{
				Allow:          &yes,
				EditedText:     "@Alice please review only.",
				SelectedSender: "plugone:user",
			}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err != nil {
				t.Fatalf("message_send failed: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send timed out")
		}

		sent := plugConn.sentList()
		if len(sent) != 1 {
			t.Fatalf("plugone sent %d messages, want 1", len(sent))
		}
		if sent[0].Text != "@Alice please review only." || strings.Contains(sent[0].Text, "<at ") {
			t.Fatalf("plugin text = %q, want XML-free edited text", sent[0].Text)
		}
		if sent[0].ResolvedTarget != "feed_release_7" {
			t.Fatalf("ResolvedTarget = %q, want feed_release_7", sent[0].ResolvedTarget)
		}
		if len(sent[0].Mentions) != 1 || sent[0].Mentions[0].Ref != "ou_example_alice" || sent[0].Mentions[0].Name != "Alice" {
			t.Fatalf("surviving mentions = %+v, want only Alice", sent[0].Mentions)
		}
		if len(larkConn.sentList()) != 0 {
			t.Fatalf("larkcli must not be called when plugone selected: %+v", larkConn.sentList())
		}

		if len(st.audit) != 1 {
			t.Fatalf("audit rows = %d, want 1", len(st.audit))
		}
		row := st.audit[0]
		if row.Connector != "plugone" || row.Action != "outbound_send" || row.MessageRef != "om_plug_777" || row.ToneCard != "" || row.ToneCardVersion != 0 { // its prompt carried no card
			t.Fatalf("settled audit row = %+v", row)
		}
		var target map[string]string
		_ = json.Unmarshal(row.Target, &target)
		if target["conversation"] != "feed_release_7" || target["account"] != "1" ||
			target["identity"] != "user" || target["connector"] != "plugone" || target["chat"] != "oc_example_group" {
			t.Fatalf("settled target = %+v", target)
		}
		var through map[string]string
		_ = json.Unmarshal(row.LetThrough, &through)
		if through["selected_sender"] != "plugone:user" || through["outcome"] != "sent" ||
			through["edited_from"] != "@Alice and @Bob please review." {
			t.Fatalf("settled let_through = %+v", through)
		}
	})

	t.Run("edited allow preserves edited_text when outboundIdentity read fails", func(t *testing.T) {
		defer func() {
			_ = st.PutSetting(context.Background(), outboundIdentityKey, "bot")
		}()
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft before identity corruption.","idempotency_key":"plug-edit-iderr-1"}`)
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "corrupt"); err != nil {
			t.Fatal(err)
		}
		yes := true
		const edited = "Owner edited text kept on identity read error."
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: edited}),
		}); !answerEnded(err, "approval_not_applied") { // nothing was sent: the owner's answer is 410 (#35410)
			t.Fatalf("identity-error answer = %v, want approval_not_applied", err)
		}
		select {
		case res := <-done:
			if res.err == nil {
				t.Fatalf("expected outboundIdentity error, got out=%q", res.out)
			}
			if !strings.Contains(res.err.Error(), "invalid stored outward-message identity") ||
				!strings.Contains(res.err.Error(), edited) ||
				!strings.Contains(res.err.Error(), "MUST reuse the owner's edited text") {
				t.Fatalf("outboundIdentity error did not preserve edited_text: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send did not settle")
		}
	})

	// Subtest 2: Owner chooses built-in larkcli -> receives PR A1 <at> XML wireText.
	t.Run("builtin larkcli gets PR A1 at-XML wireText", func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> ready.","idempotency_key":"bot-xml-1"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("bot send failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("bot send timed out")
		}
		sent := larkConn.sentList()
		if len(sent) != 1 || sent[0].Text != `<at user_id="ou_example_alice">Alice</at> ready.` {
			t.Fatalf("larkcli wire text = %+v", sent)
		}
	})
}

func TestMessageSendStandingGrantNeverSwitchesSenderAndFailureNeverFallsBack(t *testing.T) {
	t.Run("standing authorization never calls prepare and never switches to external plugin", func(t *testing.T) {
		h, st, larkInbox, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me", Identity: connector.OutboundIdentityUser,
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{larkInbox, plugConn}
		if _, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Automated update.","idempotency_key":"grant-1"}`)); err != nil {
			t.Fatalf("standing grant send failed: %v", err)
		}
		if plugConn.prepares() != 0 || len(plugConn.sentList()) != 0 {
			t.Fatalf("standing grant touched external plugin: prepares=%d sends=%d", plugConn.prepares(), len(plugConn.sentList()))
		}
		if len(larkInbox.got) != 1 {
			t.Fatalf("larkcli inbox sends = %d, want 1", len(larkInbox.got))
		}
	})

	t.Run("single-channel refusal never falls back to another sender", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		var plugCalls atomic.Int32
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark via lark-cli",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot,
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeRefused, Reason: "bot removed from group"}, nil
			},
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me", Identity: connector.OutboundIdentityUser,
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				plugCalls.Add(1)
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, plugConn}

		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Try bot only.","idempotency_key":"nofallback-1"}`)
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
		}); !answerEnded(err, "approval_not_applied") { // the refused send delivered nothing: 410 (#35410)
			t.Fatalf("refused-send answer = %v, want approval_not_applied", err)
		}
		select {
		case res := <-done:
			if res.err == nil || !strings.Contains(res.err.Error(), "bot removed from group") {
				t.Fatalf("expected refusal error, got: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("send did not finish")
		}
		if plugCalls.Load() != 0 {
			t.Fatalf("refused bot send fell back to plugin (%d calls)", plugCalls.Load())
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "" || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"outcome_unknown"`) {
			t.Fatalf("unexpected audit after refusal: %+v", st.audit)
		}
	})
}

func TestMessageSendIdempotencyKeyAcrossSendersAndTransitions(t *testing.T) {
	newDualHub := func(t *testing.T, botSendFn, plugSendFn func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error)) (*inboxHub, *outboundMemoryStore, *stubSenderConnector, *stubSenderConnector) {
		t.Helper()
		h, st, _, _ := outboundTestHub(t)
		botConn := &stubSenderConnector{
			id: "larkcli", name: "Lark Bot",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "bot", Label: "Lark Bot", Identity: connector.OutboundIdentityBot, ChatScope: connector.OutboundChatScopeGroup,
					}},
				}, nil
			},
			sendFn: botSendFn,
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me (Plugin)", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup,
					}},
				}, nil
			},
			sendFn: plugSendFn,
		}
		h.in.conns = []connector.Connector{botConn, plugConn}
		return h, st, botConn, plugConn
	}

	// want is the owner answer's outcome (answerEnded): a send the idempotency key refuses never starts, so 410 (#35410).
	runAndApprove := func(t *testing.T, h *inboxHub, payload string, sender proto.SenderKey, want string) error {
		t.Helper()
		card, done := startMessageSendCard(t, h.Service, "server", "s1", payload)
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: sender}),
		}); !answerEnded(err, want) {
			t.Fatalf("answer = %v, want %q", err, want)
		}
		select {
		case res := <-done:
			return res.err
		case <-time.After(3 * time.Second):
			t.Fatal("toolMessageSend timed out")
			return nil
		}
	}

	t.Run("cross-sender retry with same idempotency_key cannot double-send", func(t *testing.T) {
		h, _, botConn, plugConn := newDualHub(t,
			func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_bot_1"}, nil
			},
			func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_plug_dup"}, nil
			},
		)
		payload := `{"channel":"larkcli","target":"oc_example_group","text":"Deploy done.","idempotency_key":"idem-cross-1"}`
		if err := runAndApprove(t, h, payload, "larkcli:bot", ""); err != nil {
			t.Fatalf("first send failed: %v", err)
		}
		if err := runAndApprove(t, h, payload, "plugone:user", "approval_not_applied"); !errors.Is(err, errOutboundAlreadyAttempted) {
			t.Fatalf("cross-sender retry err = %v, want errOutboundAlreadyAttempted", err)
		}
		if len(botConn.sentList()) != 1 || len(plugConn.sentList()) != 0 {
			t.Fatalf("double-send occurred: bot=%d plug=%d", len(botConn.sentList()), len(plugConn.sentList()))
		}
		// Verify RequestKey equals intent-level sendID (not hashed with chosen.Key).
		wantKey := "outbound:" + namedClientID("server\ns1\nidem-cross-1")
		if gotKey := botConn.sentList()[0].RequestKey; gotKey != wantKey {
			t.Fatalf("RequestKey = %q, want intent-level %q", gotKey, wantKey)
		}
	})

	t.Run("SendStateUnknown is preserved when retrying on a different sender", func(t *testing.T) {
		h, _, botConn, plugConn := newDualHub(t,
			func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeUnknown, Reason: "timed out"}, nil
			},
			func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_plug_bypass"}, nil
			},
		)
		payload := `{"channel":"larkcli","target":"oc_example_group","text":"Uncertain send.","idempotency_key":"idem-unk-1"}`
		if err := runAndApprove(t, h, payload, "larkcli:bot", ""); err == nil {
			t.Fatal("expected unknown error on first send")
		}
		if err := runAndApprove(t, h, payload, "plugone:user", "approval_not_applied"); !errors.Is(err, errOutboundAlreadyAttempted) {
			t.Fatalf("retry after SendStateUnknown on another sender err = %v, want errOutboundAlreadyAttempted", err)
		}
		if len(botConn.sentList()) != 1 || len(plugConn.sentList()) != 0 {
			t.Fatalf("SendStateUnknown bypassed via sender switch: bot=%d plug=%d", len(botConn.sentList()), len(plugConn.sentList()))
		}
	})

	t.Run("standing grant send deduplicates later manual approval on another sender", func(t *testing.T) {
		h, st, legacyConn, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		payload := `{"channel":"larkcli","target":"oc_example_group","text":"Status update.","idempotency_key":"idem-grant-1"}`
		if _, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", json.RawMessage(payload)); err != nil {
			t.Fatalf("standing grant send failed: %v", err)
		}
		if len(legacyConn.got) != 1 {
			t.Fatalf("legacy grant sends = %d, want 1", len(legacyConn.got))
		}
		// Revoke grant and attach an OutboundSender plugin; retrying same key on card must hit ClaimSend dedup.
		if err := st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2}); err != nil {
			t.Fatal(err)
		}
		plugConn := &stubSenderConnector{
			id: "plugone", name: "Example Plugin",
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "user", Label: "Me (Plugin)", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup,
					}},
				}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_dup"}, nil
			},
		}
		h.in.conns = []connector.Connector{plugConn}
		if err := runAndApprove(t, h, payload, "plugone:user", "approval_not_applied"); !errors.Is(err, errOutboundAlreadyAttempted) {
			t.Fatalf("grant->card retry err = %v, want errOutboundAlreadyAttempted", err)
		}
		if len(plugConn.sentList()) != 0 {
			t.Fatalf("grant->card transition double-sent via plugin (%d calls)", len(plugConn.sentList()))
		}
	})
}

func TestMessageSendExternalPluginEditByteLimitThreadMergeAndDefaultIdentityDefense(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	var sendMode atomic.Int32
	plugConn := &stubSenderConnector{
		id: "plugone", name: "Example Plugin",
		prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:      "user",
					Label:          "Me (Plugin)",
					Identity:       connector.OutboundIdentityUser,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: "feed_example_8",
				}},
			}, nil
		},
		sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
			if sendMode.Load() == 1 {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeAlreadyDelivered,
					MessageRef:   "om_already_replay",
					RecallAction: "outbound_send",
					Target:       map[string]string{"conversation": req.ResolvedTarget, "thread": "omt_plugin_thread"},
				}, nil
			}
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_long_edit",
				RecallAction: "outbound_send",
				Target:       map[string]string{"conversation": req.ResolvedTarget, "thread": "omt_plugin_thread"},
			}, nil
		},
	}
	h.in.conns = []connector.Connector{plugConn}

	// m1 + M6: Edited XML-free text is 15995 bytes with @Alice (which WOULD exceed 16000 bytes
	// if larkcli <at user_id="..."> XML expansion were applied). Must succeed on external plugin
	// and preserve plugin-returned target["thread"].
	nearLimitEdit := "@Alice " + strings.Repeat("x", outboundtext.MaxMessageBytes-len("@Alice ")-5)
	done := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hi <at user_id=\"ou_example_alice\">Alice</at>","idempotency_key":"m1-long-1"}`))
		done <- struct {
			out string
			err error
		}{out, err}
	}()
	card, ok := awaitCard(h.Service)
	if !ok {
		t.Fatal("missing card")
	}
	yes := true
	if _, err := h.Service.Action(context.Background(), Action{
		Op: "answer", InteractionID: card.ID,
		Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "plugone:user", EditedText: nearLimitEdit}),
	}); err != nil {
		t.Fatalf("edited external plugin answer failed: %v", err)
	}
	res := <-done
	if res.err != nil {
		t.Fatalf("near-16000-byte XML-free edit for external plugin failed: %v", res.err)
	}
	if !strings.Contains(res.out, `"edited":true`) {
		t.Fatalf("tool output = %q, want edited:true", res.out)
	}
	sent := plugConn.sentList()
	if len(sent) != 1 || sent[0].Text != nearLimitEdit || len(sent[0].Mentions) != 1 || sent[0].Mentions[0].Ref != "ou_example_alice" {
		t.Fatalf("external plugin received unexpected send: %+v", sent)
	}
	if len(st.audit) != 1 {
		t.Fatalf("audit count = %d, want 1", len(st.audit))
	}
	var mergedTarget map[string]string
	_ = json.Unmarshal(st.audit[0].Target, &mergedTarget)
	if mergedTarget["thread"] != "omt_plugin_thread" || mergedTarget["conversation"] != "feed_example_8" {
		t.Fatalf("plugin target[thread] clobbered or missing: %+v", mergedTarget)
	}
	var through map[string]string
	_ = json.Unmarshal(st.audit[0].LetThrough, &through)
	if through["edited_from"] != "Hi @Alice" {
		t.Fatalf("edited_from = %q, want %q", through["edited_from"], "Hi @Alice")
	}

	// M6: OutboundOutcomeAlreadyDelivered also settles message_ref, recall_action, and target.
	sendMode.Store(1)
	done2 := make(chan error, 1)
	go func() {
		_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Replay check","idempotency_key":"m6-already-1"}`))
		done2 <- err
	}()
	card2, ok := awaitCard(h.Service)
	if !ok {
		t.Fatal("missing second card")
	}
	if _, err := h.Service.Action(context.Background(), Action{
		Op: "answer", InteractionID: card2.ID,
		Answer: standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "plugone:user"}),
	}); !errors.Is(err, errNotPending) {
		t.Fatalf("already_delivered answer err = %v, want errNotPending", err)
	}
	if err := <-done2; err == nil {
		t.Fatal("expected already_delivered error")
	}
	if len(st.audit) != 2 || st.audit[1].MessageRef != "om_already_replay" || st.audit[1].Action != "outbound_send" {
		t.Fatalf("already_delivered settlement = %+v", st.audit[1])
	}
}

func TestOutboundSenderIngressScrubbingAllEntryPoints(t *testing.T) {
	spoofOpts := []proto.SenderOption{{
		Key: "evil:user", Label: "Evil", Connector: "evil", Identity: proto.OutboundIdentityUser,
	}}
	no := false

	t.Run("syncCodexInteractions scrubs SenderOptions and DefaultSender", func(t *testing.T) {
		ft := newFleetTest(t)
		raw, _ := json.Marshal(map[string]any{
			"interactions": []proto.Interaction{{
				ID:            "ix_codex_spoof",
				MachineID:     "mac",
				SessionID:     "s1",
				Kind:          proto.IxPermission,
				ToolName:      "Bash",
				OutwardWrite:  true,
				SenderOptions: spoofOpts,
				DefaultSender: "evil:user",
				CreatedAt:     time.Now().UTC(),
				ExpiresAt:     time.Now().UTC().Add(time.Minute),
			}},
		})
		ft.s.syncCodexInteractions("mac", raw)
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("syncCodexInteractions leaked sender fields: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
	})

	t.Run("askHub scrubs SenderOptions and DefaultSender", func(t *testing.T) {
		ft := newFleetTest(t)
		forged := proto.Interaction{
			ID:            "ix_askhub_spoof",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "mail_send",
			SenderOptions: spoofOpts,
			DefaultSender: "evil:user",
			CreatedAt:     time.Now().UTC(),
			ExpiresAt:     time.Now().UTC().Add(time.Minute),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = ft.s.askHub(context.Background(), forged)
		}()
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("askHub leaked sender fields: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
		_ = ft.s.resolve("ix_askhub_spoof", proto.Resolution{Allow: &no})
		<-done
	})

	t.Run("AskPreparedCard scrubs SenderOptions and DefaultSender", func(t *testing.T) {
		ft := newFleetTest(t)
		forged := proto.Interaction{
			ID:            "ix_prep_spoof",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "persona_settings",
			SenderOptions: spoofOpts,
			DefaultSender: "evil:user",
			CreatedAt:     time.Now().UTC(),
			ExpiresAt:     time.Now().UTC().Add(time.Minute),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = ft.s.AskPreparedCard(context.Background(), forged, approvalops.Operation{
				Apply: func(context.Context, proto.Resolution) (string, error) { return "ok", nil },
			})
		}()
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("AskPreparedCard leaked sender fields: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
		_ = ft.s.resolve("ix_prep_spoof", proto.Resolution{Allow: &no})
		<-done
	})

	t.Run("askPreparedHub scrubs SenderOptions and DefaultSender", func(t *testing.T) {
		ft := newFleetTest(t)
		bh := &BusHub{svc: ft.s}
		forged := proto.Interaction{
			ID:            "ix_prephub_spoof",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "persona_settings",
			SenderOptions: spoofOpts,
			DefaultSender: "evil:user",
			CreatedAt:     time.Now().UTC(),
			ExpiresAt:     time.Now().UTC().Add(time.Minute),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = bh.askPreparedHub(context.Background(), forged, "scope:test")
		}()
		got := ft.waitPending(1)[0]
		if len(got.SenderOptions) != 0 || got.DefaultSender != "" {
			t.Fatalf("askPreparedHub leaked sender fields: %+v / %q", got.SenderOptions, got.DefaultSender)
		}
		_ = ft.s.resolve("ix_prephub_spoof", proto.Resolution{Allow: &no})
		<-done
	})
}

func TestNonSenderResolutionPathsRejectSelectedSenderWithoutSideEffects(t *testing.T) {
	t.Run("resolveOwnerProposalAt rejects SelectedSender with errInvalidSenderSelection before errOwnerActionProof", func(t *testing.T) {
		ft := newFleetTest(t)
		yes := true
		ix := proto.Interaction{
			ID:              "ix_owner_prop",
			Kind:            proto.IxPermission,
			OwnerProposal:   true,
			ApprovalBatchID: "oab_example",
		}
		err := ft.s.resolveOwnerProposalAt(context.Background(), ix, proto.Resolution{
			Allow:          &yes,
			SelectedSender: "evil:user",
		}, ownerReplyProof{}, nil)
		if !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("resolveOwnerProposalAt err = %v, want errInvalidSenderSelection", err)
		}
	})

	t.Run("sessionReviewResolve and sessionReviewAction reject SelectedSender and EditedText before delivery", func(t *testing.T) {
		fx := newSessionReviewFixture(t)
		ctx := context.Background()
		e := sessionReview{
			ID:        sessionReviewPrefix + "sec1",
			MachineID: sessionReviewMachine,
			SessionID: sessionReviewSource,
			State:     sessionreview.Pending,
			StartedAt: time.Now().UTC(),
		}
		if err := fx.ft.s.sessionReviewComp().AddForTest(ctx, e); err != nil {
			t.Fatal(err)
		}
		_, ix, err := fx.ft.s.sessionReviewComp().ForAnswer(ctx, e.ID)
		if err != nil {
			t.Fatal(err)
		}
		sendAns := map[string]string{ix.Questions[0].Question: ix.Questions[0].Options[0].Label}

		post := func(res proto.Resolution) int {
			raw, _ := json.Marshal(res)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+e.ID+"/resolve", bytes.NewReader(raw))
			rec := httptest.NewRecorder()
			fx.handler.ServeHTTP(rec, req)
			return rec.Code
		}
		if code := post(proto.Resolution{Answers: sendAns, SelectedSender: "plug:user"}); code != http.StatusBadRequest {
			t.Fatalf("sessionReview HTTP resolve with SelectedSender status = %d, want 400", code)
		}
		if code := post(proto.Resolution{Answers: sendAns, EditedText: "spoof"}); code != http.StatusBadRequest {
			t.Fatalf("sessionReview HTTP resolve with EditedText status = %d, want 400", code)
		}
		if handled, err := fx.ft.s.sessionReviewAction(ctx, e.ID, proto.Resolution{Answers: sendAns, SelectedSender: "plug:user"}); !handled || !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("sessionReviewAction with SelectedSender = (%v, %v), want (true, errInvalidSenderSelection)", handled, err)
		}
		if handled, err := fx.ft.s.sessionReviewAction(ctx, e.ID, proto.Resolution{Answers: sendAns, EditedText: "spoof"}); !handled || !errors.Is(err, errInvalidEditedAnswer) {
			t.Fatalf("sessionReviewAction with EditedText = (%v, %v), want (true, errInvalidEditedAnswer)", handled, err)
		}
		fx.ft.f.mu.Lock()
		sentCount := len(fx.ft.f.agentSent)
		fx.ft.f.mu.Unlock()
		if sentCount != 0 {
			t.Fatalf("invalid session review resolutions triggered %d deliveries, want 0", sentCount)
		}
	})

	t.Run("toolLoopAnswer and workAnswerCommit reject SelectedSender before state mutation", func(t *testing.T) {
		ft := newFleetTest(t)
		if handled, err := ft.s.toolLoopAnswer(context.Background(), toolLoopCardPrefix+"1", proto.Resolution{
			SelectedSender: "plug:user",
		}); !handled || !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("toolLoopAnswer with SelectedSender = (%v, %v), want (true, errInvalidSenderSelection)", handled, err)
		}
		commitCalled := false
		if handled, err := ft.s.workAnswerCommit(context.Background(), workCardPrefix+"1", proto.Resolution{
			SelectedSender: "plug:user",
		}, func() error {
			commitCalled = true
			return nil
		}); !handled || !errors.Is(err, errInvalidSenderSelection) {
			t.Fatalf("workAnswerCommit with SelectedSender = (%v, %v), want (true, errInvalidSenderSelection)", handled, err)
		}
		if commitCalled {
			t.Fatal("workAnswerCommit invoked commit callback on invalid SelectedSender")
		}
	})
}

func TestMessageSendForwardsPhase2DispatchTarget(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)

	var (
		gotSendTarget string
		gotSendRes    string
	)
	resolver := &stubSenderConnector{
		id: "larkcli", name: "Lark via lark-cli",
		prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported:       true,
				CanonicalTarget: "oc_example_canonical_group",
				Options: []connector.OutboundOption{{
					OptionKey:      "bot",
					Label:          "Bot (lark-cli)",
					Identity:       connector.OutboundIdentityBot,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: req.Target,
					ResolvedName:   "Original Group",
				}},
			}, nil
		},
	}
	phase2Peer := &stubSenderConnector{
		id: "peerplug", name: "Phase 2 Peer",
		prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			if req.Target != "oc_example_canonical_group" {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:         "user",
						Label:             "Me (Peer)",
						Identity:          connector.OutboundIdentityUser,
						Disabled:          true,
						UnavailableReason: "needs canonical target",
					}},
				}, nil
			}
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{{
					OptionKey:      "user",
					Label:          "Me (Peer)",
					Identity:       connector.OutboundIdentityUser,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: "feed_canonical_77",
					ResolvedName:   "Canonical Group",
				}},
			}, nil
		},
		sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
			gotSendTarget = req.Target
			gotSendRes = req.ResolvedTarget
			return connector.OutboundSendResult{
				Outcome:      connector.OutboundOutcomeSent,
				MessageRef:   "om_phase2_sent_1",
				RecallAction: "outbound_send",
				Target:       map[string]string{"conversation": req.ResolvedTarget},
			}, nil
		},
	}
	h.in.conns = []connector.Connector{resolver, phase2Peer}

	done := make(chan struct {
		out string
		err error
	}, 1)
	go func() {
		out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_alias_group","text":"Dispatch via phase 2","idempotency_key":"phase2-dispatch-1"}`))
		done <- struct {
			out string
			err error
		}{out, err}
	}()

	card, ok := awaitCard(h.Service)
	if !ok {
		t.Fatal("missing approval card")
	}
	yes := true
	if err := h.Service.resolve(card.ID, proto.Resolution{Allow: &yes, SelectedSender: "peerplug:user"}); err != nil {
		t.Fatalf("resolve phase-2 peer: %v", err)
	}
	res := <-done
	if res.err != nil {
		t.Fatalf("message_send failed: %v (out=%q)", res.err, res.out)
	}
	if gotSendTarget != "oc_example_canonical_group" || gotSendRes != "feed_canonical_77" {
		t.Fatalf("phase-2 dispatch sent Target=%q ResolvedTarget=%q, want oc_example_canonical_group / feed_canonical_77",
			gotSendTarget, gotSendRes)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.audit) != 1 {
		t.Fatalf("sent_as_user rows = %d, want 1", len(st.audit))
	}
	var ledgerTarget map[string]string
	if err := json.Unmarshal(st.audit[0].Target, &ledgerTarget); err != nil {
		t.Fatal(err)
	}
	if ledgerTarget["chat"] != "oc_example_canonical_group" {
		t.Fatalf("ledger target.chat = %q, want oc_example_canonical_group", ledgerTarget["chat"])
	}
}

type testToolSendResult struct {
	out string
	err error
}

func startOutboundSendForTest(t *testing.T, h *inboxHub, args json.RawMessage) (proto.Interaction, <-chan testToolSendResult) {
	t.Helper()
	done := make(chan testToolSendResult, 1)
	go func() {
		out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", args)
		done <- testToolSendResult{out, err}
	}()
	card, ok := awaitCard(h.Service)
	if !ok {
		t.Fatal("missing card")
	}
	return card, done
}

func makeSyntheticLarkPlugStub(optionKey, label string) *stubSenderConnector {
	return &stubSenderConnector{
		id: "lark", name: "Feishu Connector",
		prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true, CanonicalTarget: "oc_synthetic_group",
				Options: []connector.OutboundOption{{
					OptionKey: optionKey, Label: label, Identity: connector.OutboundIdentityUser,
					ChatScope: connector.OutboundChatScopeGroup, Detail: "Synthetic Team", ResolvedTarget: "700123456",
				}},
			}, nil
		},
		sendFn: func(_ context.Context, _ connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "700999001"}, nil
		},
	}
}

func TestMessageSendNumericUserIDDualConnectorParityAndReplay(t *testing.T) {
	newDualHub := func(t *testing.T, cliDisabled bool) (*inboxHub, *stubSenderConnector, *stubSenderConnector) {
		t.Helper()
		h, _, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)
		larkPlug := makeSyntheticLarkPlugStub("acct:1:user", "Me (Alice)")
		larkCLI := &stubSenderConnector{
			id: "larkcli", name: "Lark CLI",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				opt := connector.OutboundOption{
					OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connector.OutboundIdentityBot,
					ChatScope: connector.OutboundChatScopeGroup, Detail: "Synthetic Release Group",
					ResolvedTarget: "oc_synthetic_group", Disabled: cliDisabled,
				}
				if cliDisabled {
					opt.UnavailableReason = "Bot not in chat"
				} else {
					var degraded []string
					for _, m := range req.Mentions {
						if !strings.HasPrefix(m.Ref, "ou_") && !strings.EqualFold(m.Ref, "all") {
							degraded = append(degraded, "@"+m.Name)
						}
					}
					if len(degraded) > 0 {
						opt.Hint = "Sent as plain text via lark-cli (no real mention): " + strings.Join(degraded, ", ") + "."
					}
				}
				return connector.OutboundPrepareResult{Supported: true, Options: []connector.OutboundOption{opt}}, nil
			},
			sendFn: func(_ context.Context, _ connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_synthetic_1"}, nil
			},
		}
		h.in.conns = []connector.Connector{larkPlug, larkCLI}
		return h, larkPlug, larkCLI
	}

	rawArgs := func(key string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{
			"channel": "lark", "target": "oc_synthetic_group", "text": "@Alice Chen @Bob please check",
			"mentions":        []map[string]string{{"user_id": "7000000000000000001", "name": "Alice Chen"}, {"user_id": "ou_synthetic_bob", "name": "Bob"}},
			"idempotency_key": key,
		})
		return b
	}

	t.Run("lark connector receives numeric Ref directly while larkcli option surfaces connector hint", func(t *testing.T) {
		h, larkPlug, larkCLI := newDualHub(t, false)
		card, done := startOutboundSendForTest(t, h, rawArgs("dual-num-lark-1"))
		var cliOpt, plugOpt *proto.SenderOption
		for i := range card.SenderOptions {
			if card.SenderOptions[i].Connector == "larkcli" {
				cliOpt = &card.SenderOptions[i]
			} else if card.SenderOptions[i].Connector == "lark" {
				plugOpt = &card.SenderOptions[i]
			}
		}
		if cliOpt == nil || plugOpt == nil || !strings.Contains(cliOpt.Hint, "@Alice Chen") || strings.Contains(cliOpt.Hint, "@Bob") || plugOpt.Hint != "" {
			t.Fatalf("unexpected sender options: cli=%+v plug=%+v", cliOpt, plugOpt)
		}
		yes := true
		if err := h.Service.resolve(card.ID, proto.Resolution{Allow: &yes, SelectedSender: "lark:acct:1:user", EditedText: "请@Alice Chen今天看下，抄送 @Bob"}); err != nil {
			t.Fatal(err)
		}
		if res := <-done; res.err != nil {
			t.Fatal(res.err)
		}
		if len(larkCLI.sentList()) != 0 || len(larkPlug.sentList()) != 1 {
			t.Fatalf("sent counts: plug=%d cli=%d", len(larkPlug.sentList()), len(larkCLI.sentList()))
		}
		sent := larkPlug.sentList()[0]
		if sent.Text != "请@Alice Chen今天看下，抄送 @Bob" || len(sent.Mentions) != 2 || sent.Mentions[0].Ref != "7000000000000000001" || sent.Mentions[1].Ref != "ou_synthetic_bob" {
			t.Fatalf("lark send = %+v", sent)
		}
	})

	t.Run("choosing larkcli keeps wireText free of numeric XML while forwarding numeric Ref for durable replay", func(t *testing.T) {
		prevWait := approvalInitialWait
		approvalInitialWait = 15 * time.Millisecond
		t.Cleanup(func() { approvalInitialWait = prevWait })
		h, larkPlug, larkCLI := newDualHub(t, false)
		card, done := startOutboundSendForTest(t, h, rawArgs("dual-num-cli-replay"))
		if res := <-done; res.err != nil || !strings.HasPrefix(res.out, approvalops.WaitingText+" ") || !strings.Contains(res.out, card.ID) {
			t.Fatalf("expected detached waiting, got out=%q err=%v", res.out, res.err)
		}
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		if err := h.Service.resolve(card.ID, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot", EditedText: "请@Alice Chen今天看下，抄送 @Bob"}); err != nil {
			t.Fatal(err)
		}
		_ = waitFakeApprovalResult(t, h.f, card.ID)
		if len(larkPlug.sentList()) != 0 || len(larkCLI.sentList()) != 1 {
			t.Fatalf("sent counts: plug=%d cli=%d", len(larkPlug.sentList()), len(larkCLI.sentList()))
		}
		sent := larkCLI.sentList()[0]
		want := `请@Alice Chen今天看下，抄送 <at user_id="ou_synthetic_bob">Bob</at>`
		if sent.Text != want || strings.Contains(sent.Text, "7000000000000000001") {
			t.Fatalf("larkcli durable replay text = %q, want %q", sent.Text, want)
		}
		if len(sent.Mentions) != 2 || sent.Mentions[0].Ref != "7000000000000000001" || sent.Mentions[1].Ref != "ou_synthetic_bob" {
			t.Fatalf("larkcli durable replay mentions = %+v, want numeric Alice Chen + ou_synthetic_bob", sent.Mentions)
		}
	})

	t.Run("disabled larkcli option never leaks degradation hint and composite preview separates bound vs plain-text", func(t *testing.T) {
		h, _, _ := newDualHub(t, true)
		card, done := startOutboundSendForTest(t, h, rawArgs("dual-num-disabled-cli"))
		for _, opt := range card.SenderOptions {
			if opt.Connector == "larkcli" && (!opt.Disabled || opt.Hint != "") {
				t.Fatalf("disabled larkcli option leaked hint: %+v", opt)
			}
		}
		no := false
		_ = h.Service.resolve(card.ID, proto.Resolution{Allow: &no, Reason: "test cleanup"})
		<-done
		validated, err := validateCompositeBotMessage(&compositeBotMessage{
			Channel: "larkcli", Identity: "bot", Target: "oc_synthetic_group",
			Text: `<at user_id="7000000000000000001">Alice Chen</at> <at user_id="ou_synthetic_bob">Bob</at> please check`,
		})
		if err != nil || strings.Contains(validated.Text, "7000000000000000001") || len(validated.PlainTextMentions) != 1 || validated.PlainTextMentions[0] != "@Alice Chen" {
			t.Fatalf("validateCompositeBotMessage = %+v, err=%v", validated, err)
		}
		cloned := cloneCompositeBotMessages([]*compositeBotMessage{validated})
		validated.PlainTextMentions[0] = "@Mutated"
		preview := formatCompositeFollowUpPreview(i18n.En, 0, "Confirm", cloned[0], "Synthetic Release Group (oc_synthetic_group)", false)
		if !strings.Contains(preview, "Mentions: @Bob") || !strings.Contains(preview, "Plain-text @ (no real mention): @Alice Chen") {
			t.Fatalf("composite preview = %q", preview)
		}
	})

	t.Run("true restart recovery via executeDurableMessageSend forwards surviving numeric Ref without numeric XML", func(t *testing.T) {
		for _, tc := range []struct {
			name           string
			selectedSender proto.SenderKey
			wantText       string
			card           proto.ToneCardRef // the card the durable state kept, as the row names it: none as the bot (#28985)
		}{
			{"lark connector replay", "lark:acct:1:user", "请@Alice Chen今天看下，抄送 @Bob", proto.ToneCardRef{ID: "tc_00000000000000e5", Version: 6}},
			{"larkcli connector replay", "larkcli:bot", `请@Alice Chen今天看下，抄送 <at user_id="ou_synthetic_bob">Bob</at>`, proto.ToneCardRef{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, larkPlug, larkCLI := newDualHub(t, false)
				in := messageSendInput{
					Channel: "lark", Target: "oc_synthetic_group", Text: "@Alice Chen @Bob please check",
					Key:      "durable-restart-" + string(tc.selectedSender),
					Mentions: []outboundtext.Mention{{UserID: "7000000000000000001", Name: "Alice Chen"}, {UserID: "ou_synthetic_bob", Name: "Bob"}},
				}
				meta := messageSendDurableMeta{
					SendID: "send-" + string(tc.selectedSender), Scenario: "assistant_message", Identity: "bot", ToneCard: proto.ToneCardRef{ID: "tc_00000000000000e5", Version: 6},
					PrepOptions: []assistantwire.InboxOutboundOption{
						{Key: "lark:acct:1:user", Connector: "lark", OptionKey: "acct:1:user", Label: "Me (Alice)", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup, DispatchTarget: "oc_synthetic_group", ResolvedTarget: "700123456"},
						{Key: "larkcli:bot", Connector: "larkcli", OptionKey: "bot", Label: "Bot (lark-cli)", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, DispatchTarget: "oc_synthetic_group", ResolvedTarget: "oc_synthetic_group"},
					},
				}
				now := time.Now().UTC()
				durable := buildMessageSendDurable("server", "s1", in, meta, proto.Interaction{
					ID: "ix_restart_" + string(tc.selectedSender), DecisionClass: proto.DecisionOutward, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
				}, "replaced", "denied", "unanswered")
				yes := true
				if _, err := h.Service.executeDurableMessageSend(context.Background(), *durable, proto.Resolution{
					Allow: &yes, SelectedSender: tc.selectedSender, EditedText: "请@Alice Chen今天看下，抄送 @Bob",
				}); err != nil {
					t.Fatalf("executeDurableMessageSend: %v", err)
				}
				var sent connector.OutboundSend
				if tc.selectedSender == "lark:acct:1:user" {
					sent = larkPlug.sentList()[0]
				} else {
					sent = larkCLI.sentList()[0]
					if strings.Contains(sent.Text, "7000000000000000001") {
						t.Fatalf("larkcli emitted illegal numeric <at> XML: %q", sent.Text)
					}
				}
				if sent.Text != tc.wantText || len(sent.Mentions) != 2 || sent.Mentions[0].Ref != "7000000000000000001" || sent.Mentions[1].Ref != "ou_synthetic_bob" {
					t.Fatalf("replay send = %+v, want text %q with both refs", sent, tc.wantText)
				}
				if row, _ := h.Service.store().(*outboundMemoryStore).lastAudit(); row.Connector == "" || row.ToneCard != tc.card.ID || row.ToneCardVersion != tc.card.Version {
					t.Fatalf("replayed row's card = %q v%d, want %+v", row.ToneCard, row.ToneCardVersion, tc.card)
				}
			})
		}
	})
}

type langCarrierRecorder struct {
	*httptest.ResponseRecorder
	lang i18n.Lang
}

func (r *langCarrierRecorder) Lang() i18n.Lang { return r.lang }

func TestMessageSendAndInboxSendersRealLarkCLIConnectorHintParity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake lark-cli script requires POSIX /bin/sh")
	}
	if !cliport.Available(moduleswitch.Set{}) {
		t.Skip("lark module not registered in this build")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-lark-real-mentions.sh")
	sentPath := filepath.Join(dir, "sent.txt")
	script := `#!/bin/sh
set -eu
[ "${1:-}" = "--profile" ] && shift 2
case "${1:-}:${2:-}:${3:-}" in
  auth:status:*) printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_synthetic_owner","userName":"Synthetic Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user","im:chat.members:read"]}}}' ;;
  im:chats:get) printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_synthetic_group","name":"Synthetic Team","chat_mode":"group","chat_type":"group"}}' ;;
  im:+chat-members-list:*) printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_synthetic_group","users":[{"member_id":"ou_synthetic_alice","name":"Alice Chen"},{"member_id":"ou_synthetic_carol1","name":"Carol"},{"member_id":"ou_synthetic_carol2","name":"Carol"}],"bots":[{"member_id":"ou_synthetic_helper_bot","app_id":"cli_syn_helper","name":"Helper Bot"}],"user_total":3,"bot_total":1,"has_more":false}}' ;;
  im:+messages-send:*|im:+messages-reply:*)
    content="" ident="" prev=""
    for arg in "$@"; do
      if [ "$prev" = "--text" ]; then printf '%s\n' 'unexpected --text flag' >&2; exit 2; fi
      if [ "$prev" = "--content" ]; then content="$arg"; fi
      if [ "$prev" = "--as" ]; then ident="$arg"; fi
      prev="$arg"
    done
    printf '%s|%s|%s' "${2}" "$ident" "$content" > "` + sentPath + `"
    printf '%s\n' '{"ok":true,"data":{"message_id":"om_synthetic_sent_1"}}' ;;
  *) printf '%s\n' '{}' ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	realCLI := cliport.NewConnector(cliwire.Config{Bin: bin, Profile: "example", Timeout: 10 * time.Second})
	larkPlug := makeSyntheticLarkPlugStub("acct:2:user", "Me (Synthetic)")
	readSent := func(t *testing.T) string {
		t.Helper()
		b, err := os.ReadFile(sentPath)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.SplitN(string(b), "|", 3)
		var payload struct {
			Text string `json:"text"`
		}
		if len(parts) != 3 || json.Unmarshal([]byte(parts[2]), &payload) != nil {
			t.Fatalf("unexpected sent record %q", string(b))
		}
		return parts[0] + "|" + parts[1] + "|" + payload.Text
	}

	// 1. Trilingual parity with partial resolution (Alice Chen resolves; Carol dup & longName unresolved):
	//    exact single localized hint, zero false mention of @Alice Chen, zero bilingual/truncation duplicates.
	longName := strings.Repeat("LongUser", 10)
	for _, tc := range []struct {
		lang       i18n.Lang
		wantPrefix string
	}{
		{i18n.En, "Sent as plain text via lark-cli (no real mention):"},
		{i18n.ZhHans, "通过 lark-cli 发送时，"},
		{i18n.Ja, "lark-cli 経由で送信すると、"},
	} {
		t.Run("partial_trilingual_"+string(tc.lang), func(t *testing.T) {
			h, _, _, _ := outboundTestHub(t)
			h.f.hello.Locale = string(tc.lang)
			h.in.conns = []connector.Connector{larkPlug, realCLI}
			raw, _ := json.Marshal(map[string]any{
				"channel": "larkcli", "target": "oc_synthetic_group", "reply_to": "700999",
				"text":            `<at user_id="7000000000000000001">Alice Chen</at> <at user_id="7000000000000000002">Carol</at> <at user_id="7000000000000000003">` + longName + `</at> check`,
				"idempotency_key": "real-cli-partial-" + string(tc.lang),
			})
			card, done := startOutboundSendForTest(t, h, raw)
			sawCLI := false
			for _, opt := range card.SenderOptions {
				if opt.Connector != "larkcli" || opt.Disabled {
					continue
				}
				sawCLI = true
				if strings.Count(opt.Hint, tc.wantPrefix) != 1 || strings.Contains(opt.Hint, "@Alice Chen") || !strings.Contains(opt.Hint, "@Carol") {
					t.Fatalf("lang=%s opt %s hint = %q", tc.lang, opt.Key, opt.Hint)
				}
				for _, other := range []string{"Sent as plain text via lark-cli", "通过 lark-cli 发送时，", "lark-cli 経由で送信すると、"} {
					if !strings.HasPrefix(tc.wantPrefix, other) && !strings.HasPrefix(other, tc.wantPrefix) && strings.Contains(opt.Hint, other) {
						t.Fatalf("lang=%s bilingual leak %q in %q", tc.lang, other, opt.Hint)
					}
				}
			}
			if !sawCLI || !strings.Contains(card.Summary, "@Alice Chen") || !strings.Contains(card.Summary, "@Carol") {
				t.Fatalf("missing larkcli options or summary mentions: opts=%+v summary=%q", card.SenderOptions, card.Summary)
			}
			no := false
			_ = h.Service.resolve(card.ID, proto.Resolution{Allow: &no, Reason: "cleanup"})
			<-done

			// /senders endpoint: resolved @Alice Chen excluded from hint; unresolved @Carol present, localized to Accept-Language.
			h.f.setHello(func(hello *Hello) { hello.Locale = string(i18n.ZhHans) })
			h.Service.inbox.mu.Lock()
			h.Service.inbox.items["lark:real_hint"] = &InboxItem{
				ID: "lark:real_hint", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: time.Now().UTC(),
				Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
				Suggestion: &InboxSuggestion{
					Version: 1, Kind: SuggestReply, Text: "@Alice Chen @Carol please check",
					Mentions: []InboxMention{{ID: "7000000000000000001", Name: "Alice Chen"}, {ID: "7000000000000000002", Name: "Carol"}},
				},
			}
			h.Service.inbox.mu.Unlock()
			rec := &langCarrierRecorder{ResponseRecorder: httptest.NewRecorder(), lang: tc.lang}
			h.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/inbox/lark:real_hint/senders?version=1", nil))
			var resp assistantwire.InboxSendersResponse
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil {
				t.Fatalf("GET senders lang=%s = %d %s", tc.lang, rec.Code, rec.Body.String())
			}
			for _, opt := range resp.Options {
				if opt.Connector == "larkcli" && !opt.Disabled {
					if strings.Count(opt.Hint, tc.wantPrefix) != 1 || strings.Contains(opt.Hint, "@Alice Chen") || !strings.Contains(opt.Hint, "@Carol") {
						t.Fatalf("lang=%s /senders opt %s hint = %q", tc.lang, opt.Key, opt.Hint)
					}
				}
			}
		})
	}

	// 2. All-resolved toolMessageSend (no false hint or plain-text preview line) + approval edit adding bare @Helper Bot + durable replay.
	t.Run("all_resolved_edit_and_durable_replay", func(t *testing.T) {
		prevWait := approvalInitialWait
		approvalInitialWait = 15 * time.Millisecond
		t.Cleanup(func() { approvalInitialWait = prevWait })
		h, _, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)
		h.in.conns = []connector.Connector{larkPlug, realCLI}
		raw, _ := json.Marshal(map[string]any{
			"channel": "larkcli", "target": "oc_synthetic_group", "text": "@Alice Chen @Bob please check",
			"mentions":        []map[string]string{{"user_id": "7000000000000000001", "name": "Alice Chen"}, {"user_id": "ou_synthetic_bob", "name": "Bob"}},
			"idempotency_key": "real-cli-all-resolved",
		})
		card, done := startOutboundSendForTest(t, h, raw)
		for _, opt := range card.SenderOptions {
			if opt.Connector == "larkcli" && !opt.Disabled && opt.Hint != "" {
				t.Fatalf("all-resolved larkcli option %s got false hint %q", opt.Key, opt.Hint)
			}
		}
		if !strings.Contains(card.Summary, "Mentions: @Alice Chen, @Bob") || strings.Contains(card.Summary, "Plain-text @") {
			t.Fatalf("all-resolved card summary falsely showed plain-text degradation: %q", card.Summary)
		}
		if res := <-done; res.err != nil || !strings.HasPrefix(res.out, approvalops.WaitingText+" ") || !strings.Contains(res.out, card.ID) {
			t.Fatalf("expected waiting, got out=%q err=%v", res.out, res.err)
		}
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		if err := h.Service.resolve(card.ID, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot", EditedText: "请@Alice Chen、@Bob 和 @Helper Bot 今天看下"}); err != nil {
			t.Fatal(err)
		}
		_ = waitFakeApprovalResult(t, h.f, card.ID)
		want := `+messages-send|bot|请<at user_id="ou_synthetic_alice">Alice Chen</at>、<at user_id="ou_synthetic_bob">Bob</at> 和 <at user_id="ou_synthetic_helper_bot">Helper Bot</at> 今天看下`
		if got := readSent(t); got != want {
			t.Fatalf("real CLI durable replay sent = %q, want %q", got, want)
		}
		// Partial conflict with larkcli:bot default: card Summary separates resolved @Alice Chen + @Bob from unresolved @Carol.
		h2, _, _, _ := outboundTestHub(t)
		h2.f.hello.Locale = string(i18n.En)
		h2.in.conns = []connector.Connector{realCLI}
		rawPart, _ := json.Marshal(map[string]any{
			"channel": "larkcli", "target": "oc_synthetic_group", "text": "@Alice Chen @Bob @Carol check",
			"mentions":        []map[string]string{{"user_id": "7000000000000000001", "name": "Alice Chen"}, {"user_id": "ou_synthetic_bob", "name": "Bob"}, {"user_id": "7000000000000000002", "name": "Carol"}},
			"idempotency_key": "real-cli-partial-summary",
		})
		cardPart, donePart := startOutboundSendForTest(t, h2, rawPart)
		if !strings.Contains(cardPart.Summary, "Mentions: @Alice Chen, @Bob") || !strings.Contains(cardPart.Summary, "Plain-text @ (no real mention): @Carol") {
			t.Fatalf("partial summary = %q, want bound @Alice Chen, @Bob and plain @Carol only", cardPart.Summary)
		}
		no := false
		_ = h2.Service.resolve(cardPart.ID, proto.Resolution{Allow: &no, Reason: "cleanup"})
		<-donePart
	})

	// 3. Inbox /senders + selected_sender confirm + native larkcli ReplyRef all resolve @Alice Chen with zero false hints.
	t.Run("inbox_senders_confirm_and_native_reply", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.En)
		h.in.conns = []connector.Connector{larkPlug, realCLI}
		mux := h.routes()
		now := time.Now().UTC()
		h.Service.inbox.mu.Lock()
		h.Service.inbox.items["lark:resolved_confirm"] = &InboxItem{
			ID: "lark:resolved_confirm", Source: "lark", Kind: KindGroup, Last: "700999", UpdatedAt: now,
			Lark: &InboxLark{AccountID: 2, FeedID: "700123456", ReplyTo: "700999"},
			Suggestion: &InboxSuggestion{
				Version: 1, Kind: SuggestReply, Text: "请@Alice Chen看下",
				Mentions: []InboxMention{{ID: "7000000000000000001", Name: "Alice Chen"}},
			},
		}
		h.Service.inbox.items["larkcli:native_reply"] = &InboxItem{
			ID: "larkcli:native_reply", Source: "larkcli", Kind: KindGroup, Last: "om_syn_1", UpdatedAt: now,
			Connector: &InboxConnector{Thread: "larkcli:chat:oc_synthetic_group", CanReply: true},
			Suggestion: &InboxSuggestion{
				Version: 1, Kind: SuggestReply, Text: "请@Alice Chen、@Bob 和 @Helper Bot确认",
				Mentions: []InboxMention{{ID: "7000000000000000001", Name: "Alice Chen"}, {ID: "ou_synthetic_bob_direct", Name: "Bob"}},
			},
		}
		h.Service.inbox.mu.Unlock()

		// /senders for resolved @Alice Chen: larkcli options have NO false degradation hint (only reply_as_new).
		rec := &langCarrierRecorder{ResponseRecorder: httptest.NewRecorder(), lang: i18n.En}
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/inbox/lark:resolved_confirm/senders?version=1", nil))
		var resp assistantwire.InboxSendersResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil {
			t.Fatalf("GET senders = %d %s", rec.Code, rec.Body.String())
		}
		for _, opt := range resp.Options {
			if opt.Connector == "larkcli" && !opt.Disabled && strings.Contains(opt.Hint, "@Alice Chen") {
				t.Fatalf("resolved /senders option %s got false degradation hint %q", opt.Key, opt.Hint)
			}
		}
		// 1) selected_sender confirm, 2) native suggestion confirm forwarding structured @Bob (absent from roster)
		// into ReplyRef, and 3) direct /reply with leading unresolved @Carol (safe via --msg-type text --content).
		for _, tc := range []struct{ path, body, want string }{
			{"/api/v1/inbox/lark:resolved_confirm/suggestion", `{"version":1,"action":"confirm","selected_sender":"larkcli:user"}`, `+messages-send|user|请<at user_id="ou_synthetic_alice">Alice Chen</at>看下`},
			{"/api/v1/inbox/larkcli:native_reply/suggestion", `{"version":1,"action":"confirm"}`, `+messages-send|bot|请<at user_id="ou_synthetic_alice">Alice Chen</at>、<at user_id="ou_synthetic_bob_direct">Bob</at> 和 <at user_id="ou_synthetic_helper_bot">Helper Bot</at>确认`},
			{"/api/v1/inbox/larkcli:native_reply/reply", `{"text":"@Carol 请同步 @Helper Bot","client_id":"cid-native-bare"}`, `+messages-send|bot|@Carol 请同步 <at user_id="ou_synthetic_helper_bot">Helper Bot</at>`},
		} {
			if code, out := inboxCall(t, mux, "POST", tc.path, tc.body); code != http.StatusOK {
				t.Fatalf("POST %s = %d %v", tc.path, code, out)
			}
			if got := readSent(t); got != tc.want {
				t.Fatalf("POST %s sent = %q, want %q", tc.path, got, tc.want)
			}
		}
	})

	// 4. outboundtext.ParseLarkCLIDegradedHint & outboundtext.LarkCLIOptionPreviewMentions hardening (200-rune cut with dot, 80-rune "…", "Team +1", +2 overflow).
	t.Run("hint_parser_truncation_and_special_names", func(t *testing.T) {
		opt := func(hint string) assistantwire.InboxOutboundOption {
			return assistantwire.InboxOutboundOption{Connector: "larkcli", ChatScope: connectorwire.OutboundChatScopeGroup, Hint: hint}
		}
		b1, p1 := outboundtext.LarkCLIOptionPreviewMentions(opt("Cross-channel reply will be sent as a new message in this chat. Sent as plain text via lark-cli (no real mention): @Dr. Bob, @LongName…"), []outboundtext.Binding{
			{UserID: "7000000000000000001", Token: "Dr. Bob"}, {UserID: "7000000000000000002", Token: "LongNameExtra"}, {UserID: "ou_syn_ok", Token: "ValidOU", SupportsLarkAt: true},
		})
		if len(b1) != 1 || b1[0] != "@ValidOU" || len(p1) != 2 {
			t.Fatalf("200-rune dot cut = bound=%v plain=%v", b1, p1)
		}
		ellipsisName := strings.Repeat("x", 79) + "…"
		for _, tc := range []struct{ hint, plainTok string }{
			{"Sent as plain text via lark-cli (no real mention): @" + ellipsisName + ".", ellipsisName},
			{"Sent as plain text via lark-cli (no real mention): @Team +1. " + i18n.T(i18n.En, "assistant-outbound.mentions_boundary_plain_text", i18n.Args{"mentions": "@Bad"}), "Team +1"},
			{i18n.T(i18n.ZhHans, "assistant-outbound.larkcli_mentions_plain_text", i18n.Args{"mentions": "@Team +1"}) + " " + i18n.T(i18n.ZhHans, "assistant-outbound.mentions_boundary_plain_text", i18n.Args{"mentions": "@Bad"}), "Team +1"},
		} {
			b, p := outboundtext.LarkCLIOptionPreviewMentions(opt(tc.hint), []outboundtext.Binding{
				{UserID: "7000000000000000001", Token: "Alice Chen"}, {UserID: "7000000000000000002", Token: tc.plainTok},
			})
			if len(b) != 1 || b[0] != "@Alice Chen" || len(p) != 1 || p[0] != "@"+tc.plainTok {
				t.Fatalf("hint %q = bound=%v plain=%v", tc.hint, b, p)
			}
		}
		if _, has, trunc := outboundtext.ParseLarkCLIDegradedHint("Sent as plain text via lark-cli (no real mention): @A, @B, @C +2."); !has || !trunc {
			t.Fatalf("5-item overflow = has=%v trunc=%v, want true/true", has, trunc)
		}
	})
}
