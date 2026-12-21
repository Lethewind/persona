//go:build unix

package hubedge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/procs"
)

// Policy budgets, not measurements: how long each step of a switch may take before it counts as failed.
const (
	defaultHoldMax      = 60 * time.Second  // a connection waits this long for a slot to serve it
	defaultStandbyWait  = 90 * time.Second  // a new binary starts and checks itself (config, database)
	defaultReleaseWait  = 20 * time.Second  // the old slot stops (the hub's own stop budget is 8 s)
	defaultActivateWait = 120 * time.Second // the new slot migrates its database and listens
	defaultConfirmWait  = 3 * time.Minute   // an update's new slot confirms it (selfupdate.go: 2 minutes)
	maxWaiting          = 4096              // connections held at once (the socket unit's backlog)
	maxFailedStarts     = 5                 // the active slot dying this many times in a row ends the edge (the service manager takes over)
)

type switchReq struct {
	m      Msg
	phases chan string
	done   chan error
}

func (r switchReq) progress(phase string) {
	select {
	case r.phases <- phase:
	default: // Progress is advisory. The terminal receipt is delivered separately.
	}
}

type regReq struct {
	m      Msg
	conn   net.Conn
	reader io.Reader
	done   chan error
}

type holdReq struct {
	hold bool
	kind string
	done chan error
}

type extEvent struct {
	slot  *proc
	ready bool
	err   error
}

type edge struct {
	o         Options
	ctx       context.Context
	startFile os.FileInfo // the resident edge, independent of the slot currently serving
	attempted os.FileInfo
	handoff   []*os.File

	mu             sync.Mutex
	active         *proc
	startingActive *proc // cold external slot waiting for Ready
	standbys       map[string]*proc
	gate           chan struct{} // closed while connections may go to active
	held           bool
	served         string // the name of the slot that served last: a new slot takes the other one

	workers   sync.WaitGroup
	waiting   atomic.Int32
	reqs      chan switchReq
	regs      chan regReq
	holds     chan holdReq
	extEvents chan extEvent

	// The update the active slot is the result of, until it confirms it.
	confirmBuild       int64
	confirmHandoverGen int64
	restoreBuild       int64 // requested update selector, including wildcard zero
	previousBuild      int64
	rollback           *Msg // restored target until a matching slot serves it
	preflightFailures  int
	confirmBy          *time.Timer

	// Nothing serves: start retryBinary again at retry (the edge's loop only).
	failures    int
	retry       <-chan time.Time
	retryBinary string
	idleSeq     int64

	// onGateWait is an optional test hook invoked right before dialActive blocks on <-gate.
	onGateWait func()
}

// Run owns the listeners, active slot and relay workers until shutdown or repeated startup failure.
func Run(ctx context.Context, o Options) (err error) {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	o.HoldMax = budget(o.HoldMax, defaultHoldMax)
	o.StandbyWait = budget(o.StandbyWait, defaultStandbyWait)
	o.ReleaseWait = budget(o.ReleaseWait, defaultReleaseWait)
	o.ActivateWait = budget(o.ActivateWait, defaultActivateWait)
	o.ConfirmWait = budget(o.ConfirmWait, defaultConfirmWait)
	var startFile, attempted os.FileInfo
	if !o.ExternalSlots {
		startFile, _ = os.Stat(o.Binary)
	}
	for {
		e := &edge{o: o, startFile: startFile, attempted: attempted, gate: make(chan struct{}), held: true,
			reqs: make(chan switchReq), holds: make(chan holdReq)}
		err = e.run(ctx)
		if len(e.handoff) == 0 {
			return err
		}
		if err != nil || ctx.Err() != nil {
			closeFiles(e.handoff)
			return err
		}
		o.Listeners, err = e.execOrRecover()
		if err != nil {
			return err
		}
		attempted = e.attempted
	}
}

func (e *edge) run(ctx context.Context) (err error) {
	o := e.o
	runCtx, cancel := context.WithCancel(ctx)
	e.ctx = runCtx
	relayCtx, cancelRelays := context.WithCancel(context.WithoutCancel(ctx))
	defer func() {
		cancel()
		drain := time.AfterFunc(o.ReleaseWait, cancelRelays)
		err = errors.Join(err, e.stop())
		e.workers.Wait()
		drain.Stop()
		cancelRelays()
	}()
	if err := os.MkdirAll(o.RunDir, 0o700); err != nil {
		return err
	}
	var ctl net.Listener
	if o.ExternalSlots {
		e.regs, e.extEvents = make(chan regReq), make(chan extEvent, 8)
		e.standbys = make(map[string]*proc)
		ctl, err = e.listenControl()
		if err != nil {
			return fmt.Errorf("hub edge: control socket: %w", err)
		}
		e.o.Logf("hub edge %s: holding %d port(s), waiting for external slots (%s)", o.Version, len(o.Listeners), o.Control)
	} else {
		e.o.Logf("hub edge %s: holding %d port(s), starting the hub (%s)", o.Version, len(o.Listeners), o.Binary)
		if err := e.startServing(o.Binary); err != nil {
			return fmt.Errorf("hub edge: the hub did not start: %w", err)
		}
	}
	for _, ln := range o.Listeners {
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		e.serve(ln, func(c net.Conn) { e.relay(relayCtx, c, port) })
	}
	if !o.ExternalSlots {
		ctl, err = e.listenControl()
		if err != nil {
			e.o.Logf("hub edge: control socket: %v (hub switch is not available)", err)
		}
	}
	if ctl != nil {
		defer ctl.Close()
	}
	return e.supervise()
}

