//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type chatTitleOutboundConnector struct {
	outboundConnector
	mu      sync.Mutex
	titleFn func(ctx context.Context, target string) (string, error)
	calls   int
}

func (c *chatTitleOutboundConnector) ChatTitle(ctx context.Context, target string) (string, error) {
	c.mu.Lock()
	c.calls++
	fn := c.titleFn
	c.mu.Unlock()
	if fn == nil {
		return "", nil
	}
	return fn(ctx, target)
}

func (c *chatTitleOutboundConnector) titleCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// A new conversation has no id while its first message's prompt is built: the card that prompt carries is noted under
// the id its start returns, so a message_send in its first turn records it with its version (#28985), the outward card
// for an as-owner conversation and the owner's for one the owner reads. Under an id the manager chose it is noted before
// the node answers (the first tool calls can come first), and a start that fails takes it back.
func TestFirstTurnMessageSendKeepsItsStartsCard(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	styleFleet(h.Service, "server")
	ctx, yes, tc := context.Background(), true, h.Service.tonecards()
	if err := st.PutSetting(ctx, outboundIdentityKey, "user"); err != nil {
		t.Fatal(err)
	}
	for i, origin := range []string{OriginLarkAgent, OriginExtension, OriginUser} {
		started, err := h.Service.Start(ctx, StartParams{Text: "Hello", Origin: origin})
		if err != nil {
			t.Fatal(err)
		}
		card, done := startMessageSendCard(t, h.Service, "server", started.SessionID, fmt.Sprintf(`{"channel":"larkcli","target":"oc_example_group","text":"First turn %d.","idempotency_key":"first-%d"}`, i, i))
		if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes})}); err != nil {
			t.Fatal(err)
		}
		want := map[bool]proto.ToneCardID{true: "tc_00000000000000b1", false: "tc_00000000000000b2"}[origin == OriginUser]
		if res := <-done; res.err != nil || len(st.audit) != i+1 || st.audit[i].ToneCard != want || st.audit[i].ToneCardVersion != 1 {
			t.Fatalf("%s: %v %+v", origin, res.err, st.audit)
		}
	}
	var early proto.ToneCardRef
	h.f.mu.Lock()
	h.f.onAssistantSend = func(_ *fakeHub, p map[string]any) { id, _ := p["new_session_id"].(string); early = tc.Spoken(id) }
	h.f.mu.Unlock()
	if _, err := h.Service.Start(ctx, StartParams{Text: "Hello", Origin: OriginExtension, NewSessionID: "s_chosen"}); err != nil ||
		early != (proto.ToneCardRef{ID: "tc_00000000000000b2", Version: 1}) || tc.Spoken("s_chosen") != early {
		t.Fatalf("a chosen id's card before the start returned: %v %+v", err, early)
	}
	h.f.mu.Lock()
	h.f.failAssistant = errors.New("the launcher is missing")
	h.f.mu.Unlock()
	if _, err := h.Service.Start(ctx, StartParams{Text: "Hello", Origin: OriginExtension, NewSessionID: "s_failed"}); err == nil ||
		early != (proto.ToneCardRef{ID: "tc_00000000000000b2", Version: 1}) || tc.Spoken("s_failed") != (proto.ToneCardRef{}) {
		t.Fatalf("a failed start kept its card: %v %+v", err, tc.Spoken("s_failed"))
	}
}

