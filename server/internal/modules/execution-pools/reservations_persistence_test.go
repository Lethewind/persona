package executionpools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeReservationRow struct {
	poolKey     string
	groupName   string
	holder      string
	writerEpoch int64
	expiresAt   time.Time
}

type fakePersistentSettings struct {
	*fakeSettings
	mu                 sync.Mutex
	rows               map[string]fakeReservationRow
	listCalls          int
	putCalls           int
	deleteCalls        int
	deleteExpiredCalls int
	listErr            error
	putErr             error
	deleteErr          error
	listEntered        chan struct{}
	listGate           chan struct{}
	deletedCh          chan string
	deletedExpiredCh   chan string
}

func newFakePersistentSettings() *fakePersistentSettings {
	return &fakePersistentSettings{
		fakeSettings:     &fakeSettings{},
		rows:             map[string]fakeReservationRow{},
		deletedCh:        make(chan string, 16),
		deletedExpiredCh: make(chan string, 16),
	}
}

func (f *fakePersistentSettings) PutExecutionPoolReservation(_ context.Context, reservationKey, poolKey, groupName string, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putCalls++
	if f.putErr != nil {
		return f.putErr
	}
	f.rows[reservationKey] = fakeReservationRow{
		poolKey: poolKey, groupName: groupName, holder: "mgr-test", writerEpoch: 1, expiresAt: time.Now().Add(ttl),
	}
	return nil
}

func (f *fakePersistentSettings) DeleteExecutionPoolReservation(_ context.Context, reservationKey string) error {
	f.mu.Lock()
	f.deleteCalls++
	err := f.deleteErr
	if err == nil {
		delete(f.rows, reservationKey)
	}
	f.mu.Unlock()
	if err == nil {
		select {
		case f.deletedCh <- reservationKey:
		default:
		}
	}
	return err
}

func (f *fakePersistentSettings) DeleteExpiredExecutionPoolReservation(_ context.Context, reservationKey string) error {
	f.mu.Lock()
	f.deleteExpiredCalls++
	err := f.deleteErr
	if err == nil {
		if row, ok := f.rows[reservationKey]; ok && !time.Now().Before(row.expiresAt) {
			delete(f.rows, reservationKey)
		}
	}
	f.mu.Unlock()
	if err == nil {
		select {
		case f.deletedExpiredCh <- reservationKey:
		default:
		}
	}
	return err
}

func (f *fakePersistentSettings) ListExecutionPoolReservations(ctx context.Context, each func(reservationKey, poolKey, groupName, holder string, writerEpoch int64, remaining time.Duration)) error {
	f.mu.Lock()
	f.listCalls++
	entered, gate := f.listEntered, f.listGate
	f.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	if f.listErr != nil {
		err := f.listErr
		f.mu.Unlock()
		return err
	}
	type snap struct {
		key string
		row fakeReservationRow
		rem time.Duration
	}
	now := time.Now()
	var items []snap
	for k, r := range f.rows {
		if rem := r.expiresAt.Sub(now); rem > 0 {
			items = append(items, snap{key: k, row: r, rem: rem})
		}
	}
	f.mu.Unlock()
	for _, it := range items {
		each(it.key, it.row.poolKey, it.row.groupName, it.row.holder, it.row.writerEpoch, it.rem)
	}
	return nil
}

type persistentFakeHost struct {
	*fakeHost
	pSettings *fakePersistentSettings
}

func newPersistentFakeHost(t testing.TB, ps *fakePersistentSettings) *persistentFakeHost {
	h := newFakeHost(t)
	h.settings = ps.fakeSettings
	return &persistentFakeHost{fakeHost: h, pSettings: ps}
}

func (h *persistentFakeHost) Settings() settingsStore { return h.pSettings }

func seedCappedPool(t *testing.T, svc *Service, id proto.ExecutionPoolID, maxConc int) {
	t.Helper()
	if _, err := svc.saveExecutionPool(t.Context(), proto.ExecutionPoolConfig{
		ID:                 id,
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
		MaxConcurrentTasks: maxConc,
	}, nil); err != nil {
		t.Fatalf("save pool %s: %v", id, err)
	}
}

