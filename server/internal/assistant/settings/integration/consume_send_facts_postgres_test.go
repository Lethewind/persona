package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type sendFactsRelayCall struct {
	SessionID string
	Text      string
}

type sendFactsPgHub struct {
	*guidedPgHub
	sfMu              sync.Mutex
	notifyLogs        []string
	outboundSends     []assistantwire.InboxOutboundSendParams
	legacyReplies     []string
	legacyReplyParams []map[string]any
	relays            []sendFactsRelayCall
	relayErrFor       map[string]error
	cardUpdates       map[string][]proto.Interaction
	prepareScope      map[string]connectorwire.OutboundChatScope
	prepareOpts       map[string][]assistantwire.InboxOutboundOption
	helloModels       assistantwire.HubModels
	nextMsgSeq        atomic.Int32
}

func newSendFactsPgHub() *sendFactsPgHub {
	base := newGuidedPgHub()
	base.sessions["server"] = append(base.sessions["server"],
		proto.Session{SessionID: "dir_leader", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "bypassPermissions"},
		proto.Session{SessionID: "space_lead", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "bypassPermissions"},
		proto.Session{SessionID: "side-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "bypassPermissions"},
	)
	return &sendFactsPgHub{
		guidedPgHub:  base,
		cardUpdates:  map[string][]proto.Interaction{},
		prepareScope: map[string]connectorwire.OutboundChatScope{},
		prepareOpts:  map[string][]assistantwire.InboxOutboundOption{},
		relayErrFor:  map[string]error{},
	}
}

func (h *sendFactsPgHub) Hello(ctx context.Context) (assistant.Hello, error) {
	out, err := h.guidedPgHub.Hello(ctx)
	if err != nil {
		return out, err
	}
	h.sfMu.Lock()
	m := h.helloModels
	h.sfMu.Unlock()
	if m.AI.BaseURL != "" {
		out.Models = m
	}
	return out, nil
}

func (h *sendFactsPgHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	raw, _ := json.Marshal(req.Notification)
	h.sfMu.Lock()
	h.notifyLogs = append(h.notifyLogs, string(raw))
	h.sfMu.Unlock()
	return assistant.NotifyResult{}, nil
}

func (h *sendFactsPgHub) Tell(event string, payload any) error {
	if event == assistantwire.EventFleetInteraction {
		if fi, ok := payload.(assistantwire.FleetInteraction); ok && fi.Interaction.ID != "" {
			h.sfMu.Lock()
			h.cardUpdates[fi.Interaction.ID] = append(h.cardUpdates[fi.Interaction.ID], fi.Interaction)
			h.sfMu.Unlock()
		}
	}
	return h.guidedPgHub.Tell(event, payload)
}

func (h *sendFactsPgHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistantwire.DeviceSessionSend, assistantwire.DeviceSessionSendOnce, assistantwire.DeviceAssistantSend:
		var p struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.sfMu.Lock()
		h.relays = append(h.relays, sendFactsRelayCall{SessionID: p.SessionID, Text: p.Text})
		retErr := h.relayErrFor[p.SessionID]
		h.sfMu.Unlock()
		if retErr != nil {
			return nil, retErr
		}
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return h.guidedPgHub.DeviceCall(ctx, call)
	}
}

func (h *sendFactsPgHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.AppID != assistantwire.AppInbox {
		return json.RawMessage(`{}`), nil
	}
	switch call.Method {
	case assistantwire.InboxConfigMethod:
		return json.Marshal(assistantwire.InboxConfig{})
	case "sources":
		return json.Marshal(map[string]any{"sources": []assistantwire.InboxSource{{ID: "lark", Name: "Lark"}, {ID: "larkcli", Name: "Lark CLI"}}})
	case assistantwire.InboxMessagePolicy:
		return json.Marshal(map[string]any{"sender_identity": true})
	case assistantwire.InboxReply, "reply":
		var p map[string]any
		_ = json.Unmarshal(call.Params, &p)
		h.sfMu.Lock()
		h.legacyReplies = append(h.legacyReplies, fmt.Sprintf("%v", p["text"]))
		h.legacyReplyParams = append(h.legacyReplyParams, p)
		h.sfMu.Unlock()
		return json.Marshal(map[string]any{"message_ref": fmt.Sprintf("om_legacy_%d", h.nextMsgSeq.Add(1))})
	case assistantwire.InboxOutboundPrepare:
		var p assistantwire.InboxOutboundPrepareParams
		_ = json.Unmarshal(call.Params, &p)
		h.sfMu.Lock()
		scope := h.prepareScope[p.Target]
		customOpts := h.prepareOpts[p.Target]
		h.sfMu.Unlock()
		if len(customOpts) > 0 {
			return json.Marshal(assistantwire.InboxOutboundPrepareResult{
				HasCapOutboundSend: true,
				Options:            customOpts,
			})
		}
		if scope == "" {
			scope = connectorwire.OutboundChatScopeGroup
		}
		return json.Marshal(assistantwire.InboxOutboundPrepareResult{
			HasCapOutboundSend: true,
			Options: []assistantwire.InboxOutboundOption{
				{
					Key:            proto.SenderKey("larkcli:user"),
					Connector:      "larkcli",
					OptionKey:      "user",
					Label:          "You (larkcli)",
					Identity:       connectorwire.OutboundIdentityUser,
					ChatScope:      scope,
					DispatchTarget: p.Target,
					ResolvedTarget: p.Target,
					ResolvedName:   "Test Chat",
				},
			},
		})
	case assistantwire.InboxOutboundSend:
		var p assistantwire.InboxOutboundSendParams
		_ = json.Unmarshal(call.Params, &p)
		h.sfMu.Lock()
		h.outboundSends = append(h.outboundSends, p)
		h.sfMu.Unlock()
		return json.Marshal(assistantwire.InboxOutboundSendResult{
			Outcome:    connectorwire.OutboundOutcomeSent,
			MessageRef: fmt.Sprintf("om_sent_%d", h.nextMsgSeq.Add(1)),
		})
	case assistantwire.InboxChatTitle:
		return json.Marshal(map[string]string{"title": "Test Chat"})
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *sendFactsPgHub) cardSummaries(id string) []string {
	h.sfMu.Lock()
	defer h.sfMu.Unlock()
	list := h.cardUpdates[id]
	out := make([]string, len(list))
	for i, ix := range list {
		out[i] = ix.Summary
	}
	return out
}

func (h *sendFactsPgHub) relaysFor(session string) []string {
	h.sfMu.Lock()
	defer h.sfMu.Unlock()
	var out []string
	for _, r := range h.relays {
		if r.SessionID == session {
			out = append(out, r.Text)
		}
	}
	return out
}

func seedInboxItemPostgres(t *testing.T, database *db.DB, id, kind, feedID, lastMsgID, draftText string, draftSeq int64, isGroup bool) {
	t.Helper()
	now := time.Now().UTC().Add(-2 * time.Minute)
	item := assistant.InboxItem{
		ID:        id,
		Source:    "lark",
		Kind:      kind,
		Title:     "Test Chat",
		Last:      lastMsgID,
		UpdatedAt: now,
		ArrivedAt: now,
		Tier:      assistant.TierAction,
		Lark: &assistant.InboxLark{
			FeedID:    feedID,
			AccountID: 1,
			IsGroup:   isGroup,
			ReplyTo:   lastMsgID,
		},
		Suggestion: &assistant.InboxSuggestion{
			Kind:          assistant.SuggestReply,
			Version:       1,
			Text:          draftText,
			At:            now,
			DraftSeq:      draftSeq,
			DraftSeqKnown: true,
		},
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.PutInboxItem(t.Context(), id, raw, now, nil); err != nil {
		t.Fatal(err)
	}
}

type sendFactsPgDevices struct {
	*fleetTestDevices
	sfHub *sendFactsPgHub
}

func (d *sendFactsPgDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.sfHub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}

func (*sendFactsPgDevices) SetAttention(link.Attention) {}

func newSendFactsPgService(t *testing.T, st *guidedPgStore, hub *sendFactsPgHub) *assistant.Service {
	t.Helper()
	var ended atomic.Bool
	t.Cleanup(func() { ended.Store(true) })
	return assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Devices: &sendFactsPgDevices{fleetTestDevices: &fleetTestDevices{hub: hub.fleetTestHub}, sfHub: hub},
		Trust:   &fleetTestTrust{},
		Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			if !ended.Load() {
				t.Logf(format, args...)
			}
		},
	})
}