func TestMessageSendCardSetsEditableTextAndSendsEditedBodyWithAudit(t *testing.T) {
	t.Run("edited allow sends edited body and records edited_from", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		h.Service.tonecards().Spoke("s1", proto.ToneCardRef{ID: "tc_00000000000000e1", Version: 2}) // a bot's send never keeps it
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Original assistant draft.","idempotency_key":"edit-1"}`)
		if card.EditableText != "Original assistant draft." || !card.CanClarify || !card.NoHandBack || card.AlwaysHonored == nil || *card.AlwaysHonored {
			t.Fatalf("unexpected card flags/text: %+v", card)
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "Owner-edited update."})}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			var body struct {
				Sent, Edited bool
				Text         string
			}
			if res.err != nil || json.Unmarshal([]byte(res.out), &body) != nil || !body.Sent || !body.Edited || body.Text != "Owner-edited update." {
				t.Fatalf("tool result = %q, err=%v", res.out, res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("edited message_send did not settle")
		}
		if len(c.got) != 1 || c.got[0].Text != "Owner-edited update." || len(st.audit) != 1 {
			t.Fatalf("transport=%+v audit=%d", c.got, len(st.audit))
		}
		row := st.audit[0]
		if row.Text != "Owner-edited update." || row.Summary != "Owner-edited update." ||
			row.OriginKind != connectorwire.SentOriginAPI || row.NodeID != "server" || row.Lang != proto.VoiceLintLangEn ||
			row.PipelineVersion != "" || row.EditReason != "" || row.LintHits != nil || row.Authored != proto.SentAuthoredModelEdited || row.ToneCard != "" || row.ToneCardVersion != 0 {
			t.Fatalf("bot audit row = %+v", row)
		}
		var through map[string]any
		if err := json.Unmarshal(row.LetThrough, &through); err != nil || through["kind"] != "card" || through["interaction_id"] != card.ID ||
			through["edited_from"] != "Original assistant draft." || through["outcome"] != "sent" {
			t.Fatalf("let_through = %+v err=%v", through, err)
		}
	})

	t.Run("user edited card records origin_kind, lang, pipeline_version, lint_hits, edit_reason and the tone card", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		setSettings(t, h.Service, func(v *Settings) {
			m := proto.OutboundVoiceGateModeStrict
			v.Main, v.MainMachineID, v.MachineID, v.OutboundVoiceGate = "s_main", "server", "server", &m
		})
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		h.Service.tonecards().Spoke("s_main", proto.ToneCardRef{ID: "tc_00000000000000e1", Version: 2}) // the card its prompt carried (#28985)
		card, done := startMessageSendCard(t, h.Service, "server", "s_main",
			`{"channel":"larkcli","target":"oc_example_group","text":"要不我先帮你改一下文档。","idempotency_key":"user-voice-meta"}`) // i18n-ignore: Chinese voice-gate fixture
		h.Service.tonecards().Spoke("s_main", proto.ToneCardRef{ID: "tc_00000000000000e2"}) // rebound after the text was written
		if card.LintReport == nil || len(card.LintReport.HardBlocks) == 0 {
			t.Fatalf("expected card with hard_blocks, got %+v", card)
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "收到，我看下", EditReason: proto.VoiceLintEditReasonOverstepped})}); err != nil { // i18n-ignore: test fixture
			t.Fatal(err)
		}
		if res := <-done; res.err != nil {
			t.Fatalf("user edited send failed: %v", res.err)
		}
		if len(st.audit) != 1 {
			t.Fatalf("audit rows = %d, want 1", len(st.audit))
		}
		r := st.audit[0]
		if r.OriginKind != connectorwire.SentOriginMain || r.NodeID != "server" || r.Lang != proto.VoiceLintLangZh ||
			r.PipelineVersion != connectorwire.SentVoicePipelineVersion || r.EditReason != proto.VoiceLintEditReasonOverstepped ||
			r.LintHits == nil || len(r.LintHits.HardBlocks) == 0 || len(r.LintHits.AutoFixes) != 1 || r.ToneCard != "tc_00000000000000e1" || r.ToneCardVersion != 2 {
			t.Fatalf("user voice-gate audit row = %+v (lint_hits=%+v)", r, r.LintHits)
		}
	})

	t.Run("unchanged edited_text omits edited_from", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Unchanged body.","idempotency_key":"edit-same"}`)
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "Unchanged body."})}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err != nil || res.out != `{"sent":true}` {
				t.Fatalf("unchanged result = %q, %v", res.out, res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("unchanged send did not settle")
		}
		var through map[string]any
		if len(c.got) != 1 || c.got[0].Text != "Unchanged body." || json.Unmarshal(st.audit[0].LetThrough, &through) != nil {
			t.Fatalf("transport=%+v let_through=%s", c.got, st.audit[0].LetThrough)
		}
		if _, has := through["edited_from"]; has || st.audit[0].Authored != proto.SentAuthoredModel {
			t.Fatalf("unexpected edited_from or authorship on unchanged send: %+v %q", through, st.audit[0].Authored)
		}
	})
}

func TestMessageSendCardEditedTextFailsClosedOnInvalidOrOversizeInput(t *testing.T) {
	t.Run("invalid edited envelopes do not consume card", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft.","idempotency_key":"invalid-edit"}`)
		yes, no := true, false
		rawOversize := strings.Repeat("界", 5334) // 16002 UTF-8 bytes > 16000
		if editedAnswerAllowed(card, proto.Resolution{Allow: &yes, EditedText: "\xff\xfe"}) {
			t.Fatal("invalid UTF-8 EditedText must be rejected before consuming card")
		}
		for _, bad := range []proto.Resolution{
			{Allow: &yes, EditedText: "   \n\t"}, {Allow: &yes, Always: true, EditedText: "edited"},
			{Allow: &yes, Message: "extra note", EditedText: "edited"}, {Allow: &no, EditedText: "edited"}, {Allow: &yes, EditedText: rawOversize},
		} {
			if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, bad)}); !errors.Is(err, errInvalidEditedAnswer) {
				t.Fatalf("Action(%+v) = %v, want errInvalidEditedAnswer", bad, err)
			}
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("invalid edit sent or audited: sends=%+v audit=%+v", c.got, st.audit)
		}
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "Shortened draft."})}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err != nil {
				t.Fatalf("shortened edit failed: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("card did not settle")
		}
		if len(c.got) != 1 || c.got[0].Text != "Shortened draft." {
			t.Fatalf("shortened send = %+v, want Shortened draft.", c.got)
		}
	})

	t.Run("post-expansion oversize edited text fails closed before audit or transport", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> Short draft.","idempotency_key":"oversize-edit"}`)
		yes := true
		// Raw EditedText is <= 16000 bytes, so it passes envelope pre-validation,
		// but restoring <at user_id="ou_example_alice">Alice</at> exceeds 16000 bytes.
		nearLimit := "@Alice " + strings.Repeat("a", outboundtext.MaxMessageBytes-10)
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: nearLimit}),
		}); !answerEnded(err, "approval_not_applied") { // nothing was sent: the owner's answer is 410 (#35410)
			t.Fatalf("oversize edited answer = %v, want approval_not_applied", err)
		}
		select {
		case res := <-done:
			if !errors.Is(res.err, outboundtext.ErrEditedLimit) {
				t.Fatalf("post-expansion oversize error = %v, want outboundtext.ErrEditedLimit", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("oversize edit did not settle")
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("oversize edited text reached transport or audit: sends=%+v audit=%+v", c.got, st.audit)
		}
	})
}

