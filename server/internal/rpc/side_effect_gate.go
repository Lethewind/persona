package rpc

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// EnvSideEffectGateMode selects observe (default) vs enforce behavior for passive SideEffectGate states.
const EnvSideEffectGateMode = "PERSONA_SIDE_EFFECT_GATE_MODE"

const sideEffectGateLogEvery = time.Minute

var (
	// ErrSideEffectFenced reports that the gate is permanently fenced (e.g., writer lease lost).
	ErrSideEffectFenced = errors.New("rpc: side-effect gate fenced")
	// ErrSideEffectFrozen reports that the gate is frozen and rejected a side effect.
	ErrSideEffectFrozen = errors.New("rpc: side-effect gate frozen")
	// ErrSideEffectProbation reports that the gate is in probation and rejected a side effect.
	ErrSideEffectProbation = errors.New("rpc: side-effect gate in probation")
)

// GateMode controls whether passive fencing observes (counts/logs) or enforces (refuses) side effects.
type GateMode struct{ name string }

var (
	GateModeObserve = GateMode{name: "observe"}
	GateModeEnforce = GateMode{name: "enforce"}
)

func (m GateMode) String() string {
	if m.name == "" {
		return GateModeObserve.name
	}
	return m.name
}

func (m GateMode) IsEnforce() bool { return m.name == GateModeEnforce.name }
func (m GateMode) IsObserve() bool { return !m.IsEnforce() }

// ParseGateMode enables enforce only on explicit case-insensitive "enforce"; all else observes.
func ParseGateMode(raw string) GateMode {
	if strings.EqualFold(strings.TrimSpace(raw), GateModeEnforce.name) {
		return GateModeEnforce
	}
	return GateModeObserve
}

// GateModeFromEnv reads PERSONA_SIDE_EFFECT_GATE_MODE, defaulting to GateModeObserve.
func GateModeFromEnv() GateMode {
	return ParseGateMode(os.Getenv(EnvSideEffectGateMode))
}

// GateState represents the lifecycle state of a SideEffectGate.
type GateState struct{ name string }

var (
	GateOpen         = GateState{name: "open"}
	GateFrozen       = GateState{name: "frozen"}
	GateProbation    = GateState{name: "probation"}
	GateRevalidating = GateState{name: "revalidating"}
	GateFenced       = GateState{name: "fenced"}
)

func (s GateState) String() string {
	if s.name == "" {
		return GateOpen.name
	}
	return s.name
}

func (s GateState) IsOpen() bool         { return s.name == "" || s.name == GateOpen.name }
func (s GateState) IsFrozen() bool       { return s.name == GateFrozen.name }
func (s GateState) IsProbation() bool    { return s.name == GateProbation.name }
func (s GateState) IsRevalidating() bool { return s.name == GateRevalidating.name }
func (s GateState) IsFenced() bool       { return s.name == GateFenced.name }

// GateSnapshot is an immutable point-in-time view of a SideEffectGate's state and counters.
type GateSnapshot struct {
	state        GateState
	mode         GateMode
	enforcedHold bool
	reason       string
	inflight     int64
	passedTotal  int64
	blockedTotal int64
	bypassTotal  int64
}

func (s GateSnapshot) State() GateState   { return s.state }
func (s GateSnapshot) Mode() GateMode     { return s.mode }
func (s GateSnapshot) EnforcedHold() bool { return s.enforcedHold }
func (s GateSnapshot) Reason() string     { return s.reason }
func (s GateSnapshot) Inflight() int64    { return s.inflight }
func (s GateSnapshot) PassedTotal() int64 { return s.passedTotal }
func (s GateSnapshot) BlockedTotal() int64 {
	return s.blockedTotal
}
func (s GateSnapshot) BypassTotal() int64 { return s.bypassTotal }

