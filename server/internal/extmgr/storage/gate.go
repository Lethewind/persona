package storage

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// DefaultMaxReadsPerPlugin caps concurrent read-only storage operations per
	// installation before borrowing Postgres connections.
	DefaultMaxReadsPerPlugin = 4
	// DefaultMaxQueuedPerPlugin caps queued callers waiting for a plugin's lane
	// before fast-failing with ErrBusy without touching Postgres.
	DefaultMaxQueuedPerPlugin = 16
	// DefaultGateWaitTimeout bounds how long a queued caller waits in memory for
	// its plugin lane before returning ErrBusy.
	DefaultGateWaitTimeout = 2 * time.Second
)

type gateWaiter struct {
	write bool
	ready chan struct{}
}

type pluginLane struct {
	activeReads int
	activeWrite bool
	waiters     []*gateWaiter
}

// PerPluginGate serializes write operations per installation (single-flight) and
// bounds concurrent read operations per installation in memory, fast-failing
// excessive bursts with ErrBusy before borrowing Postgres connections.
// Its zero value is ready for use with the package defaults.
type PerPluginGate struct {
	mu          sync.Mutex
	lanes       map[string]*pluginLane
	maxReads    int
	maxQueued   int
	waitTimeout time.Duration
}

// NewPerPluginGate constructs a PerPluginGate with explicit bounds; non-positive
// arguments fall back to the package defaults.
func NewPerPluginGate(maxReads, maxQueued int, waitTimeout time.Duration) *PerPluginGate {
	return &PerPluginGate{
		maxReads:    maxReads,
		maxQueued:   maxQueued,
		waitTimeout: waitTimeout,
	}
}

func (g *PerPluginGate) limits() (int, int, time.Duration) {
	maxReads := g.maxReads
	if maxReads <= 0 {
		maxReads = DefaultMaxReadsPerPlugin
	}
	maxQueued := g.maxQueued
	if maxQueued <= 0 {
		maxQueued = DefaultMaxQueuedPerPlugin
	}
	waitTimeout := g.waitTimeout
	if waitTimeout <= 0 {
		waitTimeout = DefaultGateWaitTimeout
	}
	return maxReads, maxQueued, waitTimeout
}

// Acquire reserves a single-flight write slot or bounded read slot for plugin.
// Callers must invoke the returned release function exactly once (idempotent).
func (g *PerPluginGate) Acquire(ctx context.Context, plugin string, write bool) (func(), error) {
	if g == nil {
		return func() {}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	maxReads, maxQueued, waitTimeout := g.limits()

	g.mu.Lock()
	if g.lanes == nil {
		g.lanes = map[string]*pluginLane{}
	}
	lane := g.lanes[plugin]
	if lane == nil {
		lane = &pluginLane{}
		g.lanes[plugin] = lane
	}
	canRun := len(lane.waiters) == 0 && !lane.activeWrite && ((write && lane.activeReads == 0) || (!write && lane.activeReads < maxReads))
	if canRun {
		if write {
			lane.activeWrite = true
		} else {
			lane.activeReads++
		}
		g.mu.Unlock()
		return g.makeRelease(plugin, lane, write), nil
	}
	if len(lane.waiters) >= maxQueued {
		g.mu.Unlock()
		return nil, ErrBusy
	}
	w := &gateWaiter{write: write, ready: make(chan struct{})}
	lane.waiters = append(lane.waiters, w)
	g.mu.Unlock()

	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()

	select {
	case <-w.ready:
		return g.makeRelease(plugin, lane, write), nil
	case <-ctx.Done():
		g.cancelWaiter(plugin, lane, w)
		return nil, ctx.Err()
	case <-timer.C:
		g.cancelWaiter(plugin, lane, w)
		return nil, ErrBusy
	}
}

func (g *PerPluginGate) makeRelease(plugin string, lane *pluginLane, write bool) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.releaseLocked(plugin, lane, write)
			g.mu.Unlock()
		})
	}
}

func (g *PerPluginGate) cancelWaiter(plugin string, lane *pluginLane, w *gateWaiter) {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-w.ready:
		// Slot was already granted concurrently; hand it straight back.
		g.releaseLocked(plugin, lane, w.write)
		return
	default:
	}
	for i, queued := range lane.waiters {
		if queued == w {
			lane.waiters = append(lane.waiters[:i], lane.waiters[i+1:]...)
			break
		}
	}
	g.wakeLocked(plugin, lane)
}

func (g *PerPluginGate) releaseLocked(plugin string, lane *pluginLane, write bool) {
	if write {
		lane.activeWrite = false
	} else {
		lane.activeReads--
	}
	g.wakeLocked(plugin, lane)
}

