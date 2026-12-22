package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type stale410Outcome struct {
	status string
	res    *proto.Resolution
}

type stale410Store struct {
	*menuMCPStore
	mu        sync.Mutex
	outcomes  map[string]stale410Outcome
	answerers []db.CardAnswerer
}

func newStale410Store(t *testing.T) *stale410Store {
	t.Helper()
	st := &stale410Store{
		menuMCPStore: &menuMCPStore{labsTestStore: &labsTestStore{durableBatchMemStore: newDurableBatchMemStore()}},
		outcomes:     map[string]stale410Outcome{},
	}
	auto := false
	g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, AutoApproveReversibleSettings: &auto})
	return st
}

func (st *stale410Store) saveOutcome(id, status string, res *proto.Resolution) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var cp *proto.Resolution
	if res != nil {
		v := *res
		cp = &v
	}
	st.outcomes[id] = stale410Outcome{status: status, res: cp}
}

func (st *stale410Store) FinishInteraction(_ context.Context, id, status string, res *proto.Resolution) error {
	st.saveOutcome(id, status, res)
	return nil
}

func (st *stale410Store) FinishInteractionOccurrence(_ context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error) {
	st.saveOutcome(ix.ID, status, res)
	return true, false, nil
}

func (st *stale410Store) InteractionOutcome(_ context.Context, id string) (string, *proto.Resolution, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	out, ok := st.outcomes[id]
	if !ok {
		return "", nil, nil
	}
	var cp *proto.Resolution
	if out.res != nil {
		v := *out.res
		cp = &v
	}
	return out.status, cp, nil
}

func (st *stale410Store) RecordInteractionAnswerer(_ context.Context, _ string, _ *time.Time, a db.CardAnswerer) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.answerers = append(st.answerers, a)
	return nil
}

func (st *stale410Store) answererCount() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.answerers)
}

type stale410Devices struct{ menuDevices }

func (stale410Devices) Hello(json.RawMessage)                  {}
func (stale410Devices) BusUp()                                 {}
func (stale410Devices) SetKeep(map[string][]string)            {}
func (stale410Devices) Event(string, json.RawMessage) bool     { return false }
func (stale410Devices) Handler(next http.Handler) http.Handler { return next }
func (stale410Devices) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}

type stale410Env struct {
	svc   *assistant.Service
	peer  *rpc.Peer
	cards chan proto.Interaction
}

func newStale410BusEnv(t *testing.T, st *stale410Store) *stale410Env {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cards := make(chan proto.Interaction, 16)
	var seenMu sync.Mutex
	seen := map[string]bool{}
	peerReady := make(chan *rpc.Peer, 1)

	fleetHub := newFleetTestHub(false, assistant.Device{ID: "server", Online: true, Reachable: true})
	fleetHub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true}}
	devs := stale410Devices{menuDevices{&fleetTestDevices{hub: fleetHub}}}

	wsSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(rw, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnEvent = func(method string, params json.RawMessage) {
			if method != w.EventFleetInteraction {
				return
			}
			var fi w.FleetInteraction
			if json.Unmarshal(params, &fi) == nil && fi.Interaction.ID != "" {
				seenMu.Lock()
				if !seen[fi.Interaction.ID] {
					seen[fi.Interaction.ID] = true
					select {
					case cards <- fi.Interaction:
					default:
					}
				}
				seenMu.Unlock()
			}
		}
		peer.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case w.MethodHello:
				select {
				case peerReady <- peer:
				default:
				}
				return assistant.Hello{
					Owner:     "owner",
					Locale:    "en",
					Assistant: assistant.Placement{MachineID: "server", Machines: []string{"server"}, Launcher: "claude"},
				}, nil
			case w.MethodApp:
				return json.RawMessage(`{}`), nil
			case w.MethodDevice:
				var call assistant.DeviceCall
				if err := json.Unmarshal(params, &call); err != nil {
					return nil, err
				}
				return fleetHub.DeviceCall(reqCtx, call)
			default:
				return map[string]any{"ok": true}, nil
			}
		}
		_ = peer.Serve(r.Context(), conn)
	}))

	bh := assistant.NewBusHub(assistant.BusOptions{
		ID:      "assistant",
		Hub:     wsSrv.URL,
		Token:   "test-token",
		Devices: devs,
		Logf:    safeBatchLogf(t),
	})
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     bh,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = bh.Serve(ctx, svc)
	}()
	t.Cleanup(func() {
		cancel()
		wsSrv.Close()
		<-serveDone
	})

	var peer *rpc.Peer
	select {
	case peer = <-peerReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for BusHub peer")
	}
	var probe w.HTTPResponse
	if err := peer.Call(ctx, w.MethodHTTP, w.HTTPRequest{
		Method: http.MethodGet,
		Path:   "/api/v1/interactions/history",
		Header: map[string][]string{assistant.RoleHeader: {"full"}},
	}, &probe); err != nil {
		t.Fatalf("bus readiness probe: %v", err)
	}
	// The probe is served before the manager finishes its side of the handshake. Until then its Tell of a new card
	// fails (bus.ErrOffline) and the card only reaches the hub in the handshake's snapshot, which e.cards never reads.
	up, upCancel := context.WithTimeout(ctx, 5*time.Second)
	defer upCancel()
	if err := bh.WaitConnected(up); err != nil {
		t.Fatalf("timed out waiting for the manager's bus handshake: %v", err)
	}
	return &stale410Env{svc: svc, peer: peer, cards: cards}
}