func TestMessageSendCardDenyForwardsOwnerNoteAndHandlesDismissAndPending(t *testing.T) {
	t.Run("deny with reason forwards owner note", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft update.","idempotency_key":"deny-note-1"}`)
		no := false
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no, Message: "  Please send this to the release group instead.  "}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil || !strings.Contains(res.err.Error(), "nothing was sent") ||
				!strings.Contains(res.err.Error(), "Owner note: Please send this to the release group instead.") {
				t.Fatalf("deny error = %v, want owner note propagated", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("deny did not settle")
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("denied send leaked: sends=%+v audit=%+v", c.got, st.audit)
		}
	})

	t.Run("deny note sanitizes controls and caps at 1000 runes", func(t *testing.T) {
		dirty := "Stop\n\x1b]0;spoof\x07\x1b[31m\u202e\x00now " + strings.Repeat("界", 1200)
		cleaned := sanitizeOwnerDenyNote(dirty)
		if strings.ContainsAny(cleaned, "\x1b\x07\x00\u202e\n\r") {
			t.Fatalf("sanitizeOwnerDenyNote leaked control/BiDi chars: %q", cleaned)
		}
		if !strings.HasPrefix(cleaned, "Stop now ") || !strings.HasSuffix(cleaned, "…") {
			t.Fatalf("sanitizeOwnerDenyNote unexpected shape: %q", cleaned[:min(len(cleaned), 40)])
		}
		if got := utf8.RuneCountInString(cleaned); got > clarifyQuestionRunes {
			t.Fatalf("sanitizeOwnerDenyNote rune count = %d, want <= %d", got, clarifyQuestionRunes)
		}
		if got := sanitizeOwnerDenyNote("\x1b[31m\u202e\x00 \r\n\t"); got != "" {
			t.Fatalf("control-only note = %q, want empty", got)
		}

		h, _, _, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft.","idempotency_key":"deny-sanitize"}`)
		no := false
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no, Message: dirty}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil || strings.ContainsAny(res.err.Error(), "\x1b\x07\x00\u202e\n\r") ||
				!strings.Contains(res.err.Error(), "Owner note: Stop now ") {
				t.Fatalf("sanitized deny error = %q", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("deny sanitize did not settle")
		}
	})

	t.Run("resolve HTTP route bounds body size and strips spoofed pending", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft.","idempotency_key":"resolve-route"}`)
		handler := h.Service.fleetHandler(http.NotFoundHandler())
		oversizedBody := `{"allow":false,"message":"` + strings.Repeat("a", (1<<18)+64) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+card.ID+"/resolve", strings.NewReader(oversizedBody))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized /resolve status = %d, want %d (body=%s)", rec.Code, http.StatusRequestEntityTooLarge, rec.Body.String())
		}
		// Card stays pending; now send dismiss with spoofed pending/approval_id and confirm it closes as unanswered.
		spoofBody := `{"dismiss":true,"pending":true,"approval_id":"ix_spoofed"}`
		req2 := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+card.ID+"/resolve", strings.NewReader(spoofBody))
		rec2 := httptest.NewRecorder()
		handler.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("spoof /resolve status = %d (body=%s)", rec2.Code, rec2.Body.String())
		}
		select {
		case res := <-done:
			if res.err == nil || !strings.Contains(res.err.Error(), "Do not assume the owner declined") {
				t.Fatalf("spoofed pending on /resolve returned %v, want unanswered error", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("/resolve did not settle")
		}
	})

	t.Run("dismiss does not claim owner declined and warns against blind retry", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"Draft update.","idempotency_key":"dismiss-1"}`)
		if _, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Dismiss: true}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil || !strings.Contains(res.err.Error(), "Do not assume the owner declined") ||
				!strings.Contains(res.err.Error(), "do not retry automatically") {
				t.Fatalf("dismiss error = %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("dismiss did not settle")
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("dismissed send leaked: sends=%+v audit=%+v", c.got, st.audit)
		}
	})

	t.Run("one-shot sessionless fallback supports sanitized deny note, rejects spoofed pending, and supports edited allow", func(t *testing.T) {
		// Sessionless caller triggers waitOneShotPreparedCard (CanClarify=false).
		for _, tc := range []struct {
			name string
			res  proto.Resolution
			want func(t *testing.T, out string, err error, c *outboundConnector, st *outboundMemoryStore)
		}{
			{
				name: "deny with sanitized note",
				res:  proto.Resolution{Allow: new(bool), Message: "Wrong\n\x1b[31m\u202e recipient"},
				want: func(t *testing.T, _ string, err error, c *outboundConnector, st *outboundMemoryStore) {
					if err == nil || !strings.Contains(err.Error(), "Owner note: Wrong recipient") ||
						strings.ContainsAny(err.Error(), "\x1b\u202e\n") || len(c.got) != 0 || len(st.audit) != 0 {
						t.Fatalf("one-shot deny note: err=%v sends=%+v audit=%+v", err, c.got, st.audit)
					}
				},
			},
			{
				name: "spoofed pending on destroyed one-shot card returns unanswered",
				res:  proto.Resolution{Dismiss: true, Pending: true},
				want: func(t *testing.T, out string, err error, c *outboundConnector, st *outboundMemoryStore) {
					if err == nil || out == approvalops.WaitingText || !strings.Contains(err.Error(), "Do not assume the owner declined") || len(c.got) != 0 || len(st.audit) != 0 {
						t.Fatalf("one-shot spoofed pending: out=%q err=%v sends=%+v", out, err, c.got)
					}
				},
			},
			{
				name: "edited allow sends and audits edited_from",
				res:  func() proto.Resolution { y := true; return proto.Resolution{Allow: &y, EditedText: "One-shot edited"} }(),
				want: func(t *testing.T, out string, err error, c *outboundConnector, st *outboundMemoryStore) {
					if err != nil || !strings.Contains(out, `"edited":true`) || len(c.got) != 1 || c.got[0].Text != "One-shot edited" ||
						len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"edited_from":"One-shot draft"`) {
						t.Fatalf("one-shot edit: out=%q err=%v sends=%+v audit=%+v", out, err, c.got, st.audit)
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, st, c, _ := outboundTestHub(t)
				type result struct {
					out string
					err error
				}
				done := make(chan result, 1)
				go func() {
					out, err := h.Service.toolMessageSend(context.Background(), "", "",
						json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"One-shot draft","idempotency_key":"oneshot-`+tc.name+`"}`))
					done <- result{out, err}
				}()
				card, ok := awaitCard(h.Service)
				if !ok || card.CanClarify || card.EditableText != "One-shot draft" {
					t.Fatalf("unexpected one-shot card: %+v", card)
				}
				// Verify Action rejects malformed edited answer on one-shot card too.
				yes := true
				if _, err := h.Service.Action(context.Background(), Action{
					Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, Always: true, EditedText: "bad"}),
				}); !errors.Is(err, errInvalidEditedAnswer) {
					t.Fatalf("one-shot invalid edit = %v, want errInvalidEditedAnswer", err)
				}
				if _, err := h.Service.Action(context.Background(), Action{
					Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, tc.res),
				}); err != nil {
					t.Fatal(err)
				}
				select {
				case r := <-done:
					tc.want(t, r.out, r.err, c, st)
				case <-time.After(3 * time.Second):
					t.Fatal("one-shot card did not settle")
				}
			})
		}
	})
}

func TestMessageSendCardShowsSanitizedChatTitleAndDegradesGracefully(t *testing.T) {
	setupWithTitle := func(t *testing.T, fn func(context.Context, string) (string, error)) (*inboxHub, *outboundMemoryStore, *chatTitleOutboundConnector) {
		t.Helper()
		h, st, _, _ := outboundTestHub(t)
		tc := &chatTitleOutboundConnector{titleFn: fn}
		h.in.conns = []connector.Connector{tc}
		return h, st, tc
	}

	t.Run("formats resolved title across en, zh-Hans, and ja", func(t *testing.T) {
		for _, langCase := range []struct {
			lang i18n.Lang
			want string
		}{
			{i18n.En, "Chat: Example Sync Group (oc_example_group)"},
			{i18n.ZhHans, "会话：Example Sync Group（oc_example_group）"},
			{i18n.Ja, "会話：Example Sync Group（oc_example_group）"},
		} {
			t.Run(string(langCase.lang), func(t *testing.T) {
				h, _, _ := setupWithTitle(t, func(context.Context, string) (string, error) {
					return "Example Sync Group", nil
				})
				h.f.hello.Locale = string(langCase.lang)
				ctx := context.Background()
				done := make(chan error, 1)
				go func() {
					_, err := h.Service.toolMessageSend(ctx, "server", "s1",
						json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello team.","idempotency_key":"title-lang"}`))
					done <- err
				}()
				card, ok := awaitCard(h.Service)
				if !ok {
					t.Fatal("missing card")
				}
				if !strings.Contains(card.Summary, langCase.want) {
					t.Fatalf("summary(%s) = %q, want %q", langCase.lang, card.Summary, langCase.want)
				}
				no := false
				_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
				<-done
			})
		}
	})

	t.Run("sanitizes newlines, ANSI CSI/OSC, and BiDi overrides in untrusted title", func(t *testing.T) {
		h, _, _ := setupWithTitle(t, func(context.Context, string) (string, error) {
			return "Eng\nSender: Me\x1b]0;spoof\x07\x1b[31m\u202eAlert\r\tGroup", nil
		})
		h.f.hello.Locale = string(i18n.En)
		ctx := context.Background()
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"title-spoof"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if strings.ContainsAny(card.Summary, "\x1b\x07\r\u202e") {
			t.Fatalf("summary leaked control/BiDi chars: %q", card.Summary)
		}
		if strings.Contains(card.Summary, "\nSender: Me") {
			t.Fatalf("untrusted title forged a Sender header line: %q", card.Summary)
		}
		if !strings.Contains(card.Summary, "Chat: Eng Sender: MeAlert Group (oc_example_group)") {
			t.Fatalf("sanitized chat line missing: %q", card.Summary)
		}
		no := false
		_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done
	})

	t.Run("identical title to target id does not duplicate", func(t *testing.T) {
		h, _, _ := setupWithTitle(t, func(context.Context, string) (string, error) {
			return "oc_example_group", nil
		})
		h.f.hello.Locale = string(i18n.En)
		ctx := context.Background()
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"title-same"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if strings.Contains(card.Summary, "oc_example_group (oc_example_group)") || !strings.Contains(card.Summary, "Chat: oc_example_group\n") {
			t.Fatalf("duplicated target id: %q", card.Summary)
		}
		no := false
		_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done
	})

	t.Run("timeout degrades gracefully to raw target id without blocking card", func(t *testing.T) {
		prev := outboundChatTitleTimeout
		outboundChatTitleTimeout = 25 * time.Millisecond
		t.Cleanup(func() { outboundChatTitleTimeout = prev })

		h, _, tc := setupWithTitle(t, func(ctx context.Context, _ string) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		h.f.hello.Locale = string(i18n.En)
		ctx := context.Background()
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"title-timeout"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("card blocked on slow chat title lookup")
		}
		if tc.titleCalls() != 1 || !strings.Contains(card.Summary, "Chat: oc_example_group\n") {
			t.Fatalf("timeout fallback summary = %q (calls=%d)", card.Summary, tc.titleCalls())
		}
		no := false
		_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done
	})

	t.Run("lookup error falls back cleanly and standing grant skips lookup", func(t *testing.T) {
		h, st, tc := setupWithTitle(t, func(context.Context, string) (string, error) {
			return "", errors.New("cli temporarily unavailable")
		})
		h.f.hello.Locale = string(i18n.En)
		ctx := context.Background()
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Hello.","idempotency_key":"title-err"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !strings.Contains(card.Summary, "Chat: oc_example_group\n") {
			t.Fatalf("error fallback summary = %q", card.Summary)
		}
		no := false
		_, _ = h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done

		before := tc.titleCalls()
		putMessageGrant(t, st, "assistant_message")
		if _, err := h.Service.toolMessageSend(ctx, "server", "s1",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Auto.","idempotency_key":"title-grant"}`)); err != nil {
			t.Fatal(err)
		}
		if tc.titleCalls() != before {
			t.Fatalf("standing grant unexpectedly called ChatTitle (%d -> %d)", before, tc.titleCalls())
		}
	})
}

