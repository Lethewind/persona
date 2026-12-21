package taskapp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

const (
	routeStopLossList   = "GET /api/v1/assistant/stoploss"
	routeStopLossCreate = "POST /api/v1/assistant/stoploss"
	routeStopLossDelete = "DELETE /api/v1/assistant/stoploss/{id}"

	maxStopLossBodyBytes  = 16 << 10
	maxStopLossTTLSeconds = 365 * 24 * 3600 // 1 year upper bound prevents int64*time.Second overflow
)

func decodeStopLossBody(w http.ResponseWriter, body io.ReadCloser, dst any) error {
	if body == nil {
		return io.EOF
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, body, maxStopLossBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra struct{}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("stoploss: unexpected trailing JSON data")
	}
	return nil
}

// RegisterStopLoss binds the three full-owner Manager stop-loss HTTP endpoints:
//   - GET /api/v1/assistant/stoploss
//   - POST /api/v1/assistant/stoploss
//   - DELETE /api/v1/assistant/stoploss/{id}
func RegisterStopLoss(
	handle func(string, http.HandlerFunc),
	full func(*http.Request) bool,
	ctrlFn func() *stoploss.Controller,
	observeErr func(error),
	onChange func(context.Context, proto.StopLossDirective, proto.StopLossSnapshot) (interrupted, cancelled int),
) {
	if handle == nil {
		return
	}
	checkFull := func(w http.ResponseWriter, r *http.Request) bool {
		if full != nil && !full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return false
		}
		return true
	}
	controller := func(w http.ResponseWriter) *stoploss.Controller {
		if ctrlFn == nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return nil
		}
		c := ctrlFn()
		if c == nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return nil
		}
		return c
	}

	handle(routeStopLossList, func(w http.ResponseWriter, r *http.Request) {
		if !checkFull(w, r) {
			return
		}
		ctrl := controller(w)
		if ctrl == nil {
			return
		}
		q := r.URL.Query()
		rawAll := strings.TrimSpace(cmp.Or(q.Get("all"), q.Get("include_all")))
		includeAll := rawAll == "1" || strings.EqualFold(rawAll, "true")
		limit := 100
		if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
			n, err := strconv.Atoi(rawLim)
			if err != nil || n <= 0 {
				apierr.Write(w, http.StatusBadRequest, errors.New("stoploss: limit must be a positive integer"))
				return
			}
			limit = min(n, 500)
		}
		items, rev, err := ctrl.List(r.Context(), includeAll, limit)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if items == nil {
			items = []proto.StopLossDirective{}
		}
		apierr.WriteJSON(w, wire.StopLossListResponse{Revision: rev, Items: items})
	})

	handle(routeStopLossCreate, func(w http.ResponseWriter, r *http.Request) {
		if !checkFull(w, r) {
			return
		}
		ctrl := controller(w)
		if ctrl == nil {
			return
		}
		var req wire.StopLossCreateRequest
		if err := decodeStopLossBody(w, r.Body, &req); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if req.TTLSeconds < 0 || req.TTLSeconds > maxStopLossTTLSeconds {
			apierr.Write(w, http.StatusBadRequest, errors.New("stoploss: ttl_seconds must be between 0 and 31536000"))
			return
		}
		if req.TTLSeconds > 0 && !req.ExpiresAt.IsZero() {
			apierr.Write(w, http.StatusBadRequest, errors.New("stoploss: specify either ttl_seconds or expires_at, not both"))
			return
		}
		if !req.ExpiresAt.IsZero() && !req.ExpiresAt.After(time.Now().UTC()) {
			apierr.Write(w, http.StatusBadRequest, errors.New("stoploss: expires_at must be in the future"))
			return
		}
		ttl := time.Duration(req.TTLSeconds) * time.Second
		created, snap, err := ctrl.Activate(r.Context(), proto.StopLossDirective{
			ID:        req.ID,
			Scope:     req.Scope,
			Target:    req.Target,
			Action:    req.Action,
			Reason:    req.Reason,
			CreatedBy: "owner",
			ExpiresAt: req.ExpiresAt,
		}, ttl)
		if err != nil {
			if errors.Is(err, stoploss.ErrInvalidDirective) {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			if observeErr != nil {
				observeErr(err)
			}
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		interrupted, cancelled := 0, 0
		if onChange != nil {
			interrupted, cancelled = onChange(r.Context(), created, snap)
		}
		apierr.WriteJSON(w, wire.StopLossMutateResponse{
			Revision:    snap.Revision,
			Directive:   created,
			Interrupted: interrupted,
			Cancelled:   cancelled,
		})
	})

	handle(routeStopLossDelete, func(w http.ResponseWriter, r *http.Request) {
		if !checkFull(w, r) {
			return
		}
		ctrl := controller(w)
		if ctrl == nil {
			return
		}
		id := proto.StopLossDirectiveID(strings.TrimSpace(r.PathValue("id")))
		if id == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("stoploss: id is required"))
			return
		}
		prevRev := ctrl.Snapshot().Revision
		cleared, snap, found, err := ctrl.Clear(r.Context(), id, "owner")
		if err != nil {
			if errors.Is(err, stoploss.ErrInvalidDirective) {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			if observeErr != nil {
				observeErr(err)
			}
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if !found {
			apierr.Write(w, http.StatusNotFound, errors.New("stop-loss directive not found"))
			return
		}
		interrupted, cancelled := 0, 0
		if onChange != nil && cleared.State == proto.StopLossStateCleared && cleared.Revision > prevRev {
			interrupted, cancelled = onChange(r.Context(), cleared, snap)
		}
		apierr.WriteJSON(w, wire.StopLossMutateResponse{
			Revision:    snap.Revision,
			Directive:   cleared,
			Interrupted: interrupted,
			Cancelled:   cancelled,
		})
	})
}

// EnsureStopLossController lazily initializes and hydrates the per-Service stop-loss controller
// without mutating any package-global breaker probe.
func EnsureStopLossController(slot *atomic.Pointer[stoploss.Controller], rawStore any) *stoploss.Controller {
	if slot == nil {
		return nil
	}
	if c := slot.Load(); c != nil {
		if c.HasStore() && !c.IsHydrated() {
			hctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = c.TryHydrate(hctx, 2*time.Second)
			cancel()
		}
		return c
	}
	st, _ := rawStore.(stoploss.Store)
	c := stoploss.NewController(st)
	if st != nil {
		hctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = c.Hydrate(hctx)
		cancel()
	}
	if slot.CompareAndSwap(nil, c) {
		return c
	}
	return slot.Load()
}

// ResolveStopLossRootTodo walks Todo.PartOf links (cycle-safe, max depth 32) so child todos inherit
// their root workflow and direction for stop-loss enforcement.
func ResolveStopLossRootTodo(todoID string, lookup func(string) (partOf, directionID string, ok bool)) (rootTodoID, directionID string) {
	cur := strings.TrimSpace(todoID)
	if cur == "" || lookup == nil {
		return cur, ""
	}
	seen := map[string]bool{}
	for range 32 {
		if seen[cur] {
			break
		}
		seen[cur] = true
		partOf, dir, ok := lookup(cur)
		if !ok {
			break
		}
		if directionID == "" && dir != "" {
			directionID = dir
		}
		partOf = strings.TrimSpace(partOf)
		if partOf == "" {
			break
		}
		cur = partOf
	}
	return cur, directionID
}

// StopLossTarget builds a normalized stoploss.Target from task/session attributes.
// When rootTodoID differs from todoID (child todo linked via PartOf), both workflow IDs are attached
// so directives targeting either the root workflow or the child todo match.
func StopLossTarget(todoID, rootTodoID, directionID, machine, launcher, model, session string) stoploss.Target {
	wf := ""
	if todoID != "" {
		wf = "todo:" + todoID
	}
	rootWF := ""
	if rootTodoID != "" && rootTodoID != todoID {
		rootWF = "todo:" + rootTodoID
	}
	return stoploss.NewTarget().
		WithWorkflow(wf).
		WithRootWorkflow(rootWF).
		WithDirection(directionID).
		WithLauncher(launcher).
		WithModel(model).
		WithMachine(machine).
		WithSession(session)
}

// StopLossErrorArgs formats structured error args describing a stop-loss decision for PlanTask records.
func StopLossErrorArgs(dec stoploss.Decision) map[string]string {
	d := dec.Directive()
	return map[string]string{
		"action":       dec.Action().String(),
		"scope":        string(d.Scope),
		"target":       d.Target,
		"directive_id": string(d.ID),
	}
}

// StopLossErrorCodeArgs extracts proto.CodeStopLossBlocked and structured args when err is a stop-loss refusal.
func StopLossErrorCodeArgs(err error) (string, map[string]string, bool) {
	be, ok := stoploss.AsBlocked(err)
	if !ok {
		return "", nil, false
	}
	return proto.CodeStopLossBlocked, StopLossErrorArgs(be.Decision()), true
}

// StopLossDrained reports whether err is a non-destructive stop-loss drain refusal (distinct from cancel).
func StopLossDrained(err error) bool {
	be, ok := stoploss.AsBlocked(err)
	return ok && be.Decision().DrainsNewOnly()
}

// OwnerDecidesCard reports whether ix is ANY pending interaction that only the owner may approve
// (permissions, plans, forms/questions/elicitations/secrets where ownercard.Approval != "")
// and must never be auto-denied or disrupted by stop-loss drain/cancel.
func OwnerDecidesCard(ix proto.Interaction) bool {
	return stoploss.PreservesOwnerCard(ownercard.Approval(ix))
}

// ApplyStopLossEffects propagates a directive snapshot to connected nodes and enforces cancel/clear
// side effects while guaranteeing that drain lets in-flight work finish, neither drain nor cancel
// ever auto-denies or disrupts pending ownerDecides cards, and node-interrupted sessions are not
// double-interrupted or double-counted by the Manager sweep.
func ApplyStopLossEffects(
	ctx context.Context,
	ctrl *stoploss.Controller,
	d proto.StopLossDirective,
	snap proto.StopLossSnapshot,
	devs any,
	cancelQueued func(context.Context, *stoploss.Controller) int,
	pendingInteractions func() []proto.Interaction,
	canonicalMachine func(string) string,
	activeSessions func(context.Context) []proto.Session,
	sessionTarget func(context.Context, proto.Session) stoploss.Target,
	interruptSession func(context.Context, string, string) error,
) (interrupted, cancelled int) {
	canon := func(m string) string {
		if canonicalMachine != nil {
			return canonicalMachine(m)
		}
		return m
	}
	nodeInterrupted := 0
	seen := map[[2]string]bool{}
	if bcd, ok := devs.(interface {
		BroadcastStopLossDetailed(context.Context, proto.StopLossSnapshot) (int, int, [][2]string)
	}); ok {
		var ids [][2]string
		nodeInterrupted, _, ids = bcd.BroadcastStopLossDetailed(ctx, snap)
		for _, pair := range ids {
			seen[[2]string{canon(pair[0]), pair[1]}] = true
		}
	} else if bc, ok := devs.(interface {
		BroadcastStopLoss(context.Context, proto.StopLossSnapshot) (int, int)
	}); ok {
		nodeInterrupted, _ = bc.BroadcastStopLoss(ctx, snap)
	}
	if d.State == proto.StopLossStateCleared {
		if w, ok := devs.(interface{ WakeHeldForStopLoss() }); ok {
			w.WakeHeldForStopLoss()
		}
		return 0, 0
	}
	if d.Action != proto.StopLossActionCancel || ctrl == nil {
		// Drain blocks new starts/dispatches/spawns while letting in-flight work and pending ownerDecides cards finish.
		return 0, 0
	}
	if cancelQueued != nil {
		cancelled += cancelQueued(ctx, ctrl)
	}
	if ch, ok := devs.(interface{ CancelHeldForStopLoss(context.Context) int }); ok {
		cancelled += ch.CancelHeldForStopLoss(ctx)
	}
	ownerCards := map[[2]string]bool{}
	if pendingInteractions != nil {
		for _, ix := range pendingInteractions() {
			if OwnerDecidesCard(ix) {
				ownerCards[[2]string{canon(ix.MachineID), ix.SessionID}] = true
			}
		}
	}
	if activeSessions != nil && sessionTarget != nil && interruptSession != nil {
		for _, sess := range activeSessions(ctx) {
			if sess.MachineID == "" || sess.SessionID == "" {
				continue
			}
			key := [2]string{canon(sess.MachineID), sess.SessionID}
			if seen[key] {
				continue
			}
			seen[key] = true
			if sess.Status != proto.StatusWorking && sess.State != proto.StateWorking {
				continue
			}
			if ownerCards[key] {
				continue
			}
			target := sessionTarget(ctx, sess)
			if _, ok := ctrl.ShouldCancelActive(target); !ok {
				continue
			}
			if err := interruptSession(ctx, sess.MachineID, sess.SessionID); err == nil {
				interrupted++
			}
		}
	}
	return interrupted + nodeInterrupted, cancelled
}

// SweepExpiredStopLoss transitions expired directives in ctrl, broadcasts the updated snapshot over
// ControlLane, and wakes drain-deferred held messages/starts whenever at least one directive expired.
func SweepExpiredStopLoss(ctx context.Context, ctrl *stoploss.Controller, devs any, observeErr func(error)) int64 {
	if ctrl == nil {
		return 0
	}
	n, snap, err := ctrl.Expire(ctx)
	if err != nil {
		if observeErr != nil {
			observeErr(err)
		}
		return 0
	}
	if n <= 0 {
		return 0
	}
	if bc, ok := devs.(interface {
		BroadcastStopLoss(context.Context, proto.StopLossSnapshot) (int, int)
	}); ok {
		_, _ = bc.BroadcastStopLoss(ctx, snap)
	}
	if w, ok := devs.(interface{ WakeHeldForStopLoss() }); ok {
		w.WakeHeldForStopLoss()
	}
	return n
}
