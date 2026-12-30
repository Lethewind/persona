package workflowbudget_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

type memDigestStore struct {
	mu      sync.Mutex
	data    map[string][]byte
	getErr  error
	putErr  error
	putHits int
}

func (m *memDigestStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return false, m.getErr
	}
	raw, ok := m.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memDigestStore) PutSetting(_ context.Context, key string, v any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putHits++
	if m.putErr != nil {
		return m.putErr
	}
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.data[key] = raw
	return nil
}

func TestDefaultsScopeNarrowingAndDigestCoalescing(t *testing.T) {
	t.Setenv("PERSONA_WORKFLOW_BUDGET_MODE", "")
	ctrl := workflowbudget.NewController(nil)
	if ctrl.Mode() != workflowbudget.ModeShadow {
		t.Fatalf("default mode = %v, want shadow", ctrl.Mode())
	}
	pol := ctrl.Policy()
	if pol.MaxTokens != 20_000_000 || pol.MaxCostUSD != 50 || pol.DefaultDeadlineSeconds != 86400 || pol.MaxAttempts != 20 || pol.MaxDepth != 3 || pol.MaxChildren != 12 {
		t.Fatalf("unexpected default policy: %+v", pol)
	}

	// Scope context propagation + narrowing-only inheritance across root -> child -> grandchild.
	t0 := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	root := workflowbudget.NewScope("todo:r1", workflowbudget.ScopeTodoTree, rpc.LineageID("lin-1"), "r1", "conv-1").
		WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxTokens: 1000, MaxCostUSD: 5, MaxAttempts: 5, MaxDepth: 3, MaxChildren: 4}, t0.Add(2*time.Hour)))
	child := root.Child(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxTokens: 400, MaxCostUSD: 10, MaxDepth: 2}, t0.Add(time.Hour)))
	grand := child.Child(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxTokens: 9999, MaxDepth: 99}, t0.Add(5*time.Hour)))
	if child.Depth() != 1 || grand.Depth() != 2 {
		t.Fatalf("depths: child=%d grand=%d", child.Depth(), grand.Depth())
	}
	if grand.Limits().Policy().MaxTokens != 400 || grand.Limits().Policy().MaxCostUSD != 5 || grand.Limits().Policy().MaxDepth != 2 || !grand.Limits().Deadline().Equal(t0.Add(time.Hour)) {
		t.Fatalf("grandchild widened parent limits: %+v %v", grand.Limits().Policy(), grand.Limits().Deadline())
	}
	ctx := workflowbudget.WithScope(context.Background(), grand)
	gotScope, ok := workflowbudget.ScopeFromContext(ctx)
	if !ok || gotScope.WorkflowID() != "todo:r1" || gotScope.Depth() != 2 {
		t.Fatalf("ScopeFromContext: ok=%v scope=%+v", ok, gotScope)
	}

	// Digest coalescing: zero notices in shadow, max 1/hour in enforce, survives restart via DigestStore.
	st := &memDigestStore{}
	dig := workflowbudget.NewDigest(st, time.Hour)
	dig.Record(workflowbudget.ModeShadow, workflowbudget.NewDigestEntry("wf-sh", workflowbudget.DimTokens, "shadow", t0))
	if dig.PendingCount() != 0 {
		t.Fatalf("shadow mode must record 0 digest entries, got %d", dig.PendingCount())
	}
	dig.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry("wf-1", workflowbudget.DimTokens, "limit", t0))
	dig.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry("wf-2", workflowbudget.DimAttempts, "attempts", t0))
	entries, flushed := dig.FlushDue(context.Background(), t0)
	if !flushed || len(entries) != 2 {
		t.Fatalf("first flush: flushed=%v len=%d", flushed, len(entries))
	}
	// Restart simulated with new Digest sharing DigestStore: suppressed within 1 hour, flushes at +1h.
	restarted := workflowbudget.NewDigest(st, time.Hour)
	restarted.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry("wf-3", workflowbudget.DimCostUSD, "cost", t0.Add(30*time.Minute)))
	if _, ok := restarted.FlushDue(context.Background(), t0.Add(30*time.Minute)); ok {
		t.Fatal("digest must not flush twice within 1h across restart")
	}
	entries2, flushed2 := restarted.FlushDue(context.Background(), t0.Add(time.Hour))
	if !flushed2 || len(entries2) != 1 || entries2[0].WorkflowID() != "wf-3" {
		t.Fatalf("digest flush after 1h: flushed=%v entries=%+v", flushed2, entries2)
	}
}

