package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

func TestModelsSpendingCapRoutesPushAndCircuitIsolation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }))
	spendcap.SwapDefaultForTest(t, lim)

	f := newFakeHub().withMachine()
	f.ownModels = true
	st := newMemStoreL3()
	s := newServiceOn(t, f, st)

	var srvHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srvHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "claude-sonnet-4-6",
			"stop_reason": "end_turn",
			"content":     []map[string]string{{"type": "text", "text": "hello"}},
			"usage":       map[string]int{"input_tokens": 1000, "output_tokens": 500},
		})
	}))
	defer srv.Close()

	key, _ := s.SealKey("secret-k")
	putLaunchers(t, s, StoredLauncher{
		KeySealed: key,
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "gw-main",
			Kind:    "api",
			BaseURL: srv.URL,
			Model:   "claude-sonnet-4-6",
		},
	})
	if err := s.SaveModelRecord(ctx, "kb", 0, assistantwire.ModelBinding{
		Provider: "launcher.gw-main",
		Model:    "claude-sonnet-4-6",
	}); err != nil {
		t.Fatal(err)
	}

	// Configure a 1-call daily spending cap through the real HTTP settings contract.
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/settings/spending-cap",
		strings.NewReader(`{"enabled":true,"action":"stop","daily":{"max_calls":1}}`))
	putRec := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/settings/spending-cap status=%d body=%s", putRec.Code, putRec.Body.String())
	}

	// Verify policy persisted in settings store.
	var stored assistantwire.SpendingCapPolicy
	ok, err := st.Setting(ctx, assistantwire.SpendingCapSettingKey, &stored)
	if err != nil || !ok || !stored.Enabled {
		t.Fatalf("persisted policy ok=%v err=%v stored=%+v", ok, err, stored)
	}

	// Execute 1st purpose call via CountedClient -> succeeds, records tokens + catalog USD estimate, notifies owner once.
	callCtx := spendcap.WithLimiter(ctx, lim)
	client := s.PurposeModel("kb.compress")
	if _, err := client.Chat(callCtx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "go"}}}); err != nil {
		t.Fatalf("1st purpose call failed: %v", err)
	}
	if srvHits.Load() != 1 {
		t.Fatalf("srvHits = %d, want 1", srvHits.Load())
	}

	// Execute 2nd through 15th calls -> all rejected by spending cap WITHOUT hitting server or tripping purposeHealth circuit breaker!
	for i := 0; i < 14; i++ {
		_, err := client.Chat(callCtx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "blocked"}}})
		if !spendcap.IsExceeded(err) {
			t.Fatalf("call %d err = %v, want spending cap exceeded", i+2, err)
		}
		rpcErr := ModelCallError(callCtx, i18n.En, err)
		var re *rpc.Error
		if !errors.As(rpcErr, &re) || re.Code != assistantwire.CodeSpendingCapExceeded {
			t.Fatalf("ModelCallError = %v, want code %q", rpcErr, assistantwire.CodeSpendingCapExceeded)
		}
	}
	if srvHits.Load() != 1 {
		t.Fatalf("blocked calls reached upstream: srvHits=%d, want 1", srvHits.Load())
	}

	// Purpose circuit breaker must remain healthy (not tripped by local cap rejections).
	for _, rec := range s.PurposeHealthState().Snapshots("kb.compress") {
		if rec.State == "open" {
			t.Fatalf("local spending cap rejection must not open purpose circuit breaker: %+v", rec)
		}
	}

	// Owner push notification delivered exactly once for the daily window.
	pushes := s.host.(*serviceHost).Pushes()
	var capPushes int
	for _, p := range pushes {
		if strings.HasPrefix(p.ID, "spending_cap:") {
			capPushes++
			if p.Level != assistantwire.LevelP0 {
				t.Fatalf("spending cap push level = %q, want P0", p.Level)
			}
		}
	}
	if capPushes != 1 {
		t.Fatalf("spending cap owner pushes = %d, want exactly 1", capPushes)
	}

	// GET /api/v1/settings/spending-cap returns live snapshot with breached=true and owner_notified=true.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/settings/spending-cap", nil)
	getRec := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/settings/spending-cap status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var snap assistantwire.SpendingCapSnapshot
	if err := json.Unmarshal(getRec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode GET snapshot: %v", err)
	}
	if !snap.Daily.Breached || !snap.Daily.OwnerNotified || snap.Daily.Calls != 1 {
		t.Fatalf("unexpected GET snapshot: %+v", snap.Daily)
	}
}

type cardSourceCaptureHost struct {
	Host
	sources []string
}

// PhysicalDeviceLayer is absent from this lightweight test host.
func (cardSourceCaptureHost) PhysicalDeviceLayer() DeviceLayer { return nil }

func (h *cardSourceCaptureHost) Push(ctx context.Context, n assistantwire.Notification) {
	h.sources = append(h.sources, platform.CardSource(ctx))
	h.Host.Push(ctx, n)
}