func budget(value, fallback time.Duration) time.Duration {
	if value <= 0 {
		return fallback
	}
	return value
}

var errUpdateRecovery = errors.New("update recovery failed")

// startAgain has the loop start binary as the serving slot, after the backoff the failures so far earn.
func (e *edge) startAgain(binary string, failures int) {
	e.retryBinary = binary
	e.retry = time.After(backoff(failures))
}

func (e *edge) supervise() error {
	var err error
	for err == nil && e.ctx.Err() == nil && len(e.handoff) == 0 {
		p := e.current()
		var msgs <-chan Msg
		var exited <-chan struct{}
		var controlBy <-chan time.Time
		if p != nil {
			msgs, exited, controlBy = p.msgs, p.exited, p.controlBy
		}
		var confirm <-chan time.Time
		if e.confirmBy != nil {
			confirm = e.confirmBy.C
		}
		select {
		case <-e.ctx.Done():
			return nil
		case m, ok := <-msgs:
			if !ok {
				p.msgs = nil
				if p.controlBy == nil {
					p.controlBy = time.After(e.o.ReleaseWait)
				}
				continue
			}
			if e.ctx.Err() != nil {
				return nil
			}
			err = e.fromActive(p, m)
		case <-controlBy:
			p.controlBy = nil
			if e.ctx.Err() != nil {
				return nil
			}
			if p.alive() {
				e.o.Logf("hub edge: slot %s lost its control pipe without exiting; restarting it", p.name)
				e.hold()
				if err := e.release(p); err != nil {
					e.o.Logf("hub edge: restarting slot %s: %v", p.name, err)
					p.controlBy = time.After(e.o.ReleaseWait)
				}
			}
		case <-exited:
			if p.confirmed.Load() {
				e.confirm(p)
			}
			e.setActive(nil)
			if p.conn != nil || e.o.ExternalSlots {
				e.clearConfirm()
				e.o.Logf("hub edge: external slot %s disconnected; holding connections until next slot activates", p.name)
				continue
			}
			if e.rollback != nil {
				e.startAgain(e.rollback.Binary, e.failures)
				continue
			}
			if p.exitCode == RespawnCode {
				e.clearConfirm()
			}
			if e.ctx.Err() != nil {
				return nil
			}
			if p.exitCode == RespawnCode {
				e.o.Logf("hub edge: slot %s asked to be started again", p.name)
				e.failures = 0
			} else {
				e.o.Logf("hub edge: slot %s exited (code %d); starting it again", p.name, p.exitCode)
				if time.Since(p.started) > time.Minute {
					e.failures = 0
				}
				e.failures++
			}
			if e.failures >= maxFailedStarts {
				err = e.failedStarts(fmt.Errorf("hub edge: the hub exited %d times in a row", e.failures))
			} else {
				e.startAgain(p.binary, e.failures)
			}
		case <-e.retry:
			binary := e.retryBinary
			e.retry, e.retryBinary = nil, ""
			err = e.restart(binary)
		case reg := <-e.regs:
			if e.ctx.Err() != nil {
				reg.done <- e.ctx.Err()
				return nil
			}
			reg.done <- e.handleRegister(reg)
		case h := <-e.holds:
			if e.ctx.Err() != nil {
				h.done <- e.ctx.Err()
				return nil
			}
			h.done <- e.handleHold(h)
		case ev := <-e.extEvents:
			if e.ctx.Err() != nil {
				return nil
			}
			err = e.handleExtEvent(ev)
		case r := <-e.reqs:
			var switchErr error
			if e.o.ExternalSlots {
				switchErr = e.switchExternal(r)
			} else {
				switchErr = e.requestSwitch(r)
			}
			close(r.phases)
			r.done <- switchErr
			if errors.Is(switchErr, errUpdateRecovery) {
				return switchErr
			}
		case <-confirm:
			if p != nil && p.confirmed.Load() {
				e.confirm(p)
				if e.confirmBy == nil {
					continue
				}
			}
			err = e.unconfirmed()
		}
	}
	return err
}

func (e *edge) failedStarts(cause error) error {
	if e.rollback != nil {
		return errors.Join(errUpdateRecovery, cause)
	}
	if e.confirmBy != nil && e.o.RestoreUpdate != nil {
		if err := e.unconfirmed(); err != nil {
			return err
		}
		if e.current() != nil || e.retry != nil {
			return nil
		}
	}
	return cause
}

func backoff(failures int) time.Duration {
	return time.Second << (min(max(failures, 1), 6) - 1)
}