func TestControllerEndToEndWithRealPostgres(t *testing.T) {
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
	// 1) Shadow mode: non-blocking across all 6 dimensions, StateDegraded in breakerreg, 0 digest entries.
	shCtrl := workflowbudget.NewController(store,
		workflowbudget.WithMode(workflowbudget.ModeShadow),
		workflowbudget.WithClock(func() time.Time { return t0 }),
		workflowbudget.WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{
			MaxTokens: 1000, MaxCostUSD: 10, MaxAttempts: 10, MaxDepth: 5, MaxChildren: 10,
		}, t0.Add(time.Hour))),
	)
	shadowCases := []struct {
		sc      workflowbudget.Scope
		resTok  int64
		att     int
		child   int
		wantDim workflowbudget.Dimension
	}{
		{workflowbudget.NewScope("lin:sh-dead", workflowbudget.ScopeLineage, "", "", "").WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{}, t0.Add(-time.Minute))), 0, 1, 0, workflowbudget.DimDeadline},
		{workflowbudget.NewScope("lin:sh-depth", workflowbudget.ScopeLineage, "", "", "").WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxDepth: 1}, t0.Add(time.Hour))).Child(workflowbudget.Limits{}).Child(workflowbudget.Limits{}), 0, 1, 0, workflowbudget.DimDepth},
		{workflowbudget.NewScope("lin:sh-child", workflowbudget.ScopeLineage, "", "", "").WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxChildren: 1}, t0.Add(time.Hour))), 0, 1, 2, workflowbudget.DimChildren},
		{workflowbudget.NewScope("lin:sh-att", workflowbudget.ScopeLineage, "", "", "").WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxAttempts: 1}, t0.Add(time.Hour))), 0, 2, 0, workflowbudget.DimAttempts},
		{workflowbudget.NewScope("lin:sh-tok", workflowbudget.ScopeLineage, "", "", "").WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxTokens: 100}, t0.Add(time.Hour))), 200, 1, 0, workflowbudget.DimTokens},
	}
	for _, tc := range shadowCases {
		res, err := shCtrl.Reserve(ctx, workflowbudget.NewReservation(tc.sc, tc.resTok, tc.att, tc.child))
		if err != nil || !res.Allowed() || !res.ShadowBreached() || res.Dimension() != tc.wantDim {
			t.Fatalf("shadow %s: res=%+v dim=%s want=%s err=%v", tc.sc.WorkflowID(), res, res.Dimension(), tc.wantDim, err)
		}
	}
	costScope := workflowbudget.NewScope("lin:sh-cost", workflowbudget.ScopeLineage, "", "", "").WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxCostUSD: 0.01}, t0.Add(time.Hour)))
	if _, err := shCtrl.RecordModelUsage(ctx, costScope, workflowbudget.NewUsageDelta(10, 10, 0, 0, 1.0, 0)); err != nil {
		t.Fatalf("shadow cost usage: %v", err)
	}
	if res, err := shCtrl.Reserve(ctx, workflowbudget.NewReservation(costScope, 0, 1, 0)); err != nil || !res.Allowed() || !res.ShadowBreached() || res.Dimension() != workflowbudget.DimCostUSD {
		t.Fatalf("shadow cost reserve: res=%+v dim=%s err=%v", res, res.Dimension(), err)
	}
	if shCtrl.Digest().PendingCount() != 0 {
		t.Fatalf("shadow mode must emit 0 digest entries, got %d", shCtrl.Digest().PendingCount())
	}
	snaps := shCtrl.BreakerSnapshots(t0)
	if len(snaps) == 0 || snaps[0].State() != breakerreg.StateDegraded {
		t.Fatalf("shadow breaker snapshots = %+v, want StateDegraded", snaps)
	}

	// 2) Enforce mode: 16-goroutine race -> exact cap, StatePaused in breakerreg, 1 digest entry, then Resume clears pause!
	digStore := &memDigestStore{}
	enfCtrl := workflowbudget.NewController(store,
		workflowbudget.WithMode(workflowbudget.ModeEnforce),
		workflowbudget.WithClock(func() time.Time { return t0 }),
		workflowbudget.WithDigest(digStore, time.Hour),
		workflowbudget.WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{
			MaxTokens: 800, MaxAttempts: 8, MaxDepth: 2, MaxChildren: 4,
		}, time.Time{})),
	)
	enfScope := workflowbudget.NewScope("todo:ctrl-enf", workflowbudget.ScopeTodoTree, "l2", "ctrl-enf", "c2")
	var okCnt, pausedCnt atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := enfCtrl.Reserve(ctx, workflowbudget.NewReservation(enfScope, 100, 1, 0))
			if err == nil {
				okCnt.Add(1)
			} else if workflowbudget.IsPaused(err) {
				pe, ok := workflowbudget.AsPaused(err)
				if !ok || !workflowbudget.IsPaused(pe.RPCError()) {
					t.Errorf("bad PausedError RPC bridge: %v", err)
				}
				pausedCnt.Add(1)
			} else {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if okCnt.Load() != 8 || pausedCnt.Load() != 8 {
		t.Fatalf("enforce 16-goroutine race: ok=%d paused=%d, want 8/8", okCnt.Load(), pausedCnt.Load())
	}
	if enfCtrl.Digest().PendingCount() != 1 {
		t.Fatalf("enforce digest pending = %d, want 1", enfCtrl.Digest().PendingCount())
	}
	if bs := enfCtrl.BreakerSnapshots(t0); len(bs) != 1 || bs[0].State() != breakerreg.StatePaused {
		t.Fatalf("enforce breaker snapshots = %+v, want 1 StatePaused", bs)
	}

	// Watermark dedup through Controller methods (RecordSessionUsage + ReconcileTranscriptUsage).
	m, s := wireids.MachineID("m1"), wireids.SessionID("s1")
	if _, err := enfCtrl.RecordSessionUsage(ctx, enfScope, m, s, workflowbudget.NewUsageDelta(300, 100, 0, 0, 0.2, 0), true); err != nil {
		t.Fatalf("RecordSessionUsage: %v", err)
	}
	snap, err := enfCtrl.ReconcileTranscriptUsage(ctx, enfScope, m, s, workflowbudget.NewUsageDelta(300, 100, 0, 0, 0.2, 0))
	if err != nil || snap.DTO().TotalTokens != 400 {
		t.Fatalf("transcript dedup mismatch: snap=%+v err=%v", snap.DTO(), err)
	}

	// Resume bumps limits, preserves cumulative usage, and clears breaker cache to StateClosed.
	resumed, found, err := enfCtrl.Resume(ctx, enfScope.WorkflowID(), assistantwire.WorkflowBudgetResumeRequest{AddTokens: 800, AddAttempts: 4})
	if err != nil || !found || resumed.State() != workflowbudget.StateActive || resumed.DTO().TotalTokens != 400 || resumed.DTO().AttemptsUsed != 8 {
		t.Fatalf("Resume: found=%v snap=%+v err=%v", found, resumed.DTO(), err)
	}
	if bs := enfCtrl.BreakerSnapshots(t0); len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
		t.Fatalf("post-resume breaker snapshots = %+v, want StateClosed", bs)
	}

	// [A P0-1] Root WithLimits preserved when child reserves first AND post-Resume child without override honors bumped root.
	rootLim := workflowbudget.NewScope("todo:child-first", workflowbudget.ScopeTodoTree, "l-cf", "cf", "c-cf").
		WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxTokens: 500, MaxAttempts: 10}, time.Time{}))
	plainChild := rootLim.Child(workflowbudget.Limits{})
	if res, err := enfCtrl.Reserve(ctx, workflowbudget.NewReservation(plainChild, 400, 1, 0)); err != nil || !res.Allowed() || res.Snapshot().DTO().MaxTokens != 500 {
		t.Fatalf("child-first must preserve root MaxTokens=500: res=%+v err=%v", res, err)
	}
	// Exceeding root 500 pauses workflow; Resume bumps to 1000; plainChild reserves 300 more without re-pausing!
	if _, err := enfCtrl.Reserve(ctx, workflowbudget.NewReservation(plainChild, 200, 1, 0)); !workflowbudget.IsPaused(err) {
		t.Fatalf("expected pause on root 500, got %v", err)
	}
	if _, ok, err := enfCtrl.Resume(ctx, rootLim.WorkflowID(), assistantwire.WorkflowBudgetResumeRequest{AddTokens: 500}); err != nil || !ok {
		t.Fatalf("resume child-first: ok=%v err=%v", ok, err)
	}
	if res, err := enfCtrl.Reserve(ctx, workflowbudget.NewReservation(plainChild, 300, 1, 0)); err != nil || !res.Allowed() || res.Snapshot().DTO().ReservedTokens != 700 {
		t.Fatalf("post-resume child must honor bumped root 1000: res=%+v err=%v", res, err)
	}
	// [A P1-2] Child with tighter override (750) fails ONLY child without pausing root; parent still succeeds!
	tightChild := rootLim.Child(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxTokens: 750}, time.Time{}))
	if _, err := enfCtrl.Reserve(ctx, workflowbudget.NewReservation(tightChild, 100, 1, 0)); !workflowbudget.IsPaused(err) {
		t.Fatalf("tight child should fail, got %v", err)
	}
	if snap, ok, err := enfCtrl.Load(ctx, rootLim.WorkflowID()); err != nil || !ok || snap.State() != workflowbudget.StateActive {
		t.Fatalf("tight child reject must leave root active: ok=%v snap=%+v err=%v", ok, snap.DTO(), err)
	}
	// [A P0-2] Controller.ReleaseReservation frees reserved tokens cleanly.
	if relSnap, ok, err := enfCtrl.ReleaseReservation(ctx, rootLim, 200); err != nil || !ok || relSnap.DTO().ReservedTokens != 500 {
		t.Fatalf("ReleaseReservation: ok=%v snap=%+v err=%v", ok, relSnap.DTO(), err)
	}

	// [A P1-4] Shadow -> Enforce + Resume must NEVER resurrect StateDegraded; ModeOff returns StateClosed; HydratePaused restores paused after restart.
	transCtrl := workflowbudget.NewController(store,
		workflowbudget.WithMode(workflowbudget.ModeShadow),
		workflowbudget.WithClock(func() time.Time { return t0 }),
		workflowbudget.WithLimits(workflowbudget.NewLimits(assistantwire.WorkflowBudgetPolicy{MaxTokens: 100, MaxAttempts: 10}, time.Time{})),
	)
	trScope := workflowbudget.NewScope("lin:sh-to-enf", workflowbudget.ScopeLineage, "", "", "")
	if _, err := transCtrl.Reserve(ctx, workflowbudget.NewReservation(trScope, 150, 1, 0)); err != nil {
		t.Fatalf("shadow reserve: %v", err)
	}
	if bs := transCtrl.BreakerSnapshots(t0); len(bs) != 1 || bs[0].State() != breakerreg.StateDegraded {
		t.Fatalf("want StateDegraded in shadow, got %+v", bs)
	}
	transCtrl.SetMode(workflowbudget.ModeEnforce)
	if bs := transCtrl.BreakerSnapshots(t0); len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
		t.Fatalf("switching to enforce must drop shadow degraded entries, got %+v", bs)
	}
	if _, err := transCtrl.Reserve(ctx, workflowbudget.NewReservation(trScope, 50, 1, 0)); !workflowbudget.IsPaused(err) {
		t.Fatalf("enforce reserve should pause, got %v", err)
	}
	// Simulate Manager restart: fresh controller hydrates paused workflows into breaker cache!
	restartedCtrl := workflowbudget.NewController(store, workflowbudget.WithMode(workflowbudget.ModeEnforce))
	if err := restartedCtrl.HydratePaused(ctx); err != nil {
		t.Fatalf("HydratePaused: %v", err)
	}
	if bs := restartedCtrl.BreakerSnapshots(t0); len(bs) != 1 || bs[0].State() != breakerreg.StatePaused || bs[0].Scope() != string(trScope.WorkflowID()) {
		t.Fatalf("HydratePaused breaker = %+v, want StatePaused for %s", bs, trScope.WorkflowID())
	}
	if _, ok, err := restartedCtrl.Resume(ctx, trScope.WorkflowID(), assistantwire.WorkflowBudgetResumeRequest{AddTokens: 500}); err != nil || !ok {
		t.Fatalf("resume after shadow->enforce: ok=%v err=%v", ok, err)
	}
	// Subsequent healthy reserve in enforce must NOT resurrect StateDegraded despite historical shadow_breach_count > 0!
	if _, err := restartedCtrl.Reserve(ctx, workflowbudget.NewReservation(trScope, 50, 1, 0)); err != nil {
		t.Fatalf("post-resume reserve: %v", err)
	}
	if bs := restartedCtrl.BreakerSnapshots(t0); len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
		t.Fatalf("enforce post-resume must stay StateClosed (no shadow degraded resurrection), got %+v", bs)
	}
	// ModeOff immediately reports StateClosed.
	transCtrl.SetMode(workflowbudget.ModeOff)
	if bs := transCtrl.BreakerSnapshots(t0); len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
		t.Fatalf("ModeOff breaker = %+v, want StateClosed", bs)
	}
}

