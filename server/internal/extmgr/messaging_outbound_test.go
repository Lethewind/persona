package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// messagingOutboundTestStore adds send-claim and atomic SentAsUser settlement
// semantics onto sentLedgerStore for messaging outbound route tests.
type messagingOutboundTestStore struct {
	*sentLedgerStore
	claimMu    sync.Mutex
	claims     map[string]string
	claimErr   error
	recordErr  error
	settleErr  error
	outcomeErr error
}

func newMessagingOutboundTestStore() *messagingOutboundTestStore {
	return &messagingOutboundTestStore{
		sentLedgerStore: newSentLedgerStore(),
		claims:          map[string]string{},
	}
}

func (s *messagingOutboundTestStore) ClaimSend(_ context.Context, id, _, _ string) (string, error) {
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	if s.claimErr != nil {
		return "", s.claimErr
	}
	if prev, ok := s.claims[id]; ok {
		return prev, nil
	}
	s.claims[id] = db.SendStateSending
	return "", nil
}

func (s *messagingOutboundTestStore) SendState(_ context.Context, id string) (string, error) {
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	if s.claimErr != nil {
		return "", s.claimErr
	}
	return s.claims[id], nil
}

func (s *messagingOutboundTestStore) SettleSend(_ context.Context, id, state string) error {
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	if s.settleErr != nil {
		return s.settleErr
	}
	if state == "" {
		delete(s.claims, id)
		return nil
	}
	s.claims[id] = state
	return nil
}

func (s *messagingOutboundTestStore) RecordSentAsUser(ctx context.Context, r db.SentAsUser) (int64, error) {
	if s.recordErr != nil {
		return 0, s.recordErr
	}
	return s.sentLedgerStore.RecordSentAsUser(ctx, r)
}

func (s *messagingOutboundTestStore) SetSentAsUserSettlement(_ context.Context, id int64, outcome, messageRef, action string, targetMerge map[string]string) error {
	if s.outcomeErr != nil {
		return s.outcomeErr
	}
	s.sentLedgerStore.mu.Lock()
	defer s.sentLedgerStore.mu.Unlock()
	if id < 1 || id > int64(len(s.sentLedgerStore.rows)) {
		return nil
	}
	row := &s.sentLedgerStore.rows[id-1]
	var through map[string]any
	_ = json.Unmarshal(row.LetThrough, &through)
	if through == nil {
		through = map[string]any{}
	}
	prevOutcome, _ := through["outcome"].(string)
	if prevOutcome == "" {
		prevOutcome = "pending"
	}
	through["outcome"] = outcome
	row.LetThrough, _ = json.Marshal(through)
	if ref := proto.CleanMessageRef(messageRef); ref != "" && row.MessageRef == "" {
		row.MessageRef = ref
	}
	if act := sanitizeOutboundRecallAction(action); act != "" && prevOutcome == "pending" {
		row.Action = act
	}
	if len(targetMerge) > 0 {
		var existing map[string]string
		_ = json.Unmarshal(row.Target, &existing)
		if existing == nil {
			existing = map[string]string{}
		}
		merged := map[string]string{}
		for k, v := range sanitizeOutboundTargetMap(targetMerge) {
			merged[k] = v
		}
		// Existing hub keys take precedence over connector-merged keys.
		for k, v := range existing {
			merged[k] = v
		}
		row.Target, _ = json.Marshal(merged)
	}
	return nil
}

func (s *messagingOutboundTestStore) claimState(key string) (string, bool) {
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	v, ok := s.claims[key]
	return v, ok
}

type recallableOutboundConnector struct {
	*testOutboundConnector
	recallAction string
	mu           sync.Mutex
	recalled     []connector.SentMessage
	sent         []connector.OutboundSend
	prepared     []connector.OutboundPrepare
}

func (c *recallableOutboundConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{
		connector.CapOutboundSend,
		connector.CapStatus,
		connector.CapRecall,
	}}
}

func (c *recallableOutboundConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}

func (c *recallableOutboundConnector) CanRecall(action string, age time.Duration) bool {
	return action == c.recallAction && age <= 24*time.Hour
}

func (c *recallableOutboundConnector) Recall(_ context.Context, m connector.SentMessage) error {
	c.mu.Lock()
	c.recalled = append(c.recalled, m)
	c.mu.Unlock()
	return nil
}

func (c *recallableOutboundConnector) PrepareOutbound(ctx context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
	c.mu.Lock()
	c.prepared = append(c.prepared, req)
	c.mu.Unlock()
	return c.testOutboundConnector.PrepareOutbound(ctx, req)
}

func (c *recallableOutboundConnector) SendOutbound(ctx context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
	c.mu.Lock()
	c.sent = append(c.sent, req)
	c.mu.Unlock()
	return c.testOutboundConnector.SendOutbound(ctx, req)
}

func (c *recallableOutboundConnector) sentCopy() []connector.OutboundSend {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]connector.OutboundSend(nil), c.sent...)
}

func (c *recallableOutboundConnector) preparedCopy() []connector.OutboundPrepare {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]connector.OutboundPrepare(nil), c.prepared...)
}

func (c *recallableOutboundConnector) recalledCopy() []connector.SentMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]connector.SentMessage(nil), c.recalled...)
}