func seedAliasPostgres(t *testing.T, database *db.DB, kind connectorwire.TargetKind, larkFeed, larkcliChat string) {
	t.Helper()
	_, _, err := database.UpsertOutboundTargetAlias(t.Context(), db.OutboundTargetAlias{
		AccountScope:   "1",
		Kind:           kind,
		Left:           db.OutboundTargetAliasEndpoint{Connector: "lark", Target: larkFeed},
		Right:          db.OutboundTargetAliasEndpoint{Connector: "larkcli", Target: larkcliChat},
		EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func recordDeliveredSendPostgres(t *testing.T, database *db.DB, connector, chat, acct string, kind connectorwire.TargetKind, replyTo, identity string) int64 {
	t.Helper()
	targetJSON, _ := json.Marshal(map[string]any{
		"chat":          chat,
		"account_scope": acct,
		"target_kind":   string(kind),
		"reply_to":      replyTo,
		"identity":      identity,
	})
	ltJSON, _ := json.Marshal(map[string]any{
		"outcome":  "pending",
		"identity": identity,
	})
	id, err := database.RecordSentAsUser(t.Context(), db.SentAsUser{
		At:         time.Now().UTC(),
		Connector:  connector,
		Text:       "Settled outbound message",
		OriginKind: connectorwire.SentOriginLeader,
		Target:     targetJSON,
		LetThrough: ltJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := database.SetSentAsUserSettlementSeq(t.Context(), id, string(connectorwire.SendFactOutcomeSent), fmt.Sprintf("om_pg_%d", id), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func confirmInboxSuggestionHTTP(t *testing.T, s *assistant.Service, id, text string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"action":  "confirm",
		"version": 1,
		"text":    text,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+id+"/suggestion", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Persona-Role", "full")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func readInboxItemFromPostgres(t *testing.T, database *db.DB, id string) assistant.InboxItem {
	t.Helper()
	var found *assistant.InboxItem
	if err := database.InboxItems(t.Context(), time.Time{}, func(raw []byte) error {
		var it assistant.InboxItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		if it.ID == id {
			found = &it
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if found == nil {
		t.Fatalf("inbox item %s not found in Postgres", id)
	}
	return *found
}

func callMCPToolAsyncCtx(t *testing.T, ctx context.Context, s *assistant.Service, machine, session, name string, args map[string]any) <-chan proto.ToolResult {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"session_id": session,
		"name":       name,
		"args":       json.RawMessage(rawArgs),
		"assistant":  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan proto.ToolResult, 1)
	go func() {
		out, handled, callErr := s.NodeRequest(ctx, machine, "mcp.call", raw)
		if callErr != nil || !handled {
			ch <- proto.TextResult(fmt.Sprintf("handled=%v err=%v", handled, callErr), true)
			return
		}
		res, ok := out.(proto.ToolResult)
		if !ok {
			ch <- proto.TextResult(fmt.Sprintf("unexpected result type %T", out), true)
			return
		}
		ch <- res
	}()
	return ch
}

func callMCPToolAsync(t *testing.T, s *assistant.Service, machine, session, name string, args map[string]any) <-chan proto.ToolResult {
	return callMCPToolAsyncCtx(t, t.Context(), s, machine, session, name, args)
}

func waitNextCard(t *testing.T, h *sendFactsPgHub) proto.Interaction {
	t.Helper()
	select {
	case card := <-h.cards:
		return card
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for approval card")
		return proto.Interaction{}
	}
}

func TestConsumeSendFactsConfirm409AndAsyncProjectionPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"main":       "main-1",
		"machine_id": "server",
		"timezone":   "UTC",
		"leaders":    []string{"dir_leader"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "assistant.outbound_identity", "user"); err != nil {
		t.Fatal(err)
	}

	// Cross-connector aliases in real Postgres: lark (account 1) <-> larkcli (default single-account).
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_grp_match", "oc_grp_match")
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_grp_root", "oc_grp_root")
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_grp_edit", "oc_grp_edit")
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_grp_bot", "oc_grp_bot")
	seedAliasPostgres(t, database, connectorwire.TargetKindUserP2P, "feed_dm_live", "oc_dm_live")
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_grp_note", "oc_grp_note")

	// Seed baseline seq before drafts.
	baseSeq, err := database.CurrentSentAsUserSeq(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seedInboxItemPostgres(t, database, "it_grp_match", "group", "feed_grp_match", "om_match_1", "Draft reply", baseSeq, true)
	seedInboxItemPostgres(t, database, "it_grp_root", "group", "feed_grp_root", "om_root_1", "Draft reply", baseSeq, true)
	seedInboxItemPostgres(t, database, "it_grp_edit", "group", "feed_grp_edit", "om_edit_1", "Draft reply", baseSeq, true)
	seedInboxItemPostgres(t, database, "it_grp_bot", "group", "feed_grp_bot", "om_bot_1", "Draft reply", baseSeq, true)
	seedInboxItemPostgres(t, database, "it_dm_live", "dm", "feed_dm_live", "om_dm_1", "Draft DM reply", baseSeq, false)
	seedInboxItemPostgres(t, database, "it_grp_note", "group", "feed_grp_note", "om_note_1", "Draft group reply", baseSeq, true)

	hub := newSendFactsPgHub()
	hub.prepareScope["oc_dm_live"] = connectorwire.OutboundChatScopeOwnerDM
	svc := newSendFactsPgService(t, st, hub)

	runCtx, cancelRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		<-runDone
	})

	// Wait for inbox to load items from Postgres.
	if !pollGuidedUntil(5*time.Second, func() bool {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
		req.Header.Set("X-Persona-Role", "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		return w.Code == http.StatusOK && strings.Contains(w.Body.String(), "it_grp_match")
	}) {
		t.Fatal("timed out waiting for inbox to load seeded Postgres items")
	}

	// Case 1A: Authoritative confirm watermark catches aliased larkcli reply_to send -> HTTP 409 suggestion_stale.
	recordDeliveredSendPostgres(t, database, "larkcli", "oc_grp_match", "default", connectorwire.TargetKindGroup, "om_match_1", "user")
	w := confirmInboxSuggestionHTTP(t, svc, "it_grp_match", "Draft reply")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "suggestion_stale") {
		t.Fatalf("Case 1A expected 409 suggestion_stale, got %d %s", w.Code, w.Body.String())
	}
	if it := readInboxItemFromPostgres(t, database, "it_grp_match"); it.Suggestion != nil {
		t.Fatalf("Case 1A expected Suggestion cleared in Postgres, got %+v", it.Suggestion)
	}
	hub.sfMu.Lock()
	sentAfter1A := len(hub.legacyReplies)
	hub.sfMu.Unlock()
	if sentAfter1A != 0 {
		t.Fatalf("Case 1A dispatched %d sends despite 409", sentAfter1A)
	}

	// Case 1B: Group root message (empty reply_to) NEVER returns 409; confirm succeeds.
	recordDeliveredSendPostgres(t, database, "larkcli", "oc_grp_root", "default", connectorwire.TargetKindGroup, "", "user")
	w = confirmInboxSuggestionHTTP(t, svc, "it_grp_root", "Draft reply")
	if w.Code != http.StatusOK {
		t.Fatalf("Case 1B group root send must not block confirm: got %d %s", w.Code, w.Body.String())
	}

	// Case 1C: User-edited confirm text NEVER returns 409 even when reply_to matches.
	recordDeliveredSendPostgres(t, database, "larkcli", "oc_grp_edit", "default", connectorwire.TargetKindGroup, "om_edit_1", "user")
	w = confirmInboxSuggestionHTTP(t, svc, "it_grp_edit", "Owner custom edited reply")
	if w.Code != http.StatusOK {
		t.Fatalf("Case 1C user-edited confirm must not return 409: got %d %s", w.Code, w.Body.String())
	}

	// Case 1D: Bot identity send NEVER returns 409 even when reply_to matches.
	recordDeliveredSendPostgres(t, database, "larkcli", "oc_grp_bot", "default", connectorwire.TargetKindGroup, "om_bot_1", "bot")
	w = confirmInboxSuggestionHTTP(t, svc, "it_grp_bot", "Draft reply")
	if w.Code != http.StatusOK {
		t.Fatalf("Case 1D bot send must not return 409: got %d %s", w.Code, w.Body.String())
	}

	// Case 1E (Async SubscribeSendFacts): Leader message_send to aliased user_p2p clears DM draft automatically.
	dmCall := callMCPToolAsync(t, svc, "server", "dir_leader", "message_send", map[string]any{
		"channel": "larkcli", "target": "oc_dm_live", "text": "Already handled via leader DM", "idempotency_key": "pg-dm-live-1",
	})
	dmCard := waitNextCard(t, hub)
	yes := true
	rawAllow, _ := json.Marshal(proto.Resolution{Allow: &yes})
	if _, err := svc.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: dmCard.ID, Answer: rawAllow}); err != nil {
		t.Fatalf("approve DM send card: %v", err)
	}
	if res := <-dmCall; res.IsError {
		t.Fatalf("leader DM message_send failed: %+v", res)
	}
	if !pollGuidedUntil(5*time.Second, func() bool {
		return readInboxItemFromPostgres(t, database, "it_dm_live").Suggestion == nil
	}) {
		t.Fatalf("Case 1E async SubscribeSendFacts did not clear unique user_p2p DM draft: %+v", readInboxItemFromPostgres(t, database, "it_dm_live").Suggestion)
	}

	// Case 1F (Async SubscribeSendFacts): Leader group root message_send keeps group draft and annotates Note in place.
	grpCall := callMCPToolAsync(t, svc, "server", "dir_leader", "message_send", map[string]any{
		"channel": "larkcli", "target": "oc_grp_note", "text": "General group status update", "idempotency_key": "pg-grp-note-1",
	})
	grpCard := waitNextCard(t, hub)
	if _, err := svc.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: grpCard.ID, Answer: rawAllow}); err != nil {
		t.Fatalf("approve group send card: %v", err)
	}
	if res := <-grpCall; res.IsError {
		t.Fatalf("leader group message_send failed: %+v", res)
	}
	if !pollGuidedUntil(5*time.Second, func() bool {
		it := readInboxItemFromPostgres(t, database, "it_grp_note")
		return it.Suggestion != nil && strings.Contains(it.Suggestion.Note, "sent a message to this chat")
	}) {
		t.Fatalf("Case 1F async SubscribeSendFacts did not annotate group draft note: %+v", readInboxItemFromPostgres(t, database, "it_grp_note").Suggestion)
	}
}

func TestConsumeSendFactsCardCoordinationW0HashAndSilentWakePostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"main":       "main-1",
		"machine_id": "server",
		"timezone":   "UTC",
		"leaders":    []string{"dir_leader"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "assistant.outbound_identity", "user"); err != nil {
		t.Fatal(err)
	}

	hub := newSendFactsPgHub()
	svc := newSendFactsPgService(t, st, hub)

	runCtx, cancelRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		<-runDone
	})

	svc.FleetUp(runCtx)
	// Module 3: Direction Leader gets read-only external_sources_read; write denied; ordinary session denied both.
	leaderRead := <-callMCPToolAsync(t, svc, "server", "dir_leader", "external_sources_read", map[string]any{"action": "list"})
	if leaderRead.IsError {
		t.Fatalf("direction leader external_sources_read failed: %+v", leaderRead)
	}
	leaderWrite := <-callMCPToolAsync(t, svc, "server", "dir_leader", "external_sources_write", map[string]any{
		"action":       "set_policy",
		"external_ref": map[string]any{"provider": "lark"},
		"policy":       map[string]any{"mode": "realtime"},
	})
	if !leaderWrite.IsError {
		t.Fatalf("direction leader external_sources_write must fail closed: %+v", leaderWrite)
	}
	sideRead := <-callMCPToolAsync(t, svc, "server", "side-1", "external_sources_read", map[string]any{"action": "list"})
	if !sideRead.IsError {
		t.Fatalf("ordinary session external_sources_read must fail closed: %+v", sideRead)
	}

	// Module 2 & 4: Start pending card #1 from chat-1 on svc1 so it persists durably in Postgres,
	// then restart into svc2 so card #1 is restored in durable waiting=true state (detached origin).
	const sharedText = "Ship the Q4 patch now."
	call1Ctx, cancelCall1 := context.WithCancel(context.Background())
	call1Done := callMCPToolAsyncCtx(t, call1Ctx, svc, "server", "chat-1", "message_send", map[string]any{
		"channel": "larkcli", "target": "oc_shared_grp", "text": sharedText, "idempotency_key": "pg-coord-1",
	})
	card1 := waitNextCard(t, hub)

	// Shut down svc1 before cancelling call1Ctx, then boot svc2 on the same Postgres store so card #1
	// restores from prepared_approvals in waiting=true state.
	cancelRun()
	<-runDone

	hub2 := newSendFactsPgHub()
	svc2 := newSendFactsPgService(t, st, hub2)
	runCtx2, cancelRun2 := context.WithCancel(t.Context())
	runDone2 := make(chan struct{})
	go func() {
		defer close(runDone2)
		svc2.Run(runCtx2)
	}()
	t.Cleanup(func() {
		cancelRun2()
		<-runDone2
		cancelCall1()
		<-call1Done
	})

	// FleetUp synchronously restores card #1 from Postgres interactions + prepared_approvals in waiting=true state.
	svc2.FleetUp(runCtx2)

	call2 := callMCPToolAsync(t, svc2, "server", "dir_leader", "message_send", map[string]any{
		"channel": "larkcli", "target": "oc_shared_grp", "text": sharedText, "idempotency_key": "pg-coord-2",
	})
	card2 := waitNextCard(t, hub2)

	// Card #2's initial summary MUST report 1 other pending card + identical payload signal (D2),
	// without leaking chat-1's session ID or card #1's interaction ID.
	if !strings.Contains(card2.Summary, "1 other pending") || !strings.Contains(card2.Summary, "identical message pending") {
		t.Fatalf("card2 missing coordination hint: %q", card2.Summary)
	}
	if strings.Contains(card2.Summary, card1.ID) || strings.Contains(card2.Summary, "chat-1") {
		t.Fatalf("card2 leaked cross-session identifiers: %q", card2.Summary)
	}

	// Origin wake helper for chat-1.
	originWakes := func() []string {
		var out []string
		for _, text := range hub2.relaysFor("chat-1") {
			if strings.Contains(text, "ask_user_withdraw") {
				out = append(out, text)
			}
		}
		return out
	}

	// Approve card #2 -> real ExecuteAuditedSend -> Postgres sent_as_user -> SubscribeSendFacts ->
	// in-place non-push refresh of restored card #1 + 1 silent relay wake to chat-1.
	yes := true
	rawAllow, _ := json.Marshal(proto.Resolution{Allow: &yes})
	if _, err := svc2.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: card2.ID, Answer: rawAllow}); err != nil {
		t.Fatalf("approve card2: %v", err)
	}
	if res := <-call2; res.IsError {
		t.Fatalf("card2 send failed: %+v", res)
	}

	// Wait for in-place EventFleetInteraction update on card #1 AND silent relay wake to chat-1.
	if !pollGuidedUntil(5*time.Second, func() bool {
		for _, sum := range hub2.cardSummaries(card1.ID) {
			if strings.Contains(sum, "Coordination note: recent send to this chat") && strings.Contains(sum, "identical message already sent") {
				return len(originWakes()) >= 1
			}
		}
		return false
	}) {
		t.Fatalf("timed out waiting for in-place refresh + silent wake: summaries=%+v relays=%+v",
			hub2.cardSummaries(card1.ID), hub2.relaysFor("chat-1"))
	}

	// Assert ZERO push notifications were ever emitted for card #1's in-place refresh or silent origin wake.
	hub2.sfMu.Lock()
	notifies := append([]string(nil), hub2.notifyLogs...)
	hub2.sfMu.Unlock()
	for _, n := range notifies {
		if strings.Contains(n, card1.ID) || strings.Contains(n, "chat-1") ||
			strings.Contains(n, "recent send") || strings.Contains(n, "ask_user_withdraw") {
			t.Fatalf("in-place card refresh / silent wake must emit ZERO push notifications, got: %s", n)
		}
	}
	wakes := originWakes()
	if len(wakes) != 1 || !strings.Contains(wakes[0], card1.ID) {
		t.Fatalf("unexpected origin wake relays: %+v", wakes)
	}

	// Second send from dir_leader to the same chat within 10m MUST be deduped (still only 1 wake for chat-1).
	summariesBeforeCard3 := len(hub2.cardSummaries(card1.ID))
	call3 := callMCPToolAsync(t, svc2, "server", "dir_leader", "message_send", map[string]any{
		"channel": "larkcli", "target": "oc_shared_grp", "text": "Second update", "idempotency_key": "pg-coord-3",
	})
	var card3 proto.Interaction
	for {
		c := waitNextCard(t, hub2)
		if c.ID != card1.ID && c.ID != card2.ID {
			card3 = c
			break
		}
	}
	if _, err := svc2.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: card3.ID, Answer: rawAllow}); err != nil {
		t.Fatalf("approve card3: %v", err)
	}
	if res := <-call3; res.IsError {
		t.Fatalf("card3 send failed: %+v", res)
	}
	if !pollGuidedUntil(5*time.Second, func() bool {
		return len(hub2.cardSummaries(card1.ID)) > summariesBeforeCard3
	}) {
		t.Fatalf("expected card1 to receive second in-place refresh, got %+v", hub2.cardSummaries(card1.ID))
	}
	if got := len(originWakes()); got != 1 {
		t.Fatalf("10m origin wake dedup violated: got %d wakes (%+v), want 1", got, originWakes())
	}

	// Approve annotated restored card #1: MUST succeed cleanly, proving W0 frozen payload hash survives both
	// Postgres restart restoration AND in-place coordination annotation!
	hub2.sfMu.Lock()
	sendsBeforeCard1 := len(hub2.outboundSends)
	hub2.sfMu.Unlock()
	if _, err := svc2.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: card1.ID, Answer: rawAllow}); err != nil {
		t.Fatalf("approving annotated card1 failed (W0 payload hash regression?): %v", err)
	}
	hub2.sfMu.Lock()
	sendsAfterCard1 := len(hub2.outboundSends)
	hub2.sfMu.Unlock()
	if sendsAfterCard1 != sendsBeforeCard1+1 {
		t.Fatalf("annotated card1 did not dispatch send: before=%d after=%d", sendsBeforeCard1, sendsAfterCard1)
	}
}