func TestDigestFailClosedOrderingCapAndNilSafety(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	// [A P1-3] Fail closed on Setting error AND PutSetting error (pending retained until PutSetting succeeds).
	st := &memDigestStore{getErr: errors.New("db down")}
	d := workflowbudget.NewDigest(st, time.Hour)
	d.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry("wf-b", workflowbudget.DimTokens, "b", t0.Add(time.Second)))
	d.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry("wf-a", workflowbudget.DimTokens, "a", t0))
	if entries, ok := d.FlushDue(ctx, t0.Add(2*time.Second)); ok || len(entries) != 0 || d.PendingCount() != 2 {
		t.Fatalf("Setting error must fail closed and retain pending: ok=%v len=%d pending=%d", ok, len(entries), d.PendingCount())
	}
	st.getErr = nil
	st.putErr = errors.New("writer lease lost")
	if entries, ok := d.FlushDue(ctx, t0.Add(2*time.Second)); ok || len(entries) != 0 || d.PendingCount() != 2 {
		t.Fatalf("PutSetting error must fail closed and retain pending: ok=%v len=%d pending=%d", ok, len(entries), d.PendingCount())
	}
	st.putErr = nil
	entries, ok := d.FlushDue(ctx, t0.Add(2*time.Second))
	if !ok || len(entries) != 2 || entries[0].WorkflowID() != "wf-a" || entries[1].WorkflowID() != "wf-b" || d.PendingCount() != 0 {
		t.Fatalf("sorted flush after recovery: ok=%v entries=%+v pending=%d", ok, entries, d.PendingCount())
	}

	// Cap pending entries at 256 (evicting oldest).
	dCap := workflowbudget.NewDigest(nil, time.Hour)
	for i := range 300 {
		dCap.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry(assistantwire.WorkflowID(fmt.Sprintf("wf-%03d", i)), workflowbudget.DimTokens, "cap", t0.Add(time.Duration(i)*time.Second)))
	}
	if dCap.PendingCount() != 256 {
		t.Fatalf("pending cap = %d, want 256", dCap.PendingCount())
	}

	// [P2 #13/#15] Nil guards and NaN/Inf resume rejection.
	var nilPE *workflowbudget.PausedError
	if nilPE.Error() == "" || nilPE.WorkflowID() != "" || nilPE.Dimension() != workflowbudget.DimNone || nilPE.Reason() != "" {
		t.Fatalf("nil PausedError getters misbehaved")
	}
	var nilRPC *rpc.Error
	if workflowbudget.IsPaused(nil) || workflowbudget.IsPaused(nilPE) || workflowbudget.IsPaused(nilRPC) {
		t.Fatal("nil errors must not report IsPaused=true")
	}
	var nilCtrl *workflowbudget.Controller
	if nilCtrl.Mode() != workflowbudget.ModeOff || len(nilCtrl.BreakerSnapshots(t0)) != 1 {
		t.Fatal("nil Controller must be safe")
	}
	ctrl := workflowbudget.NewController(fakeBreakerStore{})
	for _, bad := range []assistantwire.WorkflowBudgetResumeRequest{
		{AddTokens: -1}, {AddCostUSD: -1}, {AddCostUSD: math.NaN()}, {AddCostUSD: math.Inf(1)}, {AddAttempts: -1}, {AddChildren: -1}, {ExtendDeadlineSeconds: -1},
	} {
		if _, _, err := ctrl.Resume(ctx, "wf-1", bad); err == nil {
			t.Fatalf("Resume(%+v) expected error", bad)
		}
	}

	// [A P1-4] Breaker cache stays bounded at breakerreg.DefaultMaxActive (64) and prioritizes higher-severity StatePaused.
	ctrlBound := workflowbudget.NewController(fakeBreakerStore{}, workflowbudget.WithMode(workflowbudget.ModeShadow))
	for i := range 80 {
		wf := assistantwire.WorkflowID(fmt.Sprintf("wf-sh-%03d", i))
		_, _ = ctrlBound.Reserve(ctx, workflowbudget.NewReservation(workflowbudget.NewScope(wf, workflowbudget.ScopeLineage, "", "", ""), 10, 1, 0))
	}
	if bs := ctrlBound.BreakerSnapshots(t0); len(bs) != breakerreg.DefaultMaxActive {
		t.Fatalf("bounded breaker cache len = %d, want %d", len(bs), breakerreg.DefaultMaxActive)
	}
}

