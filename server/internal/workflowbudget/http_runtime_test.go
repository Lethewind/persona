package workflowbudget_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

type fakeRuntimeHost struct {
	mu     sync.Mutex
	exempt map[string]bool
	todos  map[string]struct {
		partOf, origin string
		hasAgents      bool
	}
	sessions map[string]struct{ todoID, origin string }
	a2a      map[string]struct{ id, srcM, srcS string }
	notices  map[string]string
	lang     i18n.Lang
	mainConv string
	pricer   func(string) *proto.ModelPrice
	pending  map[string]proto.Interaction
}

func (h *fakeRuntimeHost) IsExempt(_ context.Context, _, session string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.exempt[session]
}
func (h *fakeRuntimeHost) Canonical(m string) string               { return m }
func (h *fakeRuntimeHost) Lang(context.Context) i18n.Lang          { return h.lang }
func (h *fakeRuntimeHost) MainConversation(context.Context) string { return h.mainConv }
func (h *fakeRuntimeHost) TodoLookup(id string) (string, string, bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.todos[id]
	return v.partOf, v.origin, v.hasAgents, ok
}
func (h *fakeRuntimeHost) TaskOf(_ context.Context, m, sid string) (string, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.sessions[m+"/"+sid]
	return v.todoID, v.origin, ok
}
func (h *fakeRuntimeHost) A2ALaunchParent(_ context.Context, m, sid string) (string, string, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.a2a[m+"/"+sid]
	return v.id, v.srcM, v.srcS, ok
}
func (h *fakeRuntimeHost) ModelPrice(m string) *proto.ModelPrice {
	if h.pricer != nil {
		return h.pricer(m)
	}
	return &proto.ModelPrice{Input: 10.0, Output: 10.0}
}
func (h *fakeRuntimeHost) AppendFeedNoticeOnce(_ context.Context, id, conv, _, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.notices == nil {
		h.notices = map[string]string{}
	}
	if _, exists := h.notices[id]; !exists {
		h.notices[id] = conv + "|" + text
	}
}
func (h *fakeRuntimeHost) StartAsyncWrite(fn func(context.Context)) { fn(context.Background()) }
func (h *fakeRuntimeHost) noticeCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.notices)
}

