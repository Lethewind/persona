package httpauth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// DRStore is the narrow optional Hub DR persistence surface (never widens hub.Store).
type DRStore interface {
	GetHubDRQuarantine(ctx context.Context) (db.DRQuarantine, error)
	SetHubDRQuarantine(ctx context.Context, q db.DRQuarantine) error
	RecordHubDREvent(ctx context.Context, ev db.DREvent) (int64, error)
	ListHubDREvents(ctx context.Context, kind string, limit int) ([]db.DREvent, error)
	LatestHubDREvent(ctx context.Context, kind, outcome string) (db.DREvent, bool, error)
}

// DRManagerStore is the narrow optional Manager DR persistence surface.
type DRManagerStore interface {
	GetManagerDRQuarantine(ctx context.Context) (db.DRQuarantine, error)
	SetManagerDRQuarantine(ctx context.Context, q db.DRQuarantine) error
	RecordManagerDREvent(ctx context.Context, ev db.DREvent) (int64, error)
	ListDRUncertainSideEffects(ctx context.Context, promoteRef, state string, limit int) ([]db.DRUncertainSideEffect, error)
	ResolveDRUncertainSideEffect(ctx context.Context, seq int64, resolution, note string) (bool, error)
	CountUnresolvedDRUncertain(ctx context.Context, promoteRef string) (int64, error)
}

// DRSettingStore reads and persists dr.instance_id in hub_settings.
type DRSettingStore interface {
	Setting(ctx context.Context, key string, dst any) (bool, error)
	PutSetting(ctx context.Context, key string, val any) error
}

var (
	_ DRStore        = (*db.DB)(nil)
	_ DRManagerStore = (*db.DB)(nil)
	_ DRSettingStore = (*db.DB)(nil)
)

// DRRuntime holds lock-free Hub disaster-recovery quarantine and STONITH self-fence state.
type DRRuntime struct {
	active     atomic.Bool
	selfFenced atomic.Bool
	mu         sync.RWMutex
	state      db.DRQuarantine
	instance   string
	fenceGen   uint64
	knownInst  map[string]string
}

// AllowedAdminWriteDuringDR reports whether an admin write path is permitted while DR quarantine is active.
func AllowedAdminWriteDuringDR(urlPath string) bool {
	p := path.Clean(urlPath)
	switch p {
	case "/api/v1/admin/login", "/api/v1/admin/logout", "/api/v1/admin/doctor", "/api/v1/admin/restart":
		return true
	}
	return strings.HasPrefix(p, "/api/v1/admin/dr/") || strings.HasPrefix(p, "/api/v1/admin/cli/dr/")
}

// Quarantined reports whether Hub DR quarantine or self-fence safe mode is currently active.
func (r *DRRuntime) Quarantined() bool { return r != nil && r.active.Load() }

// SelfFenced reports whether the Hub entered persistent STONITH self-fencing.
func (r *DRRuntime) SelfFenced() bool { return r != nil && r.selfFenced.Load() }

// FenceGen returns the monotonic self-fence generation used to guard unquarantine against concurrent fencing.
func (r *DRRuntime) FenceGen() uint64 {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.fenceGen
}

// ErrorCode returns the wire error code for writes refused under DR quarantine.
func (r *DRRuntime) ErrorCode() string {
	if r.SelfFenced() {
		return assistantwire.CodeDRSelfFenced
	}
	return assistantwire.CodeDRQuarantined
}