// fromActive handles what the serving slot says on its own.
func (e *edge) fromActive(p *proc, m Msg) error {
	switch m.T {
	case MsgSwitch, MsgRefreshEdge:
		var err error
		if m.T == MsgRefreshEdge {
			err = e.refreshEdge(p)
		} else {
			err = e.requestSwitch(switchReq{m: m})
		}
		if err == nil || errors.Is(err, errUpdateRecovery) {
			return err
		}
		if e.ctx.Err() == nil && p.alive() && e.current() == p {
			failed := Msg{T: MsgSwitchFailed, Reason: err.Error(), Busy: errors.Is(err, ErrBusy)}
			if err := p.sendBy(failed, time.Now().Add(edgeWriteTimeout)); err != nil {
				e.o.Logf("hub edge: reply to slot switch: %v", err)
				if p.controlBy == nil {
					p.controlBy = time.After(e.o.ReleaseWait)
				}
			}
		}
	case MsgConfirmed:
		e.confirm(p)
	}
	return nil
}

func (e *edge) confirm(p *proc) {
	if e.confirmBy != nil && (e.confirmBuild == 0 || e.confirmBuild == p.helloMsg().Build) {
		e.o.Logf("hub edge: the update to build %d is confirmed", e.confirmBuild)
		e.clearConfirm()
	}
}

func (e *edge) requestSwitch(r switchReq) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	if e.current() == nil {
		return errors.New("no hub is serving right now (it is being started again)")
	}
	if e.rollback != nil {
		return errors.New("hub edge: the restored hub is still starting")
	}
	if err := validSwitchPaths(r.m); err != nil {
		return err
	}
	return e.switchTo(r)
}

func (e *edge) validControlSwitch(m Msg) error {
	if m.TargetSlot != "" {
		if !e.o.ExternalSlots {
			return errors.New("target slot switching requires external-slots mode")
		}
		return validSlotName(m.TargetSlot)
	}
	return validSwitchPaths(m)
}

func validSwitchPaths(m Msg) error {
	if err := validBinary(m.Binary); err != nil {
		return err
	}
	if m.Prev != "" {
		return validBinary(m.Prev)
	}
	return nil
}

func (e *edge) clearConfirm() {
	if e.confirmBy != nil {
		e.confirmBy.Stop()
		e.confirmBy = nil
	}
	e.confirmHandoverGen = 0
}

// switchTo preflights the standby before holding traffic and restores service on activation failure.
func (e *edge) switchTo(r switchReq) error {
	m, old := r.m, e.current()
	if e.o.AdmitSwitch != nil {
		if err := e.o.AdmitSwitch(m); err != nil {
			return err
		}
	}
	e.o.Logf("hub edge: switching to %s (%s)", m.Binary, m.Kind)
	r.progress("starting")
	green, err := e.spawnWithHandover(m.Binary, true, ChildHandoverEnv(m.HandoverGen, m.HandoverTakeBack))
	if err != nil {
		return fmt.Errorf("start %s: %w", m.Binary, err)
	}
	if err := e.preflight(green, m.Expect); err != nil {
		if !errors.Is(err, errUpdateRecovery) && e.ctx.Err() == nil {
			e.o.Logf("hub edge: %s did not start: %v; slot %s goes on", m.Binary, err, old.name)
		}
		return fmt.Errorf("the new hub did not start: %w", err)
	}
	if e.ctx.Err() != nil {
		return errors.Join(e.ctx.Err(), e.kill(green))
	}
	// Older deploy clients set Idle. The operation kind owns the policy.
	if m.Idle && m.Kind != KindDeploy {
		if err := e.checkIdle(old); err != nil {
			if errors.Is(err, ErrBusy) {
				e.o.Logf("hub edge: slot %s is busy; dropping standby slot %s: %v", old.name, green.name, err)
			}
			return errors.Join(err, e.kill(green))
		}
	}
	r.progress("handing over")
	e.hold()
	e.clearConfirm()
	if err := e.release(old); err != nil {
		return errors.Join(err, e.kill(green))
	}
	e.setActive(nil)
	if err := e.activate(green, m.Controlled); err != nil {
		if errors.Is(err, errUpdateRecovery) || e.ctx.Err() != nil || e.rollback != nil {
			return err
		}
		back := m.Prev
		if m.Kind == KindUpdate && e.o.RestoreUpdate != nil {
			b, ok, restoreErr := e.o.RestoreUpdate(m.Expect, err)
			if restoreErr != nil {
				e.o.Logf("hub edge: restoration failed; recovery retained: %v", restoreErr)
				return fmt.Errorf("%w: %w", errUpdateRecovery, restoreErr)
			}
			if ok {
				back = cmp.Or(b, old.binary) // the binary at the restored path is the previous build
				e.setRollbackWithHandover(back, old.helloMsg().Build, m.HandoverGen)
			}
		}
		if e.ctx.Err() != nil {
			return e.ctx.Err()
		}
		back = cmp.Or(back, old.binary)
		e.o.Logf("hub edge: %s did not take over: %v; going back to %s", m.Binary, err, back)
		r.progress("going back")
		if berr := e.startServing(back); berr != nil {
			if errors.Is(berr, errUpdateRecovery) {
				return berr
			}
			if e.ctx.Err() != nil {
				return e.ctx.Err()
			}
			// Nothing serves: the edge's loop starts it again, as after a crash (hold stays on meanwhile).
			e.o.Logf("hub edge: %s did not start either: %v", back, berr)
			e.failures++
			e.startAgain(back, e.failures)
			return fmt.Errorf("the new hub did not take over (%v), and %s did not start again (%v)", err, back, berr)
		}
		e.rollback = nil
		return fmt.Errorf("the new hub did not take over: %w; back on the one before", err)
	}
	e.publish(green)
	if m.Kind == KindUpdate {
		e.previousBuild = old.helloMsg().Build
		e.restoreBuild = m.Expect
		e.confirmBuild = green.helloMsg().Build
		e.confirmHandoverGen = m.HandoverGen
		e.confirmBy = time.NewTimer(e.o.ConfirmWait)
	}
	r.progress("serving")
	return nil
}