func TestMessageSendMentionsDisplayAndProtectAtTags(t *testing.T) {
	// The cases that need no Service are outboundtext's TestMentionsDisplayAndProtectAtTags.
	t.Run("inline at tags render cleanly and survive or prune edits predictably", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.ZhHans)
		ctx := context.Background()
		raw := map[string]any{
			"channel":         "larkcli",
			"target":          "oc_example_group",
			"text":            `<at user_id="ou_example_alice">Alice</at> <at user_id="ou_example_bob">Bob</at> 请看一下 PR #42。`,
			"idempotency_key": "mentions-edit-1",
		}
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, raw))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if strings.Contains(card.Summary, "<at ") || strings.Contains(card.Summary, "ou_example_alice") {
			t.Fatalf("Summary exposed raw XML mention: %q", card.Summary)
		}
		if !strings.Contains(card.Summary, "@提及：@Alice, @Bob") {
			t.Fatalf("Summary missing grouped mentions line: %q", card.Summary)
		}
		if card.EditableText != "@Alice @Bob 请看一下 PR #42。" {
			t.Fatalf("EditableText = %q", card.EditableText)
		}

		// Owner keeps @Alice (moved into Chinese prose without spaces), drops @Bob, and adds an unverified @Dave.
		yes := true
		edited := "请@Alice今天看一下 PR #42（抄送 @Dave）。"
		if _, err := h.Service.Action(ctx, Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: edited}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("send did not finish")
		}
		wantWire := `请<at user_id="ou_example_alice">Alice</at>今天看一下 PR #42（抄送 @Dave）。`
		if len(c.got) != 1 || c.got[0].Text != wantWire {
			t.Fatalf("wire text = %q, want %q", c.got[0].Text, wantWire)
		}
		var through map[string]string
		_ = json.Unmarshal(st.audit[0].LetThrough, &through)
		if through["edited_from"] != raw["text"] {
			t.Fatalf("edited_from = %q, want original wire %q", through["edited_from"], raw["text"])
		}
	})

	t.Run("structured mentions support prepend, in-place, standing grant, and fail-closed validation", func(t *testing.T) {
		// Auto-prepend when @Name is absent in text.
		h, st, c, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		payload := map[string]any{
			"channel":         "larkcli",
			"target":          "oc_example_group",
			"text":            "Please check the build.",
			"mentions":        []outboundtext.Mention{{UserID: "ou_example_alice", Name: "Alice"}},
			"idempotency_key": "struct-prepend",
		}
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err != nil {
			t.Fatal(err)
		}
		want := `<at user_id="ou_example_alice">Alice</at> Please check the build.`
		if len(c.got) != 1 || c.got[0].Text != want {
			t.Fatalf("standing grant structured mention = %+v, want %q", c.got, want)
		}

		// Invalid structured mentions fail closed before card/audit/transport.
		for _, bad := range [][]outboundtext.Mention{
			{{UserID: "usergroup:123", Name: "Team"}},
			{{UserID: "ou_bad id", Name: "Alice"}},
			{{UserID: `ou_1" x="2`, Name: "Alice"}},
			{{UserID: "ou_example_1", Name: ""}},
			{{UserID: "ou_example_1", Name: "@Alice"}},
			{{UserID: "ou_example_1", Name: "Alice\nBob"}},
			{{UserID: "ou_example_1", Name: "Alice\u202e"}},
			{{UserID: "ou_example_1", Name: "Alice"}, {UserID: "ou_example_2", Name: "Alice"}},
			{{UserID: "ou_example_1", Name: "Alice"}, {UserID: "ou_example_1", Name: "Bob"}},
		} {
			badPayload := map[string]any{
				"channel": "larkcli", "target": "oc_example_group", "text": "Hello", "mentions": bad, "idempotency_key": "bad-m",
			}
			if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, badPayload)); err == nil {
				t.Fatalf("invalid structured mentions accepted: %+v", bad)
			}
		}
	})
}