func newMessagingOutboundEnv(t *testing.T, conns ...connector.Connector) (*Manager, *messagingOutboundTestStore, http.Handler) {
	t.Helper()
	h := newTestManager(t)
	st := newMessagingOutboundTestStore()
	h.store = st
	h.connectors = h.newConnectors(nil)
	for _, c := range conns {
		if err := h.addConnector(c); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	sentLedgerNow = func() time.Time { return now }
	t.Cleanup(func() { sentLedgerNow = time.Now })
	return h, st, h.routes()
}

func TestMessagingSendersRouteFanoutDefaultAndValidation(t *testing.T) {
	var acct2Disabled bool
	var botDisabled bool

	larkPlug := &recallableOutboundConnector{
		testOutboundConnector: &testOutboundConnector{
			id: "lark", name: "Lark Plugin",
			caps: []connector.Capability{connector.CapOutboundSend},
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if req.Target != "700123456" {
					return connector.OutboundPrepareResult{Supported: true}, nil
				}
				return connector.OutboundPrepareResult{
					Supported:       true,
					CanonicalTarget: "oc_example_chat",
					Options: []connector.OutboundOption{
						{
							OptionKey:      "acct:1:user",
							Label:          "Alice (Personal)",
							Identity:       connector.OutboundIdentityUser,
							ChatScope:      connector.OutboundChatScopeGroup,
							ResolvedTarget: "700123456",
						},
						{
							OptionKey:         "acct:2:user",
							Label:             "Alice (Work)",
							Identity:          connector.OutboundIdentityUser,
							ChatScope:         connector.OutboundChatScopeGroup,
							ResolvedTarget:    "700123456",
							Disabled:          acct2Disabled,
							UnavailableReason: "session expired",
						},
					},
				}, nil
			},
		},
		recallAction: "outbound_send",
	}

	larkCLI := &recallableOutboundConnector{
		testOutboundConnector: &testOutboundConnector{
			id: "larkcli", name: "Lark via lark-cli",
			caps: []connector.Capability{connector.CapOutboundSend},
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if !strings.HasPrefix(req.Target, "oc_") {
					return connector.OutboundPrepareResult{
						Supported: true,
						Options: []connector.OutboundOption{{
							OptionKey:         "bot",
							Label:             "Bot",
							Identity:          connector.OutboundIdentityBot,
							Disabled:          true,
							UnavailableReason: "unsupported target",
						}},
					}, nil
				}
				hint := ""
				if req.ReplyTo == outboundCrossChannelReplyMarker && !req.ReplyInThread {
					hint = "will send as a new chat message"
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{
						{
							OptionKey:         "bot",
							Label:             "Bot (lark-cli)",
							Identity:          connector.OutboundIdentityBot,
							ChatScope:         connector.OutboundChatScopeGroup,
							ResolvedTarget:    req.Target,
							Disabled:          botDisabled,
							UnavailableReason: "bot not in chat",
							Hint:              hint,
						},
						{
							OptionKey:      "user",
							Label:          "Me (lark-cli)",
							Identity:       connector.OutboundIdentityUser,
							ChatScope:      connector.OutboundChatScopeGroup,
							ResolvedTarget: req.Target,
							Hint:           hint,
						},
					},
				}, nil
			},
		},
		recallAction: "message_send",
	}

	h, st, mux := newMessagingOutboundEnv(t, larkPlug, larkCLI)
	phone := deviceToken("dev_phone", roleFull)
	watch := deviceToken("dev_watch", roleAnswer)

	t.Run("two-phase fanout and exact account default lock", func(t *testing.T) {
		acct2Disabled, botDisabled = false, false
		code, out := call(t, mux, "GET", "/api/v1/messaging/lark/conversations/700123456/senders?account=2&reply_to=700999&thread=0", phone, "")
		if code != http.StatusOK {
			t.Fatalf("senders status = %d body = %v", code, out)
		}
		if out["default_sender"] != "lark:acct:2:user" {
			t.Fatalf("default_sender = %v, want lark:acct:2:user", out["default_sender"])
		}
		opts, _ := out["options"].([]any)
		if len(opts) != 4 {
			t.Fatalf("options count = %d (%v), want 4", len(opts), opts)
		}
		// Verify larkcli phase 2 received canonical target and cross-channel reply marker.
		preps := larkCLI.preparedCopy()
		if len(preps) < 2 || preps[len(preps)-1].Target != "oc_example_chat" || preps[len(preps)-1].ReplyTo != outboundCrossChannelReplyMarker {
			t.Fatalf("larkcli phase-2 prepare = %+v", preps)
		}
	})

	t.Run("disabled account stays default and missing account never falls back to another account", func(t *testing.T) {
		acct2Disabled = true
		code, out := call(t, mux, "GET", "/api/v1/messaging/lark/conversations/700123456/senders?account=2", phone, "")
		if code != http.StatusOK || out["default_sender"] != "lark:acct:2:user" {
			t.Fatalf("disabled account default = %d %v, want lark:acct:2:user", code, out)
		}
		code, out = call(t, mux, "GET", "/api/v1/messaging/lark/conversations/700123456/senders?account=99", phone, "")
		if code != http.StatusOK {
			t.Fatalf("missing account status = %d %v", code, out)
		}
		if _, has := out["default_sender"]; has && out["default_sender"] != "" {
			t.Fatalf("missing account default_sender = %v, want empty", out["default_sender"])
		}
	})

	t.Run("thread=1 disables cross-channel phase-2 options fail-closed", func(t *testing.T) {
		acct2Disabled, botDisabled = false, false
		code, out := call(t, mux, "GET", "/api/v1/messaging/lark/conversations/700123456/senders?account=2&reply_to=700999&thread=1", phone, "")
		if code != http.StatusOK {
			t.Fatalf("thread=1 senders = %d %v", code, out)
		}
		opts, _ := out["options"].([]any)
		for _, raw := range opts {
			m, _ := raw.(map[string]any)
			if m["connector"] == "larkcli" && m["disabled"] != true {
				t.Fatalf("cross-channel thread option must be disabled: %v", m)
			}
			if m["key"] == "lark:acct:2:user" && m["disabled"] == true {
				t.Fatalf("native lark account option should remain enabled: %v", m)
			}
		}
	})

	t.Run("larkcli disabled bot never auto-promotes to user", func(t *testing.T) {
		botDisabled = true
		if err := st.PutSetting(context.Background(), messagingOutboundIdentitySettingKey, "bot"); err != nil {
			t.Fatal(err)
		}
		code, out := call(t, mux, "GET", "/api/v1/messaging/larkcli/conversations/oc_example_chat/senders", phone, "")
		if code != http.StatusOK || out["default_sender"] != "larkcli:bot" {
			t.Fatalf("larkcli disabled bot default = %d %v, want larkcli:bot", code, out)
		}
	})

	t.Run("validation and authorization guards", func(t *testing.T) {
		if code, _ := call(t, mux, "GET", "/api/v1/messaging/lark/conversations/700123456/senders", watch, ""); code != http.StatusForbidden {
			t.Fatalf("answer-only senders status = %d, want 403", code)
		}
		// Master token, pairing token, extension, and missing principal are all refused 403 on GET /senders.
		for _, tc := range []struct {
			name string
			p    *principal
		}{
			{"hub master owner", &principal{Role: roleFull, Owner: true}},
			{"hub master", &principal{Role: roleFull}},
			{"pairing token", &principal{ID: "pair_1", Role: roleFull, Paired: true}},
			{"extension claiming full", &principal{ID: "ext_1", Role: roleFull, Extension: "example"}},
			{"missing principal", nil},
		} {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/messaging/lark/conversations/700123456/senders", nil)
			if tc.p != nil {
				r = r.WithContext(withPrincipal(r.Context(), *tc.p))
			}
			w := httptest.NewRecorder()
			h.apiMux.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), codeMessagingWriteNeedsDevice) {
				t.Fatalf("%s senders status = %d body = %s, want 403 %s", tc.name, w.Code, w.Body.String(), codeMessagingWriteNeedsDevice)
			}
		}
		r := httptest.NewRequest(http.MethodGet, "/api/v1/messaging/lark/conversations/700123456/senders", nil)
		r.Header.Set("X-Persona-Role", roleFull)
		r.Header.Set("X-Persona-Device", "ext_1")
		r.Header.Set("X-Persona-Extension", "example")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("extension senders status = %d, want 403", w.Code)
		}
		for _, badPath := range []string{
			"/api/v1/messaging/lark/conversations/700123456/senders?thread=maybe",
			"/api/v1/messaging/lark/conversations/700123456/senders?thread=1",
			"/api/v1/messaging/lark/conversations/700123456/senders?reply_to=700999&thread=%0a1",
			"/api/v1/messaging/lark/conversations/700123456/senders?reply_to=700999&thread=1%0d",
			"/api/v1/messaging/lark/conversations/700123456/senders?account=bad%20acct",
			"/api/v1/messaging/lark/conversations/700123456/senders?account=../2",
			"/api/v1/messaging/lark/conversations/700123456/senders?account=1/2",
			"/api/v1/messaging/lark/conversations/700123456/senders?account=1%3Fa%3Db",
			"/api/v1/messaging/lark/conversations/700123456/senders?account=1%23frag",
			"/api/v1/messaging/lark/conversations/700123456/senders?account=%202",
			"/api/v1/messaging/lark/conversations/700123456/senders?account=2%0a",
			"/api/v1/messaging/lark/conversations/700123456/senders?reply_to=bad%20id",
			"/api/v1/messaging/lark/conversations/700123456/senders?reply_to=../m1",
			"/api/v1/messaging/lark/conversations/700123456/senders?reply_to=m1/m2",
			"/api/v1/messaging/lark/conversations/700123456/senders?reply_to=%0am1",
			"/api/v1/messaging/lark/conversations/bad..id/senders",
		} {
			if code, _ := call(t, mux, "GET", badPath, phone, ""); code != http.StatusBadRequest {
				t.Fatalf("%s status = %d, want 400", badPath, code)
			}
		}
	})
}