type hookDigestStore struct {
	mu       sync.Mutex
	last     string
	onPut    func()
	putCalls int
}

func (s *hookDigestStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == "" {
		return false, nil
	}
	if p, ok := out.(*string); ok {
		*p = s.last
	}
	return true, nil
}

func (s *hookDigestStore) PutSetting(_ context.Context, _ string, v any) error {
	s.mu.Lock()
	s.putCalls++
	if str, ok := v.(string); ok {
		s.last = str
	}
	cb := s.onPut
	s.onPut = nil
	s.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}

func TestDigestBackwardClockAndConcurrentSameTimestampRecord(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	// 1. Backward wall-clock step must not stall FlushDue for the backward offset + interval.
	st := &hookDigestStore{}
	d := workflowbudget.NewDigest(st, time.Hour)
	d.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry("wf-1", workflowbudget.DimTokens, "first", t0))
	if entries, ok := d.FlushDue(ctx, t0); !ok || len(entries) != 1 {
		t.Fatalf("initial flush = (%d, %v), want (1, true)", len(entries), ok)
	}
	steppedBack := t0.Add(-2 * time.Hour)
	d.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry("wf-2", workflowbudget.DimCostUSD, "after-back", steppedBack))
	if entries, ok := d.FlushDue(ctx, steppedBack); !ok || len(entries) != 1 || entries[0].WorkflowID() != "wf-2" {
		t.Fatalf("flush after backward clock step = (%+v, %v), want 1 entry for wf-2", entries, ok)
	}

	// 2. A concurrent Record for the same workflow with the same (or earlier) timestamp
	// arriving while PutSetting is in flight must not be deleted by FlushDue.
	st2 := &hookDigestStore{}
	d2 := workflowbudget.NewDigest(st2, time.Hour)
	d2.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry("wf-race", workflowbudget.DimTokens, "v1", t0))
	st2.onPut = func() {
		d2.Record(workflowbudget.ModeEnforce, workflowbudget.NewDigestEntry("wf-race", workflowbudget.DimCostUSD, "v2-same-ts", t0))
	}
	if entries, ok := d2.FlushDue(ctx, t0); !ok || len(entries) != 1 || entries[0].Reason() != "v1" {
		t.Fatalf("first flush = (%+v, %v), want v1", entries, ok)
	}
	if d2.PendingCount() != 1 {
		t.Fatalf("concurrent same-timestamp Record was dropped during FlushDue: pending = %d, want 1", d2.PendingCount())
	}
	if entries, ok := d2.FlushDue(ctx, t0.Add(time.Hour)); !ok || len(entries) != 1 || entries[0].Reason() != "v2-same-ts" {
		t.Fatalf("second flush = (%+v, %v), want v2-same-ts", entries, ok)
	}
}