func TestMessageSendClarifyFlows(t *testing.T) {
	t.Run("clarify releases tool then owner edits and approves", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"<at user_id=\"ou_example_alice\">Alice</at> Ready to deploy?","idempotency_key":"clarify-edit"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !card.CanClarify || !card.NoHandBack {
			t.Fatalf("expected clarifiable message_send card, got %+v", card)
		}

		// Owner clicks "Have a question".
		if err := h.Service.clarify(context.Background(), card.ID, "Did staging checks pass?", "owner-q-send-1", nil); err != nil {
			t.Fatalf("clarify failed: %v", err)
		}
		select {
		case res := <-done:
			if res.err != nil || !strings.HasPrefix(res.out, approvalops.ClarifyingText+" ") || !strings.Contains(res.out, card.ID) {
				t.Fatalf("clarified tool return = %q, %v; want ClarifyingText with %s", res.out, res.err, card.ID)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send did not release turn on clarify")
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatal("clarify must not send or audit")
		}

		// Owner later approves the same pending card with edited text after the clarification answer turn finishes.
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "@Alice Staging passed, ready to deploy."}),
		}); err != nil {
			t.Fatal(err)
		}
		wantWire := `<at user_id="ou_example_alice">Alice</at> Staging passed, ready to deploy.`
		if len(c.got) != 1 || c.got[0].Text != wantWire {
			t.Fatalf("post-clarify edited send = %+v, want %q", c.got, wantWire)
		}
		if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"edited_from"`) {
			t.Fatalf("post-clarify audit = %+v", st.audit)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "is applied and is no longer pending") || !strings.Contains(note, `"edited":true`) {
			t.Fatalf("post-clarify journal delivery = %q", note)
		}
	})

	t.Run("clarify then deny with note delivers owner note via journal", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Status update.","idempotency_key":"clarify-deny"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !card.CanClarify {
			t.Fatalf("missing clarifiable card: %+v", card)
		}
		if err := h.Service.clarify(context.Background(), card.ID, "Wait, which release is this?", "owner-q-send-2", nil); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("clarify returned error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("tool did not release on clarify")
		}
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		no := false
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &no, Message: "Hold until QA signs off."}),
		}); err != nil {
			t.Fatal(err)
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("denied post-clarify card sent: %+v %+v", c.got, st.audit)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "is denied and is no longer pending") ||
			!strings.Contains(note, "Owner note: Hold until QA signs off.") {
			t.Fatalf("post-clarify deny journal = %q", note)
		}
	})

	t.Run("clarify then identity change refuses stale allow", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Stale check.","idempotency_key":"clarify-stale"}`))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !card.CanClarify {
			t.Fatalf("missing clarifiable card: %+v", card)
		}
		if err := h.Service.clarify(context.Background(), card.ID, "Sending as bot?", "owner-q-send-3", nil); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("clarify returned error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("tool did not release on clarify")
		}
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		if res, err := h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes}),
		}); res.OK || !errors.Is(err, errNotPending) {
			t.Fatalf("stale clarified answer = (%+v, %v), want OK=false and errNotPending", res, err)
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatalf("stale clarified send escaped: %+v %+v", c.got, st.audit)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "is stale and cancelled and is no longer pending") {
			t.Fatalf("stale journal = %q", note)
		}
	})

	t.Run("initial wait detach returns WaitingText while card stays pending and later approve delivers via journal", func(t *testing.T) {
		oldInitial, oldWaiting := approvalInitialWait, approvalWaitingWindow
		approvalInitialWait, approvalWaitingWindow = 20*time.Millisecond, 5*time.Second
		t.Cleanup(func() { approvalInitialWait, approvalWaitingWindow = oldInitial, oldWaiting })

		h, st, c, _ := outboundTestHub(t)
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Detached draft.","idempotency_key":"detach-wait"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !card.CanClarify {
			t.Fatalf("missing clarifiable card: %+v", card)
		}
		// Let approvalInitialWait elapse so clarifyFlow.DetachPreparedGen releases the turn.
		select {
		case res := <-done:
			if res.err != nil || !strings.HasPrefix(res.out, approvalops.WaitingText+" ") || !strings.Contains(res.out, card.ID) {
				t.Fatalf("detached tool return = %q, %v; want WaitingText with %s", res.out, res.err, card.ID)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send did not detach on approvalInitialWait")
		}
		if pending := h.Service.pendingInteractions(); len(pending) != 1 || pending[0].ID != card.ID {
			t.Fatalf("detached card not retained as pending: %+v", pending)
		}
		if len(c.got) != 0 || len(st.audit) != 0 {
			t.Fatal("detach must not send or audit")
		}

		// Owner later approves the retained card with edited text; outcome is delivered via journal.
		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "Detached edited send."}),
		}); err != nil {
			t.Fatal(err)
		}
		if len(c.got) != 1 || c.got[0].Text != "Detached edited send." {
			t.Fatalf("detached send = %+v, want Detached edited send.", c.got)
		}
		if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"edited_from":"Detached draft."`) {
			t.Fatalf("detached audit = %+v", st.audit)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "is applied and is no longer pending") || !strings.Contains(note, `"edited":true`) {
			t.Fatalf("detached journal delivery = %q", note)
		}
	})
}

func TestMessageSendEditedExecutionErrorPreservesEditedText(t *testing.T) {
	t.Run("edited_send_failure_preserves_edited_text_and_error_chain", func(t *testing.T) {
		h, _, c, _ := outboundTestHub(t)
		downstreamErr := errors.New("connector 400: invalid target parameter")
		c.fail = downstreamErr
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Original stale draft.","idempotency_key":"edit-fail-1"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing message_send card")
		}
		yes := true
		const edited = "Owner-refined text that must not be lost."
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, EditedText: edited}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil {
				t.Fatalf("expected execution error, got out=%q", res.out)
			}
			if !errors.Is(res.err, downstreamErr) {
				t.Fatalf("error chain lost: got %v, want %v", res.err, downstreamErr)
			}
			if !strings.Contains(res.err.Error(), edited) || !strings.Contains(res.err.Error(), "MUST reuse the owner's edited text") {
				t.Fatalf("edited execution error did not preserve edited_text: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("edited message_send failure did not settle")
		}
	})

	t.Run("non_edited_send_failure_is_not_modified", func(t *testing.T) {
		h, _, c, _ := outboundTestHub(t)
		downstreamErr := errors.New("connector 400: invalid target parameter")
		c.fail = downstreamErr
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Unedited draft.","idempotency_key":"unedited-fail-1"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing message_send card")
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes}),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case res := <-done:
			if res.err == nil {
				t.Fatalf("expected execution error, got out=%q", res.out)
			}
			if res.err.Error() != downstreamErr.Error() || strings.Contains(res.err.Error(), "MUST reuse the owner's edited text") {
				t.Fatalf("non-edited execution error was unexpectedly modified: %v", res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("non-edited message_send failure did not settle")
		}
	})

	t.Run("clarified_detached_edited_send_failure_preserves_edited_text_in_journal", func(t *testing.T) {
		prevWait := approvalInitialWait
		approvalInitialWait = 15 * time.Millisecond
		t.Cleanup(func() { approvalInitialWait = prevWait })

		h, _, c, _ := outboundTestHub(t)
		c.fail = errors.New("connector 400: bad recipient")
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
				json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Detached original draft.","idempotency_key":"detach-edit-fail"}`))
			done <- result{out, err}
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing message_send card")
		}
		select {
		case res := <-done:
			if res.err != nil || !strings.HasPrefix(res.out, approvalops.WaitingText+" ") || !strings.Contains(res.out, card.ID) {
				t.Fatalf("detached tool return = %q, %v; want WaitingText with %s", res.out, res.err, card.ID)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("message_send did not detach on approvalInitialWait")
		}

		h.f.setSessions("server", proto.Session{MachineID: "server", SessionID: "s1", Assistant: true, Agent: "claude", Status: proto.StatusIdle})
		yes := true
		const edited = "Detached owner edited body."
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, EditedText: edited}),
		}); err != nil {
			t.Fatal(err)
		}
		note := waitFakeApprovalResult(t, h.f, card.ID)
		if !strings.Contains(note, "connector 400: bad recipient") || !strings.Contains(note, edited) || !strings.Contains(note, "MUST reuse the owner's edited text") {
			t.Fatalf("detached failure journal delivery = %q", note)
		}
	})
}