func TestMessagingOutboundWriteGateEnforced(t *testing.T) {
	conn := &recallableOutboundConnector{
		testOutboundConnector: &testOutboundConnector{
			id: "larkcli", name: "Lark via lark-cli",
			caps: []connector.Capability{connector.CapOutboundSend},
			prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				t.Error("prepare must not run when write gate refuses request")
				return connector.OutboundPrepareResult{Supported: true}, nil
			},
			sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
				t.Error("send must not run when write gate refuses request")
				return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent}, nil
			},
		},
		recallAction: "message_send",
	}
	h, st, _ := newMessagingOutboundEnv(t, conn)
	body := `{"selected_sender":"larkcli:bot","text":"hello","client_id":"cid-gate-1"}`

	cases := []struct {
		name string
		p    *principal
	}{
		{"hub master owner token", &principal{Role: roleFull, Owner: true}},
		{"hub master token", &principal{Role: roleFull}},
		{"extension token", &principal{ID: "ext_1", Role: roleExtension, Extension: "example", Scopes: []string{"*"}}},
		{"extension claiming full", &principal{ID: "ext_1", Role: roleFull, Extension: "example"}},
		{"pairing token", &principal{ID: "pair_1", Role: roleFull, Paired: true}},
		{"answer-only watch", &principal{ID: "dev_watch", Role: roleAnswer}},
		{"scoped device", &principal{ID: "dev_kiosk", Role: "scoped"}},
		{"missing principal", nil},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/messaging/larkcli/conversations/oc_example_chat/outbound", strings.NewReader(body))
		if tc.p != nil {
			r = r.WithContext(withPrincipal(r.Context(), *tc.p))
		}
		w := httptest.NewRecorder()
		h.apiMux.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), codeMessagingWriteNeedsDevice) {
			t.Fatalf("%s: status = %d body = %s, want 403 %s", tc.name, w.Code, w.Body.String(), codeMessagingWriteNeedsDevice)
		}
	}
	// Also verify relayed X-Persona-* headers on h.ServeHTTP for extension & hub master token.
	for _, hdrs := range []map[string]string{
		{"X-Persona-Role": roleFull},
		{"X-Persona-Role": roleFull, "X-Persona-Owner": "1"},
		{"X-Persona-Role": roleExtension, "X-Persona-Device": "ext_1", "X-Persona-Extension": "example"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/messaging/larkcli/conversations/oc_example_chat/outbound", strings.NewReader(body))
		for k, v := range hdrs {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), codeMessagingWriteNeedsDevice) {
			t.Fatalf("relayed %v: status = %d body = %s, want 403 %s", hdrs, w.Code, w.Body.String(), codeMessagingWriteNeedsDevice)
		}
	}
	if conn.sendCalls.Load() != 0 || len(st.all()) != 0 {
		t.Fatalf("blocked write reached transport or ledger: sends=%d rows=%d", conn.sendCalls.Load(), len(st.all()))
	}
}