// State returns a snapshot of the current DR quarantine record.
func (r *DRRuntime) State() db.DRQuarantine {
	if r == nil {
		return db.DRQuarantine{}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.state
}

// Instance returns the Hub's dr.instance_id used for STONITH split-brain detection.
func (r *DRRuntime) Instance() string {
	if r == nil {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.instance
}

// RememberInstance caches the observed dr.instance_id for hubID (from pairing, peer hello, or records).
func (r *DRRuntime) RememberInstance(hubID, instance string) {
	if r == nil || hubID == "" || instance == "" {
		return
	}
	r.mu.Lock()
	if r.knownInst == nil {
		r.knownInst = map[string]string{}
	}
	if _, exists := r.knownInst[hubID]; !exists && len(r.knownInst) >= 256 {
		clear(r.knownInst)
	}
	r.knownInst[hubID] = instance
	r.mu.Unlock()
}

// KnownInstance returns the cached dr.instance_id for hubID, if any.
func (r *DRRuntime) KnownInstance(hubID string) string {
	if r == nil || hubID == "" {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.knownInst[hubID]
}

// SetMemoryState sets in-memory DR quarantine and instance state (used in tests and reloads).
func (r *DRRuntime) SetMemoryState(q db.DRQuarantine, instance string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.state = q
	if instance != "" {
		r.instance = instance
	}
	sf := q.Active && q.Cause == db.DRQuarantineCauseSelfFenced
	if sf {
		r.fenceGen++
	}
	r.active.Store(q.Active)
	r.selfFenced.Store(sf)
	r.mu.Unlock()
}

// ClearIfGen updates in-memory quarantine state only if no newer STONITH self-fence raced with gen.
func (r *DRRuntime) ClearIfGen(gen uint64, lifted db.DRQuarantine) bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fenceGen != gen {
		return false
	}
	r.state = lifted
	r.active.Store(lifted.Active)
	r.selfFenced.Store(lifted.Active && lifted.Cause == db.DRQuarantineCauseSelfFenced)
	return true
}

// LoadStartup initializes dr.instance_id and fail-closed hub_dr_quarantine before serving traffic.
func (r *DRRuntime) LoadStartup(ctx context.Context, store any, logf func(string, ...any)) {
	if r == nil {
		return
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if ss, ok := store.(DRSettingStore); ok {
		var inst string
		found, err := ss.Setting(ctx, db.DRInstanceSettingKey, &inst)
		if err == nil && found && strings.TrimSpace(inst) != "" {
			r.mu.Lock()
			r.instance = strings.TrimSpace(inst)
			r.mu.Unlock()
		} else {
			inst = newDRInstanceID()
			r.mu.Lock()
			r.instance = inst
			r.mu.Unlock()
			if err == nil {
				if putErr := ss.PutSetting(ctx, db.DRInstanceSettingKey, inst); putErr != nil {
					logf("dr: persist %s: %v", db.DRInstanceSettingKey, putErr)
				}
			}
		}
	} else {
		r.mu.Lock()
		if r.instance == "" {
			r.instance = newDRInstanceID()
		}
		r.mu.Unlock()
	}

	ds, ok := store.(DRStore)
	if !ok {
		return
	}
	q, err := ds.GetHubDRQuarantine(ctx)
	if err != nil {
		// Fail closed: if hub_dr_quarantine cannot be verified at startup, enter safe mode.
		fallback := db.DRQuarantine{
			Active:      true,
			Cause:       db.DRQuarantineCauseManual,
			Reason:      "failed to read hub_dr_quarantine at startup",
			ActivatedAt: time.Now().UTC(),
		}
		r.SetMemoryState(fallback, "")
		logf("dr: startup quarantine fail-closed: %v", err)
		return
	}
	r.SetMemoryState(q, "")
	if q.Active {
		logf("dr: startup quarantine active (cause=%s promote_ref=%s local_term=%d observed_term=%d)",
			q.Cause, q.PromoteRef, q.LocalTerm, q.ObservedTerm)
	}
}

// Refresh reloads hub_dr_quarantine from store into memory.
func (r *DRRuntime) Refresh(ctx context.Context, store any) (db.DRQuarantine, error) {
	ds, ok := store.(DRStore)
	if !ok {
		return r.State(), nil
	}
	q, err := ds.GetHubDRQuarantine(ctx)
	if err != nil {
		return db.DRQuarantine{}, err
	}
	r.SetMemoryState(q, "")
	return q, nil
}

// EnterSelfFence immediately activates STONITH self-fencing in memory and persists hub_dr_quarantine + event.
// Returns true if this call transitioned the hub into self_fenced state.
func (r *DRRuntime) EnterSelfFence(ctx context.Context, store any, localTerm, observedTerm int64, observedFrom, reason string, logf func(string, ...any)) bool {
	if r == nil {
		return false
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	now := time.Now().UTC()
	r.mu.Lock()
	already := r.state.Active && r.state.Cause == db.DRQuarantineCauseSelfFenced
	q := db.DRQuarantine{
		Active:       true,
		Cause:        db.DRQuarantineCauseSelfFenced,
		PromoteRef:   r.state.PromoteRef,
		LocalTerm:    localTerm,
		ObservedTerm: observedTerm,
		ObservedFrom: observedFrom,
		Reason:       reason,
		Operator:     "stonith",
		ActivatedAt:  now,
		UpdatedAt:    now,
	}
	if !already {
		r.state = q
		r.fenceGen++
		r.active.Store(true)
		r.selfFenced.Store(true)
	}
	r.mu.Unlock()
	if already {
		return false
	}
	logf("dr: STONITH self-fence activated (local_term=%d observed_term=%d from=%s reason=%s)",
		localTerm, observedTerm, observedFrom, reason)
	if ds, ok := store.(DRStore); ok {
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := ds.SetHubDRQuarantine(pctx, q); err != nil {
			logf("dr: persist hub_dr_quarantine self_fenced: %v", err)
		}
		detail, _ := json.Marshal(struct {
			LocalTerm    int64  `json:"local_term"`
			ObservedTerm int64  `json:"observed_term"`
			ObservedFrom string `json:"observed_from"`
			Reason       string `json:"reason"`
		}{localTerm, observedTerm, observedFrom, reason})
		if _, err := ds.RecordHubDREvent(pctx, db.DREvent{
			Event:      db.DREventKindSelfFence,
			Outcome:    db.DREventOutcomeActive,
			PromoteRef: q.PromoteRef,
			Operator:   "stonith",
			Detail:     detail,
		}); err != nil {
			logf("dr: record self_fence event: %v", err)
		}
	}
	return true
}

func newDRInstanceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// DRHandlerDeps configures the Admin DR HTTP handlers.
// Exported alias over unexported struct keeps the application layer free of app-exported-record.
type DRHandlerDeps = drHandlerDeps

type drHandlerDeps struct {
	Runtime         *DRRuntime
	Store           any
	ManagerStore    any
	Dir             string
	HubDatabaseURL  string
	ExternalManager bool
	Logf            func(string, ...any)
	OnUnquarantine  func()
}

type drStatusResponse struct {
	Quarantine          db.DRQuarantine  `json:"quarantine"`
	ManagerQuarantine   *db.DRQuarantine `json:"manager_quarantine,omitempty"`
	Instance            string           `json:"instance,omitempty"`
	UnresolvedUncertain int64            `json:"unresolved_uncertain"`
	LatestVerifyAt      time.Time        `json:"latest_verify_at,omitzero"`
	LatestVerifyOutcome string           `json:"latest_verify_outcome,omitempty"`
	RecentEvents        []db.DREvent     `json:"recent_events"`
}

type drUncertainListResponse struct {
	Items      []db.DRUncertainSideEffect `json:"items"`
	Unresolved int64                      `json:"unresolved"`
}

type drResolveRequest struct {
	Resolution string `json:"state"`
	Operator   string `json:"operator,omitempty"`
	Note       string `json:"note,omitempty"`
}

type drResolveResponse struct {
	Resolved   bool   `json:"resolved"`
	Seq        int64  `json:"seq"`
	Resolution string `json:"state"`
	Unresolved int64  `json:"unresolved"`
}

type drUnquarantineRequest struct {
	Confirm         bool   `json:"confirm"`
	Operator        string `json:"operator,omitempty"`
	ForceUnresolved bool   `json:"force_unresolved,omitempty"`
	ForceSelfFenced bool   `json:"force_self_fenced,omitempty"`
}

type drUnquarantineResponse struct {
	OK         bool            `json:"ok"`
	Quarantine db.DRQuarantine `json:"quarantine"`
}

// ServeDRStatus serves GET /api/v1/admin/dr/status (works even while quarantined or self-fenced).
func ServeDRStatus(w http.ResponseWriter, r *http.Request, d DRHandlerDeps) {
	ctx := r.Context()
	limit := 10
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = min(max(n, 1), 200)
		}
	}
	memQ := d.Runtime.State()
	resp := drStatusResponse{
		Quarantine:   memQ,
		Instance:     d.Runtime.Instance(),
		RecentEvents: []db.DREvent{},
	}
	if ds, ok := d.Store.(DRStore); ok {
		if q, err := ds.GetHubDRQuarantine(ctx); err == nil {
			resp.Quarantine = mergeDRQuarantine(q, memQ)
		}
		if evs, err := ds.ListHubDREvents(ctx, "", limit); err == nil && evs != nil {
			resp.RecentEvents = evs
		}
		if ev, found, err := ds.LatestHubDREvent(ctx, db.DREventKindVerify, ""); err == nil && found {
			resp.LatestVerifyAt = ev.CreatedAt
			resp.LatestVerifyOutcome = ev.Outcome
		}
	}
	_, _ = withDRManagerStore(ctx, d, func(ms DRManagerStore) error {
		if mq, err := ms.GetManagerDRQuarantine(ctx); err == nil {
			resp.ManagerQuarantine = &mq
		} else if isMissingDRTable(err) {
			return err
		}
		if n, err := ms.CountUnresolvedDRUncertain(ctx, ""); err == nil {
			resp.UnresolvedUncertain = n
		} else if isMissingDRTable(err) {
			return err
		}
		return nil
	})
	writeJSON(w, resp)
}

// ServeDRUncertainList serves GET /api/v1/admin/dr/uncertain.
func ServeDRUncertainList(w http.ResponseWriter, r *http.Request, d DRHandlerDeps) {
	ctx := r.Context()
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	if !validDRUncertainFilter(state) {
		writeErrCode(w, http.StatusBadRequest, "invalid_state", fmt.Errorf("invalid dr uncertain state filter %q", state))
		return
	}
	promoteRef := strings.TrimSpace(r.URL.Query().Get("promote_ref"))
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = min(max(n, 1), 2000)
		}
	}
	resp := drUncertainListResponse{Items: []db.DRUncertainSideEffect{}}
	found, err := withDRManagerStore(ctx, d, func(ms DRManagerStore) error {
		items, err := ms.ListDRUncertainSideEffects(ctx, promoteRef, state, limit)
		if err != nil {
			return err
		}
		n, err := ms.CountUnresolvedDRUncertain(ctx, promoteRef)
		if err != nil {
			return err
		}
		if items != nil {
			resp.Items = items
		}
		resp.Unresolved = n
		return nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "invalid dr uncertain state") {
			writeErrCode(w, http.StatusBadRequest, "invalid_state", err)
			return
		}
		writeErrCode(w, http.StatusServiceUnavailable, "dr_store_unavailable", errors.New("manager DR store unavailable"))
		return
	}
	if !found && !d.ExternalManager {
		writeErrCode(w, http.StatusServiceUnavailable, "dr_store_unavailable", errors.New("manager DR store unavailable"))
		return
	}
	writeJSON(w, resp)
}