// SideEffectGate coordinates outbound side effects across manager producers (bus, outbox, devices).
//
// In observe mode (default), passive GateFenced / non-enforced Freeze / Probation / Revalidating
// count bypasses, invoke OnBypass, and log rate-limited warnings without disrupting callers.
// Explicit FreezeEnforced(reason) and EnterProbationEnforced() ALWAYS block Pass/PassOp/Acquire
// until Open() or ctx.Done(), even when GateMode is observe (W5-1 hot handover drain contract).
type SideEffectGate struct {
	mu           sync.Mutex
	cur          GateState
	modeOverride GateMode
	hasMode      bool
	enforcedHold bool
	reason       string
	waitCh       chan struct{}
	drainCh      chan struct{}
	beforePass   func(context.Context) error
	onBypass     func(producer, state string)
	logf         func(string, ...any)
	nowFn        func() time.Time
	lastLogAt    time.Time
	inflight     atomic.Int64
	passedTotal  atomic.Int64
	blockedTotal atomic.Int64
	bypassTotal  atomic.Int64
}

// NewSideEffectGate constructs an open SideEffectGate using PERSONA_SIDE_EFFECT_GATE_MODE.
func NewSideEffectGate() *SideEffectGate {
	return &SideEffectGate{cur: GateOpen}
}

// NewSideEffectGateWithMode constructs an open SideEffectGate pinned to mode.
func NewSideEffectGateWithMode(mode GateMode) *SideEffectGate {
	return &SideEffectGate{cur: GateOpen, modeOverride: mode, hasMode: true}
}

// SetMode pins the gate's observe/enforce mode, overriding PERSONA_SIDE_EFFECT_GATE_MODE.
func (g *SideEffectGate) SetMode(mode GateMode) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.modeOverride = mode
	g.hasMode = true
	if mode.IsObserve() && !g.enforcedHold {
		g.wakeLocked()
	}
	g.mu.Unlock()
}

// SetBeforePass registers a pre-admission hook (e.g., LeaseWakeGuard.BeforePass) executed
// outside the gate lock before evaluating gate state.
func (g *SideEffectGate) SetBeforePass(fn func(context.Context) error) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.beforePass = fn
	g.mu.Unlock()
}

// SetOnBypass registers a callback invoked whenever observe mode softens a gated side effect.
func (g *SideEffectGate) SetOnBypass(fn func(producer, state string)) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.onBypass = fn
	g.mu.Unlock()
}

// SetLogf configures the logger for rate-limited observe-mode bypass warnings.
func (g *SideEffectGate) SetLogf(fn func(string, ...any)) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.logf = fn
	g.mu.Unlock()
}

func (g *SideEffectGate) effectiveModeLocked() GateMode {
	if g.hasMode {
		return g.modeOverride
	}
	return GateModeFromEnv()
}

func (g *SideEffectGate) wakeLocked() {
	if g.waitCh != nil {
		close(g.waitCh)
		g.waitCh = nil
	}
}

func (g *SideEffectGate) ensureWaitLocked() chan struct{} {
	if g.waitCh == nil {
		g.waitCh = make(chan struct{})
	}
	return g.waitCh
}

// Open transitions a non-fenced gate back to GateOpen and wakes all waiting callers.
// Once GateFenced, Open is a no-op because fencing is terminal for the process epoch.
func (g *SideEffectGate) Open() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.cur != GateFenced {
		g.cur = GateOpen
		g.enforcedHold = false
		g.reason = ""
		g.wakeLocked()
	}
	g.mu.Unlock()
}

// Freeze transitions a non-fenced gate to passive GateFrozen (honors GateMode).
func (g *SideEffectGate) Freeze(reason string) {
	g.setHold(GateFrozen, reason, false)
}

// FreezeEnforced transitions a non-fenced gate to GateFrozen with mandatory blocking
// regardless of GateMode (W5-1 hot handover drain fence).
func (g *SideEffectGate) FreezeEnforced(reason string) {
	g.setHold(GateFrozen, reason, true)
}

// EnterProbation transitions a non-fenced gate to passive GateProbation (honors GateMode).
func (g *SideEffectGate) EnterProbation(reason string) {
	g.setHold(GateProbation, reason, false)
}