func TestW3LineageIntegrationAndTrilingualNotices(t *testing.T) {
	// W3-1 rpc.CallerLineage -> ScopeFromContext and WithScope -> outbound rpc.WithLineage propagation.
	cConn, sConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var serverSeenLineage rpc.LineageID
	var serverSeenWF assistantwire.WorkflowID
	srv := rpc.New("srv", sConn)
	srv.AcceptTrace = true
	srv.OnRequest = func(hctx context.Context, method string, _ json.RawMessage) (any, error) {
		serverSeenLineage = rpc.CallerLineage(hctx)
		if sc, ok := workflowbudget.ScopeFromContext(hctx); ok {
			serverSeenWF = sc.WorkflowID()
		}
		return map[string]bool{"ok": true}, nil
	}
	go func() { _ = srv.Serve(ctx, sConn) }()

	cli := rpc.New("cli", cConn)
	go func() { _ = cli.Serve(ctx, cConn) }()
	t.Cleanup(func() {
		cli.Close(nil)
		srv.Close(nil)
	})

	sc := workflowbudget.TodoScope("todo_root_42", "conv_main", "", 0)
	callCtx := workflowbudget.WithScope(ctx, sc)
	var out map[string]bool
	if err := cli.Call(callCtx, "demo.ping", map[string]any{}, &out); err != nil {
		t.Fatalf("rpc.Call: %v", err)
	}
	if serverSeenLineage != rpc.LineageID("todo:todo_root_42") || serverSeenWF != assistantwire.WorkflowID("todo:todo_root_42") {
		t.Fatalf("W3-1 lineage propagation mismatch: lineage=%q wf=%q", serverSeenLineage, serverSeenWF)
	}

	// W3-1 lineage normalization avoids lin:lin_ double prefix; ExplicitScopeFromContext ignores ambient HTTP trace.
	if got := workflowbudget.WorkflowIDForLineage(rpc.LineageID("lin_0123456789abcdef")); got != assistantwire.WorkflowID("lin:0123456789abcdef") {
		t.Fatalf("WorkflowIDForLineage(lin_...) = %q, want lin:0123456789abcdef", got)
	}
	ambientCtx := rpc.WithLineage(ctx, rpc.LineageID("lin_0123456789abcdef"))
	if _, ok := workflowbudget.ExplicitScopeFromContext(ambientCtx); ok {
		t.Fatal("ExplicitScopeFromContext must ignore ambient rpc.CallerLineage")
	}
	if sc, _, _, _ := workflowbudget.BuildAgentStartScope(ambientCtx, "", "", "", "", "main-chat", true, nil); sc.WorkflowID() != "" {
		t.Fatalf("exempt caller with ambient HTTP lineage must yield empty scope, got %+v", sc)
	}
	// Anti-escape: bounded worker passing another targetTodoID stays bound to caller's root workflow!
	if sc, _, _, addChild := workflowbudget.BuildAgentStartScope(ambientCtx, "t_other", "t_child", "conv-1", "", "w1", false, func(id string) (string, string, bool) {
		if id == "t_child" {
			return "t_parent", "conv-1", true
		}
		return "", "conv-1", true
	}); sc.WorkflowID() != "todo:t_parent" || addChild != 1 {
		t.Fatalf("worker agent_start escaped parent budget: wf=%q addChild=%d", sc.WorkflowID(), addChild)
	}
	// Cross-todo and A2A->Todo BuildTodoScope inheritance preserve parent WorkflowID and increment depth.
	a2aParentCtx := workflowbudget.WithScope(ctx, workflowbudget.A2AScope("a2a-root", "conv-1", "", 1))
	inheritedTodo := workflowbudget.BuildTodoScope(a2aParentCtx, "t_sub", "conv-1", nil, 0)
	if inheritedTodo.WorkflowID() != "a2a:a2a-root" || inheritedTodo.Depth() < 2 {
		t.Fatalf("A2A->Todo inheritance mismatch: wf=%q depth=%d", inheritedTodo.WorkflowID(), inheritedTodo.Depth())
	}

	// Trilingual feedNotice & queue reason localization across en, zh-Hans, ja.
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "token limit"},
		{i18n.ZhHans, "Token 上限"},
		{i18n.Ja, "トークン上限"},
	} {
		msg := workflowbudget.PausedFeedNotice(tc.lang, "todo:r1", workflowbudget.DimTokens)
		if !strings.Contains(msg, tc.want) || !strings.Contains(msg, "todo:r1") {
			t.Fatalf("lang=%s PausedFeedNotice=%q missing %q", tc.lang, msg, tc.want)
		}
		reason := workflowbudget.PausedQueueReason(tc.lang, workflowbudget.DimTokens)
		if !strings.Contains(reason, tc.want) {
			t.Fatalf("lang=%s PausedQueueReason=%q missing %q", tc.lang, reason, tc.want)
		}
	}

	// SumTranscriptUsage deduplicates (ID, Model) and sums Fold.Usage cleanly.
	items := []proto.Item{
		{Usage: []proto.TokenUsage{
			{ID: "u1", Model: "m1", Input: 1000, Output: 500},
			{ID: "u1", Model: "m1", Input: 1000, Output: 500}, // duplicate
		}},
		{Fold: &proto.Fold{Usage: []proto.TokenUsage{
			{ID: "u2", Model: "m1", Input: 200, Output: 100, CacheRead: 50},
		}}},
	}
	delta := workflowbudget.SumTranscriptUsage(items, func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10, Output: 20} })
	if delta.TotalTokens() != 1850 {
		t.Fatalf("SumTranscriptUsage TotalTokens = %d, want 1850", delta.TotalTokens())
	}
}

