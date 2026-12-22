package stoploss

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// SyncFunc handles an authoritative ControlLane stop-loss sync on a live Node.
type SyncFunc func(context.Context, proto.StopLossSyncParams) (proto.StopLossSyncResult, error)

type syncCtxKey struct{}

// WithSync attaches fn to ctx so nodecmd's node.Bind handler reaches the active Node instance.
func WithSync(ctx context.Context, fn SyncFunc) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, syncCtxKey{}, fn)
}

// DispatchSync invokes the active Node's stop-loss sync handler attached to ctx, if any.
func DispatchSync(ctx context.Context, p proto.StopLossSyncParams) (proto.StopLossSyncResult, bool, error) {
	fn, ok := ctx.Value(syncCtxKey{}).(SyncFunc)
	if !ok || fn == nil {
		return proto.StopLossSyncResult{}, false, nil
	}
	res, err := fn(ctx, p)
	return res, true, err
}

// DecodeEvent decodes a ControlLane EventStopLossSync payload.
func DecodeEvent(event string, params json.RawMessage) (proto.StopLossSnapshot, bool) {
	if event != proto.EventStopLossSync {
		return proto.StopLossSnapshot{}, false
	}
	var p proto.StopLossSyncParams
	if json.Unmarshal(params, &p) != nil {
		return proto.StopLossSnapshot{}, false
	}
	return p.Snapshot, true
}

// NodeState encapsulates one Node connection's stop-loss reconnect barrier and local evaluator.
// All fields are unexported to stay domain-rule clean.
type NodeState struct {
	fence        atomic.Pointer[Fence]
	stateMu      sync.Mutex
	infoSeen     bool
	managerSync  bool
	sweepMu      sync.Mutex
	sweepRunning bool
	sweepPending bool
	sweepCtx     context.Context
	sweepFn      func()
}

// Reset arms a fresh reconnect stop-loss sync barrier for a new connection.
func (s *NodeState) Reset() {
	if s == nil {
		return
	}
	s.stateMu.Lock()
	s.infoSeen = false
	s.managerSync = false
	s.fence.Store(NewFence())
	s.stateMu.Unlock()
	s.sweepMu.Lock()
	s.sweepPending = false
	s.sweepCtx = nil
	s.sweepFn = nil
	s.sweepMu.Unlock()
}

// Fence returns the current connection's Fence (nil if Reset has never been called).
func (s *NodeState) Fence() *Fence {
	if s == nil {
		return nil
	}
	return s.fence.Load()
}

func (s *NodeState) ensureFenceLocked() *Fence {
	if f := s.fence.Load(); f != nil {
		return f
	}
	fresh := NewFence()
	s.fence.Store(fresh)
	return fresh
}

