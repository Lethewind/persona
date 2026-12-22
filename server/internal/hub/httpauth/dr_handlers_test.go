package httpauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/managerconf"
	recoveryops "github.com/nwverse/persona/server/internal/operations/recovery"
)

type memDRStore struct {
	mu          sync.Mutex
	hubQ        db.DRQuarantine
	mgrQ        db.DRQuarantine
	hubErr      error
	settings    map[string]any
	events      map[string][]db.DREvent
	uncertain   []db.DRUncertainSideEffect
	nextEventID int64
}

func newMemDRStore() *memDRStore {
	return &memDRStore{
		settings: map[string]any{},
		events:   map[string][]db.DREvent{},
	}
}

func (s *memDRStore) Setting(_ context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.settings[key]
	if !ok {
		return false, nil
	}
	raw, _ := json.Marshal(v)
	return true, json.Unmarshal(raw, dst)
}

func (s *memDRStore) PutSetting(_ context.Context, key string, val any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[key] = val
	return nil
}

func (s *memDRStore) GetHubDRQuarantine(_ context.Context) (db.DRQuarantine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hubErr != nil {
		return db.DRQuarantine{}, s.hubErr
	}
	return s.hubQ, nil
}

func (s *memDRStore) GetManagerDRQuarantine(_ context.Context) (db.DRQuarantine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mgrQ, nil
}

func (s *memDRStore) SetHubDRQuarantine(_ context.Context, q db.DRQuarantine) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hubQ = q
	return nil
}

func (s *memDRStore) SetManagerDRQuarantine(_ context.Context, q db.DRQuarantine) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mgrQ = q
	return nil
}

func (s *memDRStore) recordEvent(part string, ev db.DREvent) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextEventID++
	ev.Seq = s.nextEventID
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	s.events[part] = append([]db.DREvent{ev}, s.events[part]...)
	return ev.Seq, nil
}

func (s *memDRStore) RecordHubDREvent(_ context.Context, ev db.DREvent) (int64, error) {
	return s.recordEvent("hub", ev)
}

func (s *memDRStore) RecordManagerDREvent(_ context.Context, ev db.DREvent) (int64, error) {
	return s.recordEvent("manager", ev)
}