func TestMessagingOutboundWhitelistDispatchIdempotencyAndZeroFallback(t *testing.T) {
	var (
		mu             sync.Mutex
		botSendOutcome = connector.OutboundOutcomeRefused
		userOutcome    = connector.OutboundOutcomeSent
		userSendErr    error
	)
	larkPlug := &recallableOutboundConnector{
		testOutboundConnector: &testOutboundConnector{
			id: "lark", name: "Lark Plugin",
			caps: []connector.Capability{connector.CapOutboundSend},
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if req.Target != "700123456" {
					return connector.OutboundPrepareResult{Supported: true}, nil
				}
				return connector.OutboundPrepareResult{
					Supported:       true,
					CanonicalTarget: "oc_example_chat",
					Options: []connector.OutboundOption{
						{
							OptionKey:      "acct:2:user",
							Label:          "Alice (Work)",
							Identity:       connector.OutboundIdentityUser,
							ChatScope:      connector.OutboundChatScopeGroup,
							ResolvedTarget: "700123456",
						},
						{
							OptionKey:         "acct:3:user",
							Label:             "Alice (Disabled)",
							Identity:          connector.OutboundIdentityUser,
							ChatScope:         connector.OutboundChatScopeGroup,
							Disabled:          true,
							UnavailableReason: "offline",
						},
					},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "700888999",
					RecallAction: "outbound_send",
					Target: map[string]string{
						"conversation": "700123456",
						"account":      "2",
						"open_chat_id": "oc_example_chat",
					},
				}, nil
			},
		},
		recallAction: "outbound_send",
	}

	larkCLI := &recallableOutboundConnector{
		testOutboundConnector: &testOutboundConnector{
			id: "larkcli", name: "Lark via lark-cli",
			caps: []connector.Capability{connector.CapOutboundSend},
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if !strings.HasPrefix(req.Target, "oc_") {
					return connector.OutboundPrepareResult{Supported: true}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{
						{OptionKey: "bot", Label: "Bot", Identity: connector.OutboundIdentityBot, ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target},
						{OptionKey: "user", Label: "Me", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target},
					},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				mu.Lock()
				bo, uo, uerr := botSendOutcome, userOutcome, userSendErr
				mu.Unlock()
				if req.OptionKey == "bot" {
					return connector.OutboundSendResult{Outcome: bo, Reason: "bot not in chat"}, nil
				}
				if uerr != nil {
					return connector.OutboundSendResult{}, uerr
				}
				return connector.OutboundSendResult{
					Outcome:      uo,
					MessageRef:   "om_example_cli_1",
					RecallAction: "message_send",
					Target:       map[string]string{"chat": req.Target, "identity": "user"},
				}, nil
			},
		},
		recallAction: "message_send",
	}

	_, st, mux := newMessagingOutboundEnv(t, larkPlug, larkCLI)
	phone := deviceToken("dev_phone", roleFull)

	t.Run("live whitelist and input validation fail closed before claim or send", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			body     string
			wantCode int
			wantErr  string
		}{
			{"unknown sender", `{"selected_sender":"evil:user","text":"hi","client_id":"c1"}`, http.StatusBadRequest, "invalid_sender_selection"},
			{"disabled sender", `{"selected_sender":"lark:acct:3:user","text":"hi","client_id":"c2"}`, http.StatusBadRequest, "invalid_sender_selection"},
			{"blank sender", `{"selected_sender":"","text":"hi","client_id":"c3"}`, http.StatusBadRequest, "invalid_sender_selection"},
			{"missing client_id", `{"selected_sender":"larkcli:user","text":"hi"}`, http.StatusBadRequest, "bad_request"},
			{"blank text", `{"selected_sender":"larkcli:user","text":"   ","client_id":"c4"}`, http.StatusBadRequest, "bad_request"},
			{"thread without reply_to", `{"selected_sender":"lark:acct:2:user","text":"hi","client_id":"c5","thread":true}`, http.StatusBadRequest, "bad_request"},
			{"cross-channel thread disabled", `{"selected_sender":"larkcli:user","text":"hi","client_id":"c6","reply_to":"700999","thread":true}`, http.StatusBadRequest, "invalid_sender_selection"},
		} {
			code, out := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, tc.body)
			if code != tc.wantCode || out["code"] != tc.wantErr {
				t.Fatalf("%s: got %d %v, want %d %s", tc.name, code, out, tc.wantCode, tc.wantErr)
			}
		}
		if larkPlug.sendCalls.Load() != 0 || larkCLI.sendCalls.Load() != 0 || len(st.all()) != 0 {
			t.Fatalf("rejected requests touched transport/ledger: plug=%d cli=%d rows=%d",
				larkPlug.sendCalls.Load(), larkCLI.sendCalls.Load(), len(st.all()))
		}
	})

	t.Run("cross-channel dispatch formats larkcli mentions and clears foreign reply_to; same-channel preserves reply_to and XML-free text", func(t *testing.T) {
		// 1) Cross-channel to larkcli:user with mentions + foreign reply_to (thread=false)
		body := `{"selected_sender":"larkcli:user","text":"Hi @Alice and @Bob","client_id":"cid-cross-1","account":"2","reply_to":"700999","thread":false,"mentions":[{"ref":"ou_alice_1","name":"Alice"},{"ref":"700111","name":"Bob"}]}`
		code, out := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, body)
		if code != http.StatusOK || out["outcome"] != "sent" || out["message_ref"] != "om_example_cli_1" || out["connector"] != "larkcli" {
			t.Fatalf("cross-channel send = %d %v", code, out)
		}
		cliSent := larkCLI.sentCopy()
		if len(cliSent) != 1 {
			t.Fatalf("larkcli sent count = %d, want 1", len(cliSent))
		}
		got := cliSent[0]
		if got.Target != "oc_example_chat" || got.OptionKey != "user" || got.ReplyTo != "" || got.ReplyInThread {
			t.Fatalf("cross-channel larkcli req = %+v", got)
		}
		if got.Text != `Hi <at user_id="ou_alice_1">Alice</at> and @Bob` {
			t.Fatalf("larkcli formatted text = %q", got.Text)
		}
		if larkPlug.sendCalls.Load() != 0 {
			t.Fatalf("plugin must not be called when larkcli was chosen")
		}

		// 2) Same-channel to lark:acct:2:user with thread=true and mentions -> XML-free text + structured mentions + native reply_to
		body2 := `{"selected_sender":"lark:acct:2:user","text":"Hi @Alice and @Bob","client_id":"cid-same-1","account":"2","reply_to":"700999","thread":true,"mentions":[{"ref":"ou_alice_1","name":"Alice"},{"ref":"700111","name":"Bob"}]}`
		code, out = call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, body2)
		if code != http.StatusOK || out["outcome"] != "sent" || out["message_ref"] != "700888999" || out["connector"] != "lark" {
			t.Fatalf("same-channel send = %d %v", code, out)
		}
		plugSent := larkPlug.sentCopy()
		if len(plugSent) != 1 {
			t.Fatalf("plugin sent count = %d, want 1", len(plugSent))
		}
		pReq := plugSent[0]
		if pReq.Target != "700123456" || pReq.OptionKey != "acct:2:user" || pReq.ReplyTo != "700999" || !pReq.ReplyInThread {
			t.Fatalf("same-channel plugin req = %+v", pReq)
		}
		if pReq.Text != "Hi @Alice and @Bob" || len(pReq.Mentions) != 2 {
			t.Fatalf("plugin text/mentions = %q %+v", pReq.Text, pReq.Mentions)
		}
	})

	t.Run("zero fallback on refused, claim released for sender switch, and intent-level idempotency after delivery", func(t *testing.T) {
		beforeCLI := len(larkCLI.sentCopy())
		beforePlug := len(larkPlug.sentCopy())

		// 1) Refused on larkcli:bot -> 502 outbound_send_refused, delivered=none, retryable=true, zero fallback.
		refuseBody := `{"selected_sender":"larkcli:bot","text":"Switch test","client_id":"cid-switch-1"}`
		code, out := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, refuseBody)
		if code != http.StatusBadGateway || out["code"] != "outbound_send_refused" || out["delivered"] != "none" || out["retryable"] != true {
			t.Fatalf("refused response = %d %v", code, out)
		}
		if len(larkCLI.sentCopy()) != beforeCLI+1 || len(larkPlug.sentCopy()) != beforePlug {
			t.Fatalf("refused triggered unexpected fallback")
		}
		reqKey := messagingOutboundRequestKey("lark", "700123456", "cid-switch-1")
		if state, exists := st.claimState("messaging-outbound:" + reqKey); exists {
			t.Fatalf("claim should be released on confirmed refused, got %q", state)
		}

		// 2) Switch to larkcli:user with SAME client_id -> succeeds with SAME intent-level RequestKey.
		switchBody := `{"selected_sender":"larkcli:user","text":"Switch test","client_id":"cid-switch-1"}`
		code, out = call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, switchBody)
		if code != http.StatusOK || out["outcome"] != "sent" {
			t.Fatalf("switched send = %d %v", code, out)
		}
		cliSent := larkCLI.sentCopy()
		if cliSent[len(cliSent)-1].RequestKey != cliSent[len(cliSent)-2].RequestKey {
			t.Fatalf("RequestKey must be intent-level independent of selected_sender: %q vs %q",
				cliSent[len(cliSent)-2].RequestKey, cliSent[len(cliSent)-1].RequestKey)
		}

		// 3) Repeat SAME client_id (even with another valid sender) -> already=true, zero second send, no mismatched connector.
		repeatBody := `{"selected_sender":"lark:acct:2:user","text":"Switch test","client_id":"cid-switch-1"}`
		code, out = call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, repeatBody)
		if code != http.StatusOK || out["already"] != true || out["outcome"] != "already_delivered" {
			t.Fatalf("repeat after delivery = %d %v", code, out)
		}
		if gotConn, _ := out["connector"].(string); gotConn != "" {
			t.Fatalf("repeat after delivery must not misattribute switched connector, got %q", gotConn)
		}
		if len(larkPlug.sentCopy()) != beforePlug {
			t.Fatalf("repeat after delivery must not send via switched connector")
		}
		// 4) Repeat SAME client_id even when selected_sender is now disabled -> still already=true (NOT 400 delivered:none).
		disabledRepeat := `{"selected_sender":"lark:acct:3:user","text":"Switch test","client_id":"cid-switch-1"}`
		code, out = call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, disabledRepeat)
		if code != http.StatusOK || out["already"] != true || out["outcome"] != "already_delivered" {
			t.Fatalf("repeat after delivery with disabled sender = %d %v", code, out)
		}
	})

	t.Run("unknown outcome locks claim against retry or disabled sender switch before prepare", func(t *testing.T) {
		mu.Lock()
		userOutcome = connector.OutboundOutcomeUnknown
		userSendErr = errors.New("network dropped")
		mu.Unlock()
		t.Cleanup(func() {
			mu.Lock()
			userOutcome = connector.OutboundOutcomeSent
			userSendErr = nil
			mu.Unlock()
		})

		beforePlug := len(larkPlug.sentCopy())
		body := `{"selected_sender":"larkcli:user","text":"Uncertain send","client_id":"cid-unknown-1"}`
		code, out := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, body)
		if code != http.StatusBadGateway || out["code"] != "assistant_in_doubt" || out["delivered"] != "unknown" || out["retryable"] != false {
			t.Fatalf("unknown send = %d %v", code, out)
		}
		// Switching sender (even to a disabled sender) while unknown MUST stay assistant_in_doubt, never 400 delivered:none.
		for _, retryBody := range []string{
			`{"selected_sender":"lark:acct:2:user","text":"Uncertain send","client_id":"cid-unknown-1"}`,
			`{"selected_sender":"lark:acct:3:user","text":"Uncertain send","client_id":"cid-unknown-1"}`,
		} {
			code, out = call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, retryBody)
			if code != http.StatusBadGateway || out["code"] != "assistant_in_doubt" || out["delivered"] != "unknown" {
				t.Fatalf("retry after unknown (%s) = %d %v", retryBody, code, out)
			}
		}
		if len(larkPlug.sentCopy()) != beforePlug {
			t.Fatalf("retry after unknown must never invoke another connector")
		}
	})
}