// ServeDRUncertainResolve serves POST /api/v1/admin/dr/uncertain/{seq}/resolve.
func ServeDRUncertainResolve(w http.ResponseWriter, r *http.Request, d DRHandlerDeps) {
	seq, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("seq")), 10, 64)
	if err != nil || seq <= 0 {
		writeErrCode(w, http.StatusBadRequest, "invalid_seq", errors.New("seq must be a positive integer"))
		return
	}
	var req drResolveRequest
	if err := decodeDRJSONBody(w, r, &req, 64<<10); err != nil {
		writeDRBodyError(w, err)
		return
	}
	resState := strings.TrimSpace(req.Resolution)
	if resState != db.DRUncertainStateConfirmedSent && resState != db.DRUncertainStateDiscarded && resState != db.DRUncertainStateReconciled {
		writeErrCode(w, http.StatusBadRequest, "invalid_state", errors.New("state must be confirmed_sent, discarded, or reconciled"))
		return
	}
	note := strings.TrimSpace(req.Note)
	if op := strings.TrimSpace(req.Operator); op != "" {
		if note != "" {
			note = "[" + op + "] " + note
		} else {
			note = "[" + op + "]"
		}
	}
	var resp drResolveResponse
	found, err := withDRManagerStore(r.Context(), d, func(ms DRManagerStore) error {
		updated, err := ms.ResolveDRUncertainSideEffect(r.Context(), seq, resState, note)
		if err != nil {
			return err
		}
		if !updated {
			return pgx.ErrNoRows
		}
		unresolved, err := ms.CountUnresolvedDRUncertain(r.Context(), "")
		if err != nil {
			return err
		}
		resp = drResolveResponse{Resolved: true, Seq: seq, Resolution: resState, Unresolved: unresolved}
		return nil
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErrCode(w, http.StatusNotFound, "not_found", errors.New("unresolved uncertain side effect not found"))
			return
		}
		writeErrCode(w, http.StatusServiceUnavailable, "dr_store_unavailable", errors.New("failed to resolve uncertain side effect"))
		return
	}
	if !found {
		writeErrCode(w, http.StatusServiceUnavailable, "dr_store_unavailable", errors.New("manager DR store unavailable"))
		return
	}
	writeJSON(w, resp)
}