func (e *stale410Env) pendingMenu(t *testing.T, ctx context.Context, args string) (proto.Interaction, <-chan proto.ToolResult) {
	t.Helper()
	done := make(chan proto.ToolResult, 1)
	go func() { done <- callSettingsTool(ctx, e.svc, "conv1", json.RawMessage(args)) }()
	select {
	case card := <-e.cards:
		return card, done
	case got := <-done:
		t.Fatalf("expected approval card, got %s", labResultText(got))
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for approval card")
	}
	return proto.Interaction{}, nil
}

func (e *stale410Env) httpResolve(t *testing.T, id, lang, body string) (int, map[string]any) {
	t.Helper()
	hdr := map[string][]string{
		assistant.RoleHeader: {"full"},
		w.DeviceIDHeader:     {"dev_phone"},
		w.ClientHeader:       {"web/1"},
	}
	if lang != "" {
		hdr["Accept-Language"] = []string{lang}
	}
	var resp w.HTTPResponse
	err := e.peer.Call(t.Context(), w.MethodHTTP, w.HTTPRequest{
		OwnerAnswer: true,
		Method:      http.MethodPost,
		Path:        "/api/v1/interactions/" + id + "/resolve",
		Header:      hdr,
		Body:        []byte(body),
	}, &resp)
	if err != nil {
		t.Fatalf("bus http resolve %s: %v", id, err)
	}
	var out map[string]any
	_ = json.Unmarshal(resp.Body, &out)
	return resp.Status, out
}

func assertGone410Body(t *testing.T, label string, statusCode int, body map[string]any, wantCode, wantReason, wantErr string) {
	t.Helper()
	if statusCode != http.StatusGone {
		t.Fatalf("%s: HTTP status = %d, want 410; body=%v", label, statusCode, body)
	}
	if body["status"] != "cancelled" {
		t.Fatalf("%s: status = %v, want cancelled; body=%v", label, body["status"], body)
	}
	if body["code"] != wantCode {
		t.Fatalf("%s: code = %v, want %q; body=%v", label, body["code"], wantCode, body)
	}
	if body["reason"] != wantReason {
		t.Fatalf("%s: reason = %v, want %q; body=%v", label, body["reason"], wantReason, body)
	}
	if body["retryable"] != false {
		t.Fatalf("%s: retryable = %v, want false; body=%v", label, body["retryable"], body)
	}
	if body["delivered"] != "none" {
		t.Fatalf("%s: delivered = %v, want none; body=%v", label, body["delivered"], body)
	}
	if wantErr != "" && body["error"] != wantErr {
		t.Fatalf("%s: error = %v, want %q; body=%v", label, body["error"], wantErr, body)
	}
}