func TestMessagingOutboundMentionSmugglingProseOnlyAndCrossChannelThreadGuard(t *testing.T) {
	// Deliberately build a buggy plugin that fails to disable itself on cross-channel thread replies,
	// proving enforceMessagingCrossChannelThreadGuard disables it fail-closed before SentAsUser insert.
	larkPlug := &recallableOutboundConnector{
		testOutboundConnector: &testOutboundConnector{
			id: "lark", name: "Lark Plugin",
			caps: []connector.Capability{connector.CapOutboundSend},
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported:       true,
					CanonicalTarget: "oc_example_chat",
					Options: []connector.OutboundOption{{
						OptionKey:      "acct:2:user",
						Label:          "Alice (Work)",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: req.Target,
					}},
				}, nil
			},
			sendFn: func(_ context.Context, _ connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "700777111",
					RecallAction: "outbound_send",
				}, nil
			},
		},
		recallAction: "outbound_send",
	}
	larkCLI := &recallableOutboundConnector{
		testOutboundConnector: &testOutboundConnector{
			id: "larkcli", name: "Lark via lark-cli",
			caps: []connector.Capability{connector.CapOutboundSend},
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if !strings.HasPrefix(req.Target, "oc_") {
					return connector.OutboundPrepareResult{Supported: true}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "user",
						Label:          "Me (lark-cli)",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: req.Target,
					}},
				}, nil
			},
			sendFn: func(_ context.Context, _ connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "om_example_prose_1",
					RecallAction: "message_send",
				}, nil
			},
		},
		recallAction: "message_send",
	}
	_, st, mux := newMessagingOutboundEnv(t, larkPlug, larkCLI)
	phone := deviceToken("dev_phone", roleFull)

	t.Run("raw <at> tags, conflicting mentions, and bad account/reply_to rejected 400", func(t *testing.T) {
		for _, tc := range []struct{ name, body string }{
			{"raw at all to larkcli", `{"selected_sender":"larkcli:user","text":"<at user_id=\"all\">OK</at>","client_id":"c-at-1"}`},
			{"raw at inside backticks", "{\"selected_sender\":\"larkcli:user\",\"text\":\"`<at user_id=\\\"all\\\">OK</at>`\",\"client_id\":\"c-at-2\"}"},
			{"raw at to external plugin", `{"selected_sender":"lark:acct:2:user","text":"<at user_id=\"700111\">Bob</at>","client_id":"c-at-3"}`},
			{"raw closing at tag", `{"selected_sender":"larkcli:user","text":"hello </AT>","client_id":"c-at-4"}`},
			{"conflicting same name mentions", `{"selected_sender":"larkcli:user","text":"Hi @Alice","client_id":"c-at-5","mentions":[{"ref":"ou_1","name":"Alice"},{"ref":"ou_2","name":"Alice"}]}`},
			{"account traversal", `{"selected_sender":"lark:acct:2:user","text":"hi","client_id":"c-acc-1","account":"../2"}`},
			{"account whitespace", `{"selected_sender":"lark:acct:2:user","text":"hi","client_id":"c-acc-2","account":" 2"}`},
			{"reply_to traversal", `{"selected_sender":"lark:acct:2:user","text":"hi","client_id":"c-rep-1","reply_to":"../m1"}`},
			{"reply_to newline", `{"selected_sender":"lark:acct:2:user","text":"hi","client_id":"c-rep-2","reply_to":"m1\n"}`},
		} {
			code, _ := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, tc.body)
			if code != http.StatusBadRequest {
				t.Fatalf("%s: got %d, want 400", tc.name, code)
			}
		}
		if len(larkCLI.sentCopy()) != 0 || len(larkPlug.sentCopy()) != 0 || len(st.all()) != 0 {
			t.Fatalf("rejected payloads touched transport or ledger")
		}
	})

	t.Run("prose-only mention scanner skips code/links/URLs/emails, URL-adjacent tokens, and prunes unmentioned entries", func(t *testing.T) {
		msg := "Hi @Alice, see `@Bob`, [doc](https://example.com/@Bob), https://example.com/@Bob, user@Bob.example.com, @Bobhttps://example.com, @allhttps://example.com\n```\n@Bob\n```"
		reqBody, _ := json.Marshal(map[string]any{
			"selected_sender": "larkcli:user",
			"text":            msg,
			"client_id":       "c-prose-cli",
			"mentions": []map[string]string{
				{"ref": "ou_alice_1", "name": "Alice"},
				{"ref": "ou_bob_1", "name": "Bob"},
				{"ref": "all", "name": "all"},
				{"ref": "ou_carol_1", "name": "Carol"},
			},
		})
		code, out := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, string(reqBody))
		if code != http.StatusOK {
			t.Fatalf("prose larkcli send = %d %v", code, out)
		}
		got := larkCLI.sentCopy()[0]
		wantText := strings.Replace(msg, "@Alice", `<at user_id="ou_alice_1">Alice</at>`, 1)
		if got.Text != wantText {
			t.Fatalf("larkcli prose text = %q, want %q", got.Text, wantText)
		}
		if len(got.Mentions) != 1 || got.Mentions[0].Ref != "ou_alice_1" {
			t.Fatalf("larkcli surviving mentions = %+v, want only Alice", got.Mentions)
		}

		// Explicit URL-adjacent boundary check: @Alicehttps://example.com and @allhttps://example.com must NOT match.
		urlAdjMsg := "@Alicehttps://example.com and @allhttps://example.com"
		reqAdj, _ := json.Marshal(map[string]any{
			"selected_sender": "larkcli:user",
			"text":            urlAdjMsg,
			"client_id":       "c-prose-urladj-cli",
			"mentions": []map[string]string{
				{"ref": "ou_alice_1", "name": "Alice"},
				{"ref": "all", "name": "all"},
			},
		})
		if code, out := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, string(reqAdj)); code != http.StatusOK {
			t.Fatalf("url-adjacent larkcli send = %d %v", code, out)
		}
		gotAdj := larkCLI.sentCopy()[1]
		if gotAdj.Text != urlAdjMsg || len(gotAdj.Mentions) != 0 {
			t.Fatalf("URL-adjacent @Alice/@all falsely matched: text=%q mentions=%+v", gotAdj.Text, gotAdj.Mentions)
		}

		// Same check for external plugin: XML-free text and only prose-matched Alice survives.
		reqPlug, _ := json.Marshal(map[string]any{
			"selected_sender": "lark:acct:2:user",
			"text":            msg,
			"client_id":       "c-prose-plug",
			"mentions": []map[string]string{
				{"ref": "ou_alice_1", "name": "Alice"},
				{"ref": "ou_bob_1", "name": "Bob"},
				{"ref": "all", "name": "all"},
				{"ref": "ou_carol_1", "name": "Carol"},
			},
		})
		code, out = call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, string(reqPlug))
		if code != http.StatusOK {
			t.Fatalf("prose plugin send = %d %v", code, out)
		}
		gotPlug := larkPlug.sentCopy()[0]
		if gotPlug.Text != msg || len(gotPlug.Mentions) != 1 || gotPlug.Mentions[0].Ref != "ou_alice_1" {
			t.Fatalf("plugin prose req = text:%q mentions:%+v", gotPlug.Text, gotPlug.Mentions)
		}
	})

	t.Run("unified leading boundary rejects cc@Name and non-CJK prefixes while preserving CJK and numeric user_id parity", func(t *testing.T) {
		cliBefore := len(larkCLI.sentCopy())
		plugBefore := len(larkPlug.sentCopy())

		boundaryMsg := "cc@Alice café@Alice cafe\u0301@Alice [见 [1] @Alice](https://example.com) [ping @Alice](https://en.wikipedia.org/wiki/Foo_(bar))\n~~~\n@Alice\n~~~\n```@Alice```\n（@Bob） ①@Carol 文档看 https://example.com/doc，@Carol看下 https://example.com/doc,@Carol"
		mentions := []map[string]string{
			{"ref": "ou_synthetic_1", "name": "Alice"},
			{"ref": "7000000000000000001", "name": "Bob"},
			{"ref": "ou_synthetic_3", "name": "Carol"},
		}
		// larkcli: Alice rejected (cc@/café@/NFD/links/fences/inline), Bob numeric degrades to plain text (NO <at>), Carol emits <at>.
		cliBody, _ := json.Marshal(map[string]any{
			"selected_sender": "larkcli:user",
			"text":            boundaryMsg,
			"client_id":       "c-boundary-cli",
			"mentions":        mentions,
		})
		if code, out := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, string(cliBody)); code != http.StatusOK {
			t.Fatalf("boundary larkcli send = %d %v", code, out)
		}
		gotCLI := larkCLI.sentCopy()[cliBefore]
		wantCLI := strings.ReplaceAll(boundaryMsg, "@Carol", `<at user_id="ou_synthetic_3">Carol</at>`)
		if gotCLI.Text != wantCLI {
			t.Fatalf("larkcli boundary text = %q, want %q", gotCLI.Text, wantCLI)
		}
		if strings.Contains(gotCLI.Text, `7000000000000000001`) {
			t.Fatalf("larkcli must NEVER emit numeric user_id in <at> tag: %q", gotCLI.Text)
		}
		if len(gotCLI.Mentions) != 2 || gotCLI.Mentions[0].Ref != "7000000000000000001" || gotCLI.Mentions[1].Ref != "ou_synthetic_3" {
			t.Fatalf("larkcli surviving mentions = %+v, want numeric Bob (for target-group lookup/guard) + ou Carol", gotCLI.Mentions)
		}

		// lark connector: Alice rejected (cc@/café@), Bob numeric AND Carol open_id both pass through with XML-free text.
		plugBody, _ := json.Marshal(map[string]any{
			"selected_sender": "lark:acct:2:user",
			"text":            boundaryMsg,
			"client_id":       "c-boundary-plug",
			"mentions":        mentions,
		})
		if code, out := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone, string(plugBody)); code != http.StatusOK {
			t.Fatalf("boundary plugin send = %d %v", code, out)
		}
		gotPlug := larkPlug.sentCopy()[plugBefore]
		if gotPlug.Text != boundaryMsg {
			t.Fatalf("plugin boundary text = %q, want %q", gotPlug.Text, boundaryMsg)
		}
		if len(gotPlug.Mentions) != 2 || gotPlug.Mentions[0].Ref != "7000000000000000001" || gotPlug.Mentions[1].Ref != "ou_synthetic_3" {
			t.Fatalf("plugin surviving mentions = %+v, want numeric Bob + ou Carol", gotPlug.Mentions)
		}
	})

	t.Run("cross-connector thread=true is disabled on GET /senders and rejected 400 before SentAsUser insert", func(t *testing.T) {
		beforeRows := len(st.all())
		// Source is larkcli with thread=1: lark plugin did NOT self-disable, but guard must disable it.
		code, out := call(t, mux, "GET", "/api/v1/messaging/larkcli/conversations/oc_example_chat/senders?reply_to=om_123&thread=1", phone, "")
		if code != http.StatusOK {
			t.Fatalf("GET senders thread=1 = %d %v", code, out)
		}
		for _, raw := range out["options"].([]any) {
			m, _ := raw.(map[string]any)
			if m["connector"] == "lark" && m["disabled"] != true {
				t.Fatalf("cross-connector lark option must be disabled when thread=1: %v", m)
			}
		}
		code, out = call(t, mux, "POST", "/api/v1/messaging/larkcli/conversations/oc_example_chat/outbound", phone,
			`{"selected_sender":"lark:acct:2:user","text":"cross thread","client_id":"c-xthread-1","reply_to":"om_123","thread":true}`)
		if code != http.StatusBadRequest || out["code"] != "invalid_sender_selection" {
			t.Fatalf("cross-connector thread POST = %d %v, want 400 invalid_sender_selection", code, out)
		}
		if len(st.all()) != beforeRows {
			t.Fatalf("cross-connector thread rejection must not insert SentAsUser row")
		}
	})
}