// ServeDRUnquarantine serves POST /api/v1/admin/dr/unquarantine.
func ServeDRUnquarantine(w http.ResponseWriter, r *http.Request, d DRHandlerDeps) {
	var req drUnquarantineRequest
	if err := decodeDRJSONBody(w, r, &req, 64<<10); err != nil {
		writeDRBodyError(w, err)
		return
	}
	if !req.Confirm {
		writeErrCode(w, http.StatusBadRequest, "confirm_required", errors.New("confirm=true is required to lift DR quarantine"))
		return
	}
	ctx := r.Context()
	operator := strings.TrimSpace(req.Operator)
	if operator == "" {
		operator = "admin"
	}

	fenceGen := d.Runtime.FenceGen()
	memQ := d.Runtime.State()
	dbQ := db.DRQuarantine{}
	cur := memQ
	ds, hasHubStore := d.Store.(DRStore)
	if hasHubStore {
		var err error
		dbQ, err = ds.GetHubDRQuarantine(ctx)
		if err != nil {
			writeErrCode(w, http.StatusServiceUnavailable, "dr_store_unavailable", errors.New("failed to read hub DR quarantine"))
			return
		}
		cur = mergeDRQuarantine(dbQ, memQ)
	}

	var mgrQ db.DRQuarantine
	var unresolved int64
	mgrFound, mErr := withDRManagerStore(ctx, d, func(ms DRManagerStore) error {
		q, err := ms.GetManagerDRQuarantine(ctx)
		if err != nil {
			return err
		}
		n, err := ms.CountUnresolvedDRUncertain(ctx, "")
		if err != nil {
			return err
		}
		mgrQ = q
		unresolved = n
		return nil
	})
	if mErr != nil {
		writeErrCode(w, http.StatusServiceUnavailable, "dr_store_unavailable", errors.New("failed to read manager DR quarantine state"))
		return
	}
	if !mgrFound && !d.ExternalManager {
		writeErrCode(w, http.StatusServiceUnavailable, "dr_store_unavailable", errors.New("manager DR store unavailable"))
		return
	}

	selfFenced := (cur.Active && cur.Cause == db.DRQuarantineCauseSelfFenced) ||
		(mgrQ.Active && mgrQ.Cause == db.DRQuarantineCauseSelfFenced) ||
		d.Runtime.SelfFenced()
	if selfFenced && !req.ForceSelfFenced {
		writeErrCode(w, http.StatusConflict, assistantwire.CodeDRSelfFenced,
			errors.New("hub or manager is self-fenced; verify stale primary isolation and pass force_self_fenced=true"))
		return
	}
	if unresolved > 0 && !req.ForceUnresolved {
		writeErrCode(w, http.StatusConflict, "dr_unresolved_uncertain",
			fmt.Errorf("%d unresolved uncertain side effect(s) remain; resolve them or pass force_unresolved=true", unresolved))
		return
	}

	now := time.Now().UTC()
	detail, _ := json.Marshal(struct {
		ForceUnresolved bool  `json:"force_unresolved,omitempty"`
		ForceSelfFenced bool  `json:"force_self_fenced,omitempty"`
		Unresolved      int64 `json:"unresolved,omitempty"`
	}{req.ForceUnresolved, req.ForceSelfFenced, unresolved})

	if d.Runtime.FenceGen() != fenceGen {
		writeErrCode(w, http.StatusConflict, assistantwire.CodeDRSelfFenced,
			errors.New("hub entered STONITH self-fencing while lifting quarantine"))
		return
	}

	mgrCleared := false
	restoreManager := func() {
		if !mgrCleared {
			return
		}
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := withDRManagerStore(rctx, d, func(ms DRManagerStore) error {
			return ms.SetManagerDRQuarantine(rctx, mgrQ)
		}); err != nil && d.Logf != nil {
			d.Logf("dr: restore manager_dr_quarantine after aborted unquarantine: %v", err)
		}
	}

	if mgrFound && mgrQ.Active {
		mqCleared := db.DRQuarantine{
			Active:       false,
			Cause:        db.DRQuarantineCauseNone,
			PromoteRef:   mgrQ.PromoteRef,
			LocalTerm:    mgrQ.LocalTerm,
			ObservedTerm: mgrQ.ObservedTerm,
			ObservedFrom: mgrQ.ObservedFrom,
			Reason:       "unquarantined",
			Operator:     operator,
			ActivatedAt:  mgrQ.ActivatedAt,
			LiftedAt:     now,
			UpdatedAt:    now,
		}
		clearedFound, clearErr := withDRManagerStore(ctx, d, func(ms DRManagerStore) error {
			return ms.SetManagerDRQuarantine(ctx, mqCleared)
		})
		if clearErr != nil || !clearedFound {
			writeErrCode(w, http.StatusServiceUnavailable, "dr_store_unavailable", errors.New("failed to clear manager DR quarantine"))
			return
		}
		mgrCleared = true
	}

	lifted := db.DRQuarantine{
		Active:       false,
		Cause:        db.DRQuarantineCauseNone,
		PromoteRef:   cur.PromoteRef,
		LocalTerm:    cur.LocalTerm,
		ObservedTerm: cur.ObservedTerm,
		ObservedFrom: cur.ObservedFrom,
		Reason:       "unquarantined",
		Operator:     operator,
		ActivatedAt:  cur.ActivatedAt,
		LiftedAt:     now,
		UpdatedAt:    now,
	}
	hubCleared := false
	if hasHubStore && (dbQ.Active || cur.Active) {
		if err := ds.SetHubDRQuarantine(ctx, lifted); err != nil {
			restoreManager()
			writeErrCode(w, http.StatusServiceUnavailable, "dr_store_unavailable", errors.New("failed to clear hub DR quarantine"))
			return
		}
		hubCleared = true
	}

	if !d.Runtime.ClearIfGen(fenceGen, lifted) {
		if hasHubStore {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = ds.SetHubDRQuarantine(rctx, d.Runtime.State())
			cancel()
		}
		restoreManager()
		writeErrCode(w, http.StatusConflict, assistantwire.CodeDRSelfFenced,
			errors.New("hub entered STONITH self-fencing while lifting quarantine"))
		return
	}
	if mgrCleared {
		_, _ = withDRManagerStore(ctx, d, func(ms DRManagerStore) error {
			_, err := ms.RecordManagerDREvent(ctx, db.DREvent{
				Event:      db.DREventKindUnquarantine,
				Outcome:    db.DREventOutcomeOK,
				PromoteRef: mgrQ.PromoteRef,
				Operator:   operator,
				Detail:     detail,
			})
			return err
		})
	}
	if hubCleared {
		_, _ = ds.RecordHubDREvent(ctx, db.DREvent{
			Event:      db.DREventKindUnquarantine,
			Outcome:    db.DREventOutcomeOK,
			PromoteRef: cur.PromoteRef,
			Operator:   operator,
			Detail:     detail,
		})
	}
	if d.Logf != nil {
		d.Logf("dr: quarantine lifted by %s (promote_ref=%s force_unresolved=%t force_self_fenced=%t)",
			operator, cur.PromoteRef, req.ForceUnresolved, req.ForceSelfFenced)
	}
	if d.OnUnquarantine != nil {
		d.OnUnquarantine()
	}
	writeJSON(w, drUnquarantineResponse{OK: true, Quarantine: lifted})
}