func (s *memDRStore) ListHubDREvents(_ context.Context, kind string, limit int) ([]db.DREvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.DREvent
	for _, ev := range s.events["hub"] {
		if kind != "" && ev.Event != kind {
			continue
		}
		out = append(out, ev)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *memDRStore) LatestHubDREvent(_ context.Context, kind, outcome string) (db.DREvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ev := range s.events["hub"] {
		if ev.Event != kind {
			continue
		}
		if outcome != "" && ev.Outcome != outcome {
			continue
		}
		return ev, true, nil
	}
	return db.DREvent{}, false, nil
}

func (s *memDRStore) ListDRUncertainSideEffects(_ context.Context, promoteRef, state string, limit int) ([]db.DRUncertainSideEffect, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.DRUncertainSideEffect
	for _, it := range s.uncertain {
		if promoteRef != "" && it.PromoteRef != promoteRef {
			continue
		}
		if state != "" && it.Resolution != state {
			continue
		}
		out = append(out, it)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *memDRStore) ResolveDRUncertainSideEffect(_ context.Context, seq int64, resolution, note string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.uncertain {
		if s.uncertain[i].Seq == seq && s.uncertain[i].Resolution == db.DRUncertainStateUncertain {
			s.uncertain[i].Resolution = resolution
			s.uncertain[i].Note = note
			s.uncertain[i].ResolvedAt = time.Now().UTC()
			return true, nil
		}
	}
	return false, nil
}

func (s *memDRStore) CountUnresolvedDRUncertain(_ context.Context, promoteRef string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, it := range s.uncertain {
		if promoteRef != "" && it.PromoteRef != promoteRef {
			continue
		}
		if it.Resolution == db.DRUncertainStateUncertain {
			n++
		}
	}
	return n, nil
}

func TestDRRuntimeFailClosedAndSelfFenceAcrossRestart(t *testing.T) {
	// 1. Fail-closed on startup DB read error.
	errStore := newMemDRStore()
	errStore.hubErr = errors.New("connection refused")
	var rtErr DRRuntime
	rtErr.LoadStartup(t.Context(), errStore, nil)
	if !rtErr.Quarantined() || rtErr.SelfFenced() || rtErr.ErrorCode() != assistantwire.CodeDRQuarantined {
		t.Fatalf("expected fail-closed quarantine on DB error: active=%t selfFenced=%t code=%s",
			rtErr.Quarantined(), rtErr.SelfFenced(), rtErr.ErrorCode())
	}

	// 2. Normal startup seeds dr.instance_id and stays active=false when DB row is inactive.
	store := newMemDRStore()
	var rt DRRuntime
	rt.LoadStartup(t.Context(), store, nil)
	if rt.Quarantined() || rt.Instance() == "" {
		t.Fatalf("unexpected clean startup state: quarantined=%t inst=%q", rt.Quarantined(), rt.Instance())
	}
	firstInst := rt.Instance()

	// 3. EnterSelfFence persists self_fenced + audit event and is idempotent.
	if !rt.EnterSelfFence(t.Context(), store, 5, 105, "hub-member", "observed_higher_term_same_hub_id", nil) {
		t.Fatal("first EnterSelfFence should report transition")
	}
	if rt.EnterSelfFence(t.Context(), store, 5, 106, "hub-member", "repeat", nil) {
		t.Fatal("second EnterSelfFence must be idempotent")
	}
	if !rt.Quarantined() || !rt.SelfFenced() || rt.ErrorCode() != assistantwire.CodeDRSelfFenced {
		t.Fatalf("expected self_fenced runtime: active=%t selfFenced=%t code=%s",
			rt.Quarantined(), rt.SelfFenced(), rt.ErrorCode())
	}
	if len(store.events["hub"]) != 1 || store.events["hub"][0].Event != db.DREventKindSelfFence {
		t.Fatalf("expected 1 self_fence event, got %+v", store.events["hub"])
	}

	// 4. Restarting a fresh DRRuntime against the same store reloads self_fenced (never auto-unfences!).
	var restarted DRRuntime
	restarted.LoadStartup(t.Context(), store, nil)
	if !restarted.Quarantined() || !restarted.SelfFenced() || restarted.Instance() != firstInst {
		t.Fatalf("restarted hub did not preserve self_fenced and instance: q=%t sf=%t inst=%q want=%q",
			restarted.Quarantined(), restarted.SelfFenced(), restarted.Instance(), firstInst)
	}
}

func TestAdminDRHandlersLifecycleAndGuards(t *testing.T) {
	store := newMemDRStore()
	store.hubQ = db.DRQuarantine{
		Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-ref-1", LocalTerm: 105,
	}
	store.mgrQ = db.DRQuarantine{
		Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-ref-1",
	}
	store.uncertain = []db.DRUncertainSideEffect{
		{Seq: 1, PromoteRef: "dr-ref-1", SourceTable: "manager_outbox", RowKey: "push-1", Category: db.DRUncertainKindOutboxPush, Resolution: db.DRUncertainStateUncertain, Summary: "push-1"},
	}
	_, _ = store.RecordHubDREvent(t.Context(), db.DREvent{
		Event: db.DREventKindVerify, Outcome: db.DREventOutcomeOK, CreatedAt: time.Now().UTC().Add(-time.Hour),
	})

	var rt DRRuntime
	rt.LoadStartup(t.Context(), store, nil)
	unquarantineCallbacks := 0
	deps := DRHandlerDeps{
		Runtime: &rt, Store: store, ManagerStore: store,
		OnUnquarantine: func() { unquarantineCallbacks++ },
	}

	// 1. Read-only status works while quarantined.
	rec := httptest.NewRecorder()
	ServeDRStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/dr/status", nil), deps)
	if rec.Code != http.StatusOK {
		t.Fatalf("status HTTP=%d body=%s", rec.Code, rec.Body.String())
	}
	var st drStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Quarantine.Active || st.UnresolvedUncertain != 1 || st.LatestVerifyAt.IsZero() {
		t.Fatalf("unexpected DR status: %+v", st)
	}

	// 2. Unquarantine refuses without confirm=true.
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":false}`)), deps)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without confirm, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Unquarantine refuses while unresolved uncertain side effects remain.
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true}`)), deps)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 with unresolved uncertain, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. List & resolve uncertain side effect.
	rec = httptest.NewRecorder()
	ServeDRUncertainList(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/dr/uncertain?state=uncertain", nil), deps)
	if rec.Code != http.StatusOK {
		t.Fatalf("uncertain list HTTP=%d", rec.Code)
	}
	var list drUncertainListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Items) != 1 || list.Unresolved != 1 {
		t.Fatalf("unexpected uncertain list: %+v err=%v", list, err)
	}

	resolveReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/uncertain/1/resolve", bytes.NewBufferString(`{"state":"discarded","operator":"op1","note":"verified"}`))
	resolveReq.SetPathValue("seq", "1")
	rec = httptest.NewRecorder()
	ServeDRUncertainResolve(rec, resolveReq, deps)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve HTTP=%d body=%s", rec.Code, rec.Body.String())
	}

	// Re-resolving returns 404.
	resolveReq2 := httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/uncertain/1/resolve", bytes.NewBufferString(`{"state":"discarded"}`))
	resolveReq2.SetPathValue("seq", "1")
	rec = httptest.NewRecorder()
	ServeDRUncertainResolve(rec, resolveReq2, deps)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on second resolve, got %d", rec.Code)
	}

	// 5. Unquarantine succeeds now and triggers hot-resume callback.
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true,"operator":"op1"}`)), deps)
	if rec.Code != http.StatusOK {
		t.Fatalf("unquarantine HTTP=%d body=%s", rec.Code, rec.Body.String())
	}
	if rt.Quarantined() || store.hubQ.Active || store.mgrQ.Active || unquarantineCallbacks != 1 {
		t.Fatalf("unquarantine did not clear both stores and invoke callback: rt=%t hub=%t mgr=%t cb=%d",
			rt.Quarantined(), store.hubQ.Active, store.mgrQ.Active, unquarantineCallbacks)
	}

	// 6. Self-fenced hub refuses unquarantine without force_self_fenced, allows with it.
	rt.EnterSelfFence(t.Context(), store, 105, 205, "hub-peer", "observed_higher_term_same_hub_id", nil)
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true}`)), deps)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for self_fenced without force, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true,"force_self_fenced":true}`)), deps)
	if rec.Code != http.StatusOK || rt.Quarantined() || rt.SelfFenced() {
		t.Fatalf("force_self_fenced unquarantine failed: code=%d q=%t sf=%t", rec.Code, rt.Quarantined(), rt.SelfFenced())
	}
}