func TestStaleResolveHTTP410ConcurrentDoubleClickAndPostFinish(t *testing.T) {
	st := newStale410Store(t)
	env := newStale410BusEnv(t, st)
	card, done := env.pendingMenu(t, t.Context(), menuSet)

	enteredApply := make(chan struct{})
	releaseApply := make(chan struct{})
	st.beforeCAS = func() {
		close(enteredApply)
		<-releaseApply
		// Mutate profile while Click 1 is inside op.Apply so CAS loses with ErrStale.
		g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, UILabs: w.UILabs{MainContextMenu: w.LabOff}})
	}

	type httpRes struct {
		code int
		body map[string]any
	}
	click1 := make(chan httpRes, 1)
	go func() {
		c, b := env.httpResolve(t, card.ID, "zh-Hans", `{"allow":true}`)
		click1 <- httpRes{c, b}
	}()

	select {
	case <-enteredApply:
	case <-time.After(5 * time.Second):
		t.Fatal("click 1 never entered op.Apply")
	}

	// Click 2 arrives while Click 1 is blocked inside op.Apply (Window A race).
	click2 := make(chan httpRes, 1)
	go func() {
		c, b := env.httpResolve(t, card.ID, "en", `{"allow":true}`)
		click2 <- httpRes{c, b}
	}()

	// Click 2 must wait for Click 1's terminal outcome instead of returning early HTTP 200 "resolved".
	select {
	case early := <-click2:
		t.Fatalf("click 2 returned prematurely before Apply settled: %+v", early)
	case <-time.After(40 * time.Millisecond):
	}

	close(releaseApply)

	res1 := <-click1
	res2 := <-click2
	assertGone410Body(t, "click1", res1.code, res1.body, "approval_stale", "stale", "未执行（审批已失效）")
	assertGone410Body(t, "click2(in-flight race)", res2.code, res2.body, "approval_stale", "stale", "Not applied (request is no longer current)")

	toolRes := <-done
	if !strings.Contains(labResultText(toolRes), "fresh approval") {
		t.Fatalf("tool result = %s", labResultText(toolRes))
	}
	if got := st.answererCount(); got != 0 {
		t.Fatalf("cardanswer.Record must be skipped on 410, recorded %d times", got)
	}

	// Click 3 arrives after finishPending removed the card from memory (DB outcome lookup).
	code3, body3 := env.httpResolve(t, card.ID, "en", `{"allow":true}`)
	assertGone410Body(t, "click3(post-finishPending)", code3, body3, "approval_stale", "stale", "Not applied (request is no longer current)")
	if got := st.answererCount(); got != 0 {
		t.Fatalf("cardanswer.Record must still be 0 after post-finish 410, got %d", got)
	}
}