func mergeDRQuarantine(dbQ, memQ db.DRQuarantine) db.DRQuarantine {
	if !memQ.Active {
		return dbQ
	}
	if !dbQ.Active {
		return memQ
	}
	if memQ.Cause == db.DRQuarantineCauseSelfFenced && dbQ.Cause != db.DRQuarantineCauseSelfFenced {
		return memQ
	}
	return dbQ
}

func validDRUncertainFilter(state string) bool {
	return state == "" || state == db.DRUncertainStateUncertain || state == db.DRUncertainStateConfirmedSent ||
		state == db.DRUncertainStateDiscarded || state == db.DRUncertainStateReconciled
}

func decodeDRJSONBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	if r.Body == nil {
		return errors.New("empty body")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON data")
		}
		return err
	}
	return nil
}

func writeDRBodyError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeErrCode(w, http.StatusRequestEntityTooLarge, "body_too_large", errors.New("request body too large"))
		return
	}
	writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid JSON body"))
}

func isMissingDRTable(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "require a manager database") || strings.Contains(msg, "requires a manager database")
}

func withDRDatabaseURL(rawURL, dbName string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", err
	}
	u.RawPath = ""
	q := u.Query()
	for k := range q {
		if strings.EqualFold(k, "dbname") || strings.EqualFold(k, "database") {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	u.Path = "/" + dbName
	out := u.String()
	cfg, err := pgx.ParseConfig(out)
	if err != nil {
		return "", err
	}
	if cfg.Database != dbName {
		return "", fmt.Errorf("resolved database %q does not match requested %q", cfg.Database, dbName)
	}
	return out, nil
}

func withDRManagerStore(ctx context.Context, d DRHandlerDeps, fn func(DRManagerStore) error) (bool, error) {
	if d.ManagerStore != nil {
		if ms, ok := d.ManagerStore.(DRManagerStore); ok {
			return true, fn(ms)
		}
	}
	if ms, ok := d.Store.(DRManagerStore); ok {
		err := fn(ms)
		if !isMissingDRTable(err) {
			return true, err
		}
	}
	var ownDB managerconf.OwnDatabase
	if d.Dir != "" {
		ownDB = managerconf.ReadOwnDatabase(d.Dir)
	}
	mgrURL := strings.TrimSpace(ownDB.URL)
	if mgrURL == "" && strings.TrimSpace(ownDB.Name) != "" {
		if strings.TrimSpace(d.HubDatabaseURL) == "" {
			return false, errors.New("manager database_name configured without hub database URL")
		}
		var err error
		mgrURL, err = withDRDatabaseURL(d.HubDatabaseURL, strings.TrimSpace(ownDB.Name))
		if err != nil {
			return false, err
		}
	}
	if mgrURL == "" && !ownDB.Moved.IsZero() {
		return false, errors.New("manager database moved without a configured address")
	}
	if mgrURL != "" {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		conn, err := pgx.Connect(cctx, mgrURL)
		if err != nil {
			return false, err
		}
		defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
		return true, fn(&pgConnDRManagerStore{conn: conn})
	}
	if strings.TrimSpace(d.HubDatabaseURL) != "" {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		conn, err := pgx.Connect(cctx, d.HubDatabaseURL)
		if err != nil {
			return false, err
		}
		defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
		var hasMgr bool
		if err := conn.QueryRow(cctx, `SELECT to_regclass('public.manager_dr_quarantine') IS NOT NULL AND to_regclass('public.dr_uncertain_side_effects') IS NOT NULL`).Scan(&hasMgr); err != nil {
			return false, err
		}
		if hasMgr {
			return true, fn(&pgConnDRManagerStore{conn: conn})
		}
	}
	return false, nil
}

type pgConnDRManagerStore struct{ conn *pgx.Conn }

func (s *pgConnDRManagerStore) GetManagerDRQuarantine(ctx context.Context) (db.DRQuarantine, error) {
	qTable, err := db.DRQuarantineTable("manager")
	if err != nil {
		return db.DRQuarantine{}, err
	}
	var q db.DRQuarantine
	var act, lift sql.NullTime
	err = s.conn.QueryRow(ctx, `SELECT active, cause, promote_ref, local_term, observed_term,
		observed_from, reason, operator, activated_at, lifted_at, updated_at FROM `+qTable+` WHERE singleton = 1`).
		Scan(&q.Active, &q.Cause, &q.PromoteRef, &q.LocalTerm, &q.ObservedTerm, &q.ObservedFrom,
			&q.Reason, &q.Operator, &act, &lift, &q.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.DRQuarantine{}, nil
	}
	if err != nil {
		return db.DRQuarantine{}, err
	}
	if act.Valid {
		q.ActivatedAt = act.Time.UTC()
	}
	if lift.Valid {
		q.LiftedAt = lift.Time.UTC()
	}
	q.UpdatedAt = q.UpdatedAt.UTC()
	return q, nil
}

func (s *pgConnDRManagerStore) SetManagerDRQuarantine(ctx context.Context, q db.DRQuarantine) error {
	qTable, err := db.DRQuarantineTable("manager")
	if err != nil {
		return err
	}
	_, err = s.conn.Exec(ctx, `INSERT INTO `+qTable+` (
			singleton, active, cause, promote_ref, local_term, observed_term, observed_from,
			reason, operator, activated_at, lifted_at, updated_at
		) VALUES (1, $1, $2, $3, $4, $5, $6, $7, $8,
			CASE WHEN $1 THEN now() ELSE NULL END, CASE WHEN $1 THEN NULL ELSE now() END, now())
		ON CONFLICT (singleton) DO UPDATE SET
			active = EXCLUDED.active, cause = EXCLUDED.cause, promote_ref = EXCLUDED.promote_ref,
			local_term = EXCLUDED.local_term, observed_term = EXCLUDED.observed_term, observed_from = EXCLUDED.observed_from,
			reason = EXCLUDED.reason, operator = EXCLUDED.operator,
			activated_at = CASE WHEN EXCLUDED.active THEN now() ELSE `+qTable+`.activated_at END,
			lifted_at = CASE WHEN EXCLUDED.active THEN NULL ELSE now() END, updated_at = now()`,
		q.Active, q.Cause, q.PromoteRef, q.LocalTerm, q.ObservedTerm, q.ObservedFrom, q.Reason, q.Operator)
	return err
}

func (s *pgConnDRManagerStore) RecordManagerDREvent(ctx context.Context, ev db.DREvent) (int64, error) {
	eTable, err := db.DREventsTable("manager")
	if err != nil {
		return 0, err
	}
	detail := strings.TrimSpace(string(ev.Detail))
	if detail == "" {
		detail = "{}"
	}
	var seq int64
	err = s.conn.QueryRow(ctx, `INSERT INTO `+eTable+` (kind, outcome, promote_ref, operator, detail)
		VALUES ($1, $2, $3, $4, $5::jsonb) RETURNING seq`,
		ev.Event, ev.Outcome, ev.PromoteRef, ev.Operator, detail).Scan(&seq)
	return seq, err
}

func (s *pgConnDRManagerStore) ListDRUncertainSideEffects(ctx context.Context, promoteRef, state string, limit int) ([]db.DRUncertainSideEffect, error) {
	if state != "" && state != db.DRUncertainStateUncertain && state != db.DRUncertainStateConfirmedSent &&
		state != db.DRUncertainStateDiscarded && state != db.DRUncertainStateReconciled {
		return nil, fmt.Errorf("invalid dr uncertain state filter %q", state)
	}
	limit = min(max(limit, 1), 2000)
	rows, err := s.conn.Query(ctx, `SELECT seq, promote_ref, source_table, row_key, item_kind, prior_state,
		state, summary, payload, note, created_at, resolved_at FROM dr_uncertain_side_effects
		WHERE ($1 = '' OR promote_ref = $1) AND ($2 = '' OR state = $2) ORDER BY seq ASC LIMIT $3`,
		promoteRef, state, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (db.DRUncertainSideEffect, error) {
		var it db.DRUncertainSideEffect
		var resolved sql.NullTime
		err := r.Scan(&it.Seq, &it.PromoteRef, &it.SourceTable, &it.RowKey, &it.Category, &it.Prior,
			&it.Resolution, &it.Summary, &it.Payload, &it.Note, &it.CreatedAt, &resolved)
		if err != nil {
			return db.DRUncertainSideEffect{}, err
		}
		it.CreatedAt = it.CreatedAt.UTC()
		if resolved.Valid {
			it.ResolvedAt = resolved.Time.UTC()
		}
		return it, nil
	})
}

func (s *pgConnDRManagerStore) ResolveDRUncertainSideEffect(ctx context.Context, seq int64, resolution, note string) (bool, error) {
	tag, err := s.conn.Exec(ctx, `UPDATE dr_uncertain_side_effects SET state = $2, note = $3, resolved_at = now()
		WHERE seq = $1 AND state = 'uncertain'`, seq, resolution, note)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *pgConnDRManagerStore) CountUnresolvedDRUncertain(ctx context.Context, promoteRef string) (int64, error) {
	var n int64
	err := s.conn.QueryRow(ctx, `SELECT count(*) FROM dr_uncertain_side_effects
		WHERE state = 'uncertain' AND ($1 = '' OR promote_ref = $1)`, promoteRef).Scan(&n)
	return n, err
}