// unconfirmed restores the preceding build unless the serving candidate has committed.
func (e *edge) unconfirmed() error {
	build, gen := e.confirmBuild, e.confirmHandoverGen
	e.clearConfirm()
	if e.ctx.Err() != nil || e.o.RestoreUpdate == nil {
		return nil
	}
	binary, ok, err := e.o.RestoreUpdate(e.restoreBuild, nil)
	if err != nil {
		if p := e.current(); errors.Is(err, ErrUpdateCommitted) && build != 0 && p != nil && p.helloMsg().Build == build && p.alive() {
			e.o.Logf("hub edge: build %d committed; keeping slot %s serving while it confirms", build, p.name)
			return nil
		}
		e.o.Logf("hub edge: restoration failed; recovery retained: %v", err)
		return fmt.Errorf("%w: %w", errUpdateRecovery, err)
	}
	if !ok || e.ctx.Err() != nil {
		return nil // confirmed, rolled back, or shutting down meanwhile
	}
	e.o.Logf("hub edge: the update to build %d was not confirmed within %s: going back", build, e.o.ConfirmWait)
	e.retry, e.retryBinary, e.failures = nil, "", 0
	e.setRollbackWithHandover(binary, e.previousBuild, gen)
	return e.restart(binary)
}

func (e *edge) setRollback(binary string, build int64) {
	e.setRollbackWithHandover(binary, build, 0)
}

func (e *edge) setRollbackWithHandover(binary string, build, handoverGen int64) {
	e.rollback = &Msg{
		T:                MsgSwitch,
		Binary:           binary,
		Kind:             KindRollback,
		Expect:           build,
		HandoverGen:      handoverGen,
		HandoverTakeBack: handoverGen > 0,
	}
	e.preflightFailures = 0
}

// restart keeps the restored target across failed preflights and cold-start retries.
func (e *edge) restart(binary string) error {
	if e.ctx.Err() != nil {
		return nil
	}
	var err error
	if e.rollback != nil && e.current() != nil {
		err = e.switchTo(switchReq{m: *e.rollback})
	}
	if !errors.Is(err, errUpdateRecovery) && e.ctx.Err() == nil && e.current() == nil {
		err = e.startServing(binary)
	}
	switch {
	case errors.Is(err, errUpdateRecovery):
		return err
	case e.ctx.Err() != nil:
		return nil
	case err == nil:
		if e.rollback != nil {
			e.rollback = nil
			e.failures = 0
		}
		return nil
	}
	if e.rollback != nil {
		e.o.Logf("hub edge: going back: %v", err)
		if e.current() != nil {
			e.preflightFailures++
			e.startAgain(binary, e.preflightFailures)
			return nil
		}
	}
	e.o.Logf("hub edge: the hub did not start: %v", err)
	e.failures++
	if e.failures >= maxFailedStarts {
		return e.failedStarts(fmt.Errorf("hub edge: the hub did not start %d times in a row: %w", e.failures, err))
	}
	e.startAgain(binary, e.failures)
	return nil
}

// stop closes the listeners before releasing the serving slot and any registered candidates.
func (e *edge) stop() error {
	e.clearConfirm()
	for _, ln := range e.o.Listeners {
		_ = ln.Close()
	}
	e.mu.Lock()
	p, starting, standbys := e.active, e.startingActive, e.standbys
	e.startingActive, e.standbys = nil, nil
	e.holdLocked()
	e.mu.Unlock()
	if p != nil {
		e.o.Logf("hub edge: stopping slot %s", p.name)
	}
	err := errors.Join(e.release(p), e.release(starting))
	for _, sp := range standbys {
		err = errors.Join(err, e.release(sp))
	}
	return err
}

func (e *edge) handleRegister(req regReq) error {
	name := req.m.Slot
	e.mu.Lock()
	for k, sp := range e.standbys {
		if !sp.alive() {
			delete(e.standbys, k)
		}
	}
	if e.startingActive != nil && !e.startingActive.alive() {
		e.startingActive = nil
	}
	if (e.active != nil && e.active.name == name && e.active.alive()) ||
		(e.startingActive != nil && e.startingActive.name == name) ||
		e.standbys[name] != nil {
		e.mu.Unlock()
		return fmt.Errorf("slot %s is already registered", name)
	}
	standby := req.m.Standby || e.active != nil || e.startingActive != nil
	e.mu.Unlock()
	p := e.newExternalProc(req)
	reply := Msg{T: MsgRegistered, Proto: Proto, Slot: name, Standby: standby, Sockets: p.sockets, OK: true}
	if err := p.sendBy(reply, time.Now().Add(edgeWriteTimeout)); err != nil {
		return errors.Join(fmt.Errorf("write registered reply: %w", err), e.kill(p))
	}
	e.mu.Lock()
	if !standby {
		e.startingActive = p
		e.mu.Unlock()
		e.o.Logf("hub edge: external slot %s registered as active (pid %d)", name, req.m.PID)
		e.workers.Go(func() { e.watchExternalStarting(p) })
		return nil
	}
	e.standbys[name] = p
	e.mu.Unlock()
	e.o.Logf("hub edge: external slot %s registered as standby (pid %d)", name, req.m.PID)
	e.workers.Go(func() { e.watchExternalStandby(p) })
	return nil
}