type fakeBreakerStore struct{}

func (fakeBreakerStore) ReserveWorkflowBudget(_ context.Context, p db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error) {
	return db.WorkflowBudgetResult{
		Allowed: true, ShadowBreached: true, BreachedDimension: assistantwire.BudgetDimTokens,
		Snapshot: assistantwire.WorkflowBudgetSnapshot{
			WorkflowID: p.Scope.WorkflowID, State: assistantwire.BudgetStateActive,
			ShadowBreachCount: 1, ShadowLastDimension: assistantwire.BudgetDimTokens, ShadowLastAt: time.Now().UTC(), Revision: 1,
		},
	}, nil
}
func (fakeBreakerStore) RecordWorkflowUsage(context.Context, db.WorkflowUsageParams) (db.WorkflowBudgetResult, error) {
	return db.WorkflowBudgetResult{Allowed: true}, nil
}
func (fakeBreakerStore) ReconcileWorkflowSessionUsage(context.Context, db.WorkflowUsageParams) (db.WorkflowBudgetResult, error) {
	return db.WorkflowBudgetResult{Allowed: true}, nil
}
func (fakeBreakerStore) ReleaseWorkflowReservation(context.Context, assistantwire.WorkflowID, int64) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	return assistantwire.WorkflowBudgetSnapshot{}, false, nil
}
func (fakeBreakerStore) LoadWorkflowBudget(context.Context, assistantwire.WorkflowID) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	return assistantwire.WorkflowBudgetSnapshot{}, false, nil
}
func (fakeBreakerStore) ListWorkflowBudgets(context.Context, assistantwire.BudgetState, int) ([]assistantwire.WorkflowBudgetSnapshot, error) {
	return nil, nil
}
func (fakeBreakerStore) ResumeWorkflowBudget(context.Context, assistantwire.WorkflowID, assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	return assistantwire.WorkflowBudgetSnapshot{}, false, nil
}