type stubRecoverySvc struct {
	err error
}

func (s stubRecoverySvc) Overview(context.Context) (recoveryops.Overview, error) {
	return recoveryops.Overview{}, s.err
}
func (s stubRecoverySvc) Inspect(context.Context, string) (recoveryops.Check, error) {
	return recoveryops.Check{State: "passed"}, s.err
}
func (s stubRecoverySvc) Verify(context.Context, string) (recoveryops.Check, error) {
	return recoveryops.Check{State: "passed"}, s.err
}

func TestRecoveryHandlersDelegation(t *testing.T) {
	rec := httptest.NewRecorder()
	ServeRecoveryOverview(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hub/recovery", nil), stubRecoverySvc{}, "dev-1", false, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-full device should get 403, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	ServeRecoveryOverview(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hub/recovery", nil), stubRecoverySvc{err: recoveryops.ErrBusy}, "dev-1", true, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("ErrBusy should map to 409, got %d", rec.Code)
	}
}

type hubOnlyDRStore struct{ inner *memDRStore }

func (h hubOnlyDRStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	return h.inner.Setting(ctx, key, dst)
}
func (h hubOnlyDRStore) PutSetting(ctx context.Context, key string, val any) error {
	return h.inner.PutSetting(ctx, key, val)
}
func (h hubOnlyDRStore) GetHubDRQuarantine(ctx context.Context) (db.DRQuarantine, error) {
	return h.inner.GetHubDRQuarantine(ctx)
}
func (h hubOnlyDRStore) SetHubDRQuarantine(ctx context.Context, q db.DRQuarantine) error {
	return h.inner.SetHubDRQuarantine(ctx, q)
}
func (h hubOnlyDRStore) RecordHubDREvent(ctx context.Context, ev db.DREvent) (int64, error) {
	return h.inner.RecordHubDREvent(ctx, ev)
}
func (h hubOnlyDRStore) ListHubDREvents(ctx context.Context, kind string, limit int) ([]db.DREvent, error) {
	return h.inner.ListHubDREvents(ctx, kind, limit)
}
func (h hubOnlyDRStore) LatestHubDREvent(ctx context.Context, kind, outcome string) (db.DREvent, bool, error) {
	return h.inner.LatestHubDREvent(ctx, kind, outcome)
}