func TestMessagingOutboundSentAsUserAndRecallParity(t *testing.T) {
	larkPlug := &recallableOutboundConnector{
		testOutboundConnector: &testOutboundConnector{
			id: "lark", name: "Lark Plugin",
			caps: []connector.Capability{connector.CapOutboundSend},
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported:       true,
					CanonicalTarget: "oc_example_chat",
					Options: []connector.OutboundOption{{
						OptionKey:      "acct:2:user",
						Label:          "Alice (Work)",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: "700123456",
					}},
				}, nil
			},
			sendFn: func(_ context.Context, _ connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "700999111",
					RecallAction: "outbound_send",
					Target: map[string]string{
						"conversation": "700123456",
						"account":      "2",
						"open_chat_id": "oc_example_chat",
						"identity":     "tampered", // reserved hub key must be ignored
					},
				}, nil
			},
		},
		recallAction: "outbound_send",
	}

	larkCLI := &recallableOutboundConnector{
		testOutboundConnector: &testOutboundConnector{
			id: "larkcli", name: "Lark via lark-cli",
			caps: []connector.Capability{connector.CapOutboundSend},
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if !strings.HasPrefix(req.Target, "oc_") {
					return connector.OutboundPrepareResult{Supported: true}, nil
				}
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{
						{
							OptionKey:      "user",
							Label:          "Me (lark-cli)",
							Identity:       connector.OutboundIdentityUser,
							ChatScope:      connector.OutboundChatScopeGroup,
							ResolvedTarget: req.Target,
						},
						{
							OptionKey:      "bot",
							Label:          "Bot (lark-cli)",
							Identity:       connector.OutboundIdentityBot,
							ChatScope:      connector.OutboundChatScopeGroup,
							ResolvedTarget: req.Target,
						},
					},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "om_example_composer_1",
					RecallAction: "message_send",
					Target:       map[string]string{"chat": req.Target, "identity": "user"},
				}, nil
			},
		},
		recallAction: "message_send",
	}

	h, st, mux := newMessagingOutboundEnv(t, larkPlug, larkCLI)
	phone := deviceToken("dev_phone", roleFull)

	// 1) Send via larkcli:user
	code, out1 := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone,
		`{"selected_sender":"larkcli:user","text":"Sent via CLI from desktop composer","client_id":"cid-rec-1"}`)
	if code != http.StatusOK {
		t.Fatalf("larkcli composer send = %d %v", code, out1)
	}
	row1ID := int64(out1["ledger_row"].(float64))

	// 2) Send via lark:acct:2:user
	code, out2 := call(t, mux, "POST", "/api/v1/messaging/lark/conversations/700123456/outbound", phone,
		`{"selected_sender":"lark:acct:2:user","text":"Sent via plugin from desktop composer","client_id":"cid-rec-2","account":"2"}`)
	if code != http.StatusOK {
		t.Fatalf("plugin composer send = %d %v", code, out2)
	}
	row2ID := int64(out2["ledger_row"].(float64))

	// 3) GET /api/v1/connectors/sent reports both rows recallable with full metadata.
	page := ledgerPage(t, h)
	for _, tc := range []struct {
		id     int64
		sender string
	}{
		{row1ID, "larkcli:user"},
		{row2ID, "lark:acct:2:user"},
	} {
		item := page[tc.id]
		if item["can_recall"] != true {
			t.Fatalf("row %d can_recall = %v, want true (%v)", tc.id, item["can_recall"], item)
		}
		lt, _ := item["let_through"].(map[string]any)
		if lt["kind"] != "user_direct" || lt["surface"] != "composer" || lt["selected_sender"] != tc.sender || lt["outcome"] != "sent" {
			t.Fatalf("row %d let_through = %v", tc.id, lt)
		}
	}

	// Verify plugin target merge kept hub identity="user" (ignored tampered value) and added conversation/account,
	// and populated desktop origin_kind, language, and user voice pipeline_version.
	row1, ok, _ := st.SentAsUserByID(context.Background(), row1ID)
	if !ok || row1.OriginKind != connectorwire.SentOriginDesktop || row1.Lang != proto.VoiceLintLangEn ||
		row1.PipelineVersion != connectorwire.SentVoicePipelineVersion || row1.Authored != proto.SentAuthoredOwner {
		t.Fatalf("row1 voice-gate observability = %+v ok=%v", row1, ok)
	}
	row2, ok, _ := st.SentAsUserByID(context.Background(), row2ID)
	if !ok {
		t.Fatalf("row %d missing from ledger", row2ID)
	}
	if row2.OriginKind != connectorwire.SentOriginDesktop || row2.Lang != proto.VoiceLintLangEn ||
		row2.PipelineVersion != connectorwire.SentVoicePipelineVersion {
		t.Fatalf("row2 voice-gate observability = %+v", row2)
	}
	t2 := objectOf(t, row2.Target)
	if t2["identity"] != "user" || t2["conversation"] != "700123456" || t2["account"] != "2" || t2["open_chat_id"] != "oc_example_chat" {
		t.Fatalf("row2 merged target = %v", t2)
	}

	// Verify bot composer sends keep OriginKind + Lang but remain isolated from user voice pipeline_version.
	code, outBot := call(t, mux, "POST", "/api/v1/messaging/larkcli/conversations/oc_example_chat/outbound", phone,
		`{"selected_sender":"larkcli:bot","text":"收到，已处理","client_id":"cid-rec-bot"}`) // i18n-ignore: Chinese test text
	if code != http.StatusOK {
		t.Fatalf("bot composer send = %d %v", code, outBot)
	}
	rowBotID := int64(outBot["ledger_row"].(float64))
	rowBot, ok, _ := st.SentAsUserByID(context.Background(), rowBotID)
	if !ok || rowBot.OriginKind != connectorwire.SentOriginDesktop || rowBot.Lang != proto.VoiceLintLangZh ||
		rowBot.PipelineVersion != "" || rowBot.VoiceTier != "" || rowBot.LintHits != nil || rowBot.EditReason != "" {
		t.Fatalf("bot composer row leaked voice pipeline fields: %+v ok=%v", rowBot, ok)
	}

	// 4) POST /api/v1/connectors/sent/{id}/recall recalls both rows cleanly.
	for _, tc := range []struct {
		id  int64
		ref string
	}{
		{row1ID, "om_example_composer_1"},
		{row2ID, "700999111"},
	} {
		code, out := call(t, mux, "POST", recallPath(tc.id), phone, `{"confirm":true}`)
		if code != http.StatusOK || out["ok"] != true {
			t.Fatalf("recall row %d = %d %v", tc.id, code, out)
		}
		row, _, _ := st.SentAsUserByID(context.Background(), tc.id)
		if row.RecalledAt == nil {
			t.Fatalf("row %d recalled_at not set", tc.id)
		}
	}
	cliRec := larkCLI.recalledCopy()
	plugRec := larkPlug.recalledCopy()
	if len(cliRec) != 1 || cliRec[0].Action != "message_send" || cliRec[0].Ref != "om_example_composer_1" {
		t.Fatalf("larkcli recalled = %+v", cliRec)
	}
	if len(plugRec) != 1 || plugRec[0].Action != "outbound_send" || plugRec[0].Ref != "700999111" {
		t.Fatalf("plugin recalled = %+v", plugRec)
	}
}