func (e *edge) watchExternalStarting(p *proc) {
	send := func(ev extEvent) {
		select {
		case e.extEvents <- ev:
		case <-e.ctx.Done():
		}
	}
	for {
		select {
		case m, ok := <-p.msgs:
			if !ok {
				<-p.exited
				send(extEvent{slot: p, err: errors.New("disconnected before ready")})
				return
			}
			switch m.T {
			case MsgHello:
				p.setHello(m)
			case MsgFailed:
				send(extEvent{slot: p, err: errors.New(m.Reason)})
				return
			case MsgReady:
				send(extEvent{slot: p, ready: true})
				return
			}
		case <-e.ctx.Done():
			return
		}
	}
}

func (e *edge) watchExternalStandby(p *proc) {
	defer close(p.standbyCh)
	for {
		select {
		case m, ok := <-p.msgs:
			if !ok {
				<-p.exited
				e.removeStandby(p.name, p)
				return
			}
			switch m.T {
			case MsgHello:
				p.setHello(m)
			case MsgStandby:
				p.standbyReady.Store(true)
				h := p.helloMsg()
				e.o.Logf("hub edge: external slot %s standby ready (%s, build %d)", p.name, h.Version, h.Build)
				return
			case MsgFailed:
				e.mu.Lock()
				p.failReason = m.Reason
				e.mu.Unlock()
				e.o.Logf("hub edge: external slot %s self-check failed: %s", p.name, m.Reason)
				return
			}
		case <-e.ctx.Done():
			return
		}
	}
}

func (e *edge) handleExtEvent(ev extEvent) error {
	e.mu.Lock()
	if e.startingActive == ev.slot {
		e.startingActive = nil
	}
	e.mu.Unlock()
	if ev.ready && e.current() == nil && ev.slot.alive() {
		e.publish(ev.slot)
		return nil
	}
	if !ev.ready {
		e.o.Logf("hub edge: external slot %s failed to start: %v", ev.slot.name, ev.err)
	}
	return e.kill(ev.slot)
}

func (e *edge) handleHold(h holdReq) error {
	// An external deploy stops its old container after Hold and before
	// SwitchSlot. Check the serving slot while it can still answer, except for
	// an explicit deployment: like the later switch phases, it may interrupt
	// work owned by the retiring slot. Planned and legacy holds send no
	// KindDeploy and keep the conservative idle gate.
	if old := e.current(); h.hold && e.o.ExternalSlots && old != nil && h.kind != KindDeploy {
		if err := e.checkIdle(old); err != nil {
			return err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if h.hold {
		e.holdLocked()
		if e.active != nil {
			e.active.released.Store(true)
		}
		return nil
	}
	if e.active == nil {
		return errors.New("cannot unhold: no active slot is serving")
	}
	e.active.released.Store(false)
	e.unholdLocked()
	return nil
}

func (e *edge) removeStandby(name string, target *proc) {
	e.mu.Lock()
	if e.standbys[name] == target {
		delete(e.standbys, name)
	}
	e.mu.Unlock()
}

func (e *edge) switchExternal(r switchReq) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	target := r.m.TargetSlot
	if target == "" {
		return errors.New("target slot name is required in external-slots mode")
	}
	e.mu.Lock()
	green := e.standbys[target]
	if green != nil && !green.alive() {
		delete(e.standbys, target)
		green = nil
	}
	e.mu.Unlock()
	if green == nil {
		return fmt.Errorf("standby slot %q is not registered", target)
	}
	r.progress("waiting standby")
	waitTimer := time.NewTimer(e.o.StandbyWait)
	defer waitTimer.Stop()
	select {
	case <-green.standbyCh:
	case <-waitTimer.C:
		e.removeStandby(target, green)
		return errors.Join(fmt.Errorf("standby slot %s did not complete self-check within %s", target, e.o.StandbyWait), e.kill(green))
	case <-e.ctx.Done():
		return e.ctx.Err()
	}
	if !green.standbyReady.Load() || !green.alive() {
		e.mu.Lock()
		reason := green.failReason
		if e.standbys[target] == green {
			delete(e.standbys, target)
		}
		e.mu.Unlock()
		if reason == "" {
			reason = "slot exited before becoming ready"
		}
		return errors.Join(fmt.Errorf("standby slot %s failed self-check: %s", target, reason), e.kill(green))
	}
	if old := e.current(); old != nil && r.m.Idle && r.m.Kind != KindDeploy {
		if err := e.checkIdle(old); err != nil {
			return err
		}
	}
	e.removeStandby(target, green)
	r.progress("handing over")
	e.hold()
	e.clearConfirm()
	if err := e.release(e.current()); err != nil {
		return errors.Join(err, e.kill(green))
	}
	e.setActive(nil)
	if err := e.activate(green, r.m.Controlled); err != nil {
		return fmt.Errorf("slot %s did not take over: %w", green.name, err)
	}
	e.publish(green)
	r.progress("serving")
	return nil
}

func validBinary(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%q is not an absolute path", path)
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not an executable file", path)
	}
	return nil
}