func TestPoolReservationsReadOnlyRestoreRetryFailClosedAndConcurrentSafety(t *testing.T) {
	ps := newFakePersistentSettings()
	ps.rows["pre-1"] = fakeReservationRow{
		poolKey: "capped", groupName: "pool:capped", holder: "mgr-old", writerEpoch: 1, expiresAt: time.Now().Add(2 * time.Minute),
	}
	ps.rows["pre-expired"] = fakeReservationRow{
		poolKey: "capped", groupName: "pool:capped", holder: "mgr-old", writerEpoch: 1, expiresAt: time.Now().Add(-time.Minute),
	}
	h := newPersistentFakeHost(t, ps)
	svc := New(h)
	ctx := t.Context()
	seedCappedPool(t, svc, "capped", 2)

	// 1) Fix 6: transient restore error fails closed on reserve, resolve, ResolveTask, HTTP /resolve, and skips bare release DELETE.
	ps.listErr = errors.New("temporary pg outage")
	if _, id, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "capped"}, i18n.En); err == nil || id != "" {
		t.Fatalf("reserve during restore outage = (id=%q, err=%v), want error", id, err)
	}
	if _, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "capped"}, i18n.En); err == nil {
		t.Fatal("resolveExecutionPool during restore outage should fail closed")
	}
	if _, _, _, _, _, _, _, err := svc.ResolveTask(ctx, "capped", "", "", "", "", "", ""); err == nil {
		t.Fatal("ResolveTask during restore outage should fail closed")
	}
	if code, _ := callRoute(t, svc, http.MethodPost, "/api/v1/execution/pools/resolve", `{"pool":"capped"}`, ""); code != http.StatusServiceUnavailable {
		t.Fatalf("POST /pools/resolve during restore outage status = %d, want 503", code)
	}
	// Fix 4: failed restore must NOT run bare DeleteExecutionPoolReservation.
	if svc.releaseExecutionPoolSlot("pre-1") || ps.deleteCalls != 0 {
		t.Fatalf("release during failed restore ran bare delete: deleteCalls=%d", ps.deleteCalls)
	}
	if h.GroupClaims("pool:capped") != 0 || svc.restored.Load() {
		t.Fatalf("restore failure polluted state: claims=%d restored=%v", h.GroupClaims("pool:capped"), svc.restored.Load())
	}
	ps.listErr = nil

	// 2) W5-1 Hook #9: AdmissionLimit triggers strictly read-only restore (zero puts/deletes).
	if _, _, _, _, _, ok := svc.AdmissionLimit(ctx, "capped", "claude"); !ok {
		t.Fatal("AdmissionLimit returned ok=false")
	}
	ps.mu.Lock()
	puts, dels, delExp, expiredStillThere := ps.putCalls, ps.deleteCalls, ps.deleteExpiredCalls, len(ps.rows)
	ps.mu.Unlock()
	if puts != 0 || dels != 0 || delExp != 0 || expiredStillThere != 2 {
		t.Fatalf("restore performed writes: puts=%d dels=%d delExp=%d rows=%d", puts, dels, delExp, expiredStillThere)
	}
	if got := h.GroupClaims("pool:capped"); got != 1 {
		t.Fatalf("restored GroupClaims = %d, want 1", got)
	}

	// 3) Concurrent restore race on a brand-new Service: only 1 List call, exactly 1 new slot granted (cap 2 total).
	ps2 := newFakePersistentSettings()
	ps2.rows["pre-1"] = fakeReservationRow{
		poolKey: "capped", groupName: "pool:capped", holder: "mgr-old", writerEpoch: 1, expiresAt: time.Now().Add(2 * time.Minute),
	}
	h2 := newPersistentFakeHost(t, ps2)
	svc2 := New(h2)
	seedCappedPool(t, svc2, "capped", 2)

	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var granted, saturated int
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, id, err := svc2.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "capped"}, i18n.En)
			if err != nil {
				t.Errorf("concurrent reserve: %v", err)
				return
			}
			mu.Lock()
			if res.Saturated || id == "" {
				saturated++
			} else {
				granted++
			}
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if granted != 1 || saturated != workers-1 {
		t.Fatalf("concurrent post-restart reserve: granted=%d saturated=%d, want 1 and %d", granted, saturated, workers-1)
	}
	ps2.mu.Lock()
	lists := ps2.listCalls
	ps2.mu.Unlock()
	if lists != 1 {
		t.Fatalf("concurrent restore ran List %d times, want 1", lists)
	}
}