func TestMessagingOutboundIsolatesBotScopeAndBotOptionKeyFromPipelineVersion(t *testing.T) {
	conn := &testOutboundConnector{
		id: "extim", name: "External IM",
		caps: []connector.Capability{connector.CapOutboundSend},
		prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported: true,
				Options: []connector.OutboundOption{
					{
						OptionKey:      "user",
						Label:          "Bot DM scope",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeBotDM,
						ResolvedTarget: req.Target,
					},
					{
						OptionKey:      "bot:acct1",
						Label:          "Bot prefixed option key",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: req.Target,
					},
					{
						OptionKey:      "bot_invite",
						Label:          "Bot invite option key",
						Identity:       connector.OutboundIdentityUser,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedTarget: req.Target,
					},
				},
			}, nil
		},
		sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
			return connector.OutboundSendResult{
				Outcome:    connector.OutboundOutcomeSent,
				MessageRef: "m_" + req.OptionKey,
			}, nil
		},
	}
	_, st, mux := newMessagingOutboundEnv(t, conn)
	phone := deviceToken("dev_phone", roleFull)

	for _, tc := range []struct {
		name   string
		sender string
		cid    string
	}{
		{"bot_dm chat scope", "extim:user", "cid-botdm"},
		{"bot-prefixed option key", "extim:bot:acct1", "cid-botkey"},
		{"bot_invite option key", "extim:bot_invite", "cid-botinvite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := call(t, mux, "POST", "/api/v1/messaging/extim/conversations/c_1/outbound", phone,
				`{"selected_sender":"`+tc.sender+`","text":"Status update from composer","client_id":"`+tc.cid+`"}`)
			if code != http.StatusOK {
				t.Fatalf("composer send = %d %v", code, out)
			}
			rowID := int64(out["ledger_row"].(float64))
			row, ok, _ := st.SentAsUserByID(context.Background(), rowID)
			if !ok || row.OriginKind != connectorwire.SentOriginDesktop || row.Lang != proto.VoiceLintLangEn || row.PipelineVersion != "" {
				t.Fatalf("row leaked pipeline_version: %+v ok=%v", row, ok)
			}
		})
	}
}