// proc tracks one slot, controlled over subprocess pipes or an external registration socket.
type proc struct {
	name, binary string
	image        os.FileInfo
	cmd          *exec.Cmd
	conn         net.Conn           // external control transport
	cancelRead   context.CancelFunc // unblocks a full external mailbox on forced close
	out          *lineWriter
	msgs         chan Msg // closed once the slot's pipe ends
	exited       chan struct{}
	reaped       chan struct{}
	confirmed    atomic.Bool      // decoded before exited closes, even when the mailbox is full
	failure      error            // first startup failure, readable once msgs closes
	controlBy    <-chan time.Time // supervisor grace after control EOF
	exitCode     int
	helloMu      sync.Mutex
	hello        Msg
	sockets      map[string]string      // port -> path
	found        map[string]os.FileInfo // path -> the file already there when the slot started (not its own)
	started      time.Time
	released     atomic.Bool // released or held ahead of an external stop
	standbyReady atomic.Bool
	standbyCh    chan struct{}
	failReason   string // under edge.mu
}

func (p *proc) setHello(m Msg) {
	p.helloMu.Lock()
	p.hello = m
	p.helloMu.Unlock()
}

func (p *proc) helloMsg() Msg {
	p.helloMu.Lock()
	defer p.helloMu.Unlock()
	return p.hello
}

func (p *proc) sendBy(m Msg, until time.Time) error {
	if w, ok := p.out.w.(interface{ SetWriteDeadline(time.Time) error }); ok {
		if err := w.SetWriteDeadline(until); err != nil {
			return err
		}
	}
	return p.out.send(m)
}

func (p *proc) alive() bool {
	if p.exited == nil {
		return false
	}
	select {
	case <-p.reaped:
		return false
	case <-p.exited:
		return false
	default:
		return true
	}
}

func (e *edge) slotSockets(name string) (sockets map[string]string, found map[string]os.FileInfo, env string) {
	sockets = make(map[string]string, len(e.o.Listeners))
	found = make(map[string]os.FileInfo)
	socks := make([]string, 0, len(e.o.Listeners))
	for _, ln := range e.o.Listeners {
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		path := filepath.Join(e.o.RunDir, "slot-"+name+"-"+port+".sock")
		sockets[port] = path
		if fi, err := os.Lstat(path); err == nil {
			found[path] = fi
		}
		socks = append(socks, port+"="+path)
	}
	return sockets, found, strings.Join(socks, ";")
}

func (e *edge) newExternalProc(req regReq) *proc {
	sockets, found, _ := e.slotSockets(req.m.Slot)
	ctx, cancel := context.WithCancel(e.ctx)
	p := &proc{name: req.m.Slot, conn: req.conn, cancelRead: cancel, out: &lineWriter{w: req.conn},
		hello: req.m, sockets: sockets, found: found, started: time.Now(), msgs: make(chan Msg, 16),
		exited: make(chan struct{}), standbyCh: make(chan struct{})}
	e.workers.Go(func() {
		defer close(p.exited)
		defer p.removeSockets()
		defer req.conn.Close()
		defer cancel()
		p.readControl(io.NopCloser(req.reader), ctx.Done())
	})
	return p
}

// spawn uses the name opposite the last serving slot so failed standbys cannot unlink its sockets.
func (e *edge) spawn(binary string, standby bool) (*proc, error) {
	return e.spawnWithHandover(binary, standby, "")
}

func (e *edge) spawnWithHandover(binary string, standby bool, handoverSpec string) (*proc, error) {
	name := "a"
	e.mu.Lock()
	if e.served == "a" {
		name = "b"
	}
	e.mu.Unlock()
	sockets, found, socks := e.slotSockets(name)
	p := &proc{name: name, binary: binary, msgs: make(chan Msg, 8), exited: make(chan struct{}),
		sockets: sockets, found: found}
	toSlotR, toSlotW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	fromSlotR, fromSlotW, err := os.Pipe()
	if err != nil {
		_ = toSlotR.Close()
		_ = toSlotW.Close()
		return nil, err
	}
	role := "active"
	if standby {
		role = "standby"
	}
	env := procs.ChildEnv(WithChildHandoverEnv(append(os.Environ(), EnvSlot+"="+name, EnvRole+"="+role, EnvSockets+"="+socks), handoverSpec))
	cmd := exec.Command(binary, e.o.Args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{toSlotR, fromSlotW}       // fds 3 and 4 (slot.go)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // its own group: what it started goes with it (kill)
	if e.canRefresh() {
		p.image, _ = os.Stat(binary)
	}
	if err = e.ctx.Err(); err == nil {
		err = cmd.Start()
	}
	_ = toSlotR.Close()
	_ = fromSlotW.Close()
	if err != nil {
		_ = toSlotW.Close()
		_ = fromSlotR.Close()
		return nil, err
	}
	p.cmd, p.out, p.started = cmd, &lineWriter{w: toSlotW}, time.Now()
	p.reaped = make(chan struct{})
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		p.readControl(fromSlotR, p.reaped)
	}()
	go func() {
		_ = cmd.Wait()
		p.exitCode = cmd.ProcessState.ExitCode()
		_ = toSlotW.Close()
		close(p.reaped) // releases a reader publishing to a retired mailbox
		// Drain final messages, even if a descendant still holds the pipe open.
		closeRead := time.AfterFunc(edgeWriteTimeout, func() { _ = fromSlotR.Close() })
		<-readDone
		closeRead.Stop()
		p.removeSockets()
		close(p.exited)
	}()
	e.o.Logf("hub edge: slot %s started (%s, %s, pid %d)", name, binary, role, cmd.Process.Pid)
	return p, nil
}