func TestStaleResolveChannelCallbackAndPostFinishSecondClick(t *testing.T) {
	st := newStale410Store(t)
	env := newStale410BusEnv(t, st)
	card, done := env.pendingMenu(t, t.Context(), menuSet)

	// Make the pending approval stale before the channel callback runs.
	g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, UILabs: w.UILabs{MainContextMenu: w.LabOff}})

	ev, err := json.Marshal(map[string]any{
		"action":  map[string]any{"value": map[string]any{"a": "ix", "id": card.ID, "allow": "1"}},
		"context": map[string]any{"open_message_id": "om_stale_cb", "open_chat_id": "oc_stale"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Click 1 hits live channelResolveAt -> InteractionResolveReceipt{OK: false, Status: "cancelled", Reason: "stale"}.
	resp1, err := env.svc.FeishuAction(t.Context(), assistant.FeishuAction{Event: ev, Action: "owner_stale_1"})
	if err != nil || resp1 == nil || resp1.Toast == nil || resp1.Card == nil {
		t.Fatalf("FeishuAction click 1 = (%+v, %v)", resp1, err)
	}
	if resp1.Toast.Type != "warning" || resp1.Toast.Content != "Not applied (request is no longer current)" {
		t.Fatalf("click 1 toast = %+v, want warning stale message", resp1.Toast)
	}
	rawCard1, _ := json.Marshal(resp1.Card.Data)
	if s1 := string(rawCard1); strings.Contains(s1, "✓") || strings.Contains(s1, "Allowed") || !strings.Contains(s1, "Not applied (request is no longer current)") {
		t.Fatalf("click 1 card = %s", s1)
	}
	<-done
	if got := st.answererCount(); got != 0 {
		t.Fatalf("channel stale resolve must skip cardanswer.Record, got %d", got)
	}

	// Click 2 hits post-finishPending InteractionsGet -> interactionEndedReceipt preserves Reason: "stale".
	resp2, err := env.svc.FeishuAction(t.Context(), assistant.FeishuAction{Event: ev, Action: "owner_stale_2"})
	if err != nil || resp2 == nil || resp2.Toast == nil || resp2.Card == nil {
		t.Fatalf("FeishuAction click 2 = (%+v, %v)", resp2, err)
	}
	if resp2.Toast.Type != "warning" || resp2.Toast.Content != "Not applied (request is no longer current)" {
		t.Fatalf("click 2 toast = %+v, want warning stale message", resp2.Toast)
	}
	rawCard2, _ := json.Marshal(resp2.Card.Data)
	if s2 := string(rawCard2); strings.Contains(s2, "✓") || strings.Contains(s2, "Allowed") || !strings.Contains(s2, "Not applied (request is no longer current)") {
		t.Fatalf("click 2 card = %s", s2)
	}
}

func TestCallerGoneOutcomePreservesReasonAndNoCheckmark(t *testing.T) {
	st := newStale410Store(t)
	env := newStale410BusEnv(t, st)
	callerCtx, cancelCaller := context.WithCancel(t.Context())
	card, done := env.pendingMenu(t, callerCtx, menuSet)

	// Cancel the waiting caller before anyone answers -> triggers caller_gone cleanup.
	cancelCaller()
	<-done

	status, kept, err := st.InteractionOutcome(t.Context(), card.ID)
	if err != nil || status != "cancelled" || kept == nil || !kept.Dismiss || kept.Reason != "caller_gone" {
		t.Fatalf("stored outcome = (%q, %+v, %v), want cancelled + {Dismiss:true, Reason:caller_gone}", status, kept, err)
	}
	// Verify channelsEnded text & botcard markdown omit checkmark and never say Dismissed/已忽略.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		how := fleetview.ResolutionText(lang, card, *kept)
		if botcard.ClosedOutcomeApplied(lang, how) {
			t.Fatalf("ClosedOutcomeApplied(%q, %q) = true, want false", lang, how)
		}
		if md := botcard.ClosedOutcomeMarkdown(lang, how); strings.Contains(md, "✓") || strings.Contains(md, "Dismissed") || strings.Contains(md, "已忽略") {
			t.Fatalf("ClosedOutcomeMarkdown(%q) = %q", lang, md)
		}
	}

	// A late HTTP resolve after caller_gone returns HTTP 410 approval_cancelled / caller_gone.
	code, body := env.httpResolve(t, card.ID, "zh-Hans", `{"allow":true}`)
	assertGone410Body(t, "late caller_gone HTTP", code, body, "approval_cancelled", "caller_gone", "未执行（发起方已停止等待）")

	// A late channel callback also surfaces caller_gone warning without checkmark.
	ev, _ := json.Marshal(map[string]any{
		"action":  map[string]any{"value": map[string]any{"a": "ix", "id": card.ID, "allow": "1"}},
		"context": map[string]any{"open_message_id": "om_cg_cb", "open_chat_id": "oc_cg"},
	})
	resp, err := env.svc.FeishuAction(t.Context(), assistant.FeishuAction{Event: ev, Action: "owner_cg"})
	if err != nil || resp == nil || resp.Toast == nil || resp.Card == nil {
		t.Fatalf("FeishuAction caller_gone = (%+v, %v)", resp, err)
	}
	if resp.Toast.Type != "warning" || resp.Toast.Content != "Not applied (caller stopped waiting)" {
		t.Fatalf("caller_gone toast = %+v", resp.Toast)
	}
	rawCard, _ := json.Marshal(resp.Card.Data)
	if cs := string(rawCard); strings.Contains(cs, "✓") || strings.Contains(cs, "Dismissed") || !strings.Contains(cs, "Not applied (caller stopped waiting)") {
		t.Fatalf("caller_gone card = %s", cs)
	}
}

func TestConcurrentDoubleClickSuccessReturnsIdempotent200(t *testing.T) {
	st := newStale410Store(t)
	env := newStale410BusEnv(t, st)
	card, done := env.pendingMenu(t, t.Context(), menuSet)

	enteredApply := make(chan struct{})
	releaseApply := make(chan struct{})
	st.beforeCAS = func() {
		close(enteredApply)
		<-releaseApply
	}

	type httpRes struct {
		code int
		body map[string]any
	}
	click1 := make(chan httpRes, 1)
	go func() {
		c, b := env.httpResolve(t, card.ID, "en", `{"allow":true}`)
		click1 <- httpRes{c, b}
	}()

	select {
	case <-enteredApply:
	case <-time.After(5 * time.Second):
		t.Fatal("click 1 never entered op.Apply")
	}

	click2 := make(chan httpRes, 1)
	go func() {
		c, b := env.httpResolve(t, card.ID, "en", `{"allow":true}`)
		click2 <- httpRes{c, b}
	}()

	select {
	case early := <-click2:
		t.Fatalf("click 2 returned prematurely before Apply settled: %+v", early)
	case <-time.After(40 * time.Millisecond):
	}

	close(releaseApply)

	res1 := <-click1
	res2 := <-click2
	if res1.code != http.StatusOK || res1.body["ok"] != true {
		t.Fatalf("click 1 = (%d, %v), want 200 ok", res1.code, res1.body)
	}
	if res2.code != http.StatusOK || res2.body["ok"] != true || res2.body["already"] != true || res2.body["status"] != "resolved" {
		t.Fatalf("click 2 = (%d, %v), want 200 already resolved", res2.code, res2.body)
	}
	if toolRes := <-done; toolRes.IsError || !strings.Contains(labResultText(toolRes), "Saved "+menuKey) {
		t.Fatalf("tool result = %+v", toolRes)
	}
	if got := st.answererCount(); got != 1 {
		t.Fatalf("cardanswer.Record count = %d, want 1", got)
	}
}

func (e *stale410Env) pendingMenuFor(t *testing.T, ctx context.Context, session, args string) (proto.Interaction, <-chan proto.ToolResult) {
	t.Helper()
	done := make(chan proto.ToolResult, 1)
	go func() { done <- callSettingsTool(ctx, e.svc, session, json.RawMessage(args)) }()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case card := <-e.cards:
		return card, done
	case got := <-done:
		t.Fatalf("expected approval card for %s, got %s", session, labResultText(got))
	case <-timer.C:
		t.Fatalf("timed out waiting for approval card for %s", session)
	}
	return proto.Interaction{}, nil
}