func (g *PerPluginGate) wakeLocked(plugin string, lane *pluginLane) {
	maxReads, _, _ := g.limits()
	for len(lane.waiters) > 0 {
		head := lane.waiters[0]
		if head.write {
			if lane.activeWrite || lane.activeReads > 0 {
				break
			}
			lane.waiters = lane.waiters[1:]
			lane.activeWrite = true
			close(head.ready)
			break
		}
		if lane.activeWrite || lane.activeReads >= maxReads {
			break
		}
		lane.waiters = lane.waiters[1:]
		lane.activeReads++
		close(head.ready)
	}
	if !lane.activeWrite && lane.activeReads == 0 && len(lane.waiters) == 0 {
		delete(g.lanes, plugin)
	}
}

// IsRequestMethod reports whether method only validates scope and mints a
// replayable request ID without touching stored state.
func IsRequestMethod(method string) bool {
	return method == "storage.request"
}

// IsReadMethod reports whether method reads stored state without mutating it.
func IsReadMethod(method string) bool {
	switch method {
	case "storage.get", "storage.list", "storage.queue.list", "storage.blob.read":
		return true
	default:
		return false
	}
}

// IsSecretWriteMethod reports whether a managed secrets method mutates rows.
func IsSecretWriteMethod(method string) bool {
	return method == "secrets.put" || method == "secrets.delete"
}

// Load decodes and validates a persisted business storage document.
func Load(data json.RawMessage) (State, error) {
	var state State
	if len(data) > DocumentMost || json.Unmarshal(data, &state) != nil {
		return state, ErrCorrupt
	}
	return state, state.Validate()
}

// BindRun is the update that makes run the space's active one. It fences the previous
// run's queue leases as unknown and changes nothing when run is active already.
func BindRun(run string) func(json.RawMessage, string) (json.RawMessage, any, bool, error) {
	return func(raw json.RawMessage, previousRun string) (json.RawMessage, any, bool, error) {
		state, err := Load(raw)
		if err != nil {
			return nil, nil, false, err
		}
		state.ReplaceRun(run)
		next, err := json.Marshal(state)
		return next, nil, previousRun != run, err
	}
}

// CallUpdate runs one guest call on the stored document. A call that
// changes nothing (get, list, request, a receipt replay) hands the stored bytes
// back as they are: the backend writes nothing for it, and encoding a document
// of up to storage.DocumentMost would run inside the open transaction, with its
// locks held.
func CallUpdate(scope Scope, method string, params json.RawMessage) func(json.RawMessage, string) (json.RawMessage, any, bool, error) {
	return func(raw json.RawMessage, previousRun string) (json.RawMessage, any, bool, error) {
		state, err := Load(raw)
		if err != nil {
			return nil, nil, false, err
		}
		if previousRun != scope.Run {
			return nil, nil, false, ErrStale
		}
		// Load has just validated state.
		value, changed, err := execute(&state, true, scope, method, params, time.Now())
		if err != nil {
			return nil, nil, false, err
		}
		encoded, err := json.Marshal(value)
		if err != nil || wire.ValidateResult(method, encoded) != nil {
			return nil, nil, false, ErrCorrupt
		}
		if !changed {
			return raw, value, false, nil
		}
		next, err := json.Marshal(state)
		return next, value, true, err
	}
}

// RunCall validates parameters, gates per-plugin concurrency, and dispatches
// storage.request, read-only methods, and mutations through the supplied store
// hooks under a bounded 5s RPC timeout.
func RunCall(
	ctx context.Context,
	gate *PerPluginGate,
	scope Scope,
	method string,
	params json.RawMessage,
	checkScope func(context.Context, Scope) error,
	runRead func(context.Context, Scope, func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error),
	runWrite func(context.Context, Scope, json.RawMessage, func(json.RawMessage, string) (json.RawMessage, any, bool, error)) (any, error),
) (any, error) {
	if wire.ValidateParams(method, params) != nil {
		return nil, ErrInvalid
	}
	write := !IsReadMethod(method) && !IsRequestMethod(method)
	release, err := gate.Acquire(ctx, scope.Plugin, write)
	if err != nil {
		return nil, err
	}
	defer release()

	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if IsRequestMethod(method) && checkScope != nil {
		var in struct{}
		if err := decode(params, &in); err != nil {
			return nil, err
		}
		if err := checkScope(call, scope); err != nil {
			return nil, err
		}
		result := map[string]string{"request_id": NewRequestID(time.Now())}
		encoded, err := json.Marshal(result)
		if err != nil || wire.ValidateResult(method, encoded) != nil {
			return nil, ErrCorrupt
		}
		return result, nil
	}
	update := CallUpdate(scope, method, params)
	if IsReadMethod(method) && runRead != nil {
		return runRead(call, scope, update)
	}
	initial, _ := json.Marshal(NewState())
	return runWrite(call, scope, initial, update)
}