func TestWorkflowBudgetHTTPRoutesAndRealPostgresE2E_T1_to_T7(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := db.Open(ctx, url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now().UTC()
	var fullAccess atomic.Bool
	fullAccess.Store(true)
	var resumedIDs []assistantwire.WorkflowID

	ctrl := workflowbudget.NewController(store,
		workflowbudget.WithMode(workflowbudget.ModeShadow),
		workflowbudget.WithDigest(store, time.Hour),
		workflowbudget.WithClock(func() time.Time { return t0 }),
	)
	mux := http.NewServeMux()
	workflowbudget.Routes(
		func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) },
		func() workflowbudget.DigestStore { return store },
		func() *workflowbudget.Controller { return ctrl },
		func(*http.Request) bool { return fullAccess.Load() },
		func(r *http.Request) i18n.Lang { return i18n.FromRequest(r).Or(i18n.En) },
		func(_ context.Context, wf assistantwire.WorkflowID) { resumedIDs = append(resumedIDs, wf) },
	)

	doReq := func(method, target, body string) *httptest.ResponseRecorder {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, rdr)
		req.Header.Set("Accept-Language", "en")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Non-full access rejected with 403 across all 5 endpoints.
	fullAccess.Store(false)
	for _, ep := range [][2]string{
		{http.MethodGet, "/api/v1/settings/workflow-budget"},
		{http.MethodPut, "/api/v1/settings/workflow-budget"},
		{http.MethodGet, "/api/v1/assistant/budgets"},
		{http.MethodGet, "/api/v1/assistant/budgets/todo:x"},
		{http.MethodPost, "/api/v1/assistant/budgets/todo:x/resume"},
	} {
		if rec := doReq(ep[0], ep[1], `{}`); rec.Code != http.StatusForbidden {
			t.Fatalf("non-full %s %s status=%d, want 403", ep[0], ep[1], rec.Code)
		}
	}
	fullAccess.Store(true)

	// Default policy is shadow; invalid mode/state/limit rejected with 400.
	if rec := doReq(http.MethodGet, "/api/v1/settings/workflow-budget", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET settings status=%d body=%s", rec.Code, rec.Body.String())
	} else {
		var p assistantwire.WorkflowBudgetPolicy
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		if p.Mode != assistantwire.BudgetModeShadow {
			t.Fatalf("default policy mode=%q, want shadow", p.Mode)
		}
	}
	if rec := doReq(http.MethodPut, "/api/v1/settings/workflow-budget", `{"mode":"bogus"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid mode status=%d, want 400", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/api/v1/assistant/budgets?state=invalid", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid state status=%d, want 400", rec.Code)
	}
	if rec := doReq(http.MethodGet, "/api/v1/assistant/budgets?limit=0", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid limit status=%d, want 400", rec.Code)
	}

	host := &fakeRuntimeHost{
		exempt: map[string]bool{"main-chat": true, "dir-leader": true},
		todos: map[string]struct {
			partOf, origin string
			hasAgents      bool
		}{
			"t_root":  {partOf: "", origin: "main-chat"},
			"t_child": {partOf: "t_root", origin: "main-chat"},
			"t_grand": {partOf: "t_child", origin: "main-chat"},
		},
		sessions: map[string]struct{ todoID, origin string }{
			"m1/w1": {todoID: "t_root", origin: "main-chat"},
			"m2/w2": {todoID: "t_child", origin: "main-chat"},
		},
		lang:     i18n.En,
		mainConv: "main-chat",
		pending: map[string]proto.Interaction{
			"ix-owner-1": {ID: "ix-owner-1", Kind: proto.IxPermission, ToolName: "Bash", Summary: "owner approval pending"},
		},
	}
	rt := workflowbudget.NewRuntime(ctrl, host)

	// T5: Shadow mode (via PUT settings) breaches without pausing or emitting notices, surfaces StateDegraded.
	if rec := doReq(http.MethodPut, "/api/v1/settings/workflow-budget", `{"mode":"shadow","max_tokens":500,"max_attempts":1,"max_depth":1,"max_children":1}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT shadow policy status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := rt.ReservePlanTask(ctx, "t_root", false, false, false, false); err != nil {
		t.Fatalf("T5 shadow attempt 1 err=%v", err)
	}
	if _, err := rt.ReservePlanTask(ctx, "t_grand", true, false, false, false); err != nil {
		t.Fatalf("T5 shadow breach must NOT error/pause: err=%v", err)
	}
	if host.noticeCount() != 0 {
		t.Fatalf("T5 shadow mode must emit 0 notices, got %d", host.noticeCount())
	}
	if snaps := ctrl.BreakerSnapshots(t0); len(snaps) == 0 || snaps[0].State() != breakerreg.StateDegraded {
		t.Fatalf("T5 shadow breaker = %+v, want StateDegraded", snaps)
	}

	// T4: Main Chat and Direction Leader are strictly exempt from workflow usage attribution.
	rt.RecordSessionUsage(ctx, "m1", "main-chat", map[string]proto.UsageCounts{"claude-sonnet-4-6": {Input: 900_000, Output: 100_000}}, false)
	rt.RecordSessionUsage(ctx, "m1", "dir-leader", map[string]proto.UsageCounts{"claude-sonnet-4-6": {Input: 900_000, Output: 100_000}}, false)
	rt.ReconcileTranscript(ctx, "t_root", "main-chat", "m1", "main-chat", []proto.Item{{Usage: []proto.TokenUsage{{ID: "m-u1", Input: 500_000}}}})
	snapBefore, ok, err := ctrl.Load(ctx, "todo:t_root")
	if err != nil || !ok || snapBefore.DTO().TotalTokens != 0 {
		t.Fatalf("T4 exempt sessions must not charge workflow tokens: ok=%v err=%v tot=%d", ok, err, snapBefore.DTO().TotalTokens)
	}

	// T3: Zero double-count across node_session rolling updates, reconnect replay, transcript reconciliation, and Manager restart.
	rt.RecordSessionUsage(ctx, "m1", "w1", map[string]proto.UsageCounts{"claude-sonnet-4-6": {Input: 300, Output: 100}}, false)
	rt.RecordSessionUsage(ctx, "m1", "w1", map[string]proto.UsageCounts{"claude-sonnet-4-6": {Input: 300, Output: 100}}, false) // replay
	// Turn-end transcript reports 350 in / 150 out (50+50 above node_session) -> adds ONLY +100!
	rt.ReconcileTranscript(ctx, "t_root", "main-chat", "m1", "w1", []proto.Item{
		{Usage: []proto.TokenUsage{{ID: "tu-1", Model: "claude-sonnet-4-6", Input: 350, Output: 150}}},
	})
	// Late node_session catches up to 350/150 -> adds 0!
	rt.RecordSessionUsage(ctx, "m1", "w1", map[string]proto.UsageCounts{"claude-sonnet-4-6": {Input: 350, Output: 150}}, false)
	// Simulate Manager restart with fresh Controller + LoadPolicy + HydratePaused.
	ctrl2 := workflowbudget.NewController(store, workflowbudget.WithDigest(store, time.Hour), workflowbudget.WithClock(func() time.Time { return t0 }))
	if err := workflowbudget.LoadPolicy(ctx, store, ctrl2); err != nil {
		t.Fatalf("T3 LoadPolicy after restart: %v", err)
	}
	reloaded, ok, err := ctrl2.Load(ctx, "todo:t_root")
	if err != nil || !ok || reloaded.DTO().TotalTokens != 500 || reloaded.DTO().AttemptsUsed != 2 {
		t.Fatalf("T3 restart+watermark dedup mismatch: ok=%v err=%v snap=%+v", ok, err, reloaded.DTO())
	}

	// T1 + T6: Switch to enforce via HTTP PUT; breach pauses silently, writes exactly 1 feedNotice,
	// leaves pending ownerDecides card untouched, flushes hourly digest, and manual HTTP resume wakes & unblocks.
	if rec := doReq(http.MethodPut, "/api/v1/settings/workflow-budget", `{"mode":"enforce","max_tokens":500,"max_attempts":5,"max_depth":2,"max_children":2}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT enforce policy status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Repeat blocked dispatches -> must pause silently and emit ONLY ONE deduplicated feedNotice.
	for attempt := range 3 {
		_, rerr := rt.ReservePlanTask(ctx, "t_child", false, false, false, false)
		if !workflowbudget.IsPaused(rerr) {
			t.Fatalf("T6 enforce attempt %d expected PausedError, got %v", attempt, rerr)
		}
	}
	if host.noticeCount() != 1 {
		t.Fatalf("T6 expected exactly 1 deduplicated feedNotice, got %d: %+v", host.noticeCount(), host.notices)
	}
	if _, stillPending := host.pending["ix-owner-1"]; !stillPending {
		t.Fatal("T6 pending ownerDecides card must remain untouched")
	}
	// Hourly digest flushes once to main conversation, then suppresses within 1h.
	rt.FlushDigest(ctx, t0)
	if host.noticeCount() != 2 {
		t.Fatalf("T6 expected 1 pause notice + 1 digest notice, got %d: %+v", host.noticeCount(), host.notices)
	}
	// List paused via HTTP GET /api/v1/assistant/budgets?state=paused.
	if rec := doReq(http.MethodGet, "/api/v1/assistant/budgets?state=paused", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET paused budgets status=%d body=%s", rec.Code, rec.Body.String())
	} else {
		var list assistantwire.WorkflowBudgetListResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &list)
		if len(list.Items) != 1 || list.Items[0].WorkflowID != "todo:t_root" || list.Items[0].State != assistantwire.BudgetStatePaused {
			t.Fatalf("GET paused list = %+v", list)
		}
	}
	// Manual resume via HTTP POST /api/v1/assistant/budgets/todo:t_root/resume with +1000 tokens, +5 attempts, +2 children.
	if rec := doReq(http.MethodPost, "/api/v1/assistant/budgets/todo:t_root/resume", `{"add_tokens":1000,"add_attempts":5,"add_children":2}`); rec.Code != http.StatusOK {
		t.Fatalf("POST resume status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(resumedIDs) != 1 || resumedIDs[0] != "todo:t_root" {
		t.Fatalf("onResume callback not invoked: %+v", resumedIDs)
	}
	if !rt.IsPauseCleared(ctx, "main-chat", "t_root") {
		t.Fatal("T6 IsPauseCleared must be true after resume")
	}
	// Next dispatch now succeeds and marks t_child charged once; retry of t_child does NOT double-charge children_spawned!
	if _, err := rt.ReservePlanTask(ctx, "t_child", false, false, false, false); err != nil {
		t.Fatalf("T6 dispatch after resume failed: %v", err)
	}
	snapChild1, _, _ := ctrl.Load(ctx, "todo:t_root")
	if _, err := rt.ReservePlanTask(ctx, "t_child", false, false, false, false); err != nil {
		t.Fatalf("T6 retry of t_child failed: %v", err)
	}
	snapChild2, _, _ := ctrl.Load(ctx, "todo:t_root")
	if snapChild2.DTO().ChildrenSpawned != snapChild1.DTO().ChildrenSpawned {
		t.Fatalf("retry double-charged children_spawned: before=%d after=%d", snapChild1.DTO().ChildrenSpawned, snapChild2.DTO().ChildrenSpawned)
	}

	// Regression checks (multi-turn transcript, multi-model pricing, A2A->Todo inheritance, HTTP bounds/trailing/503/409, mode switch breakers):
	// 1) Multi-model session pricing: 1M Haiku ($1/M=$1.00) + 10k Opus ($15/M=$0.15) = $1.15 (NOT $15.15!).
	host.pricer = func(model string) *proto.ModelPrice {
		switch model {
		case "claude-haiku-4-5":
			return &proto.ModelPrice{Input: 1.0, Output: 5.0}
		case "claude-opus-4-6":
			return &proto.ModelPrice{Input: 15.0, Output: 75.0}
		default:
			return &proto.ModelPrice{Input: 10.0, Output: 10.0}
		}
	}
	host.todos["t_mm"] = struct {
		partOf, origin string
		hasAgents      bool
	}{origin: "main-chat"}
	host.sessions["m1/w_mm"] = struct{ todoID, origin string }{todoID: "t_mm", origin: "main-chat"}
	host.a2a = map[string]struct{ id, srcM, srcS string }{
		"m2/a2a_child": {id: "a2a-1", srcM: "m1", srcS: "w_mm"},
	}
	if rec := doReq(http.MethodPut, "/api/v1/settings/workflow-budget", `{"mode":"enforce","max_tokens":5000000,"max_cost_usd":50,"max_attempts":20,"max_depth":3,"max_children":12}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT mm policy status=%d body=%s", rec.Code, rec.Body.String())
	}
	rt.RecordSessionUsage(ctx, "m1", "w_mm", map[string]proto.UsageCounts{
		"claude-haiku-4-5": {Input: 1_000_000},
		"claude-opus-4-6":  {Input: 10_000},
	}, false)
	mmSnap, ok, err := ctrl.Load(ctx, "todo:t_mm")
	if err != nil || !ok || mmSnap.DTO().TotalTokens != 1_010_000 || mmSnap.DTO().EstimatedCostUSD < 1.14 || mmSnap.DTO().EstimatedCostUSD > 1.16 {
		t.Fatalf("multi-model pricing mismatch: ok=%v err=%v tot=%d cost=%.4f (want 1010000 / $1.15)", ok, err, mmSnap.DTO().TotalTokens, mmSnap.DTO().EstimatedCostUSD)
	}
	// 2) Todo worker -> A2A child rolls up live usage & dispatch into parent todo:t_mm!
	rt.RecordSessionUsage(ctx, "m2", "a2a_child", map[string]proto.UsageCounts{"claude-haiku-4-5": {Input: 50_000}}, false)
	mmAfterA2A, _, _ := ctrl.Load(ctx, "todo:t_mm")
	if mmAfterA2A.DTO().TotalTokens != 1_060_000 {
		t.Fatalf("A2A child of todo worker did not roll up into todo:t_mm: tot=%d, want 1060000", mmAfterA2A.DTO().TotalTokens)
	}
	if err := rt.ReserveDispatch(ctx, "m2", "a2a_child", "a2a-2"); err != nil {
		t.Fatalf("A2A grandchild ReserveDispatch under todo:t_mm failed: %v", err)
	}
	mmAfterDisp, _, _ := ctrl.Load(ctx, "todo:t_mm")
	if mmAfterDisp.DTO().ChildrenSpawned != 1 {
		t.Fatalf("A2A grandchild dispatch did not charge todo:t_mm children_spawned: got %d", mmAfterDisp.DTO().ChildrenSpawned)
	}
	// 3) Multi-turn transcript reconciliation (Turn 2 < Turn 1) accumulates and emits pause notice on breach!
	host.todos["t_mt"] = struct {
		partOf, origin string
		hasAgents      bool
	}{origin: "main-chat"}
	if rec := doReq(http.MethodPut, "/api/v1/settings/workflow-budget", `{"mode":"enforce","max_tokens":1200,"max_attempts":10,"max_depth":3,"max_children":12}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT mt policy status=%d", rec.Code)
	}
	noticesBeforeMT := host.noticeCount()
	rt.ReconcileTranscript(ctx, "t_mt", "main-chat", "m3", "s_mt", []proto.Item{{Usage: []proto.TokenUsage{{ID: "t1", Model: "claude-haiku-4-5", Input: 1000}}}})
	rt.ReconcileTranscript(ctx, "t_mt", "main-chat", "m3", "s_mt", []proto.Item{{Usage: []proto.TokenUsage{{ID: "t2", Model: "claude-haiku-4-5", Input: 400}}}})
	mtSnap, _, _ := ctrl.Load(ctx, "todo:t_mt")
	if mtSnap.DTO().TotalTokens != 1400 || mtSnap.State() != workflowbudget.StatePaused {
		t.Fatalf("multi-turn transcript reconciliation failed: tot=%d state=%s (want 1400/paused)", mtSnap.DTO().TotalTokens, mtSnap.State())
	}
	if host.noticeCount() != noticesBeforeMT+1 {
		t.Fatalf("transcript-triggered pause must emit 1 feedNotice: before=%d after=%d", noticesBeforeMT, host.noticeCount())
	}
	// Overshot workflow (1400 > 1200) resumed with add_tokens=500 -> max_tokens becomes GREATEST(1200,1400)+500 = 1900!
	if rec := doReq(http.MethodPost, "/api/v1/assistant/budgets/todo:t_mt/resume", `{"add_tokens":500}`); rec.Code != http.StatusOK {
		t.Fatalf("POST overshot resume status=%d body=%s", rec.Code, rec.Body.String())
	} else {
		var rs assistantwire.WorkflowBudgetSnapshot
		_ = json.Unmarshal(rec.Body.Bytes(), &rs)
		if rs.MaxTokens != 1900 {
			t.Fatalf("overshot resume max_tokens=%d, want 1900", rs.MaxTokens)
		}
	}
	// 4) Child-only tighter override denial leaves parent active and emits 0 workflow-paused notices.
	noticesBeforeChildOnly := host.noticeCount()
	tightChild := workflowbudget.TodoScope("t_mt", "main-chat", "", 0).
		Child(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxTokens: 1000}, time.Time{}))
	if _, cerr := workflowbudget.ReserveAndNotify(ctx, ctrl, tightChild, "main-chat", "t_mt", 1, 1, func(id, target, ref string, pe *workflowbudget.PausedError) {
		host.AppendFeedNoticeOnce(ctx, id, target, ref, "should-not-emit")
	}); !workflowbudget.IsPaused(cerr) {
		t.Fatalf("expected tight child denial, got %v", cerr)
	} else if pe, ok := workflowbudget.AsPaused(cerr); !ok || pe.IsWorkflowPaused() {
		t.Fatalf("child-only override denial must report IsWorkflowPaused()==false, got %+v", pe)
	}
	if host.noticeCount() != noticesBeforeChildOnly {
		t.Fatalf("child-only override denial must emit 0 workflow-paused notices: before=%d after=%d", noticesBeforeChildOnly, host.noticeCount())
	}
	// 5) HTTP upper bounds, trailing JSON, nil-store 503, and completed 409 Conflict.
	if rec := doReq(http.MethodPut, "/api/v1/settings/workflow-budget", `{"mode":"shadow","max_attempts":2000000}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("max_attempts overflow status=%d, want 400", rec.Code)
	}
	if rec := doReq(http.MethodPut, "/api/v1/settings/workflow-budget", `{"mode":"shadow"}{"extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT trailing JSON status=%d, want 400", rec.Code)
	}
	if rec := doReq(http.MethodPost, "/api/v1/assistant/budgets/todo:t_mt/resume", `{"add_tokens":10}{"junk":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("POST resume trailing JSON status=%d, want 400", rec.Code)
	}
	if rec := doReq(http.MethodPost, "/api/v1/assistant/budgets/todo:t_mt/resume", `{"add_depth":2000000}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("POST resume add_depth overflow status=%d, want 400", rec.Code)
	}
	nilMux := http.NewServeMux()
	nilCtrl := workflowbudget.NewController(nil)
	workflowbudget.Routes(func(p string, h http.HandlerFunc) { nilMux.HandleFunc(p, h) }, nil, func() *workflowbudget.Controller { return nilCtrl }, nil, nil, nil)
	for _, ep := range [][2]string{
		{http.MethodGet, "/api/v1/assistant/budgets"},
		{http.MethodGet, "/api/v1/assistant/budgets/todo:x"},
		{http.MethodPost, "/api/v1/assistant/budgets/todo:x/resume"},
	} {
		rec := httptest.NewRecorder()
		nilMux.ServeHTTP(rec, httptest.NewRequest(ep[0], ep[1], strings.NewReader(`{}`)))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil-store %s %s status=%d, want 503", ep[0], ep[1], rec.Code)
		}
	}
	// Switching enforce -> shadow clears stale StatePaused entries in BreakerSnapshots.
	_, _ = ctrl.Reserve(ctx, workflowbudget.NewReservation(workflowbudget.TodoScope("t_mt", "main-chat", "", 0), 999999, 1, 0))
	if rec := doReq(http.MethodPut, "/api/v1/settings/workflow-budget", `{"mode":"shadow","max_tokens":1000,"max_attempts":10,"max_depth":3,"max_children":12}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT switch to shadow status=%d", rec.Code)
	}
	for _, bs := range ctrl.BreakerSnapshots(t0) {
		if bs.State() == breakerreg.StatePaused {
			t.Fatalf("switching enforce->shadow left stale StatePaused breaker: %+v", bs)
		}
	}
	// Completed workflow returns 409 Conflict on resume.
	if err := store.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE workflow_budgets SET state='completed' WHERE workflow_id=$1`, "todo:t_mt")
		return err
	}); err != nil {
		t.Fatalf("mark todo:t_mt completed: %v", err)
	}
	if rec := doReq(http.MethodPost, "/api/v1/assistant/budgets/todo:t_mt/resume", `{}`); rec.Code != http.StatusConflict {
		t.Fatalf("completed workflow resume status=%d, want 409 body=%s", rec.Code, rec.Body.String())
	}

	// T2: 16-goroutine concurrent Reserve on real PG -> 0 overshoot!
	if rec := doReq(http.MethodPut, "/api/v1/settings/workflow-budget", `{"mode":"enforce","max_tokens":1000,"max_attempts":10,"max_depth":3,"max_children":12}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT T2 policy status=%d body=%s", rec.Code, rec.Body.String())
	}
	raceWF := assistantwire.WorkflowID("lin:rt-race-16")
	raceScope := workflowbudget.NewScope(raceWF, workflowbudget.ScopeLineage, rpc.LineageID("lin_race16"), "", "").
		WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxTokens: 1000, MaxAttempts: 10}, t0.Add(time.Hour)))
	var okCnt atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := ctrl.Reserve(ctx, workflowbudget.NewReservation(raceScope, 100, 1, 0)); err == nil {
				okCnt.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if okCnt.Load() != 10 {
		t.Fatalf("T2 16-goroutine race allowed=%d, want exact 10 (0 overshoot)", okCnt.Load())
	}

	// T7: Global daily spend cap on real PG with Shutdown flush + restart hydration + breakerreg StateOpen + ExemptP0 + midnight rollover.
	dayTime := time.Date(2026, 12, 20, 23, 50, 0, 0, time.UTC)
	curNow := dayTime
	var clkMu sync.Mutex
	getNow := func() time.Time { clkMu.Lock(); defer clkMu.Unlock(); return curNow }
	lim1 := spendcap.New(
		spendcap.WithClock(getNow),
		spendcap.WithPricer(func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }),
		spendcap.WithWindowStore(store),
		spendcap.WithPersistInterval(time.Hour),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0),
	)
	if err := lim1.HydrateWindows(ctx); err != nil {
		t.Fatalf("T7 hydrate 1: %v", err)
	}
	lim1.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 200_000}, false) // $2 (immediate)
	lim1.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 400_000}, false) // $4 (total $6 -> breaches $5, debounced)
	if err := lim1.Shutdown(ctx); err != nil {
		t.Fatalf("T7 Shutdown: %v", err)
	}
	// Restart limiter on real PG: restores $6, breakerreg StateOpen, normal blocked, P0 exempt passes, midnight rollover clears!
	lim2 := spendcap.New(
		spendcap.WithClock(getNow),
		spendcap.WithPricer(func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }),
		spendcap.WithWindowStore(store),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0),
	)
	t.Cleanup(func() { _ = lim2.Shutdown(ctx) })
	if err := lim2.HydrateWindows(ctx); err != nil {
		t.Fatalf("T7 hydrate 2: %v", err)
	}
	if snaps := lim2.BreakerSnapshots(getNow()); len(snaps) != 1 || snaps[0].State() != breakerreg.StateOpen {
		t.Fatalf("T7 restarted breaker = %+v, want StateOpen", snaps)
	}
	if err := lim2.CheckModelCall(ctx, "m1", "api"); !spendcap.IsExceeded(err) {
		t.Fatalf("T7 normal call must be blocked after restart, got %v", err)
	}
	if err := lim2.CheckModelCall(spendcap.WithPriority(ctx, assistantwire.SpendingCapPriorityP0), "m1", "api"); err != nil {
		t.Fatalf("T7 P0 exempt call must pass, got %v", err)
	}
	clkMu.Lock()
	curNow = dayTime.Add(20 * time.Minute) // crosses UTC midnight!
	clkMu.Unlock()
	if err := lim2.CheckModelCall(ctx, "m1", "api"); err != nil {
		t.Fatalf("T7 midnight rollover must clear daily cap, got %v", err)
	}
	if snaps := lim2.BreakerSnapshots(getNow()); len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("T7 post-midnight breaker = %+v, want StateClosed", snaps)
	}
}