func TestUsageDeltaAndTranscriptSumSaturateOnInt64Overflow(t *testing.T) {
	// 1. NewUsageDelta + TotalTokens must saturate at math.MaxInt64 instead of wrapping negative or zero.
	d1 := workflowbudget.NewUsageDelta(math.MaxInt64-5, 10, 0, 0, 1.25, 0)
	if got := d1.TotalTokens(); got != math.MaxInt64 {
		t.Fatalf("NewUsageDelta(MaxInt64-5, 10).TotalTokens() = %d, want %d", got, int64(math.MaxInt64))
	}
	dZeroMod := workflowbudget.NewUsageDelta(math.MaxInt64, math.MaxInt64, 2, 0, 0, 0)
	if got := dZeroMod.TotalTokens(); got != math.MaxInt64 {
		t.Fatalf("NewUsageDelta(MaxInt64, MaxInt64, 2, 0).TotalTokens() = %d, want %d", got, int64(math.MaxInt64))
	}

	pricer := func(model string) *proto.ModelPrice {
		if model == "test-model" {
			return &proto.ModelPrice{Input: 1.0, Output: 2.0}
		}
		return nil
	}

	// 2. SumTranscriptUsage must not skip items whose 4 token fields sum to 0 mod 2^64,
	// and must saturate both per-component sums and TotalTokens() at math.MaxInt64.
	items := []proto.Item{
		{
			Usage: []proto.TokenUsage{
				{ID: "u1", Model: "test-model", Input: math.MaxInt64 - 5, Output: 1},
				{ID: "u2", Model: "test-model", Input: 20, Output: math.MaxInt64 - 1},
			},
			Fold: &proto.Fold{
				Usage: []proto.TokenUsage{
					{ID: "u3", Model: "test-model", Input: math.MaxInt64, Output: math.MaxInt64, CacheRead: 2},
				},
			},
		},
	}
	summed := workflowbudget.SumTranscriptUsage(items, pricer)
	if got := summed.TotalTokens(); got != math.MaxInt64 {
		t.Fatalf("SumTranscriptUsage.TotalTokens() = %d, want %d", got, int64(math.MaxInt64))
	}

	// Verify an isolated 0-mod-2^64 item is not treated as empty.
	zeroModItems := []proto.Item{
		{
			Usage: []proto.TokenUsage{
				{ID: "zm", Model: "test-model", Input: math.MaxInt64, Output: math.MaxInt64, CacheRead: 2},
			},
		},
	}
	zeroModDelta := workflowbudget.SumTranscriptUsage(zeroModItems, pricer)
	if got := zeroModDelta.TotalTokens(); got != math.MaxInt64 {
		t.Fatalf("SumTranscriptUsage(0 mod 2^64).TotalTokens() = %d, want %d", got, int64(math.MaxInt64))
	}

	// 3. SessionUsageDeltaByModel must saturate across models and not skip 0-mod-2^64 model entries.
	byModel := map[string]proto.UsageCounts{
		"m1": {Input: math.MaxInt64 - 5, Output: 1},
		"m2": {Input: 20, CacheRead: math.MaxInt64},
		"m3": {Input: math.MaxInt64, Output: math.MaxInt64, CacheRead: 2},
	}
	sessDelta := workflowbudget.SessionUsageDeltaByModel(byModel, pricer)
	if got := sessDelta.TotalTokens(); got != math.MaxInt64 {
		t.Fatalf("SessionUsageDeltaByModel.TotalTokens() = %d, want %d", got, int64(math.MaxInt64))
	}

	sessZeroMod := workflowbudget.SessionUsageDeltaByModel(map[string]proto.UsageCounts{
		"zm": {Input: math.MaxInt64, Output: math.MaxInt64, CacheRead: 2},
	}, pricer)
	if got := sessZeroMod.TotalTokens(); got != math.MaxInt64 {
		t.Fatalf("SessionUsageDeltaByModel(0 mod 2^64).TotalTokens() = %d, want %d", got, int64(math.MaxInt64))
	}
}