func (p *proc) readControl(r io.ReadCloser, reaped <-chan struct{}) {
	defer r.Close()
	out := p.msgs
	defer close(out)
	ready := false
	scanMsgs(r, func(m Msg) {
		if m.T == MsgReady {
			ready = true
		}
		if m.T == MsgFailed && p.failure == nil {
			p.failure = errors.New(m.Reason)
		}
		if m.T == MsgConfirmed {
			if !ready {
				return
			}
			p.confirmed.Store(true)
		}
		// Preserve a final ready/failed frame whenever the mailbox has room.
		select {
		case out <- m:
			return
		default:
		}
		select {
		case out <- m:
		case <-reaped:
		}
	})
}

// removeSockets preserves unchanged pre-existing files, including reused inodes with older timestamps.
func (p *proc) removeSockets() {
	for _, path := range p.sockets {
		now, err := os.Lstat(path)
		if err != nil {
			continue
		}
		if was, ok := p.found[path]; ok && os.SameFile(was, now) && was.ModTime().Equal(now.ModTime()) {
			continue
		}
		_ = os.Remove(path)
	}
}

var errSlotTimeout = errors.New("slot timed out")

// await records hello and waits for the requested phase, a failure, exit or deadline.
func (e *edge) await(p *proc, want string, within time.Duration) error {
	var deadline <-chan time.Time
	if within > 0 {
		deadline = time.After(within)
	}
	msgs := p.msgs
	var exited <-chan struct{}
	for {
		if err := e.ctx.Err(); err != nil {
			return err
		}
		select {
		case m, ok := <-msgs:
			if !ok {
				if p.failure != nil {
					return p.failure
				}
				msgs, exited = nil, p.exited
				continue
			}
			switch m.T {
			case MsgHello:
				p.setHello(m)
			case MsgFailed:
				return errors.New(m.Reason)
			}
			if m.T == want {
				return nil
			}
		case <-exited:
			return fmt.Errorf("it exited (code %d)", p.exitCode)
		case <-deadline:
			return fmt.Errorf("no %s within %s: %w", want, within, errSlotTimeout)
		case <-e.ctx.Done():
			return e.ctx.Err()
		}
	}
}

func (e *edge) awaitActivation(p *proc, controlled bool, err error) error {
	if err == nil {
		within := e.o.ActivateWait
		if controlled {
			within = max(within, ControlledActivateWait)
		}
		err = e.await(p, MsgReady, within)
	}
	if err == nil {
		return nil
	}
	if e.ctx.Err() != nil {
		return errors.Join(e.ctx.Err(), e.release(p))
	}
	if e.o.ClaimActivationRollback != nil {
		if blocked := e.o.ClaimActivationRollback(p.helloMsg().Build, controlled); blocked != nil {
			if errors.Is(err, errSlotTimeout) {
				// The candidate owns the commit boundary. Hold traffic until it reports readiness or exits.
				e.o.Logf("hub edge: slot %s is still activating and rollback is blocked: %v", p.name, blocked)
				err = e.await(p, MsgReady, 0)
				if err == nil {
					return nil
				}
			}
			// A failure frame or pipe closure is not evidence of process exit.
			// Only an explicit shutdown may release the candidate across this fence.
			select {
			case <-p.exited:
				return errors.Join(errUpdateRecovery, err, blocked)
			case <-e.ctx.Done():
				return errors.Join(e.ctx.Err(), e.release(p))
			}
		}
	}
	return errors.Join(err, e.kill(p))
}