func TestNotifySpendingCapTagsCardSourceContext(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, newMemStoreL3())
	rec := &cardSourceCaptureHost{Host: s.host}
	s.host = rec

	now := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	s.notifySpendingCap(context.Background(), assistantwire.SpendingCapNotice{
		Window:      assistantwire.SpendingCapWindowDaily,
		PeriodStart: now,
		ResetsAt:    now.Add(24 * time.Hour),
		Metric:      assistantwire.SpendingCapMetricCalls,
		Action:      assistantwire.SpendingCapActionStop,
		UsedCalls:   1,
		LimitCalls:  1,
	})
	if len(rec.sources) != 1 || rec.sources[0] != platform.CardSourceSpendingCap {
		t.Fatalf("push card sources = %v, want [%q]", rec.sources, platform.CardSourceSpendingCap)
	}
}

type windowStoreL3 struct {
	*memStoreL3
	daily   assistantwire.SpendingCapWindowUsage
	loads   atomic.Int32
	upserts atomic.Int32
}

func (w *windowStoreL3) LoadSpendCapWindow(_ context.Context, win string, start time.Time) (assistantwire.SpendingCapWindowUsage, time.Time, bool, error) {
	w.loads.Add(1)
	if win == assistantwire.SpendingCapWindowDaily && w.daily.PeriodStart.Equal(start) {
		return w.daily, start.Add(time.Minute), true, nil
	}
	return assistantwire.SpendingCapWindowUsage{}, time.Time{}, false, nil
}

func (w *windowStoreL3) UpsertSpendCapWindow(_ context.Context, u assistantwire.SpendingCapWindowUsage) error {
	w.upserts.Add(1)
	if u.Window == assistantwire.SpendingCapWindowDaily {
		w.daily = u
	}
	return nil
}

func TestModelsSpendingCapWiresWindowStoreAndHydrates(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	dayStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	st := &windowStoreL3{
		memStoreL3: newMemStoreL3(),
		daily: assistantwire.SpendingCapWindowUsage{
			Window: assistantwire.SpendingCapWindowDaily, PeriodStart: dayStart, ResetsAt: dayStart.AddDate(0, 0, 1),
			Calls: 4, TotalTokens: 9000, EstimatedCostUSD: 8.5,
		},
	}
	lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }))
	spendcap.SwapDefaultForTest(t, lim)
	f := newFakeHub().withMachine()
	f.ownModels = true
	_ = newServiceOn(t, f, st)
	if snap := lim.Snapshot(); snap.Daily.Calls != 4 || snap.Daily.EstimatedCostUSD != 8.5 {
		t.Fatalf("hydrated snapshot = %+v, want calls=4 cost=8.5", snap.Daily)
	}

	// [B P0-2] Switching spendcap.Default() to a Component backed by a non-WindowStore (memStoreL3) or nil host
	// MUST explicitly clear the previous WindowStore so the old DB receives 0 subsequent calls.
	_ = newServiceOn(t, f, newMemStoreL3())
	st.loads.Store(0)
	st.upserts.Store(0)
	lim.RecordModelCall(context.Background(), "m1", "api", aiwire.Usage{InputTokens: 1000}, false)
	if err := lim.Flush(context.Background()); err != nil {
		t.Fatalf("Flush after clear: %v", err)
	}
	if err := lim.HydrateWindows(context.Background()); err != nil {
		t.Fatalf("HydrateWindows after clear: %v", err)
	}
	lim.Reset(assistantwire.SpendingCapWindowDaily)
	if st.loads.Load() != 0 || st.upserts.Load() != 0 {
		t.Fatalf("old WindowStore leaked across lifecycle: loads=%d upserts=%d", st.loads.Load(), st.upserts.Load())
	}

	// Also verify nil host clears a previously attached WindowStore.
	_ = newServiceOn(t, f, st)
	New(nil).loadSpendingCapPolicy(context.Background(), lim)
	st.loads.Store(0)
	st.upserts.Store(0)
	lim.Reset(assistantwire.SpendingCapWindowDaily)
	if st.loads.Load() != 0 || st.upserts.Load() != 0 {
		t.Fatalf("nil-host loadSpendingCapPolicy leaked old WindowStore: loads=%d upserts=%d", st.loads.Load(), st.upserts.Load())
	}
}

type workflowBudgetMemStore struct {
	*memStoreL3
	mu          sync.Mutex
	modelTokens int64
	resumed     assistantwire.WorkflowID
}