func TestPoolReservationsSingleflightCancelAndReleaseRaceSafety(t *testing.T) {
	ps := newFakePersistentSettings()
	ps.rows["pre-1"] = fakeReservationRow{
		poolKey: "cap1", groupName: "pool:cap1", holder: "mgr-old", writerEpoch: 1, expiresAt: time.Now().Add(2 * time.Minute),
	}
	ps.listEntered = make(chan struct{}, 1)
	ps.listGate = make(chan struct{})
	gateClosed := false
	closeGate := func() {
		if !gateClosed {
			gateClosed = true
			close(ps.listGate)
		}
	}
	t.Cleanup(closeGate)

	h := newPersistentFakeHost(t, ps)
	svc := New(h)
	seedCappedPool(t, svc, "cap1", 1)

	// Start leader restore (blocks in List).
	leaderDone := make(chan error, 1)
	go func() {
		leaderDone <- svc.ensureReservationsRestored(t.Context())
	}()
	select {
	case <-ps.listEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not enter ListExecutionPoolReservations")
	}

	// Fix 5: waiter with short deadline returns context.DeadlineExceeded without blocking or aborting leader.
	shortCtx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := svc.ensureReservationsRestored(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter err = %v, want DeadlineExceeded", err)
	}

	// Fix 4: concurrent release waits for singleflight restore (ZERO premature DELETE) then frees claim cleanly.
	releaseDone := make(chan bool, 1)
	go func() {
		releaseDone <- svc.releaseExecutionPoolSlotCtx(t.Context(), "pre-1")
	}()
	// Confirm zero premature DELETE while List is still blocked, then unblock List.
	ps.mu.Lock()
	prematureDeletes := ps.deleteCalls
	ps.mu.Unlock()
	if prematureDeletes != 0 {
		t.Fatalf("release issued premature DELETE while restore in flight: %d", prematureDeletes)
	}
	closeGate()
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader restore err = %v", err)
	}
	if released := <-releaseDone; !released {
		t.Fatal("concurrent release after restore returned false, want true")
	}
	if got := h.GroupClaims("pool:cap1"); got != 0 {
		t.Fatalf("GroupClaims after concurrent restore+release = %d, want 0 (no orphan claim)", got)
	}
	ps.mu.Lock()
	_, stillInStore := ps.rows["pre-1"]
	ps.mu.Unlock()
	if stillInStore {
		t.Fatal("pre-1 still in store after release")
	}
}