// kill ends p and what it started, at once.
func (e *edge) kill(p *proc) error {
	if p == nil {
		return nil
	}
	// The process waiter resolves races between signaling an exiting group and reaping it.
	var signalErr error
	if p.alive() {
		if p.conn != nil {
			p.cancelRead()
			signalErr = p.conn.Close()
		} else if p.cmd != nil && p.cmd.Process != nil {
			signalErr = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	select {
	case <-p.exited:
		return nil
	case <-time.After(e.o.ReleaseWait):
		return errors.Join(fmt.Errorf("%w: slot %s has not been reaped", errUpdateRecovery, p.name), signalErr)
	}
}

// release includes the control write in the graceful shutdown budget.
func (e *edge) release(p *proc) error {
	if p == nil {
		return nil
	}
	until := time.Now().Add(e.o.ReleaseWait)
	if p.alive() {
		p.released.Store(true)
		if err := p.sendBy(Msg{T: MsgRelease}, until); err != nil {
			e.o.Logf("hub edge: releasing slot %s: %v", p.name, err)
		}
	}
	select {
	case <-p.exited:
		return nil
	case <-time.After(time.Until(until)):
		if err := e.kill(p); err != nil {
			e.o.Logf("hub edge: slot %s did not stop within %s: %v", p.name, e.o.ReleaseWait, err)
			return err
		}
		if p.cmd != nil && p.cmd.ProcessState != nil && p.cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() == syscall.SIGKILL {
			e.o.Logf("hub edge: slot %s did not stop within %s: killed", p.name, e.o.ReleaseWait)
		}
		return nil
	}
}

// startServing publishes a cold slot only after admission and readiness.
func (e *edge) startServing(binary string) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	target := e.rollback
	if target != nil {
		binary = target.Binary
	}
	var controlled bool
	if e.o.AdmitStart != nil {
		var err error
		controlled, err = e.o.AdmitStart(binary)
		if err != nil {
			return fmt.Errorf("%w: %w", errUpdateRecovery, err)
		}
	}
	handoverSpec := ""
	if target != nil {
		handoverSpec = ChildHandoverEnv(target.HandoverGen, target.HandoverTakeBack)
	}
	p, err := e.spawnWithHandover(binary, target != nil, handoverSpec)
	if err != nil {
		return err
	}
	if target != nil {
		if err := e.preflight(p, target.Expect); err != nil {
			return err
		}
		err = e.activate(p, controlled)
	} else {
		err = e.awaitActivation(p, controlled, nil)
	}
	if err != nil {
		return err
	}
	e.publish(p)
	return nil
}

// preflight checks identity while the standby still needs permission to activate.
func (e *edge) preflight(p *proc, expect int64) error {
	err := e.await(p, MsgHello, e.o.StandbyWait)
	if err == nil {
		h := p.helloMsg()
		if h.Proto < 1 {
			err = errors.New("it does not speak the edge's protocol")
		} else if expect != 0 && h.Build != expect {
			err = fmt.Errorf("it is build %d, not %d", h.Build, expect)
		}
	}
	if err == nil {
		err = e.await(p, MsgStandby, e.o.StandbyWait)
	}
	if err != nil {
		return errors.Join(err, e.kill(p), e.ctx.Err())
	}
	return nil
}

const idleCheckWait = 5 * time.Second

// checkIdle asks the requesting active slot one last time whether it is still idle before releasing it.
func (e *edge) checkIdle(p *proc) error {
	if p == nil {
		return ErrBusy
	}
	if p.msgs == nil {
		return fmt.Errorf("slot %s control pipe is closed", p.name)
	}
	e.idleSeq++
	seq := e.idleSeq
	wait := min(e.o.ReleaseWait, idleCheckWait)
	if err := p.sendBy(Msg{T: MsgAskIdle, Seq: seq}, time.Now().Add(min(edgeWriteTimeout, wait))); err != nil {
		return fmt.Errorf("ask slot %s idle: %w", p.name, err)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case m, ok := <-p.msgs:
			if !ok {
				p.msgs = nil
				if p.controlBy == nil {
					p.controlBy = time.After(e.o.ReleaseWait)
				}
				return fmt.Errorf("slot %s closed its control pipe during idle check", p.name)
			}
			switch m.T {
			case MsgIdle:
				if m.Seq != seq {
					continue
				}
				if !m.OK {
					if m.Reason != "" {
						return fmt.Errorf("%w: %s", ErrBusy, m.Reason)
					}
					return ErrBusy
				}
				if !m.NativeIdle {
					return fmt.Errorf("%w: slot %s does not support native idle checks", ErrBusy, p.name)
				}
				return nil
			case MsgConfirmed:
				e.confirm(p)
			}
		case <-p.exited:
			return fmt.Errorf("slot %s exited during idle check", p.name)
		case <-timer.C:
			return fmt.Errorf("%w: slot %s did not answer idle check within %s", ErrBusy, p.name, wait)
		case <-e.ctx.Done():
			return e.ctx.Err()
		}
	}
}

func (e *edge) activate(p *proc, controlled bool) error {
	if err := e.ctx.Err(); err != nil {
		return errors.Join(err, e.kill(p))
	}
	return e.awaitActivation(p, controlled, p.sendBy(Msg{T: MsgActivate}, time.Now().Add(edgeWriteTimeout)))
}

func (e *edge) publish(p *proc) {
	e.setActive(p)
	h := p.helloMsg()
	slot := "slot"
	if p.conn != nil {
		slot = "external slot"
	}
	e.o.Logf("hub edge: %s %s serving (%s, build %d)", slot, p.name, h.Version, h.Build)
}

// slotPipes are the fds the edge passed (ExtraFiles), made close-on-exec: the nodes, plugins and agents the slot
// starts must not hold the edge's pipes open (the edge would never see this slot go away).
func slotPipes() (*os.File, *os.File, error) {
	syscall.CloseOnExec(slotReadFD)
	syscall.CloseOnExec(slotWriteFD)
	return os.NewFile(slotReadFD, "edge-in"), os.NewFile(slotWriteFD, "edge-out"), nil
}