// EnterProbationEnforced transitions a non-fenced gate to GateProbation with mandatory blocking
// regardless of GateMode (W5-1 Stage-A probation fence).
func (g *SideEffectGate) EnterProbationEnforced() {
	g.setHold(GateProbation, "probation", true)
}

// Revalidate transitions a non-fenced gate to GateRevalidating (honors GateMode).
func (g *SideEffectGate) Revalidate(reason string) {
	g.setHold(GateRevalidating, reason, false)
}

func (g *SideEffectGate) setHold(st GateState, reason string, enforced bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.cur == GateFenced {
		if enforced {
			g.enforcedHold = true
		}
		g.mu.Unlock()
		return
	}
	g.cur = st
	if enforced {
		g.enforcedHold = true
	}
	g.reason = reason
	g.ensureWaitLocked()
	g.mu.Unlock()
}

// Fence permanently transitions the gate to GateFenced and wakes any blocked waiters.
// Any active enforcedHold (from FreezeEnforced / EnterProbationEnforced) is preserved so
// observe mode never downgrades an explicit enforced hold into a passive bypass.
func (g *SideEffectGate) Fence(reason string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.cur = GateFenced
	if reason != "" {
		g.reason = reason
	}
	g.wakeLocked()
	g.mu.Unlock()
}

// Pass checks whether an outbound side effect may proceed.
func (g *SideEffectGate) Pass(ctx context.Context) error {
	return g.PassOp(ctx, "", "")
}

// PassOp checks whether a labeled outbound side effect may proceed.
func (g *SideEffectGate) PassOp(ctx context.Context, producer, opKey string) error {
	_, err := g.admit(ctx, producer, opKey, false)
	return err
}

// TryPassOp performs a non-blocking gate check without waiting on holds or invoking beforePass I/O.
// Intended for fire-and-forget notification paths that may run while callers hold locks or on read loops.
func (g *SideEffectGate) TryPassOp(producer, opKey string) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	cur := g.cur
	if cur.name == "" {
		cur = GateOpen
	}
	mode := g.effectiveModeLocked()
	enforced := g.enforcedHold
	reason := g.reason
	onBypass := g.onBypass

	if cur.IsOpen() {
		g.passedTotal.Add(1)
		g.mu.Unlock()
		return nil
	}
	if enforced || mode.IsEnforce() {
		g.blockedTotal.Add(1)
		g.mu.Unlock()
		baseErr := ErrSideEffectFrozen
		switch {
		case cur.IsFenced():
			baseErr = ErrSideEffectFenced
		case cur.IsProbation():
			baseErr = ErrSideEffectProbation
		}
		if reason != "" {
			return fmt.Errorf("%w: %s", baseErr, reason)
		}
		return baseErr
	}
	g.bypassTotal.Add(1)
	g.mu.Unlock()
	g.noteBypass(onBypass, producer, opKey, cur.String(), reason)
	return nil
}

// Acquire admits an outbound side effect and increments the in-flight counter until release()
// is called, allowing Drain(ctx) to wait for all admitted work after FreezeEnforced.
func (g *SideEffectGate) Acquire(ctx context.Context, producer string) (release func(), err error) {
	if g == nil {
		return func() {}, nil
	}
	return g.admit(ctx, producer, "", true)
}