func TestPoolReservationsRestartNoOversellLateReleaseAndProbationSafeExpiry(t *testing.T) {
	ps := newFakePersistentSettings()
	ctx := t.Context()

	// Manager 1 reserves 2/2 slots on cap-2 pool.
	h1 := newPersistentFakeHost(t, ps)
	svc1 := New(h1)
	seedCappedPool(t, svc1, "cap2", 2)
	_, id1, err := svc1.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "cap2"}, i18n.En)
	if err != nil || id1 == "" {
		t.Fatalf("mgr1 reserve 1: id=%q err=%v", id1, err)
	}
	_, id2, err := svc1.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "cap2"}, i18n.En)
	if err != nil || id2 == "" {
		t.Fatalf("mgr1 reserve 2: id=%q err=%v", id2, err)
	}

	// Manager 2 starts fresh (empty memory claims), sharing only ps.
	h2 := newPersistentFakeHost(t, ps)
	svc2 := New(h2)
	resBusy, idBusy, err := svc2.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "cap2"}, i18n.En)
	if err != nil || !resBusy.Saturated || idBusy != "" {
		t.Fatalf("mgr2 should be saturated from restored slots: res=%+v id=%q err=%v", resBusy, idBusy, err)
	}
	if got := h2.GroupClaims("pool:cap2"); got != 2 {
		t.Fatalf("mgr2 restored GroupClaims = %d, want 2", got)
	}

	// Late pool_release for Manager 1's id1 frees claim on Manager 2 and deletes PG row.
	relRaw, _ := json.Marshal(assistantwire.ExecutionPoolReleaseParams{ReservationID: id1})
	relOut, err := svc2.HandleBus(ctx, assistantwire.MethodExecutionPoolRelease, func(v any) error { return json.Unmarshal(relRaw, v) })
	if err != nil || !relOut.(assistantwire.ExecutionPoolReleaseResult).Released {
		t.Fatalf("post-restart release id1 = (%+v, %v), want Released=true", relOut, err)
	}
	if got := h2.GroupClaims("pool:cap2"); got != 1 {
		t.Fatalf("mgr2 GroupClaims after release = %d, want 1", got)
	}
	svc2.releaseExecutionPoolSlot(id2)

	// Fix 9a: restored-from-PG reservation timer expiry frees local claim with ZERO DB writes (W5-1 Stage-A probation safe).
	psRestored := newFakePersistentSettings()
	psRestored.rows["restored-short"] = fakeReservationRow{
		poolKey: "short", groupName: "pool:short", holder: "mgr-old", writerEpoch: 1, expiresAt: time.Now().Add(40 * time.Millisecond),
	}
	hRestored := newPersistentFakeHost(t, psRestored)
	svcRestored := New(hRestored)
	seedCappedPool(t, svcRestored, "short", 1)
	if err := svcRestored.ensureReservationsRestored(ctx); err != nil {
		t.Fatalf("restore short: %v", err)
	}
	timeout := time.NewTimer(2 * time.Second)
	defer timeout.Stop()
	for hRestored.GroupClaims("pool:short") > 0 {
		select {
		case <-hRestored.claimFreed:
		case <-timeout.C:
			t.Fatal("timed out waiting for restored reservation timer expiry")
		}
	}
	psRestored.mu.Lock()
	restoredDeletes, restoredDelExp := psRestored.deleteCalls, psRestored.deleteExpiredCalls
	psRestored.mu.Unlock()
	if restoredDeletes != 0 || restoredDelExp != 0 {
		t.Fatalf("restored timer expiry wrote to DB (probation unsafe): delete=%d deleteExpired=%d", restoredDeletes, restoredDelExp)
	}

	// Fix 9b: locally-created reservation timer expiry calls conditional DeleteExpiredExecutionPoolReservation.
	psLocal := newFakePersistentSettings()
	hLocal := newPersistentFakeHost(t, psLocal)
	svcLocal := New(hLocal)
	svcLocal.reservationTTL = 40 * time.Millisecond
	seedCappedPool(t, svcLocal, "local-short", 1)
	_, localID, err := svcLocal.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "local-short"}, i18n.En)
	if err != nil || localID == "" {
		t.Fatalf("local short reserve: id=%q err=%v", localID, err)
	}
	localWait := time.NewTimer(2 * time.Second)
	defer localWait.Stop()
	select {
	case deletedID := <-psLocal.deletedExpiredCh:
		if deletedID != string(localID) {
			t.Fatalf("deletedExpired id = %q, want %q", deletedID, localID)
		}
	case <-localWait.C:
		t.Fatal("timed out waiting for local reservation expiry DeleteExpiredExecutionPoolReservation")
	}
	if got := hLocal.GroupClaims("pool:local-short"); got != 0 || psLocal.deleteCalls != 0 {
		t.Fatalf("local expiry state: claims=%d unconditionalDeletes=%d, want 0, 0", got, psLocal.deleteCalls)
	}
}

