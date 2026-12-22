package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeClock struct {
	mu  sync.Mutex
	cur time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{cur: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur = c.cur.Add(d)
}

func sampleInput(cat Category, title string, conf int, exp *time.Time) ProposeInput {
	return ProposeInput{
		Category:      cat,
		TriggerReason: "Morning proactive scan",
		Title:         title,
		Subtitle:      "Synthetic fixture",
		Actions:       []string{"Run safe action step 1"},
		Evidence:      "Verified against synthetic test fixture",
		RiskLevel:     RiskLow,
		Confidence:    conf,
		SavedMins:     10,
		ExecSpec:      ExecSpec{Tool: "example.run", Target: "target-1"},
		ExpiresAt:     exp,
	}
}

func TestStorePersistenceRiskDedupeCooldownAndExpiry(t *testing.T) {
	dir := t.TempDir()
	clk := newFakeClock(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	cfg := DefaultConfig()
	cfg.MaxPending = 3
	cfg.CooldownSkipThreshold = 3
	cfg.CooldownDays = 7

	st, err := OpenStore(dir, cfg, clk.Now)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// 1. High-risk proposals must be rejected.
	high := sampleInput(CategoryCodeGuard, "Delete prod repo", 99, nil)
	high.RiskLevel = RiskHigh
	if _, err := st.AddProposal(high); !errors.Is(err, ErrHighRiskRejected) {
		t.Fatalf("expected ErrHighRiskRejected, got %v", err)
	}

	// 2. Dedupe active proposals.
	in1 := sampleInput(CategoryCodeGuard, "Merge patch PRs", 95, nil)
	in1.DedupeKey = "pr-deps-1"
	p1, err := st.AddProposal(in1)
	if err != nil {
		t.Fatalf("AddProposal 1: %v", err)
	}
	if _, err := st.AddProposal(in1); !errors.Is(err, ErrDuplicateProposal) {
		t.Fatalf("expected ErrDuplicateProposal, got %v", err)
	}

	// 3. Expiry enforcement.
	soon := clk.Now().Add(30 * time.Minute)
	pExp, err := st.AddProposal(sampleInput(CategoryCalendar, "Move 10am sync", 90, &soon))
	if err != nil {
		t.Fatalf("AddProposal exp: %v", err)
	}
	clk.Advance(31 * time.Minute)
	if _, err := st.ApplyDecision(pExp.ID, DecisionApprove, "dec_exp", ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("expected ErrExpired, got %v", err)
	}

	// 4. Deck capacity eviction keeps highest-priority items.
	for i, conf := range []int{60, 80, 99} {
		in := sampleInput(CategoryFocus, "Focus card", conf, nil)
		in.Title = "Focus card " + string(rune('A'+i))
		if _, err := st.AddProposal(in); err != nil {
			t.Fatalf("AddProposal %d: %v", i, err)
		}
	}
	pending, _, _, err := st.Deck()
	if err != nil {
		t.Fatalf("Deck: %v", err)
	}
	if len(pending) != 3 {
		t.Fatalf("expected 3 pending after cap eviction, got %d", len(pending))
	}
	if pending[0].Confidence != 99 {
		t.Fatalf("expected highest confidence card on top, got %d", pending[0].Confidence)
	}

	// 5. Consecutive skips trigger cooldown, and Undo rolls cooldown back.
	for i := 0; i < 3; i++ {
		c, err := st.AddProposal(sampleInput(CategoryCleanup, "Archive mail", 85, nil))
		if err != nil {
			t.Fatalf("AddProposal cleanup %d: %v", i, err)
		}
		if _, err := st.ApplyDecision(c.ID, DecisionReject, DecisionID("skip_"+c.ID.String()), ""); err != nil {
			t.Fatalf("reject %d: %v", i, err)
		}
		if i == 2 {
			// Category is now in cooldown.
			if _, err := st.AddProposal(sampleInput(CategoryCleanup, "Archive mail 4", 85, nil)); !errors.Is(err, ErrCategoryCooldown) {
				t.Fatalf("expected ErrCategoryCooldown, got %v", err)
			}
			// Undo the 3rd skip -> cooldown must be rolled back!
			if _, err := st.Undo(c.ID); err != nil {
				t.Fatalf("Undo 3rd skip: %v", err)
			}
			if _, err := st.AddProposal(sampleInput(CategoryCleanup, "Archive mail 4", 85, nil)); err != nil {
				t.Fatalf("expected cooldown cleared after undo, got %v", err)
			}
		}
	}

	// 6. Persistence reload across restarts + audit log written.
	st2, err := OpenStore(dir, cfg, clk.Now)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	got, err := st2.Get(p1.ID)
	if err != nil || got.Title != p1.Title {
		t.Fatalf("reloaded proposal mismatch: %+v %v", got, err)
	}
	auditBytes, err := os.ReadFile(filepath.Join(dir, auditFileName))
	if err != nil || len(auditBytes) == 0 {
		t.Fatalf("expected non-empty audit.jsonl, got err=%v len=%d", err, len(auditBytes))
	}
}

func TestExecutorUndoWindowAndConcurrentIdempotency(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.UndoWindowSeconds = 1
	st, err := OpenStore(dir, cfg, time.Now)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	var ran atomic.Int32
	exec := NewExecutor(st, func(_ context.Context, p Proposal) (string, error) {
		ran.Add(1)
		return "ok:" + p.ID.String(), nil
	}, nil)
	defer exec.Close()

	// Case A: Approve then Undo within window -> runner must NOT fire.
	p1, err := st.AddProposal(sampleInput(CategoryFocus, "Focus tonight", 90, nil))
	if err != nil {
		t.Fatalf("AddProposal p1: %v", err)
	}
	res, err := exec.Decide(p1.ID, DecisionApprove, "dec_undo_1", "")
	if err != nil || res.Proposal.Status != StatusUndoWait {
		t.Fatalf("expected undo_wait, got %+v %v", res, err)
	}
	undone, err := exec.Undo(p1.ID)
	if err != nil || undone.Status != StatusPending {
		t.Fatalf("Undo failed: %+v %v", undone, err)
	}
	time.Sleep(100 * time.Millisecond)
	if ran.Load() != 0 {
		t.Fatalf("runner should not have executed after undo, ran=%d", ran.Load())
	}

	// Case B: Concurrent idempotent Decide with same DecisionID -> runner fires exactly once.
	p2, err := st.AddProposal(sampleInput(CategoryCodeGuard, "Merge deps", 95, nil))
	if err != nil {
		t.Fatalf("AddProposal p2: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = exec.Decide(p2.ID, DecisionApprove, "same_dec_id", "")
		}()
	}
	wg.Wait()

	deadline := time.Now().Add(time.Duration(cfg.UndoWindowSeconds)*time.Second + time.Second)
	for time.Now().Before(deadline) {
		cur, _ := st.Get(p2.ID)
		if cur.Status == StatusDone {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cur, _ := st.Get(p2.ID)
	if cur.Status != StatusDone {
		t.Fatalf("expected StatusDone, got %s", cur.Status)
	}
	if ran.Load() != 1 {
		t.Fatalf("expected runner to execute once, got %d", ran.Load())
	}
	if _, err := exec.Undo(p2.ID); !errors.Is(err, ErrAlreadyExecuting) {
		t.Fatalf("expected ErrAlreadyExecuting after dispatch, got %v", err)
	}
}

func TestHTTPAPIStrictDecodingAndLifecycle(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.UndoWindowSeconds = 5
	st, err := OpenStore(dir, cfg, time.Now)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	a := &app{
		store:    st,
		executor: NewExecutor(st, nil, nil),
		proposer: NewProposer(st, nil, nil, time.Now, nil),
		now:      time.Now,
	}
	defer a.close()
	h := a.routes()

	// Unknown JSON field must fail with 400.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/propose", strings.NewReader(`{"unknown_field":1}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown field, got %d: %s", rec.Code, rec.Body.String())
	}

	// High-risk proposal returns 422.
	highBody := `{"category":"code_guard","trigger_reason":"test","title":"Drop DB","actions":["drop"],"risk_level":"high","confidence":90,"saved_mins":5,"exec_spec":{"tool":"db.drop"}}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/propose", strings.NewReader(highBody))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on high risk, got %d: %s", rec.Code, rec.Body.String())
	}

	// Valid propose -> 201.
	okBody := `{"category":"code_guard","trigger_reason":"CI green","title":"Merge 2 PRs","actions":["Merge PR #1","Delete branch"],"risk_level":"low","confidence":94,"saved_mins":8,"exec_spec":{"tool":"repo.merge"}}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/propose", strings.NewReader(okBody))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var created Proposal
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}

	// GET deck.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/quickpick/deck", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET deck: %d", rec.Code)
	}
	var deckResp deckResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &deckResp); err != nil || len(deckResp.Pending) != 1 {
		t.Fatalf("unexpected deck response: %+v %v", deckResp, err)
	}

	// Decide (approve) + idempotent replay.
	decideBody := `{"decision":"approve","decision_id":"http_dec_1"}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/proposals/"+created.ID.String()+"/decide", strings.NewReader(decideBody))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("decide: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/proposals/"+created.ID.String()+"/decide", strings.NewReader(decideBody))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var replay DecideResult
	if err := json.Unmarshal(rec.Body.Bytes(), &replay); err != nil || !replay.Idempotent {
		t.Fatalf("expected idempotent replay, got %+v %v", replay, err)
	}

	// Undo within 5s window -> 200.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/proposals/"+created.ID.String()+"/undo", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("undo: %d %s", rec.Code, rec.Body.String())
	}

	// Defer -> Requeue -> History.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/proposals/"+created.ID.String()+"/decide", strings.NewReader(`{"decision":"defer","decision_id":"http_dec_2","note":"after lunch"}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("defer: %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/quickpick/history?decision=defer&limit=10", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var hist historyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &hist); err != nil || len(hist.Items) != 1 || hist.Items[0].Note != "after lunch" {
		t.Fatalf("history mismatch: %+v %v", hist, err)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/proposals/"+created.ID.String()+"/requeue", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("requeue: %d %s", rec.Code, rec.Body.String())
	}
}