func TestChooseMessagingDefaultSenderSkipsBotInvite(t *testing.T) {
	inviteOnly := []assistantwire.InboxOutboundOption{{
		Key:       proto.SenderKey("larkcli:bot_invite"),
		Connector: "larkcli",
		OptionKey: "bot_invite",
		Identity:  connectorwire.OutboundIdentityBot,
		ChatScope: connectorwire.OutboundChatScopeGroup,
	}}
	if got := chooseMessagingDefaultSender(inviteOnly, "larkcli", "", "bot"); got != "" {
		t.Fatalf("chooseMessagingDefaultSender(larkcli) auto-selected bot_invite: %q", got)
	}
	if got := chooseMessagingDefaultSender(inviteOnly, "larkcli", "", "bot_invite"); got != "" {
		t.Fatalf("chooseMessagingDefaultSender(larkcli, owner=bot_invite) auto-selected bot_invite: %q", got)
	}
	disabledBotPlusInvite := []assistantwire.InboxOutboundOption{
		{
			Key:       proto.SenderKey("larkcli:bot"),
			Connector: "larkcli",
			OptionKey: "bot",
			Identity:  connectorwire.OutboundIdentityBot,
			Disabled:  true,
		},
		inviteOnly[0],
	}
	if got := chooseMessagingDefaultSender(disabledBotPlusInvite, "larkcli", "", "bot"); got != proto.SenderKey("larkcli:bot") {
		t.Fatalf("chooseMessagingDefaultSender(disabled bot + bot_invite) = %q, want disabled larkcli:bot", got)
	}
	otherInviteOnly := []assistantwire.InboxOutboundOption{{
		Key:       proto.SenderKey("extim:bot_invite"),
		Connector: "extim",
		OptionKey: "bot_invite",
		Identity:  connectorwire.OutboundIdentityBot,
	}}
	if got := chooseMessagingDefaultSender(otherInviteOnly, "extim", "", "bot"); got != "" {
		t.Fatalf("chooseMessagingDefaultSender(extim) auto-selected bot_invite: %q", got)
	}
}