func TestMessageSendNumericUserIDAndBoundaryParity(t *testing.T) {
	// The cases that need no Service are outboundtext's TestNumericUserIDAndBoundaryParity.
	t.Run("larkcli degrades numeric user_id honestly without XML and separates preview labels", func(t *testing.T) {
		h, _, c, _ := outboundTestHub(t)
		h.f.hello.Locale = string(i18n.ZhHans)
		ctx := context.Background()
		raw := map[string]any{
			"channel": "larkcli",
			"target":  "oc_synthetic_group",
			"text":    "@Alice Chen @Bob @all 请确认",
			"mentions": []map[string]string{
				{"user_id": "7000000000000000001", "name": "Alice Chen"},
				{"user_id": "ou_synthetic_bob", "name": "Bob"},
				{"user_id": "all", "name": "all"},
			},
			"idempotency_key": "mentions-numeric-larkcli-1",
		}
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, raw))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok {
			t.Fatal("missing card")
		}
		if strings.Contains(card.Summary, "<at ") || strings.Contains(card.Summary, "7000000000000000001") || strings.Contains(card.Summary, "ou_synthetic_bob") ||
			!strings.Contains(card.Summary, "@提及：@Bob, @all") || !strings.Contains(card.Summary, "纯文本 @（不会触发真实提醒）：@Alice Chen") || card.EditableText != "@Alice Chen @Bob @all 请确认" {
			t.Fatalf("unexpected card summary=%q editable=%q", card.Summary, card.EditableText)
		}
		yes := true
		if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes})}); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("send did not finish")
		}
		wantWire := `@Alice Chen <at user_id="ou_synthetic_bob">Bob</at> <at user_id="all">all</at> 请确认`
		if len(c.got) != 1 || c.got[0].Text != wantWire || strings.Contains(c.got[0].Text, "7000000000000000001") {
			t.Fatalf("larkcli wire text = %q, want %q", c.got[0].Text, wantWire)
		}
	})
}

