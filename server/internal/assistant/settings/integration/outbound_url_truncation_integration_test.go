package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type urlGuardIntegrationHub struct {
	*batchTestHub
	sendCount atomic.Int32
	visMu     sync.Mutex
	visCfg    *assistantwire.InboxVisibilityConfig
}

func (h *urlGuardIntegrationHub) setVisibility(cfg *assistantwire.InboxVisibilityConfig) {
	h.visMu.Lock()
	h.visCfg = cfg
	h.visMu.Unlock()
}

func (h *urlGuardIntegrationHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.batchTestHub.Hello(ctx)
	if err != nil {
		return hello, err
	}
	hello.KB = &assistantwire.KBSettings{TextDays: 30}
	return hello, nil
}

func (h *urlGuardIntegrationHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID != assistantwire.AppInbox {
		return h.batchTestHub.AppCall(ctx, call)
	}
	switch call.Method {
	case assistantwire.InboxConfigMethod:
		h.visMu.Lock()
		vis := h.visCfg
		h.visMu.Unlock()
		return json.Marshal(assistantwire.InboxConfig{Visibility: vis})
	case assistantwire.InboxOutboundPrepare:
		var prepIn assistantwire.InboxOutboundPrepareParams
		_ = json.Unmarshal(call.Params, &prepIn)
		tgt := prepIn.Target
		if tgt == "" {
			tgt = "oc_group_alpha"
		}
		return json.Marshal(assistantwire.InboxOutboundPrepareResult{
			HasCapOutboundSend: true,
			Options: []assistantwire.InboxOutboundOption{
				{
					Key:            proto.SenderKey("larkcli:bot"),
					Connector:      "larkcli",
					OptionKey:      "bot",
					Label:          "Bot (larkcli)",
					Identity:       connectorwire.OutboundIdentityBot,
					ChatScope:      connectorwire.OutboundChatScopeGroup,
					DispatchTarget: tgt,
					ResolvedTarget: tgt,
					ResolvedName:   "Group " + tgt,
				},
			},
		})
	case assistantwire.InboxOutboundSend:
		h.sendCount.Add(1)
		return json.Marshal(assistantwire.InboxOutboundSendResult{
			Outcome:    connectorwire.OutboundOutcomeSent,
			MessageRef: "om_sent_alpha_1",
		})
	case assistantwire.InboxChatTitle:
		return json.Marshal(map[string]string{"title": "Alpha Project Group"})
	default:
		return json.RawMessage(`{}`), nil
	}
}

type urlGuardIntegrationStore struct {
	*durableBatchMemStore
	auditMu   sync.Mutex
	nextID    int64
	sentRows  []db.SentAsUser
	inboxRows [][]byte
	claims    map[string]string
}

func newURLGuardIntegrationStore() *urlGuardIntegrationStore {
	return &urlGuardIntegrationStore{
		durableBatchMemStore: newDurableBatchMemStore(),
		claims:               make(map[string]string),
	}
}

func (s *urlGuardIntegrationStore) ClaimSend(_ context.Context, key, _, _ string) (string, error) {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	if cur, ok := s.claims[key]; ok {
		return cur, nil
	}
	s.claims[key] = "pending"
	return "", nil
}

func (s *urlGuardIntegrationStore) SettleSend(_ context.Context, key, state string) error {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	if state == "" {
		delete(s.claims, key)
	} else {
		s.claims[key] = state
	}
	return nil
}

func (s *urlGuardIntegrationStore) RecordSentAsUser(_ context.Context, row db.SentAsUser) (int64, error) {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	s.nextID++
	row.ID = s.nextID
	s.sentRows = append(s.sentRows, row)
	return row.ID, nil
}

func (s *urlGuardIntegrationStore) RecordSentAsUserIntent(ctx context.Context, row db.SentAsUser) (int64, bool, error) {
	id, err := s.RecordSentAsUser(ctx, row)
	return id, false, err
}