func TestPoolReservationsPersistFailureRollsBackMemoryClaim(t *testing.T) {
	ps := newFakePersistentSettings()
	h := newPersistentFakeHost(t, ps)
	svc := New(h)
	ctx := t.Context()
	seedCappedPool(t, svc, "cap1", 1)

	ps.putErr = errors.New("writer lease lost")
	raw, _ := json.Marshal(assistantwire.ExecutionPoolResolveParams{
		Request: proto.ExecutionPoolResolveRequest{Pool: "cap1"},
		Lang:    "en",
	})
	_, err := svc.HandleBus(ctx, assistantwire.MethodExecutionPoolReserve, func(v any) error { return json.Unmarshal(raw, v) })
	if !errors.Is(err, ps.putErr) {
		t.Fatalf("HandleBus reserve persist failure err = %v, want %v", err, ps.putErr)
	}
	if got := h.GroupClaims("pool:cap1"); got != 0 {
		t.Fatalf("in-memory GroupClaims leaked after persist failure: got %d, want 0", got)
	}

	ps.putErr = nil
	out, err := svc.HandleBus(ctx, assistantwire.MethodExecutionPoolReserve, func(v any) error { return json.Unmarshal(raw, v) })
	if err != nil {
		t.Fatalf("reserve after recovery: %v", err)
	}
	rr := out.(assistantwire.ExecutionPoolReserveResult)
	if rr.Result.Saturated || rr.ReservationID == "" {
		t.Fatalf("unexpected reserve after recovery: %+v", rr)
	}
	svc.releaseExecutionPoolSlot(rr.ReservationID)
}

func TestPoolReservationsSweepDeletesExpiredLocalRowAndKeepsRestoredReadOnly(t *testing.T) {
	ps := newFakePersistentSettings()
	ps.rows["restored-1"] = fakeReservationRow{
		poolKey: "cap2", groupName: "pool:cap2", holder: "mgr-old", writerEpoch: 1, expiresAt: time.Now().Add(time.Hour),
	}
	h := newPersistentFakeHost(t, ps)
	svc := New(h)
	svc.reservationTTL = time.Hour
	ctx := t.Context()
	seedCappedPool(t, svc, "cap2", 2)

	_, localID, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "cap2"}, i18n.En)
	if err != nil || localID == "" {
		t.Fatalf("local reserve: id=%q err=%v", localID, err)
	}
	if got := h.GroupClaims("pool:cap2"); got != 2 {
		t.Fatalf("GroupClaims before sweep = %d, want 2", got)
	}

	// Simulate both rows passing expiresAt in the store before their AfterFunc timers fire.
	past := time.Now().Add(-time.Minute)
	ps.mu.Lock()
	for k, row := range ps.rows {
		row.expiresAt = past
		ps.rows[k] = row
	}
	ps.mu.Unlock()

	svc.sweepExpiredReservations(time.Now().Add(2 * time.Hour))

	if got := h.GroupClaims("pool:cap2"); got != 0 {
		t.Fatalf("GroupClaims after sweep = %d, want 0", got)
	}
	ps.mu.Lock()
	dels := ps.deleteCalls
	delExp := ps.deleteExpiredCalls
	_, localStillPresent := ps.rows[string(localID)]
	_, restoredStillPresent := ps.rows["restored-1"]
	ps.mu.Unlock()
	if dels != 0 {
		t.Fatalf("sweep ran unconditional DeleteExecutionPoolReservation %d times, want 0", dels)
	}
	if delExp != 1 {
		t.Fatalf("sweep ran DeleteExpiredExecutionPoolReservation %d times, want 1 (only for expired local row)", delExp)
	}
	if localStillPresent {
		t.Fatalf("expired local reservation %q leaked in store after sweep", localID)
	}
	if !restoredStillPresent {
		t.Fatal("restored reservation was deleted by sweep (must stay read-only)")
	}
}