type sendFactsHookStore struct {
	*guidedPgStore
	mu          sync.Mutex
	onWatermark func(q db.SendFactQuery)
}

func (s *sendFactsHookStore) SentAsUserWatermark(ctx context.Context, q db.SendFactQuery) (int64, error) {
	s.mu.Lock()
	hook := s.onWatermark
	s.mu.Unlock()
	if hook != nil {
		hook(q)
	}
	return s.guidedPgStore.SentAsUserWatermark(ctx, q)
}

func seedConnectorInboxItemPostgres(t *testing.T, database *db.DB, id, kind, thread, lastMsgID, draftText string, draftSeq int64, draftSeqKnown bool) {
	t.Helper()
	now := time.Now().UTC().Add(-2 * time.Minute)
	var sug *assistant.InboxSuggestion
	if draftText != "" {
		sug = &assistant.InboxSuggestion{
			Kind:          assistant.SuggestReply,
			Version:       1,
			Text:          draftText,
			At:            now,
			DraftSeq:      draftSeq,
			DraftSeqKnown: draftSeqKnown,
		}
	}
	item := assistant.InboxItem{
		ID:        id,
		Source:    "larkcli",
		Kind:      kind,
		Title:     "Connector Chat",
		Last:      lastMsgID,
		UpdatedAt: now,
		ArrivedAt: now,
		Tier:      assistant.TierAction,
		Connector: &assistant.InboxConnector{
			Thread:   thread,
			CanReply: true,
			ReplyTo:  strings.Repeat("这是一段非常长的自然语言回复上下文提示", 12), // >256 bytes CJK prose (P1-4)
			Tags:     []connector.Tag{{Key: connector.TagChat, Value: strings.TrimPrefix(strings.Split(thread, ":thread:")[0], "larkcli:chat:")}},
		},
		Suggestion: sug,
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.PutInboxItem(t.Context(), id, raw, now, nil); err != nil {
		t.Fatal(err)
	}
}

func TestConsumeSendFactsReviewFixesScopeSymmetricAndPreLLMDraftSeqPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"main":       "main-1",
		"machine_id": "server",
		"timezone":   "UTC",
		"leaders":    []string{"dir_leader"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "assistant.outbound_identity", "user"); err != nil {
		t.Fatal(err)
	}

	// Cross-connector aliases in Postgres:
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_predraft", "oc_predraft")
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_omitted", "oc_omitted")
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_rev", "oc_rev")
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_busy", "oc_busy")
	seedAliasPostgres(t, database, connectorwire.TargetKindUserP2P, "feed_dm_dup", "oc_dm_dup")

	// Mock draft LLM server: settles a send fact MID-GENERATION (P1-1) on empty DB (baseSeq==0)!
	var settledDuringDraft atomic.Bool
	llmSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if settledDuringDraft.CompareAndSwap(false, true) {
			recordDeliveredSendPostgres(t, database, "larkcli", "oc_predraft", "default", connectorwire.TargetKindGroup, "om_predraft_1", "user")
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"content": []map[string]any{{"type": "text", "text": "Generated draft during race"}},
		})
	}))
	t.Cleanup(llmSrv.Close)
	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed pre-draft item with NO suggestion yet on empty sent_as_user (CurrentSentAsUserSeq == 0).
	now := time.Now().UTC().Add(-2 * time.Minute)
	preDraftItem := assistant.InboxItem{
		ID: "it_predraft", Source: "lark", Kind: "group", Title: "PreDraft Group",
		Context: "Can someone confirm Q4 release?", Preview: "Can someone confirm Q4 release?",
		Last: "om_predraft_1", UpdatedAt: now, ArrivedAt: now, Tier: assistant.TierAction,
		Lark: &assistant.InboxLark{FeedID: "feed_predraft", AccountID: 1, IsGroup: true, ReplyTo: "om_predraft_1"},
	}
	rawPre, _ := json.Marshal(preDraftItem)
	if err := database.PutInboxItem(t.Context(), preDraftItem.ID, rawPre, now, nil); err != nil {
		t.Fatal(err)
	}

	// Seed items for P0-1, P1-2, P1-4, P1-5!
	seedInboxItemPostgres(t, database, "it_omitted", "group", "feed_omitted", "om_omit_1", "Draft omitted", 0, true)
	seedConnectorInboxItemPostgres(t, database, "it_rev_cli", "group", "larkcli:chat:oc_rev", "om_rev_1", "Draft CLI rev", 0, true)
	seedConnectorInboxItemPostgres(t, database, "it_iso_cli", "group", "larkcli:chat:oc_rev", "om_iso_1", "Draft CLI iso", 0, true)
	seedInboxItemPostgres(t, database, "it_busy", "group", "feed_busy", "om_busy_60", "Draft busy", 0, true)
	// Two open DM items across aliased lark("1") + larkcli("default") -> uniqueDM must be FALSE!
	seedInboxItemPostgres(t, database, "it_dm_lark", "dm", "feed_dm_dup", "om_dm_dup_1", "DM lark draft", 0, false)
	seedConnectorInboxItemPostgres(t, database, "it_dm_cli", "dm", "larkcli:chat:oc_dm_dup", "om_dm_dup_2", "DM cli draft", 0, true)
	// Direct connector reply items across group / mention / dm for P0-1 #3!
	seedConnectorInboxItemPostgres(t, database, "it_conn_grp", "group", "larkcli:chat:oc_c_grp", "om_c_grp", "", 0, false)
	seedConnectorInboxItemPostgres(t, database, "it_conn_mtn", "mention", "larkcli:chat:oc_c_mtn", "om_c_mtn", "", 0, false)
	seedConnectorInboxItemPostgres(t, database, "it_conn_dm", "dm", "larkcli:chat:oc_c_dm", "om_c_dm", "", 0, false)

	hub := newSendFactsPgHub()
	hub.helloModels = assistantwire.HubModels{AI: aiwire.Config{BaseURL: llmSrv.URL, APIKeyFile: keyFile, Model: "synthetic-model"}}
	svc := newSendFactsPgService(t, st, hub)

	runCtx, cancelRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		<-runDone
	})

	if !pollGuidedUntil(5*time.Second, func() bool {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
		req.Header.Set("X-Persona-Role", "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		return w.Code == http.StatusOK && strings.Contains(w.Body.String(), "it_predraft")
	}) {
		t.Fatal("timed out waiting for inbox to load seeded items")
	}

	// P1-1: Call POST /api/v1/inbox/it_predraft/draft with publish_suggestion=true while empty DB seq==0;
	// mock LLM settles a send fact (seq=1) DURING generation; DraftSeq must be pre-LLM 0 (DraftSeqKnown=true),
	// so confirming immediately returns 409 suggestion_stale!
	draftReq := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/it_predraft/draft", strings.NewReader(`{"publish_suggestion":true}`))
	draftReq.Header.Set("Content-Type", "application/json")
	draftReq.Header.Set("X-Persona-Role", "full")
	draftRec := httptest.NewRecorder()
	svc.ServeHTTP(draftRec, draftReq)
	if draftRec.Code != http.StatusOK {
		t.Fatalf("P1-1 draft failed: %d %s", draftRec.Code, draftRec.Body.String())
	}
	draftedItem := readInboxItemFromPostgres(t, database, "it_predraft")
	if draftedItem.Suggestion == nil || draftedItem.Suggestion.DraftSeq != 0 || !draftedItem.Suggestion.DraftSeqKnown {
		t.Fatalf("P1-1 expected pre-LLM DraftSeq=0 DraftSeqKnown=true, got %+v", draftedItem.Suggestion)
	}
	wPre := confirmInboxSuggestionHTTP(t, svc, "it_predraft", draftedItem.Suggestion.Text)
	if wPre.Code != http.StatusConflict || !strings.Contains(wPre.Body.String(), "suggestion_stale") {
		t.Fatalf("P1-1 send settled during LLM generation must trigger 409 suggestion_stale, got %d %s", wPre.Code, wPre.Body.String())
	}

	// P0-1 #2: Legacy sent_as_user row with OMITTED account_scope on larkcli MUST be visible to confirm 409!
	omitTarget, _ := json.Marshal(map[string]any{"chat": "oc_omitted", "target_kind": "group", "reply_to": "om_omit_1", "identity": "user"})
	omitLT, _ := json.Marshal(map[string]any{"outcome": "pending", "identity": "user"})
	omitID, err := database.RecordSentAsUser(t.Context(), db.SentAsUser{
		At: time.Now().UTC(), Connector: "larkcli", Text: "Omitted acct send", OriginKind: connectorwire.SentOriginLeader,
		Target: omitTarget, LetThrough: omitLT,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := database.SetSentAsUserSettlementSeq(t.Context(), omitID, string(connectorwire.SendFactOutcomeSent), "om_omit_sent", "", nil); err != nil {
		t.Fatal(err)
	}
	wOmit := confirmInboxSuggestionHTTP(t, svc, "it_omitted", "Draft omitted")
	if wOmit.Code != http.StatusConflict || !strings.Contains(wOmit.Body.String(), "suggestion_stale") {
		t.Fatalf("P0-1 omitted account_scope row must trigger 409 suggestion_stale, got %d %s", wOmit.Code, wOmit.Body.String())
	}

	// P0-1 #3: replyConnectorItem across group, mention, dm stamps target_kind and reply_to!
	for _, tc := range []struct {
		id       string
		wantKind string
		wantLast string
	}{
		{"it_conn_grp", string(connectorwire.TargetKindGroup), "om_c_grp"},
		{"it_conn_mtn", string(connectorwire.TargetKindGroup), "om_c_mtn"},
		{"it_conn_dm", string(connectorwire.TargetKindUserP2P), "om_c_dm"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+tc.id+"/reply", strings.NewReader(`{"text":"Ack"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Persona-Role", "full")
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("P0-1 replyConnectorItem(%s) failed: %d %s", tc.id, rec.Code, rec.Body.String())
		}
		hub.sfMu.Lock()
		lastParams := hub.legacyReplyParams[len(hub.legacyReplyParams)-1]
		hub.sfMu.Unlock()
		if lastParams["target_kind"] != tc.wantKind || lastParams["reply_to"] != tc.wantLast {
			t.Fatalf("P0-1 replyConnectorItem(%s) params=%+v, want target_kind=%q reply_to=%q", tc.id, lastParams, tc.wantKind, tc.wantLast)
		}
	}

	// P1-2: Multi-account isolation — lark Account "2" send MUST NOT trigger 409 on larkcli("default") aliased to Account "1"!
	recordDeliveredSendPostgres(t, database, "lark", "feed_rev", "2", connectorwire.TargetKindGroup, "om_iso_1", "user")
	wIso := confirmInboxSuggestionHTTP(t, svc, "it_iso_cli", "Draft CLI iso")
	if wIso.Code != http.StatusOK {
		t.Fatalf("P1-2 multi-account isolation violated: acct 2 send blocked acct-1-aliased CLI item: %d %s", wIso.Code, wIso.Body.String())
	}

	// P1-2 + P1-4: Reverse symmetric expansion — lark Account "1" send triggers 409 on larkcli("default") item
	// even when InboxConnector.ReplyTo holds >256-byte CJK natural-language prose!
	recordDeliveredSendPostgres(t, database, "lark", "feed_rev", "1", connectorwire.TargetKindGroup, "om_rev_1", "user")
	wRev := confirmInboxSuggestionHTTP(t, svc, "it_rev_cli", "Draft CLI rev")
	if wRev.Code != http.StatusConflict || !strings.Contains(wRev.Body.String(), "suggestion_stale") {
		t.Fatalf("P1-2 symmetric lark(1)->larkcli(default) confirm expected 409, got %d %s", wRev.Code, wRev.Body.String())
	}

	// P1-2 uniqueDM: with BOTH lark("1") DM and aliased larkcli("default") DM open, a lark("1") DM root send
	// counts 2 open items -> uniqueDM=false -> confirm succeeds (never falsely clears!).
	recordDeliveredSendPostgres(t, database, "lark", "feed_dm_dup", "1", connectorwire.TargetKindUserP2P, "", "user")
	wDM := confirmInboxSuggestionHTTP(t, svc, "it_dm_cli", "DM cli draft")
	if wDM.Code != http.StatusOK {
		t.Fatalf("P1-2 non-unique aliased DM must not falsely 409: got %d %s", wDM.Code, wDM.Body.String())
	}

	// P1-5: 60 sends (59 unrelated root sends + #60 matching om_busy_60) -> NewestFirst catches #60 on confirm 409!
	for i := 1; i <= 59; i++ {
		recordDeliveredSendPostgres(t, database, "larkcli", "oc_busy", "default", connectorwire.TargetKindGroup, "", "user")
	}
	recordDeliveredSendPostgres(t, database, "larkcli", "oc_busy", "default", connectorwire.TargetKindGroup, "om_busy_60", "user")
	wBusy := confirmInboxSuggestionHTTP(t, svc, "it_busy", "Draft busy")
	if wBusy.Code != http.StatusConflict || !strings.Contains(wBusy.Body.String(), "suggestion_stale") {
		t.Fatalf("P1-5 60th matching send after 59 root sends must trigger 409, got %d %s", wBusy.Code, wBusy.Body.String())
	}
}

func TestConsumeSendFactsConfirmTOCTOUUnlockWindowPostgres(t *testing.T) {
	baseSt, database := openGuidedPgStore(t)
	if err := baseSt.PutSetting(t.Context(), "assistant", map[string]any{
		"main":       "main-1",
		"machine_id": "server",
		"timezone":   "UTC",
		"leaders":    []string{"dir_leader"},
	}); err != nil {
		t.Fatal(err)
	}
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_toctou", "oc_toctou")
	seedInboxItemPostgres(t, database, "it_toctou", "group", "feed_toctou", "om_toctou_1", "Original draft", 0, true)
	recordDeliveredSendPostgres(t, database, "larkcli", "oc_toctou", "default", connectorwire.TargetKindGroup, "om_toctou_1", "user")

	hookSt := &sendFactsHookStore{guidedPgStore: baseSt}
	hub := newSendFactsPgHub()
	var ended atomic.Bool
	t.Cleanup(func() { ended.Store(true) })
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return hookSt },
		Devices: &sendFactsPgDevices{fleetTestDevices: &fleetTestDevices{hub: hub.fleetTestHub}, sfHub: hub},
		Trust:   &fleetTestTrust{},
		Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			if !ended.Load() {
				t.Logf(format, args...)
			}
		},
	})

	runCtx, cancelRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		<-runDone
	})

	if !pollGuidedUntil(5*time.Second, func() bool {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
		req.Header.Set("X-Persona-Role", "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		return w.Code == http.StatusOK && strings.Contains(w.Body.String(), "it_toctou")
	}) {
		t.Fatal("timed out waiting for inbox to load it_toctou")
	}

	// P1-3: During confirmSuggestionReplyLocked's unlocked SentAsUserWatermark window,
	// fire a concurrent `instruct` action on the same suggestion. The relocked re-check
	// MUST observe the mutation and NEVER blindly proceed or send!
	var fired atomic.Bool
	hookSt.mu.Lock()
	hookSt.onWatermark = func(_ db.SendFactQuery) {
		if fired.CompareAndSwap(false, true) {
			body := `{"action":"instruct","version":1,"text":"Make it shorter"}`
			req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/it_toctou/suggestion", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Persona-Role", "full")
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, req)
		}
	}
	hookSt.mu.Unlock()

	w := confirmInboxSuggestionHTTP(t, svc, "it_toctou", "Original draft")
	if w.Code != http.StatusConflict {
		t.Fatalf("P1-3 concurrent instruct during confirm DB window expected 409 conflict, got %d %s", w.Code, w.Body.String())
	}
	hub.sfMu.Lock()
	sentCount := len(hub.legacyReplies)
	hub.sfMu.Unlock()
	if sentCount != 0 {
		t.Fatalf("P1-3 dispatched %d sends despite concurrent mutation during unlock window", sentCount)
	}
	live := readInboxItemFromPostgres(t, database, "it_toctou")
	if live.ReplyInstruction == nil {
		t.Fatal("P1-3 concurrent ReplyInstruction was clobbered by confirm rollback")
	}
}

func TestConsumeSendFactsSpaceSupervisorRefusedWakeAndAlternatingDedupPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"main":       "main-1",
		"machine_id": "server",
		"timezone":   "UTC",
		"leaders":    []string{"dir_leader"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "assistant.outbound_identity", "user"); err != nil {
		t.Fatal(err)
	}
	// Seed an active Space supervisor on the enabled builtin 'health' space in real Postgres (P2-4).
	if err := database.Transaction(t.Context(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `INSERT INTO assistant_tracks(slug,title) VALUES ('health','Health') ON CONFLICT DO NOTHING`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `INSERT INTO assistant_supervisors(conversation_id,scope,space_slug) VALUES ('space_lead','space','health')`)
		return err
	}); err != nil {
		t.Fatalf("seed space supervisor: %v", err)
	}
	// Seed non-default "work" account alias (where 'd' < 'w', testing P1-7 wake dedup stability!).
	if _, _, err := database.UpsertOutboundTargetAlias(t.Context(), db.OutboundTargetAlias{
		AccountScope:   "work",
		Kind:           connectorwire.TargetKindGroup,
		Left:           db.OutboundTargetAliasEndpoint{Connector: "lark", Target: "feed_work_grp"},
		Right:          db.OutboundTargetAliasEndpoint{Connector: "larkcli", Target: "oc_work_grp"},
		EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
	}); err != nil {
		t.Fatal(err)
	}

	hub := newSendFactsPgHub()
	hub.prepareOpts["feed_work_grp"] = []assistantwire.InboxOutboundOption{
		{
			Key:            proto.SenderKey("lark:work"),
			Connector:      "lark",
			OptionKey:      "work",
			Label:          "You (work)",
			Identity:       connectorwire.OutboundIdentityUser,
			ChatScope:      connectorwire.OutboundChatScopeGroup,
			DispatchTarget: "feed_work_grp",
			ResolvedTarget: "feed_work_grp",
			ResolvedName:   "Work Group",
		},
	}
	svc := newSendFactsPgService(t, st, hub)

	runCtx, cancelRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		<-runDone
	})
	svc.FleetUp(runCtx)

	// P2-4: Isolated Space supervisor MUST be denied external_sources_read while Direction Leader is allowed!
	spaceRead := <-callMCPToolAsync(t, svc, "server", "space_lead", "external_sources_read", map[string]any{"action": "list"})
	if !spaceRead.IsError {
		t.Fatalf("P2-4 isolated space supervisor must be DENIED external_sources_read: %+v", spaceRead)
	}
	leaderRead := <-callMCPToolAsync(t, svc, "server", "dir_leader", "external_sources_read", map[string]any{"action": "list"})
	if leaderRead.IsError {
		t.Fatalf("P2-4 direction leader external_sources_read failed: %+v", leaderRead)
	}

	// Create pending card #1 from chat-1 and restore on svc2 in waiting=true state.
	call1Ctx, cancelCall1 := context.WithCancel(context.Background())
	call1Done := callMCPToolAsyncCtx(t, call1Ctx, svc, "server", "chat-1", "message_send", map[string]any{
		"channel": "larkcli", "target": "oc_work_grp", "text": "Origin pending message", "idempotency_key": "pg-work-1",
	})
	card1 := waitNextCard(t, hub)
	cancelRun()
	<-runDone

	hub2 := newSendFactsPgHub()
	hub2.prepareOpts["feed_work_grp"] = hub.prepareOpts["feed_work_grp"]
	svc2 := newSendFactsPgService(t, st, hub2)
	runCtx2, cancelRun2 := context.WithCancel(t.Context())
	runDone2 := make(chan struct{})
	go func() {
		defer close(runDone2)
		svc2.Run(runCtx2)
	}()
	t.Cleanup(func() {
		cancelRun2()
		<-runDone2
		cancelCall1()
		<-call1Done
	})
	svc2.FleetUp(runCtx2)

	yes := true
	rawAllow, _ := json.Marshal(proto.Resolution{Allow: &yes})
	originWakes := func() []string {
		var out []string
		for _, text := range hub2.relaysFor("chat-1") {
			if strings.Contains(text, "ask_user_withdraw") {
				out = append(out, text)
			}
		}
		return out
	}

	// P1-7 Send #1 via lark ("work"): triggers 1st silent wake to chat-1.
	callWork := callMCPToolAsync(t, svc2, "server", "dir_leader", "message_send", map[string]any{
		"channel": "lark", "target": "feed_work_grp", "source_account": "work", "text": "Update via lark work", "idempotency_key": "pg-work-2",
	})
	var cardWork proto.Interaction
	for {
		c := waitNextCard(t, hub2)
		if c.ID != card1.ID {
			cardWork = c
			break
		}
	}
	rawAllowWork, _ := json.Marshal(proto.Resolution{Allow: &yes, SelectedSender: "lark:work"})
	if _, err := svc2.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: cardWork.ID, Answer: rawAllowWork}); err != nil {
		t.Fatal(err)
	}
	if res := <-callWork; res.IsError {
		t.Fatalf("lark(work) send failed: %+v", res)
	}
	if !pollGuidedUntil(5*time.Second, func() bool { return len(originWakes()) >= 1 }) {
		t.Fatalf("P1-7 timed out waiting for 1st wake from lark(work): %+v", hub2.relaysFor("chat-1"))
	}

	// P1-7 Send #2 via larkcli ("default") within 10m: MUST share canonical wake key with lark("work") and NOT wake again!
	summariesBefore := len(hub2.cardSummaries(card1.ID))
	callCLI := callMCPToolAsync(t, svc2, "server", "dir_leader", "message_send", map[string]any{
		"channel": "larkcli", "target": "oc_work_grp", "text": "Update via larkcli default", "idempotency_key": "pg-work-3",
	})
	var cardCLI proto.Interaction
	for {
		c := waitNextCard(t, hub2)
		if c.ID != card1.ID && c.ID != cardWork.ID {
			cardCLI = c
			break
		}
	}
	if _, err := svc2.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: cardCLI.ID, Answer: rawAllow}); err != nil {
		t.Fatal(err)
	}
	if res := <-callCLI; res.IsError {
		t.Fatalf("larkcli(default) send failed: %+v", res)
	}
	if !pollGuidedUntil(5*time.Second, func() bool { return len(hub2.cardSummaries(card1.ID)) > summariesBefore }) {
		t.Fatalf("P1-7 expected card1 in-place refresh after larkcli send")
	}
	if got := len(originWakes()); got != 1 {
		t.Fatalf("P1-7 alternating lark(work) + larkcli(default) within 10m woke %d times, want 1", got)
	}

	// P2-2: Now test permanent relay refusal on a fresh origin session (side-1) -> MUST drop with ZERO push notifications!
	hub2.sfMu.Lock()
	hub2.relayErrFor["side-1"] = &rpc.Error{Code: "conversation_deleted", Message: "deleted"}
	hub2.sfMu.Unlock()

	callRefCtx, cancelCallRef := context.WithCancel(context.Background())
	callRefDone := callMCPToolAsyncCtx(t, callRefCtx, svc2, "server", "side-1", "message_send", map[string]any{
		"channel": "larkcli", "target": "oc_refuse_grp", "text": "Origin refused wake", "idempotency_key": "pg-ref-1",
	})
	var cardRef proto.Interaction
	for {
		c := waitNextCard(t, hub2)
		if c.ID != card1.ID && c.ID != cardWork.ID && c.ID != cardCLI.ID {
			cardRef = c
			break
		}
	}
	cancelRun2()
	<-runDone2

	hub3 := newSendFactsPgHub()
	hub3.relayErrFor["side-1"] = &rpc.Error{Code: "conversation_deleted", Message: "deleted"}
	svc3 := newSendFactsPgService(t, st, hub3)
	runCtx3, cancelRun3 := context.WithCancel(t.Context())
	runDone3 := make(chan struct{})
	go func() {
		defer close(runDone3)
		svc3.Run(runCtx3)
	}()
	t.Cleanup(func() {
		cancelRun3()
		<-runDone3
		cancelCallRef()
		<-callRefDone
	})
	svc3.FleetUp(runCtx3)

	callRefSend := callMCPToolAsync(t, svc3, "server", "dir_leader", "message_send", map[string]any{
		"channel": "larkcli", "target": "oc_refuse_grp", "text": "Triggers refused wake", "idempotency_key": "pg-ref-2",
	})
	var cardRefSend proto.Interaction
	for {
		c := waitNextCard(t, hub3)
		if c.ID != cardRef.ID && c.ID != card1.ID {
			cardRefSend = c
			break
		}
	}
	if _, err := svc3.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: cardRefSend.ID, Answer: rawAllow}); err != nil {
		t.Fatal(err)
	}
	if res := <-callRefSend; res.IsError {
		t.Fatalf("refused-wake trigger send failed: %+v", res)
	}
	if !pollGuidedUntil(5*time.Second, func() bool {
		return len(hub3.relaysFor("side-1")) >= 1 && len(hub3.cardSummaries(cardRef.ID)) >= 1
	}) {
		t.Fatalf("P2-2 timed out waiting for silent wake attempt to side-1 and cardRef refresh")
	}
	// Assert ZERO push notifications were emitted for side-1, cardRef, or relay refusal
	// (only dir_leader's own cardRefSend prompt is allowed).
	hub3.sfMu.Lock()
	allNotifies := append([]string(nil), hub3.notifyLogs...)
	hub3.sfMu.Unlock()
	for _, n := range allNotifies {
		if !strings.Contains(n, cardRefSend.ID) {
			t.Fatalf("P2-2 permanently refused silent origin wake must emit ZERO push notifications, got: %s", n)
		}
	}
}

func TestConsumeSendFactsConfirmPaginationOver100InterveningSendsPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"main":       "main-1",
		"machine_id": "server",
		"timezone":   "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	seedAliasPostgres(t, database, connectorwire.TargetKindGroup, "feed_pag_100", "oc_pag_100")

	// Baseline send so draftSeq > 0.
	recordDeliveredSendPostgres(t, database, "lark", "feed_pag_100", "1", connectorwire.TargetKindGroup, "", "user")
	draftSeq, err := database.CurrentSentAsUserSeq(t.Context())
	if err != nil || draftSeq <= 0 {
		t.Fatalf("CurrentSentAsUserSeq = (%d, %v), want > 0", draftSeq, err)
	}

	// Seed two open items on the same chat with DraftSeq = draftSeq:
	//  1) it_pag_early: will receive an attributable group reply right at draftSeq+1, followed by 225 root sends!
	//  2) it_pag_unmatched: never receives a matching reply -> must still confirm 200 OK cleanly!
	seedInboxItemPostgres(t, database, "it_pag_early", "group", "feed_pag_100", "om_pag_early_1", "Draft early reply", draftSeq, true)
	seedInboxItemPostgres(t, database, "it_pag_unmatched", "group", "feed_pag_100", "om_pag_unmatched_1", "Draft unmatched reply", draftSeq, true)

	// Record the earliest attributable reply at draftSeq+1, then 225 unrelated root sends (> old 100 cap AND > 200 page size).
	recordDeliveredSendPostgres(t, database, "larkcli", "oc_pag_100", "default", connectorwire.TargetKindGroup, "om_pag_early_1", "user")
	for i := 1; i <= 225; i++ {
		conn, chat, acct := "larkcli", "oc_pag_100", "default"
		if i%3 == 0 {
			conn, chat, acct = "lark", "feed_pag_100", "1"
		}
		recordDeliveredSendPostgres(t, database, conn, chat, acct, connectorwire.TargetKindGroup, "", "user")
	}

	hub := newSendFactsPgHub()
	svc := newSendFactsPgService(t, st, hub)

	runCtx, cancelRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		<-runDone
	})

	if !pollGuidedUntil(5*time.Second, func() bool {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
		req.Header.Set("X-Persona-Role", "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		return w.Code == http.StatusOK && strings.Contains(w.Body.String(), "it_pag_early") && strings.Contains(w.Body.String(), "it_pag_unmatched")
	}) {
		t.Fatal("timed out waiting for inbox to load paginated items")
	}

	// Confirming it_pag_early MUST still detect the seq=draftSeq+1 attributable reply despite 225 newer sends!
	wEarly := confirmInboxSuggestionHTTP(t, svc, "it_pag_early", "Draft early reply")
	if wEarly.Code != http.StatusConflict || !strings.Contains(wEarly.Body.String(), "suggestion_stale") {
		t.Fatalf("early reply buried under 225 newer sends must return 409 suggestion_stale, got %d %s", wEarly.Code, wEarly.Body.String())
	}
	hub.sfMu.Lock()
	sentAfterEarly := len(hub.legacyReplies)
	hub.sfMu.Unlock()
	if sentAfterEarly != 0 {
		t.Fatalf("409 suggestion_stale dispatched %d sends, want 0", sentAfterEarly)
	}
	if cleared := readInboxItemFromPostgres(t, database, "it_pag_early"); cleared.Suggestion != nil {
		t.Fatalf("it_pag_early suggestion was not cleared in Postgres: %+v", cleared.Suggestion)
	}

	// Confirming it_pag_unmatched on the exact same 226-send chat MUST still succeed (200 OK, 1 send dispatched).
	wUnmatched := confirmInboxSuggestionHTTP(t, svc, "it_pag_unmatched", "Draft unmatched reply")
	if wUnmatched.Code != http.StatusOK {
		t.Fatalf("unmatched item on 226-send chat expected 200 OK, got %d %s", wUnmatched.Code, wUnmatched.Body.String())
	}
	hub.sfMu.Lock()
	sentAfterUnmatched := len(hub.legacyReplies)
	hub.sfMu.Unlock()
	if sentAfterUnmatched != 1 {
		t.Fatalf("unmatched item dispatched %d sends, want 1", sentAfterUnmatched)
	}
}