func (s *urlGuardIntegrationStore) SetSentAsUserOutcome(_ context.Context, _ int64, _ string) error {
	return nil
}

func (s *urlGuardIntegrationStore) SetSentAsUserSettlementSeq(_ context.Context, id int64, _ string, _ string, _ string, _ map[string]string) (int64, bool, error) {
	return id, true, nil
}

func (s *urlGuardIntegrationStore) QuerySendFacts(_ context.Context, _ db.SendFactQuery) ([]db.SentAsUser, error) {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	return slices.Clone(s.sentRows), nil
}

func (s *urlGuardIntegrationStore) RecentInboxItems(_ context.Context, _ []string, _ []string, _ time.Time, _ int) ([][]byte, error) {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	return slices.Clone(s.inboxRows), nil
}

func TestMessageSendURLTruncationGuardEndToEnd(t *testing.T) {
	kbDir := t.TempDir()
	now := time.Now().UTC()

	// Seed local KB: active project with accepted memory.jsonl link + linked target chat with recent 30d message.
	st, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	eng := &kb.Engine{Store: st}
	const (
		projectSlug = "alpha-tracker"
		chatTarget  = "oc_group_alpha"
		memFullURL  = "https://tracker.example.com/item?id=98765&view=detail"
		memBareURL  = "https://tracker.example.com/item"
		chatFullURL = "https://docs.example.test/doc/abc?sheet=s1&utm_source=chat&from=from_copylink"
		chatClean   = "https://docs.example.test/doc/abc?sheet=s1"
		chatBareURL = "https://docs.example.test/doc/abc"
	)
	chatID := kb.ChatID("larkcli", chatTarget)
	if err := st.PutProject(&kb.Project{
		Slug:   projectSlug,
		Name:   "Alpha Tracker",
		Kind:   "short",
		Status: "active",
		Chats:  []string{chatID},
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.SettleAcceptedProjectMemory(
		projectSlug,
		kb.NewAcceptedProjectMemoryInput("todo-1", "agent-1", now.Add(-2*time.Hour), "accepted tracker", []string{memFullURL}, nil),
	); err != nil {
		t.Fatal(err)
	}
	chat := &kb.Chat{
		ID:       chatID,
		Source:   "larkcli",
		SourceID: chatTarget,
		Kind:     "group",
		Name:     "Alpha Project Group",
		Projects: []string{projectSlug},
	}
	if err := st.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendMessages(chat, []kb.Line{
		{At: now.Add(-24 * time.Hour), Sender: "Alice", Text: "Please see " + chatFullURL},
	}); err != nil {
		t.Fatal(err)
	}

	baseHub := newBatchTestHub("en", false, assistant.Device{ID: "server", Name: "Server", Home: "/srv/dev", Online: true})
	baseHub.sessions["server"] = []proto.Session{
		{SessionID: "main-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/srv/dev/alpha"},
	}
	hub := &urlGuardIntegrationHub{batchTestHub: baseHub}
	store := newURLGuardIntegrationStore()
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main-1",
	}); err != nil {
		t.Fatal(err)
	}

	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})

	callSend := func(payload map[string]any) proto.ToolResult {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		return svc.Tool(ctx, assistant.ToolCall{
			Name:      "message_send",
			MachineID: "server",
			SessionID: "main-1",
			Arguments: raw,
		})
	}

	// 1. Truncated URL matching accepted memory.jsonl is blocked BEFORE any approval card is created,
	//    even when Agent supplies misleading source_facts containing the bare URL.
	res := callSend(map[string]any{
		"channel":         "larkcli",
		"target":          chatTarget,
		"text":            "Please check " + memBareURL,
		"idempotency_key": "trunc-mem-1",
		"source_facts":    []string{"Link is " + memBareURL},
	})
	if !res.IsError {
		t.Fatalf("expected truncated URL error, got success: %+v", res)
	}
	errText := labResultText(res)
	if !strings.Contains(errText, outboundvoice.ErrURLQueryTruncated.Error()) ||
		!strings.Contains(errText, memFullURL) ||
		!strings.Contains(errText, outboundvoice.AllowTruncatedURLParam+"=true") {
		t.Fatalf("unexpected truncation error payload: %s", errText)
	}
	select {
	case card := <-hub.cards:
		t.Fatalf("must NOT pop approval card when URL truncation blocks, got card %+v", card)
	default:
	}

	// 2. Truncated URL matching recent 30-day KB chat history is blocked BEFORE card creation.
	resChat := callSend(map[string]any{
		"channel":         "larkcli",
		"target":          chatTarget,
		"text":            "Check doc " + chatBareURL,
		"idempotency_key": "trunc-chat-1",
	})
	if !resChat.IsError || !strings.Contains(labResultText(resChat), `"sheet"`) {
		t.Fatalf("expected missing sheet truncation error, got %+v", resChat)
	}
	select {
	case card := <-hub.cards:
		t.Fatalf("must NOT pop approval card on chat-history truncation, got %+v", card)
	default:
	}

	// 3. Tracking-param-stripped full URL (and explicit allow_truncated_url=true escape hatch)
	//    proceed cleanly to normal approval cards with ZERO style banners / ZERO LintReport noise.
	runCardAndDeny := func(payload map[string]any) proto.Interaction {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		raw, _ := json.Marshal(payload)
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- svc.Tool(ctx, assistant.ToolCall{
				Name:      "message_send",
				MachineID: "server",
				SessionID: "main-1",
				Arguments: raw,
			})
		}()
		var card proto.Interaction
		select {
		case card = <-hub.cards:
		case out := <-done:
			t.Fatalf("expected approval card, got immediate tool result: %+v", out)
		case <-ctx.Done():
			t.Fatal("timed out waiting for approval card")
		}
		no := false
		ansRaw, _ := json.Marshal(proto.Resolution{Allow: &no})
		if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: ansRaw}); err != nil {
			t.Fatalf("deny card: %v", err)
		}
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("timed out waiting for message_send exit")
		}
		return card
	}

	cleanCard := runCardAndDeny(map[string]any{
		"channel":         "larkcli",
		"target":          chatTarget,
		"text":            "Updated sheet: " + chatClean,
		"idempotency_key": "clean-tracking-strip-1",
	})
	if cleanCard.LintReport != nil {
		t.Fatalf("expected zero LintReport UI noise on card, got %+v", cleanCard.LintReport)
	}

	escapeCard := runCardAndDeny(map[string]any{
		"channel":             "larkcli",
		"target":              chatTarget,
		"text":                "Home page: " + memBareURL,
		"idempotency_key":     "escape-hatch-1",
		"allow_truncated_url": true,
	})
	if escapeCard.LintReport != nil {
		t.Fatalf("expected zero LintReport UI noise on escape-hatch card, got %+v", escapeCard.LintReport)
	}

	// 4. Distinct valid item ID on the same endpoint does NOT false-positive.
	distinctCard := runCardAndDeny(map[string]any{
		"channel":         "larkcli",
		"target":          chatTarget,
		"text":            "Other item: https://tracker.example.com/item?id=22222&view=detail",
		"idempotency_key": "distinct-item-1",
	})
	if distinctCard.LintReport != nil {
		t.Fatalf("expected zero LintReport UI noise on distinct-item card, got %+v", distinctCard.LintReport)
	}

	// 4b. Privacy redlines end-to-end:
	//   - Visibility-excluded target chat fails with larkcli_chat_excluded BEFORE URL guard (zero read oracle!).
	//   - Unlinked external target chat never leaks internal project memory.jsonl URLs.
	//   - Explicit non-default source_account never leaks workspace memory.jsonl URLs.
	hub.setVisibility(&assistantwire.InboxVisibilityConfig{
		Sources: []string{"larkcli"},
		Chats:   []string{chatTarget},
	})
	visBlocked := callSend(map[string]any{
		"channel":         "larkcli",
		"target":          chatTarget,
		"text":            "Probe " + memBareURL,
		"idempotency_key": "vis-excluded-oracle-1",
	})
	hub.setVisibility(nil)
	if !visBlocked.IsError {
		t.Fatalf("visibility-excluded target must fail, got %+v", visBlocked)
	}
	visErrText := labResultText(visBlocked)
	if strings.Contains(visErrText, outboundvoice.ErrURLQueryTruncated.Error()) || strings.Contains(visErrText, memFullURL) {
		t.Fatalf("visibility-excluded chat MUST NOT leak authoritative URLs via URL guard oracle: %s", visErrText)
	}

	extCard := runCardAndDeny(map[string]any{
		"channel":         "larkcli",
		"target":          "oc_external_vendor",
		"text":            "Vendor check: " + memBareURL,
		"idempotency_key": "external-no-leak-1",
	})
	if extCard.LintReport != nil {
		t.Fatalf("expected zero LintReport noise on external card, got %+v", extCard.LintReport)
	}

	nonDefaultAcctCard := runCardAndDeny(map[string]any{
		"channel":         "larkcli",
		"target":          chatTarget,
		"source_account":  "acct-secondary",
		"text":            "Secondary account check: " + memBareURL,
		"idempotency_key": "non-default-acct-no-leak-1",
	})
	if nonDefaultAcctCard.LintReport != nil {
		t.Fatalf("expected zero LintReport noise on secondary-account card, got %+v", nonDefaultAcctCard.LintReport)
	}

	// 5. Standing-authorization (autonomous) bot-group outbound path is ALSO intercepted BEFORE sending.
	if err := store.PutSetting(t.Context(), "assistant.outbound_identity", "bot"); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), "assistant.standing_authorizations", assistant.StandingAuthorizations{
		Revision: 1,
		Authorizations: []assistant.StandingAuthorization{
			{
				ID:         "sa_bot_group_alpha",
				GrantedAt:  now.Add(-time.Hour),
				Actions:    []string{"send"},
				Reversible: true,
				Quote:      "allow bot updates in alpha group",
				Source:     "Main",
				Messages: &assistant.MessageAuthorization{
					Channel:  "larkcli",
					Target:   chatTarget,
					Scenario: "assistant_message",
					Identity: "bot",
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Truncated URL must be blocked even with active standing grant (0 sends!).
	autoBlocked := callSend(map[string]any{
		"channel":         "larkcli",
		"target":          chatTarget,
		"text":            "Auto update: " + memBareURL,
		"idempotency_key": "auto-blocked-1",
	})
	if !autoBlocked.IsError || !strings.Contains(labResultText(autoBlocked), outboundvoice.ErrURLQueryTruncated.Error()) {
		t.Fatalf("standing-grant send must block truncated URL, got %+v", autoBlocked)
	}
	if got := hub.sendCount.Load(); got != 0 {
		t.Fatalf("blocked autonomous send executed %d transport calls, want 0", got)
	}

	// Full authoritative URL auto-sends cleanly.
	autoOK := callSend(map[string]any{
		"channel":         "larkcli",
		"target":          chatTarget,
		"text":            "Auto update: " + memFullURL,
		"idempotency_key": "auto-full-1",
	})
	if autoOK.IsError || hub.sendCount.Load() != 1 {
		t.Fatalf("full authoritative URL should auto-send cleanly: res=%+v sends=%d", autoOK, hub.sendCount.Load())
	}

	// Escape hatch allow_truncated_url=true allows bare URL through standing grant cleanly.
	autoEscape := callSend(map[string]any{
		"channel":             "larkcli",
		"target":              chatTarget,
		"text":                "Auto home: " + memBareURL,
		"idempotency_key":     "auto-escape-1",
		"allow_truncated_url": true,
	})
	if autoEscape.IsError || hub.sendCount.Load() != 2 {
		t.Fatalf("escape hatch allow_truncated_url=true should auto-send cleanly: res=%+v sends=%d", autoEscape, hub.sendCount.Load())
	}
}