func (g *SideEffectGate) admit(ctx context.Context, producer, opKey string, track bool) (func(), error) {
	if g == nil {
		return func() {}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	g.mu.Lock()
	before := g.beforePass
	skipBefore := g.cur.IsFenced() || (g.enforcedHold && !g.cur.IsOpen())
	g.mu.Unlock()

	if before != nil && !skipBefore {
		if berr := before(ctx); berr != nil {
			g.blockedTotal.Add(1)
			return func() {}, berr
		}
	}

	for {
		g.mu.Lock()
		cur := g.cur
		if cur.name == "" {
			cur = GateOpen
		}
		mode := g.effectiveModeLocked()
		enforced := g.enforcedHold
		reason := g.reason
		onBypass := g.onBypass

		if cur.IsOpen() {
			g.passedTotal.Add(1)
			release := g.trackLocked(track)
			g.mu.Unlock()
			return release, nil
		}

		if cur.IsFenced() {
			if enforced || mode.IsEnforce() {
				g.blockedTotal.Add(1)
				g.mu.Unlock()
				if reason != "" {
					return func() {}, fmt.Errorf("%w: %s", ErrSideEffectFenced, reason)
				}
				return func() {}, ErrSideEffectFenced
			}
			g.bypassTotal.Add(1)
			release := g.trackLocked(track)
			g.mu.Unlock()
			g.noteBypass(onBypass, producer, opKey, cur.String(), reason)
			return release, nil
		}

		// Frozen / Probation / Revalidating:
		// W5-1 Hook #5: explicit FreezeEnforced / EnterProbationEnforced MUST block even in observe mode.
		if enforced || mode.IsEnforce() {
			waitCh := g.ensureWaitLocked()
			g.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				g.blockedTotal.Add(1)
				return func() {}, ctx.Err()
			}
		}

		g.bypassTotal.Add(1)
		release := g.trackLocked(track)
		g.mu.Unlock()
		g.noteBypass(onBypass, producer, opKey, cur.String(), reason)
		return release, nil
	}
}

func (g *SideEffectGate) trackLocked(track bool) func() {
	if !track {
		return func() {}
	}
	g.inflight.Add(1)
	var once sync.Once
	return func() {
		once.Do(func() {
			if g.inflight.Add(-1) == 0 {
				g.mu.Lock()
				if g.inflight.Load() == 0 && g.drainCh != nil {
					close(g.drainCh)
					g.drainCh = nil
				}
				g.mu.Unlock()
			}
		})
	}
}

func (g *SideEffectGate) noteBypass(onBypass func(string, string), producer, opKey, state, reason string) {
	if onBypass != nil {
		onBypass(producer, state)
	}
	now := time.Now()
	g.mu.Lock()
	if g.nowFn != nil {
		now = g.nowFn()
	}
	if !g.lastLogAt.IsZero() && now.Sub(g.lastLogAt) < sideEffectGateLogEvery {
		g.mu.Unlock()
		return
	}
	g.lastLogAt = now
	logf := g.logf
	g.mu.Unlock()
	if logf == nil {
		logf = log.Printf
	}
	logf("side-effect gate [observe]: bypassed state=%s producer=%s op=%s reason=%s (bypass_total=%d)",
		state, producer, opKey, reason, g.bypassTotal.Load())
}

// Drain waits until all in-flight operations admitted via Acquire have released, or ctx ends.
func (g *SideEffectGate) Drain(ctx context.Context) error {
	if g == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		g.mu.Lock()
		if g.inflight.Load() == 0 {
			g.mu.Unlock()
			return nil
		}
		if g.drainCh == nil {
			g.drainCh = make(chan struct{})
		}
		ch := g.drainCh
		g.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// BypassCount returns the total number of side effects softened in observe mode.
func (g *SideEffectGate) BypassCount() int64 {
	if g == nil {
		return 0
	}
	return g.bypassTotal.Load()
}

// Snapshot returns a point-in-time snapshot of the gate's state and counters.
func (g *SideEffectGate) Snapshot() GateSnapshot {
	if g == nil {
		return GateSnapshot{state: GateOpen, mode: GateModeFromEnv()}
	}
	g.mu.Lock()
	cur := g.cur
	if cur.name == "" {
		cur = GateOpen
	}
	snap := GateSnapshot{
		state:        cur,
		mode:         g.effectiveModeLocked(),
		enforcedHold: g.enforcedHold,
		reason:       g.reason,
		inflight:     g.inflight.Load(),
		passedTotal:  g.passedTotal.Load(),
		blockedTotal: g.blockedTotal.Load(),
		bypassTotal:  g.bypassTotal.Load(),
	}
	g.mu.Unlock()
	return snap
}