func TestAdminDRHandlersReviewRegressions(t *testing.T) {
	// 1. AllowedAdminWriteDuringDR allowlists only DR/auth/doctor/restart and blocks path traversal.
	for _, allow := range []string{
		"/api/v1/admin/login", "/api/v1/admin/logout", "/api/v1/admin/doctor", "/api/v1/admin/restart",
		"/api/v1/admin/dr/unquarantine", "/api/v1/admin/dr/uncertain/1/resolve", "/api/v1/admin/cli/dr/unquarantine",
	} {
		if !AllowedAdminWriteDuringDR(allow) {
			t.Fatalf("expected %s allowed during DR quarantine", allow)
		}
	}
	for _, deny := range []string{
		"/api/v1/admin/peers", "/api/v1/admin/peers/h1/center", "/api/v1/admin/machines",
		"/api/v1/admin/extensions/install", "/api/v1/admin/dr/../peers", "/api/v1/admin/cli/peers",
	} {
		if AllowedAdminWriteDuringDR(deny) {
			t.Fatalf("expected %s refused during DR quarantine", deny)
		}
	}

	// 2. withDRDatabaseURL strips dbname/database query params (case-insensitive) and verifies pgx target.
	rewritten, err := withDRDatabaseURL("postgres://u:p@127.0.0.1:5432/live_hub?dbname=live_hub&DATABASE=other&sslmode=disable", "persona_manager")
	if err != nil {
		t.Fatalf("withDRDatabaseURL: %v", err)
	}
	if strings.Contains(strings.ToLower(rewritten), "dbname=") || strings.Contains(strings.ToLower(rewritten), "database=") || !strings.Contains(rewritten, "/persona_manager") {
		t.Fatalf("unexpected rewritten URL: %s", rewritten)
	}

	// 3. Built-in manager mode fails closed (503) when Manager DB is unreachable/missing instead of pretending unresolved==0.
	hubOnly := hubOnlyDRStore{inner: newMemDRStore()}
	hubOnly.inner.hubQ = db.DRQuarantine{Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-1"}
	var rt DRRuntime
	rt.LoadStartup(t.Context(), hubOnly, nil)
	deps := DRHandlerDeps{Runtime: &rt, Store: hubOnly, ExternalManager: false}

	// Invalid state filter returns 400 BEFORE querying store.
	rec := httptest.NewRecorder()
	ServeDRUncertainList(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/dr/uncertain?state=bogus", nil), deps)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid state filter should return 400 even without manager store, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	ServeDRUncertainList(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/dr/uncertain", nil), deps)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("built-in manager missing store must fail closed 503 on uncertain list, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true}`)), deps)
	if rec.Code != http.StatusServiceUnavailable || !rt.Quarantined() {
		t.Fatalf("built-in manager missing store must fail closed 503 on unquarantine, got %d quarantined=%t", rec.Code, rt.Quarantined())
	}

	// 4. Manager self_fenced blocks unquarantine without force_self_fenced, and manager unquarantine event records Detail.
	full := newMemDRStore()
	full.hubQ = db.DRQuarantine{Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-2"}
	full.mgrQ = db.DRQuarantine{Active: true, Cause: db.DRQuarantineCauseSelfFenced, PromoteRef: "dr-2", LocalTerm: 7}
	var rt2 DRRuntime
	rt2.LoadStartup(t.Context(), full, nil)
	deps2 := DRHandlerDeps{Runtime: &rt2, Store: full, ManagerStore: full}

	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true}`)), deps2)
	if rec.Code != http.StatusConflict || !full.hubQ.Active || !full.mgrQ.Active {
		t.Fatalf("manager self_fenced must block unquarantine without mutating either DB: code=%d hub=%t mgr=%t", rec.Code, full.hubQ.Active, full.mgrQ.Active)
	}
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true,"force_self_fenced":true,"operator":"ops"}`)), deps2)
	if rec.Code != http.StatusOK || full.mgrQ.Active || full.hubQ.Active {
		t.Fatalf("force_self_fenced unquarantine failed: code=%d hub=%t mgr=%t", rec.Code, full.hubQ.Active, full.mgrQ.Active)
	}
	if len(full.events["manager"]) != 1 || len(full.events["manager"][0].Detail) == 0 {
		t.Fatalf("manager unquarantine event must include audit detail: %+v", full.events["manager"])
	}

	// 5. In-memory self_fenced is not masked by a stale DB active=false row, and ClearIfGen blocks concurrent race.
	full.hubQ = db.DRQuarantine{Active: false}
	rt2.SetMemoryState(db.DRQuarantine{Active: true, Cause: db.DRQuarantineCauseSelfFenced}, "")
	rec = httptest.NewRecorder()
	ServeDRStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/dr/status", nil), deps2)
	if !strings.Contains(rec.Body.String(), `"self_fenced"`) {
		t.Fatalf("ServeDRStatus masked in-memory self_fenced: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true}`)), deps2)
	if rec.Code != http.StatusConflict {
		t.Fatalf("in-memory self_fenced must block unquarantine even if DB row is inactive, got %d", rec.Code)
	}
	gen := rt2.FenceGen()
	rt2.SetMemoryState(db.DRQuarantine{Active: true, Cause: db.DRQuarantineCauseSelfFenced}, "")
	if rt2.ClearIfGen(gen, db.DRQuarantine{Active: false}) {
		t.Fatal("ClearIfGen must refuse stale generation after newer self-fence")
	}

	// 6. Strict JSON body checks: trailing garbage -> 400; oversized body -> 413.
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true}{"extra":1}`)), deps2)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON garbage should return 400, got %d", rec.Code)
	}
	huge := `{"confirm":true,"operator":"` + strings.Repeat("a", 70<<10) + `"}`
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(huge)), deps2)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON body should return 413, got %d", rec.Code)
	}
}

type hookedDRStore struct {
	*memDRStore
	onSetHub func(db.DRQuarantine) error
}

func (s *hookedDRStore) SetHubDRQuarantine(ctx context.Context, q db.DRQuarantine) error {
	if s.onSetHub != nil {
		if err := s.onSetHub(q); err != nil {
			return err
		}
	}
	return s.memDRStore.SetHubDRQuarantine(ctx, q)
}

func TestServeDRUnquarantineRollbackOnHubFailureAndSelfFenceRace(t *testing.T) {
	t.Run("stonith_self_fence_race_restores_manager_quarantine", func(t *testing.T) {
		base := newMemDRStore()
		base.hubQ = db.DRQuarantine{Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-race", LocalTerm: 10}
		base.mgrQ = db.DRQuarantine{Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-race", LocalTerm: 10}
		var rt DRRuntime
		rt.LoadStartup(t.Context(), base, nil)

		raced := false
		store := &hookedDRStore{
			memDRStore: base,
			onSetHub: func(q db.DRQuarantine) error {
				if !raced && !q.Active {
					raced = true
					// Concurrent STONITH self-fence arrives after manager quarantine was cleared.
					rt.EnterSelfFence(t.Context(), base, 10, 20, "hub-peer", "higher_term_observed", nil)
				}
				return nil
			},
		}
		callbacks := 0
		deps := DRHandlerDeps{
			Runtime: &rt, Store: store, ManagerStore: store,
			OnUnquarantine: func() { callbacks++ },
		}

		rec := httptest.NewRecorder()
		ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true,"operator":"ops"}`)), deps)
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409 on STONITH race, got %d: %s", rec.Code, rec.Body.String())
		}
		if !rt.Quarantined() || !rt.SelfFenced() || callbacks != 0 {
			t.Fatalf("runtime must remain self-fenced without callback: q=%t sf=%t cb=%d", rt.Quarantined(), rt.SelfFenced(), callbacks)
		}
		if !base.hubQ.Active || base.hubQ.Cause != db.DRQuarantineCauseSelfFenced {
			t.Fatalf("hub DR quarantine must be restored to self_fenced, got %+v", base.hubQ)
		}
		if !base.mgrQ.Active || base.mgrQ.Cause != db.DRQuarantineCausePromote || base.mgrQ.PromoteRef != "dr-race" {
			t.Fatalf("manager DR quarantine must be rolled back to active on STONITH race, got %+v", base.mgrQ)
		}
		for _, ev := range base.events["manager"] {
			if ev.Event == db.DREventKindUnquarantine {
				t.Fatalf("must not record manager unquarantine/ok event when STONITH rejected unquarantine: %+v", base.events["manager"])
			}
		}
		for _, ev := range base.events["hub"] {
			if ev.Event == db.DREventKindUnquarantine {
				t.Fatalf("must not record hub unquarantine/ok event when STONITH rejected unquarantine: %+v", base.events["hub"])
			}
		}
	})

	t.Run("hub_store_write_error_restores_manager_quarantine", func(t *testing.T) {
		base := newMemDRStore()
		base.hubQ = db.DRQuarantine{Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-hub-err", LocalTerm: 12}
		base.mgrQ = db.DRQuarantine{Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-hub-err", LocalTerm: 12}
		var rt DRRuntime
		rt.LoadStartup(t.Context(), base, nil)

		store := &hookedDRStore{
			memDRStore: base,
			onSetHub: func(db.DRQuarantine) error {
				return errors.New("hub db write timeout")
			},
		}
		callbacks := 0
		deps := DRHandlerDeps{
			Runtime: &rt, Store: store, ManagerStore: store,
			OnUnquarantine: func() { callbacks++ },
		}

		rec := httptest.NewRecorder()
		ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true,"operator":"ops"}`)), deps)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on hub store write failure, got %d: %s", rec.Code, rec.Body.String())
		}
		if !rt.Quarantined() || !base.hubQ.Active || callbacks != 0 {
			t.Fatalf("hub must remain quarantined: rt=%t db=%t cb=%d", rt.Quarantined(), base.hubQ.Active, callbacks)
		}
		if !base.mgrQ.Active || base.mgrQ.Cause != db.DRQuarantineCausePromote || base.mgrQ.PromoteRef != "dr-hub-err" {
			t.Fatalf("manager DR quarantine must be rolled back when hub unquarantine fails, got %+v", base.mgrQ)
		}
		if len(base.events["manager"]) != 0 {
			t.Fatalf("must not record manager unquarantine event when hub write fails: %+v", base.events["manager"])
		}
	})
}

func TestAdminDRHandlersSplitDBHubServerModeRealPG(t *testing.T) {
	baseURL := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	suffix := hex.EncodeToString(rb[:])
	hubName := "persona_dr_split_hub_" + suffix
	mgrName := "persona_dr_split_mgr_" + suffix

	adminConn, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatalf("connect admin PG: %v", err)
	}
	defer adminConn.Close(context.Background())
	for _, name := range []string{hubName, mgrName} {
		if _, err := adminConn.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{name}.Sanitize()); err != nil {
			t.Fatalf("create db %s: %v", name, err)
		}
		dbName := name
		t.Cleanup(func() {
			c, err := pgx.Connect(context.Background(), baseURL)
			if err != nil {
				return
			}
			defer c.Close(context.Background())
			_, _ = c.Exec(context.Background(), `DROP DATABASE IF EXISTS `+pgx.Identifier{dbName}.Sanitize()+` WITH (FORCE)`)
		})
	}

	hubURL, err := withDRDatabaseURL(baseURL, hubName)
	if err != nil {
		t.Fatal(err)
	}
	mgrURL, err := withDRDatabaseURL(baseURL, mgrName)
	if err != nil {
		t.Fatal(err)
	}
	hubDB, err := db.Open(ctx, hubURL, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer hubDB.Close()
	mgrDB, err := db.Open(ctx, mgrURL, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer mgrDB.Close()

	// Seed an in-flight outbox item in manager DB, then promote both split DBs.
	if err := mgrDB.OutboxAdd(ctx, db.OutboxItem{ID: "split-push-1", Kind: "push", Body: []byte(`{"id":"split-push-1"}`)}, 100, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgrDB.PromoteManagerDBTx(ctx, "dr-split-1", "ops", "dr_promote", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := hubDB.PromoteHubDBTx(ctx, "dr-split-1", "hub-split-1", "ops", "dr_promote", ""); err != nil {
		t.Fatal(err)
	}

	// Write manager.json in hub_server mode: database_name ONLY (no database_url).
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(managerconf.DefaultFile(dir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := managerconf.WriteOwnDatabase(dir, managerconf.OwnDatabase{Name: mgrName, Location: "hub_server"}); err != nil {
		t.Fatal(err)
	}

	var rt DRRuntime
	rt.LoadStartup(ctx, hubDB, nil)
	deps := DRHandlerDeps{
		Runtime:         &rt,
		Store:           hubDB,
		Dir:             dir,
		HubDatabaseURL:  hubURL,
		ExternalManager: false,
	}

	// 1. Status sees BOTH Hub and split Manager quarantine + unresolved uncertain count.
	rec := httptest.NewRecorder()
	ServeDRStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/dr/status", nil), deps)
	if rec.Code != http.StatusOK {
		t.Fatalf("split-DB status HTTP=%d body=%s", rec.Code, rec.Body.String())
	}
	var st drStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Quarantine.Active || st.ManagerQuarantine == nil || !st.ManagerQuarantine.Active || st.UnresolvedUncertain != 1 {
		t.Fatalf("split-DB status blind to manager DB: %+v", st)
	}

	// 2. Unquarantine refuses (409) while split Manager DB still has unresolved uncertain items.
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true}`)), deps)
	if rec.Code != http.StatusConflict {
		t.Fatalf("split-DB unquarantine must refuse unresolved uncertain, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. List & resolve uncertain item via split Manager DB.
	rec = httptest.NewRecorder()
	ServeDRUncertainList(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/dr/uncertain", nil), deps)
	var list drUncertainListResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Items) != 1 {
		t.Fatalf("split-DB uncertain list failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	resReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/uncertain/1/resolve", bytes.NewBufferString(`{"state":"discarded","operator":"ops"}`))
	resReq.SetPathValue("seq", "1")
	rec = httptest.NewRecorder()
	ServeDRUncertainResolve(rec, resReq, deps)
	if rec.Code != http.StatusOK {
		t.Fatalf("split-DB uncertain resolve failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Unquarantine succeeds and clears BOTH split Hub and split Manager DB rows!
	rec = httptest.NewRecorder()
	ServeDRUnquarantine(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/dr/unquarantine", bytes.NewBufferString(`{"confirm":true,"operator":"ops"}`)), deps)
	if rec.Code != http.StatusOK {
		t.Fatalf("split-DB unquarantine failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	hubQ, err := hubDB.GetDRQuarantineFor(ctx, "hub")
	if err != nil || hubQ.Active {
		t.Fatalf("hub_dr_quarantine still active: %+v err=%v", hubQ, err)
	}
	mgrQ, err := mgrDB.GetDRQuarantineFor(ctx, "manager")
	if err != nil || mgrQ.Active {
		t.Fatalf("manager_dr_quarantine still active in split DB: %+v err=%v", mgrQ, err)
	}
}