func TestOneShotPreparedApprovalRefusesStaleAndExpiredAllow(t *testing.T) {
	t.Run("stale_allow_matches_online_410", func(t *testing.T) {
		runStaleCase := func(t *testing.T, session string, wantClarify bool) (int, map[string]any) {
			t.Helper()
			st := newStale410Store(t)
			env := newStale410BusEnv(t, st)
			card, done := env.pendingMenuFor(t, t.Context(), session, menuSet)
			if card.CanClarify != wantClarify {
				t.Fatalf("session %q card.CanClarify = %v, want %v", session, card.CanClarify, wantClarify)
			}
			// Mutate profile while the card is pending so Apply fails with ErrStale.
			g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, UILabs: w.UILabs{MainContextMenu: w.LabOff}})

			code, body := env.httpResolve(t, card.ID, "en", `{"allow":true}`)
			assertGone410Body(t, session+" stale allow", code, body, "approval_stale", "stale", "Not applied (request is no longer current)")

			toolRes := <-done
			if !strings.Contains(labResultText(toolRes), "fresh approval") {
				t.Fatalf("%s tool result = %s", session, labResultText(toolRes))
			}
			if got := st.answererCount(); got != 0 {
				t.Fatalf("%s cardanswer.Record = %d, want 0", session, got)
			}
			code2, body2 := env.httpResolve(t, card.ID, "en", `{"allow":true}`)
			assertGone410Body(t, session+" repeat stale allow", code2, body2, "approval_stale", "stale", "Not applied (request is no longer current)")
			return code, body
		}

		onlineCode, onlineBody := runStaleCase(t, "conv1", true)
		offlineCode, offlineBody := runStaleCase(t, "offline-conv", false)
		if offlineCode != onlineCode || offlineBody["code"] != onlineBody["code"] || offlineBody["reason"] != onlineBody["reason"] ||
			offlineBody["status"] != onlineBody["status"] || offlineBody["error"] != onlineBody["error"] {
			t.Fatalf("one-shot stale response (%d, %v) differs from online (%d, %v)", offlineCode, offlineBody, onlineCode, onlineBody)
		}
	})

	t.Run("caller_gone_matches_online_410", func(t *testing.T) {
		st := newStale410Store(t)
		env := newStale410BusEnv(t, st)
		callerCtx, cancelCaller := context.WithCancel(t.Context())
		card, done := env.pendingMenuFor(t, callerCtx, "offline-conv", menuSet)
		if card.CanClarify {
			t.Fatal("offline session card must use one-shot non-clarifiable path")
		}
		cancelCaller()
		<-done

		code, body := env.httpResolve(t, card.ID, "en", `{"allow":true}`)
		assertGone410Body(t, "offline caller_gone", code, body, "approval_cancelled", "caller_gone", "Not applied (caller stopped waiting)")
	})

	t.Run("deny_and_unexpired_allow_unchanged", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			session     string
			wantClarify bool
		}{
			{name: "offline_oneshot", session: "offline-conv", wantClarify: false},
			{name: "online", session: "conv1", wantClarify: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// Deny leaves the setting unchanged and returns 200.
				stDeny := newStale410Store(t)
				envDeny := newStale410BusEnv(t, stDeny)
				denyCard, denyDone := envDeny.pendingMenuFor(t, t.Context(), tc.session, menuSet)
				if denyCard.CanClarify != tc.wantClarify {
					t.Fatalf("CanClarify = %v, want %v", denyCard.CanClarify, tc.wantClarify)
				}
				code, body := envDeny.httpResolve(t, denyCard.ID, "en", `{"allow":false}`)
				if code != http.StatusOK || body["ok"] != true {
					t.Fatalf("deny = (%d, %v), want 200 ok", code, body)
				}
				if res := <-denyDone; res.IsError || !strings.Contains(labResultText(res), "declined") {
					t.Fatalf("deny tool result = %+v", res)
				}

				// Unexpired Allow applies the setting and returns 200.
				stAllow := newStale410Store(t)
				envAllow := newStale410BusEnv(t, stAllow)
				allowCard, allowDone := envAllow.pendingMenuFor(t, t.Context(), tc.session, menuSet)
				if allowCard.CanClarify != tc.wantClarify {
					t.Fatalf("CanClarify = %v, want %v", allowCard.CanClarify, tc.wantClarify)
				}
				code, body = envAllow.httpResolve(t, allowCard.ID, "en", `{"allow":true}`)
				if code != http.StatusOK || body["ok"] != true {
					t.Fatalf("unexpired allow = (%d, %v), want 200 ok", code, body)
				}
				if res := <-allowDone; res.IsError || !strings.Contains(labResultText(res), "Saved "+menuKey) {
					t.Fatalf("unexpired allow tool result = %+v", res)
				}
				if got := stAllow.answererCount(); got != 1 {
					t.Fatalf("cardanswer.Record = %d, want 1", got)
				}
			})
		}
	})
}