func TestMessageSendStructuredBriefVoiceGate(t *testing.T) {
	t.Run("rejects invalid msg_type", func(t *testing.T) {
		h, _, _, _ := outboundTestHub(t)
		_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"ok","idempotency_key":"bad-mt","msg_type":"broadcast"}`))
		if err == nil || !strings.Contains(err.Error(), "invalid msg_type") {
			t.Fatalf("err = %v, want invalid msg_type", err)
		}
	})

	t.Run("default off and advisory gate modes never hard-block", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		raw := `{"channel":"larkcli","target":"oc_example_group","text":"deviceModel 存的是设备型号和电话号码","idempotency_key":"brief-off-1","msg_type":"reply","source_facts":["deviceModel 存的是设备型号，不是电话号码"]}` // i18n-ignore: test fixture
		if out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", json.RawMessage(raw)); err != nil || out != `{"sent":true}` || len(c.got) != 1 {
			t.Fatalf("default off standing grant blocked: out=%q err=%v got=%+v", out, err, c.got)
		}
		_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
		cardOff, doneOff := startMessageSendCard(t, h.Service, "server", "s1", `{"channel":"larkcli","target":"oc_example_group","text":"要不我先帮你改一下文档。","idempotency_key":"brief-off-card"}`) // i18n-ignore: test fixture
		if cardOff.LintReport != nil || cardOff.DraftSHA256 == "" || cardOff.EditableText != "要不我先帮你改一下文档。" {                                                                                // i18n-ignore: test fixture
			t.Fatalf("default off card mutated or linted: %+v", cardOff)
		}
		no, yes := false, true
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: cardOff.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-doneOff
		setSettings(t, h.Service, func(v *Settings) { m := proto.OutboundVoiceGateModeAdvisory; v.OutboundVoiceGate = &m })
		cardAdv, doneAdv := startMessageSendCard(t, h.Service, "server", "s1", `{"channel":"larkcli","target":"oc_example_group","text":"要不我先帮你改一下文档。","idempotency_key":"brief-adv-card"}`) // i18n-ignore: test fixture
		if cardAdv.LintReport == nil || len(cardAdv.LintReport.HardBlocks) != 0 || len(cardAdv.LintReport.SoftHints) == 0 {
			t.Fatalf("advisory card must downgrade hard blocks to soft hints: %+v", cardAdv.LintReport)
		}
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: cardAdv.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes})}); err != nil {
			t.Fatalf("advisory allow without AckHardBlocks failed: %v", err)
		}
		if res := <-doneAdv; res.err != nil {
			t.Fatalf("advisory send err = %v", res.err)
		}
		if last := st.audit[len(st.audit)-1]; last.LintHits == nil || len(last.LintHits.HardBlocks) == 0 {
			t.Fatalf("advisory sent_as_user.lint_hits must preserve raw hard_blocks: %+v", last.LintHits)
		}
	})

	t.Run("source_facts polarity flip blocks standing grant and re-lints edits", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		setSettings(t, h.Service, func(v *Settings) { m := proto.OutboundVoiceGateModeStrict; v.OutboundVoiceGate = &m })
		putMessageGrant(t, st, "assistant_message")
		raw := `{"channel":"larkcli","target":"oc_example_group","text":"deviceModel 存的是设备型号和电话号码","idempotency_key":"brief-pol-1","msg_type":"reply","source_facts":["deviceModel 存的是设备型号，不是电话号码"]}` // i18n-ignore: test fixture
		card, done := startMessageSendCard(t, h.Service, "server", "s1", raw)
		if len(c.got) != 0 {
			t.Fatalf("standing grant must not auto-send on source_facts hard block: %+v", c.got)
		}
		if card.LintReport == nil || len(card.LintReport.HardBlocks) == 0 {
			t.Fatalf("expected POLARITY_FLIP hard block on card, got %+v", card)
		}
		// Unfixed edit still fails with ErrAckRequired against persisted durable source_facts.
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "deviceModel 存的是设备型号以及电话号码"})}); !errors.Is(err, outboundvoice.ErrAckRequired) { // i18n-ignore: test fixture
			t.Fatalf("unfixed edit err = %v, want ErrAckRequired", err)
		}
		// Fixed edit clears the hard block without AckHardBlocks and sends cleanly.
		if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
			Answer: standingJSON(t, proto.Resolution{Allow: &yes, EditedText: "deviceModel 存的是设备型号，不是电话号码"})}); err != nil { // i18n-ignore: test fixture
			t.Fatalf("fixed edit failed: %v", err)
		}
		if res := <-done; res.err != nil {
			t.Fatalf("settled send err = %v", res.err)
		}
	})

	t.Run("notify ask-tail and allow_long wired on user card", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		setSettings(t, h.Service, func(v *Settings) { m := proto.OutboundVoiceGateModeStrict; v.OutboundVoiceGate = &m })
		_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
		card, done := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"发布完成了，你看下行吗？","idempotency_key":"brief-notify","msg_type":"notify"}`) // i18n-ignore: test fixture
		if card.LintReport == nil || len(card.LintReport.SoftHints) == 0 || card.LintReport.SoftHints[0].Code != proto.VoiceLintSoftHintCodeNOTIFYASKTAIL {
			t.Fatalf("expected NOTIFY_ASK_TAIL soft hint, got %+v", card.LintReport)
		}
		no := false
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done

		longBody := strings.Repeat("rollout status detail across clusters ", 35)
		args, _ := json.Marshal(map[string]any{"channel": "larkcli", "target": "oc_example_group", "text": longBody, "idempotency_key": "brief-long", "allow_long": true})
		card2, done2 := startMessageSendCard(t, h.Service, "server", "s1", string(args))
		if card2.LintReport != nil && len(card2.LintReport.SoftHints) > 0 {
			t.Fatalf("allow_long=true should suppress EN length soft hints, got %+v", card2.LintReport.SoftHints)
		}
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card2.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-done2

		// single_ask alone must not trigger false NEW_NUMBER/NEW_STATUS hard blocks, and cannot bypass UNPROMPTED_COMMITMENT.
		cardAsk, doneAsk := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"P99 已从 800ms 降到 120ms，已修复","idempotency_key":"brief-ask-ok","msg_type":"ask","single_ask":"确认是否提前发版"}`) // i18n-ignore: test fixture
		if cardAsk.LintReport != nil && len(cardAsk.LintReport.HardBlocks) > 0 {
			t.Fatalf("single_ask without source_facts caused false hard blocks: %+v", cardAsk.LintReport.HardBlocks)
		}
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: cardAsk.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-doneAsk
		cardCommit, doneCommit := startMessageSendCard(t, h.Service, "server", "s1",
			`{"channel":"larkcli","target":"oc_example_group","text":"要不我先帮你改一下配置","idempotency_key":"brief-ask-bypass","single_ask":"要不我先帮你改一下配置"}`) // i18n-ignore: test fixture
		if cardCommit.LintReport == nil || len(cardCommit.LintReport.HardBlocks) == 0 {
			t.Fatalf("single_ask must not bypass UNPROMPTED_COMMITMENT, got %+v", cardCommit.LintReport)
		}
		_, _ = h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: cardCommit.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no})})
		<-doneCommit
	})
}