func (w *workflowBudgetMemStore) ReserveWorkflowBudget(context.Context, db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error) {
	return db.WorkflowBudgetResult{Allowed: true}, nil
}
func (w *workflowBudgetMemStore) RecordWorkflowUsage(_ context.Context, p db.WorkflowUsageParams) (db.WorkflowBudgetResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.modelTokens += p.InputTokens + p.OutputTokens + p.CacheReadTokens + p.CacheWriteTokens
	return db.WorkflowBudgetResult{Allowed: true, Snapshot: assistantwire.WorkflowBudgetSnapshot{WorkflowID: p.Scope.WorkflowID, TotalTokens: w.modelTokens}}, nil
}
func (w *workflowBudgetMemStore) ReconcileWorkflowSessionUsage(_ context.Context, p db.WorkflowUsageParams) (db.WorkflowBudgetResult, error) {
	return w.RecordWorkflowUsage(context.Background(), p)
}
func (w *workflowBudgetMemStore) ReleaseWorkflowReservation(context.Context, assistantwire.WorkflowID, int64) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	return assistantwire.WorkflowBudgetSnapshot{}, false, nil
}
func (w *workflowBudgetMemStore) LoadWorkflowBudget(_ context.Context, wf assistantwire.WorkflowID) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return assistantwire.WorkflowBudgetSnapshot{WorkflowID: wf, State: assistantwire.BudgetStateActive, TotalTokens: w.modelTokens}, true, nil
}
func (w *workflowBudgetMemStore) ListWorkflowBudgets(context.Context, assistantwire.BudgetState, int) ([]assistantwire.WorkflowBudgetSnapshot, error) {
	return nil, nil
}
func (w *workflowBudgetMemStore) ResumeWorkflowBudget(_ context.Context, wf assistantwire.WorkflowID, _ assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.resumed = wf
	return assistantwire.WorkflowBudgetSnapshot{WorkflowID: wf, State: assistantwire.BudgetStateActive}, true, nil
}

func TestModelsWorkflowBudgetRoutesAndSpendCapUsageObserver(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }))
	spendcap.SwapDefaultForTest(t, lim)

	f := newFakeHub().withMachine()
	f.ownModels = true
	st := &workflowBudgetMemStore{memStoreL3: newMemStoreL3()}
	s := newServiceOn(t, f, st)

	// GET/PUT /api/v1/settings/workflow-budget mounted alongside spending-cap routes.
	getRec := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/v1/settings/workflow-budget", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/settings/workflow-budget status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	putRec := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/api/v1/settings/workflow-budget",
		strings.NewReader(`{"mode":"enforce","max_tokens":50000}`)))
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/settings/workflow-budget status=%d body=%s", putRec.Code, putRec.Body.String())
	}
	var saved assistantwire.WorkflowBudgetPolicy
	if ok, err := st.Setting(ctx, assistantwire.WorkflowBudgetPolicySettingKey, &saved); err != nil || !ok || saved.Mode != assistantwire.BudgetModeEnforce || saved.MaxTokens != 50000 {
		t.Fatalf("persisted workflow budget policy ok=%v err=%v saved=%+v", ok, err, saved)
	}

	// Verify ambient Hub HTTP trace lineage (Main Chat / Leader / Inbox / KB without explicit WithScope)
	// does NOT pollute workflow_budgets!
	ambientHTTP := rpc.WithLineage(ctx, rpc.LineageID("lin_0123456789abcdef"))
	lim.RecordModelCall(ambientHTTP, "claude-sonnet-4-6", "api", aiwire.Usage{InputTokens: 9000, OutputTokens: 1000}, false)
	st.mu.Lock()
	ambientTokens := st.modelTokens
	st.mu.Unlock()
	if ambientTokens != 0 {
		t.Fatalf("ambient HTTP lineage polluted workflowbudget with %d tokens, want 0", ambientTokens)
	}

	// Verify spendcap UsageObserver attributes Manager LLM call tokens ONLY when ctx carries explicit WithScope.
	sc := workflowbudget.TodoScope("todo-obs", "conv-1", "", 0)
	lim.RecordModelCall(workflowbudget.WithScope(ctx, sc), "claude-sonnet-4-6", "api", aiwire.Usage{InputTokens: 1200, OutputTokens: 300}, false)
	if snap := lim.Snapshot(); snap.Daily.TotalTokens != 11500 {
		t.Fatalf("spendcap snapshot TotalTokens=%d, want 11500", snap.Daily.TotalTokens)
	}
	st.mu.Lock()
	gotTokens := st.modelTokens
	st.mu.Unlock()
	if gotTokens != 1500 {
		t.Fatalf("spendcap UsageObserver attributed %d workflow tokens, want 1500", gotTokens)
	}

	// Verify POST /api/v1/assistant/budgets/{workflow_id}/resume reaches workflowbudget.Store.
	resRec := httptest.NewRecorder()
	s.host.(*serviceHost).ServeHTTP(resRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/budgets/todo:todo-obs/resume", strings.NewReader(`{}`)))
	if resRec.Code != http.StatusOK || st.resumed != "todo:todo-obs" {
		t.Fatalf("POST resume status=%d resumed=%q body=%s", resRec.Code, st.resumed, resRec.Body.String())
	}
}