// EnsureFence returns the existing Fence or lazily installs an armed one.
func (s *NodeState) EnsureFence() *Fence {
	if s == nil {
		return nil
	}
	if f := s.fence.Load(); f != nil {
		return f
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.ensureFenceLocked()
}

// ControlReady returns the reconnect barrier channel (nil when unfenced in bare unit tests).
func (s *NodeState) ControlReady() <-chan struct{} {
	if f := s.Fence(); f != nil {
		return f.Ready()
	}
	return nil
}

// ObserveManagerSync records whether the connecting Manager advertises stoploss_sync_v1.
// An N-1 Manager without stoploss_sync_v1 releases the barrier immediately via MarkLegacyReady().
func (s *NodeState) ObserveManagerSync(supportsSync bool) {
	if s == nil {
		return
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.infoSeen {
		return
	}
	s.infoSeen = true
	s.managerSync = supportsSync
	f := s.ensureFenceLocked()
	if !supportsSync {
		f.MarkLegacyReady()
	}
}

// ApplyStateLoad installs the stop-loss snapshot carried by state.load BEFORE stateReady closes.
// If an N-1 peer returned no stop_loss field and node.info has ALREADY confirmed the peer lacks
// stoploss_sync_v1, the barrier releases as legacy. If node.info has not arrived yet, the barrier
// stays armed so ObserveManagerSync decides deterministically without racing state.load.
func (s *NodeState) ApplyStateLoad(snap *proto.StopLossSnapshot) (bool, int64) {
	if s == nil {
		return false, 0
	}
	if snap != nil {
		return s.EnsureFence().ApplySnapshot(*snap)
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.infoSeen && !s.managerSync {
		if f := s.fence.Load(); f != nil {
			f.MarkLegacyReady()
		}
	}
	return false, 0
}

// ApplySync installs a ControlLane snapshot update monotonically.
func (s *NodeState) ApplySync(snap proto.StopLossSnapshot) (bool, int64) {
	if s == nil {
		return false, 0
	}
	return s.EnsureFence().ApplySnapshot(snap)
}

// ScheduleInterrupt runs fn asynchronously in a single coalesced background goroutine so synchronous
// RPC read-loop handlers (OnEventContext) and fetchState never deadlock waiting on interrupt I/O.
func (s *NodeState) ScheduleInterrupt(ctx context.Context, fn func()) {
	if s == nil || fn == nil {
		return
	}
	if ctx != nil && ctx.Err() != nil {
		return
	}
	s.sweepMu.Lock()
	s.sweepPending = true
	s.sweepCtx = ctx
	s.sweepFn = fn
	if s.sweepRunning {
		s.sweepMu.Unlock()
		return
	}
	s.sweepRunning = true
	s.sweepMu.Unlock()
	go func() {
		for {
			s.sweepMu.Lock()
			if !s.sweepPending || s.sweepFn == nil || (s.sweepCtx != nil && s.sweepCtx.Err() != nil) {
				s.sweepPending = false
				s.sweepRunning = false
				s.sweepCtx = nil
				s.sweepFn = nil
				s.sweepMu.Unlock()
				return
			}
			curFn := s.sweepFn
			s.sweepPending = false
			s.sweepMu.Unlock()
			curFn()
		}
	}()
}

// HandleEvent processes EventStopLossSync and invokes onApplied when a newer snapshot was installed.
func (s *NodeState) HandleEvent(event string, params json.RawMessage, onApplied func()) bool {
	snap, ok := DecodeEvent(event, params)
	if !ok {
		return false
	}
	if applied, _ := s.ApplySync(snap); applied && onApplied != nil {
		onApplied()
	}
	return true
}

// HandleSync processes MethodStopLossSync and invokes onApplied when a newer snapshot was installed.
func (s *NodeState) HandleSync(p proto.StopLossSyncParams, onApplied func() []string) (proto.StopLossSyncResult, error) {
	applied, rev := s.ApplySync(p.Snapshot)
	var ids []wireids.SessionID
	if applied && onApplied != nil {
		raw := onApplied()
		if len(raw) > 0 {
			ids = make([]wireids.SessionID, 0, len(raw))
			for _, id := range raw {
				if id != "" {
					ids = append(ids, wireids.SessionID(id))
				}
			}
		}
	}
	return proto.StopLossSyncResult{
		AppliedRevision: rev,
		Interrupted:     len(ids),
		InterruptedIDs:  ids,
	}, nil
}

// InterruptTargets interrupts every candidate whose stop-loss Target matches an active cancel directive
// and returns the session IDs that were interrupted.
func (s *NodeState) InterruptTargets(targets []Target, interrupt func(string) error) []string {
	var interrupted []string
	for _, tgt := range targets {
		if _, cancel := s.CancelsActive(tgt); cancel && interrupt != nil && interrupt(tgt.Session()) == nil {
			interrupted = append(interrupted, tgt.Session())
		}
	}
	return interrupted
}

// SweepAndInterrupt evaluates active local assistant processes and working runtime sessions against
// synced cancel directives, strictly skipping any session with pending interactions (ownerDecides / active asks),
// and returns the deduplicated list of interrupted session IDs.
func (s *NodeState) SweepAndInterrupt(
	procActive [][2]string,
	runtimeSessions []proto.Session,
	lookup func(string) (wf, dir, launcher, model string),
	protected func(string) bool,
	interruptProc func(string) error,
	interruptRuntime func(string) error,
) []string {
	buildTarget := func(sid, launcher, model string) Target {
		wf, dir, stL, stM := "", "", "", ""
		if lookup != nil && sid != "" {
			wf, dir, stL, stM = lookup(sid)
		}
		return NewTarget().WithSession(sid).WithWorkflow(wf).WithDirection(dir).
			WithLauncher(cmp.Or(launcher, stL)).WithModel(cmp.Or(model, stM))
	}
	seen := map[string]bool{}
	var procTargets []Target
	for _, a := range procActive {
		if a[0] == "" || seen[a[0]] || (protected != nil && protected(a[0])) {
			continue
		}
		seen[a[0]] = true
		procTargets = append(procTargets, buildTarget(a[0], a[1], ""))
	}
	interrupted := s.InterruptTargets(procTargets, interruptProc)
	var rtTargets []Target
	for _, sess := range runtimeSessions {
		sid := sess.SessionID
		if sid == "" || seen[sid] {
			continue
		}
		if sess.Status != proto.StatusWorking && sess.State != proto.StateWorking {
			continue
		}
		if sess.PendingInteractions > 0 || (protected != nil && protected(sid)) {
			continue
		}
		seen[sid] = true
		rtTargets = append(rtTargets, buildTarget(sid, cmp.Or(sess.Launcher, sess.Agent), sess.Model))
	}
	if len(rtTargets) > 0 {
		interrupted = append(interrupted, s.InterruptTargets(rtTargets, interruptRuntime)...)
	}
	return interrupted
}

// CheckStart evaluates a new-session start request against synced stop-loss directives.
func (s *NodeState) CheckStart(todoID, sid, launcher, model string, lookup func(string) (wf, dir, l, m string)) (Decision, bool) {
	wf, dir, stL, stM := "", "", "", ""
	if lookup != nil && sid != "" {
		wf, dir, stL, stM = lookup(sid)
	}
	if wf == "" && strings.TrimSpace(todoID) != "" {
		wf = "todo:" + strings.TrimSpace(todoID)
	}
	return s.BlocksNewStart(NewTarget().WithSession(sid).WithWorkflow(wf).WithDirection(dir).
		WithLauncher(cmp.Or(launcher, stL)).WithModel(cmp.Or(model, stM)))
}

// WaitReady blocks until the stop-loss barrier is released or ctx ends.
func (s *NodeState) WaitReady(ctx context.Context) error {
	ch := s.ControlReady()
	if ch == nil {
		return nil
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// BlocksNewStart reports whether target is blocked from starting or recovering by drain or cancel.
func (s *NodeState) BlocksNewStart(target Target) (Decision, bool) {
	f := s.Fence()
	if f == nil {
		return Decision{}, false
	}
	return f.BlocksNewStart(target)
}

// CancelsActive reports whether target matches an active cancel directive.
func (s *NodeState) CancelsActive(target Target) (Decision, bool) {
	f := s.Fence()
	if f == nil {
		return Decision{}, false
	}
	return f.CancelsActive(target)
}

// AllowSpoolInput filters offline spooled hooks and notifications against synced stop-loss directives.
// Entries matching an active cancel directive are dropped so cancelled offline backlog never executes.
func (s *NodeState) AllowSpoolInput(kind string, rawInput json.RawMessage, lookup func(session string) (workflow, direction, launcher, model string)) bool {
	f := s.Fence()
	if f == nil {
		return true
	}
	target := NewTarget()
	if (kind == "hook" || kind == "notify") && len(rawInput) > 0 {
		var in struct {
			Session  string `json:"session_id"`
			Launcher string `json:"launcher"`
			Model    string `json:"model"`
			Todo     string `json:"todo_id"`
		}
		if json.Unmarshal(rawInput, &in) == nil {
			sid := strings.TrimSpace(in.Session)
			wf, dir, launcher, model := "", "", strings.TrimSpace(in.Launcher), strings.TrimSpace(in.Model)
			if todo := strings.TrimSpace(in.Todo); todo != "" {
				wf = "todo:" + todo
			}
			if sid != "" {
				target = target.WithSession(sid)
				if lookup != nil {
					lwf, ldir, llauncher, lmodel := lookup(sid)
					wf = cmp.Or(lwf, wf)
					dir = cmp.Or(ldir, dir)
					launcher = cmp.Or(llauncher, launcher)
					model = cmp.Or(lmodel, model)
				}
			}
			target = target.WithWorkflow(wf).WithDirection(dir).WithLauncher(launcher).WithModel(model)
		}
	}
	_, cancelled := f.CancelsActive(target)
	return !cancelled
}