func TestProtocolConnectorEventsAndDeclarativeUI(t *testing.T) {
	const hubToken = "test-hub-token"
	var sessionQueries atomic.Int32
	sessionsByKey := map[string]hubSession{
		"mac-mini/sess_42": {
			MachineID:     "mac-mini",
			SessionID:     "sess_42",
			Title:         "Unit tests",
			Status:        "idle",
			State:         "unread",
			TurnError:     "API Error: 503 service temporarily unavailable",
			TurnErrorKind: "transient",
		},
		"mac-mini/sess_user_err": {
			MachineID:     "mac-mini",
			SessionID:     "sess_user_err",
			Title:         "Auth issue",
			Status:        "idle",
			State:         "needs_you",
			TurnError:     "API Error: 401 unauthorized",
			TurnErrorKind: "user",
		},
		"mac-mini/sess_interrupted": {
			MachineID: "mac-mini",
			SessionID: "sess_interrupted",
			Title:     "Node reboot",
			Status:    "interrupted",
			State:     "offline",
		},
	}
	hubHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+hubToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		sessionQueries.Add(1)
		mid := r.URL.Query().Get("machine_id")
		sid := r.URL.Query().Get("session_id")
		var list []hubSession
		if s, ok := sessionsByKey[mid+"/"+sid]; ok {
			list = append(list, s)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": list})
	}))
	defer hubHTTP.Close()

	a := newApp(time.Now, nil)
	h := exttest.StartWith(t, authorManifest, exttest.Serve(t, a.program()), func(p *wire.InitializeParams) {
		p.Hub.URL = hubHTTP.URL
		p.Hub.Token = hubToken
	})
	h.Answer("assistant.event", func(json.RawMessage) (any, error) {
		return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryQueued}, nil
	})

	// 1. Connector status & tools.list.
	var status wire.ConnectorStatus
	if err := h.Call("connector.status", wire.ConnectorParams{Contribution: "quickpick"}, &status); err != nil || status.State != wire.ConnectorStateOk {
		t.Fatalf("connector.status: %+v %v", status, err)
	}
	var tools wire.ConnectorTools
	if err := h.Call("connector.tools.list", wire.ConnectorParams{Contribution: "quickpick"}, &tools); err != nil || len(tools.Tools) != 2 {
		t.Fatalf("connector.tools.list: %+v %v", tools, err)
	}

	// 2. Call quickpick_propose via connector.tools.call.
	proposeArgs := bytes.NewBufferString(`{
		"dedupe_key": "tool:1",
		"category": "calendar",
		"trigger_reason": "Tomorrow 10am overlap",
		"title": "Move sync to 14:30",
		"actions": ["Reschedule weekly sync to 14:30"],
		"risk_level": "medium",
		"confidence": 92,
		"saved_mins": 15,
		"exec_spec": {"tool": "calendar.reschedule", "target": "sync"}
	}`)
	var callRes wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{
		Contribution: "quickpick",
		Name:         toolPropose,
		Args:         proposeArgs.Bytes(),
	}, &callRes); err != nil || !strings.Contains(callRes.Text, "qp_") {
		t.Fatalf("tools.call quickpick_propose: %+v %v", callRes, err)
	}

	// 3. Call quickpick_taste_summary.
	var tasteRes wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{
		Contribution: "quickpick",
		Name:         toolTasteSummary,
		Args:         json.RawMessage(`{}`),
	}, &tasteRes); err != nil || !strings.Contains(tasteRes.Text, "calendar") {
		t.Fatalf("tools.call quickpick_taste_summary: %+v %v", tasteRes, err)
	}

	// 4. Hub events proactively generate cards using the real content-free agent.changed payload.
	// ended=false must not trigger a hub lookup or create a card.
	if _, err := a.proposer.HandleEvent(context.Background(), "agent.changed", json.RawMessage(`{
		"machine_id": "mac-mini",
		"session_id": "sess_42",
		"ended": false
	}`)); err != nil {
		t.Fatalf("HandleEvent agent.changed ended=false: %v", err)
	}
	if sessionQueries.Load() != 0 {
		t.Fatalf("ended=false should not query /api/v1/sessions, got %d queries", sessionQueries.Load())
	}

	// ended=true for a non-transient user error must not create a resume card.
	if _, err := a.proposer.HandleEvent(context.Background(), "agent.changed", json.RawMessage(`{
		"machine_id": "mac-mini",
		"session_id": "sess_user_err",
		"ended": true
	}`)); err != nil {
		t.Fatalf("HandleEvent agent.changed user_err: %v", err)
	}

	// Real hub protocol notification event.agent.changed {machine_id, session_id, ended: true}.
	if err := h.Hear("event.agent.changed", map[string]any{
		"machine_id": "mac-mini",
		"session_id": "sess_42",
		"ended":      true,
	}); err != nil {
		t.Fatalf("Hear event.agent.changed: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var resumeCard *Proposal
	for time.Now().Before(deadline) {
		pending, _, _, _ := a.store.Deck()
		for i := range pending {
			if pending[i].DedupeKey == "agent_resume:mac-mini:sess_42" {
				cp := pending[i]
				resumeCard = &cp
				break
			}
		}
		if resumeCard != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if resumeCard == nil {
		t.Fatalf("expected agent_resume proposal from real agent.changed event")
	}
	if resumeCard.ExecSpec.Target != "mac-mini/sess_42" || !strings.Contains(resumeCard.Title, "Unit tests") {
		t.Fatalf("unexpected resume proposal: %+v", resumeCard)
	}

	// Interrupted session (empty turn_error_kind, status=interrupted) also triggers a resume card.
	if _, err := a.proposer.HandleEvent(context.Background(), "agent.changed", json.RawMessage(`{
		"machine_id": "mac-mini",
		"session_id": "sess_interrupted",
		"ended": true
	}`)); err != nil {
		t.Fatalf("HandleEvent agent.changed interrupted: %v", err)
	}

	if _, err := a.proposer.HandleEvent(context.Background(), "inbox.changed", json.RawMessage(`{
		"item_id": "msg_99",
		"source": "Lark",
		"title": "Release window",
		"summary": "Asking when RC ships",
		"draft": "RC ships Thursday 8pm.",
		"needs_you": true
	}`)); err != nil {
		t.Fatalf("HandleEvent inbox.changed: %v", err)
	}

	// 5. Render nav_page & overview_card across locales and tabs, checking every view with wire.CheckView.
	for _, locale := range []string{"zh-Hans", "en", "ja"} {
		for _, tab := range []string{"deck", "deferred", "history", "taste"} {
			var view wire.View
			if err := h.Call("ui.render", wire.UIParams{
				Contribution: "quickpick",
				Locale:       locale,
				State:        ext.EncodeState(pageState{Tab: tab, ShowEvidence: true}),
			}, &view); err != nil {
				t.Fatalf("ui.render (%s/%s): %v", locale, tab, err)
			}
			if err := wire.CheckView(&view); err != nil {
				t.Fatalf("wire.CheckView failed (%s/%s): %v", locale, tab, err)
			}
		}
		var card wire.View
		if err := h.Call("ui.render", wire.UIParams{
			Contribution: "quickpick-card",
			Locale:       locale,
		}, &card); err != nil {
			t.Fatalf("ui.render overview (%s): %v", locale, err)
		}
		if err := wire.CheckView(&card); err != nil {
			t.Fatalf("wire.CheckView overview failed (%s): %v", locale, err)
		}
	}

	// 6. Exercise ui.action: toggle evidence, defer with note, approve, undo.
	pending, _, _, _ := a.store.Deck()
	if len(pending) != 4 {
		t.Fatalf("expected 4 proposals (1 tool + 2 transient/interrupted agent.changed + 1 inbox.changed), got %d", len(pending))
	}
	for _, p := range pending {
		if p.DedupeKey == "agent_resume:mac-mini:sess_user_err" {
			t.Fatalf("non-transient user error session must not produce a proposal")
		}
	}
	var actRes wire.ActionResult
	if err := h.Call("ui.action", wire.UIParams{
		Contribution: "quickpick",
		Locale:       "zh-Hans",
		Action:       actDefer + pending[0].ID.String(),
		Values:       map[string]string{"note": "改成下午 4 点"},
	}, &actRes); err != nil || actRes.View == nil {
		t.Fatalf("ui.action defer: %+v %v", actRes, err)
	}
	if err := wire.CheckView(actRes.View); err != nil {
		t.Fatalf("wire.CheckView after defer: %v", err)
	}

	if err := h.Call("ui.action", wire.UIParams{
		Contribution: "quickpick",
		Locale:       "zh-Hans",
		Action:       actUndo + pending[0].ID.String(),
	}, &actRes); err != nil || actRes.View == nil {
		t.Fatalf("ui.action undo: %+v %v", actRes, err)
	}
	if err := wire.CheckView(actRes.View); err != nil {
		t.Fatalf("wire.CheckView after undo: %v", err)
	}
}

func TestEvictedProposalReturnsExpiredAndDoesNotNotify(t *testing.T) {
	a := newApp(time.Now, nil)
	h := exttest.Start(t, authorManifest, exttest.Serve(t, a.program()), json.RawMessage(`{"max_pending":3}`))
	var assistantEvents atomic.Int32
	h.Answer("assistant.event", func(json.RawMessage) (any, error) {
		assistantEvents.Add(1)
		return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryQueued}, nil
	})

	// Fill deck to capacity (max_pending = 3) with higher-priority cards.
	for i, conf := range []int{99, 95, 90} {
		in := sampleInput(CategoryCodeGuard, "High priority "+string(rune('A'+i)), conf, nil)
		p, err := a.proposer.Propose(context.Background(), in)
		if err != nil || p.Status != StatusPending {
			t.Fatalf("seed proposal %d: status=%s err=%v", i, p.Status, err)
		}
	}
	if got := assistantEvents.Load(); got != 3 {
		t.Fatalf("expected 3 assistant.event notifications for seeded cards, got %d", got)
	}

	// Inserting a lower-priority card (even with confidence >= 85) is evicted immediately:
	// AddProposal/Propose must report expired + ErrDeckFull and emit zero extra notifications.
	low := sampleInput(CategoryFocus, "Lower priority card", 86, nil)
	evicted, err := a.proposer.Propose(context.Background(), low)
	if !errors.Is(err, ErrDeckFull) {
		t.Fatalf("expected ErrDeckFull for evicted insertion, got %v", err)
	}
	if evicted.Status != StatusExpired {
		t.Fatalf("expected returned evicted proposal status=%s, got %s", StatusExpired, evicted.Status)
	}
	if got := assistantEvents.Load(); got != 3 {
		t.Fatalf("evicted proposal must not emit assistant.event, count=%d", got)
	}
	stored, err := a.store.Get(evicted.ID)
	if err != nil || stored.Status != StatusExpired {
		t.Fatalf("expected stored evicted proposal to be expired, got %+v %v", stored, err)
	}
	pending, _, _, err := a.store.Deck()
	if err != nil || len(pending) != 3 {
		t.Fatalf("expected 3 pending cards unchanged, got %d err=%v", len(pending), err)
	}

	// HTTP POST /api/v1/quickpick/propose must return 409 deck_full instead of 201.
	httpBody := `{"category":"focus","trigger_reason":"test","title":"Low priority HTTP","actions":["step 1"],"risk_level":"low","confidence":86,"saved_mins":5,"exec_spec":{"tool":"focus.set"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/propose", strings.NewReader(httpBody))
	rec := httptest.NewRecorder()
	a.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"deck_full"`) {
		t.Fatalf("expected 409 deck_full on evicted HTTP propose, got %d: %s", rec.Code, rec.Body.String())
	}

	// Connector quickpick_propose must fail with error instead of reporting success.
	var callRes wire.ConnectorCallResult
	err = h.Call("connector.tools.call", wire.ConnectorCallParams{
		Contribution: "quickpick",
		Name:         toolPropose,
		Args:         json.RawMessage(httpBody),
	}, &callRes)
	if err == nil {
		t.Fatalf("expected connector quickpick_propose error on evicted insertion, got success: %+v", callRes)
	}
	if got := assistantEvents.Load(); got != 3 {
		t.Fatalf("evicted HTTP/tool proposals must not emit assistant.event, count=%d", got)
	}
}
