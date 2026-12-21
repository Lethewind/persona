package node

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ResidentReload drains admitted RPCs while Attach is still serving. Only the final exec closes existing
// connections; conversations that are not runner-hosted (and therefore cannot be handed over) are reaped before
// that transport gap begins. Runner-hosted sessions are handed over by the exit handover state machine instead.
type ResidentReload struct {
	mu                    sync.Mutex
	active                int
	paused                bool
	headlessPaused        bool // controlled by manager sessions.list update_handoff (SetHeadlessPaused)
	prepareHeadlessPaused bool // controlled by Prepare during bounded handoff drain
	preparing             bool // true while Prepare is actively waiting to reload
	grace                 time.Duration
	graceSet              bool
	idle                  chan struct{}
	peers                 map[*rpc.Peer]residentReloadPeer
	servingPeer           *rpc.Peer // peer that has served node.configure or sessions.list
	servingGen            uint64    // increases once per such peer, not on later calls
	servingCond           *sync.Cond
	logger                *log.Logger
	draining              *proto.NodeUpdateDraining
	preflight             nodekit.PreflightSlot
	bundleMu              sync.Mutex
	bundleExit            func()
	bundleParked          bool
	bundleParkToken       string
	bundleParkGen         uint64
	bundleParkTimer       *time.Timer
}

func (r *ResidentReload) enter() (func(), error) {
	if r == nil {
		return func() {}, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused {
		return nil, &rpc.Error{Code: nodeproto.CodeRestarting, Message: nodeproto.CodeRestarting}
	}
	if r.active == 0 {
		r.idle = make(chan struct{})
	}
	r.active++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.active--
		if r.active == 0 {
			close(r.idle)
		}
	}, nil
}

func (r *ResidentReload) enterHeadless() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused || r.headlessPaused || r.prepareHeadlessPaused {
		return &rpc.Error{Code: nodeproto.CodeRestarting, Message: nodeproto.CodeRestarting}
	}
	return nil
}

// terminalOutputPaused refuses new readers once a reload has frozen RPC admission.
func (r *ResidentReload) terminalOutputPaused() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused
}

// admitted is the number of RPCs admitted and not yet finished (0 without a resident reload).
func (r *ResidentReload) admitted() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active
}

// SetLogger routes reload wait diagnostics to logger instead of the process default logger.
func (r *ResidentReload) SetLogger(logger *log.Logger) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.logger = logger
	r.mu.Unlock()
}

func (r *ResidentReload) logf(format string, args ...any) {
	r.mu.Lock()
	logger := r.logger
	r.mu.Unlock()
	if logger != nil {
		logger.Printf(format, args...)
	} else {
		log.Printf(format, args...)
	}
}

// Preparing reports whether Prepare is currently waiting to drain and restart the resident node.
func (r *ResidentReload) Preparing() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.preparing
}

// SetHeadlessPaused controls only new external assistant turns. Other RPCs and recovery of an admitted turn continue.
func (r *ResidentReload) SetHeadlessPaused(paused bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.headlessPaused = paused
	r.mu.Unlock()
}

// SetGrace sets the next Prepare's admission grace. Zero preserves the indefinite natural-idle wait.
func (r *ResidentReload) SetGrace(grace time.Duration) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.grace, r.graceSet = grace, true
	r.mu.Unlock()
}

// SetTestPeer registers p the way a serving connection does, so another package's test can
// mark that connection as serving. Production uses peer from the node's own serve loop.
func (r *ResidentReload) SetTestPeer(p *rpc.Peer) {
	r.peer(p, func() {})
}

type residentReloadPeer struct {
	disconnect   func()
	revokeOutput func()
}

func (r *ResidentReload) peer(p *rpc.Peer, disconnect func(), revokeOutput ...func()) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.peers == nil {
		r.peers = map[*rpc.Peer]residentReloadPeer{}
	}
	if disconnect != nil {
		entry := residentReloadPeer{disconnect: disconnect}
		if len(revokeOutput) != 0 {
			entry.revokeOutput = revokeOutput[0]
		}
		r.peers[p] = entry
		r.preflight.Replay(context.Background(), p)
		return
	}
	delete(r.peers, p)
	if r.servingPeer == p {
		r.servingPeer = nil
		if r.servingCond != nil {
			r.servingCond.Broadcast()
		}
	}
}

func (r *ResidentReload) servingCondLocked() *sync.Cond {
	if r.servingCond == nil {
		r.servingCond = sync.NewCond(&r.mu)
	}
	return r.servingCond
}

// MarkServing records that this peer has served node.configure or sessions.list.
// A deployment handover whose acknowledgement was dropped waits for that before
// it asks again. Another call on the same peer is still the same connection.
func (r *ResidentReload) MarkServing(p *rpc.Peer) {
	if r == nil || p == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.peers[p]; !ok || r.servingPeer == p {
		return
	}
	r.servingPeer = p
	r.servingGen++
	if r.servingCond != nil {
		r.servingCond.Broadcast()
	}
}

// ServingGen is how many hub connections have reached node.configure or sessions.list.
func (r *ResidentReload) ServingGen() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.servingGen
}

// ServingAfter reports a connection that started serving after gen and is still the serving peer.
func (r *ResidentReload) ServingAfter(gen uint64) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.servingGen > gen && r.servingPeer != nil
}

// WaitServingAfter blocks until a hub connection newer than gen is serving, or ctx ends.
func (r *ResidentReload) WaitServingAfter(ctx context.Context, gen uint64) error {
	if r == nil {
		return errors.New("resident reload is not configured")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cond := r.servingCondLocked()
	stop := context.AfterFunc(ctx, func() { cond.Broadcast() })
	defer stop()
	for r.servingGen <= gen || r.servingPeer == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		cond.Wait()
	}
	return nil
}

// HandoverAckAbandoned reports an acknowledgement that failed because the hub
// connection closed or the one-second ack timed out. Canceling the process is not that case.
func HandoverAckAbandoned(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, rpc.ErrClosed) {
		return true
	}
	var wire *rpc.Error
	if errors.As(err, &wire) {
		return wire.Message == rpc.ErrClosed.Error()
	}
	return err.Error() == rpc.ErrClosed.Error()
}

func (n *Node) SetResidentReload(r *ResidentReload) { n.reload = r }

func (r *ResidentReload) Resume() {
	r.mu.Lock()
	r.paused = false
	r.prepareHeadlessPaused = false
	r.mu.Unlock()
}

// Prepare is the pre-execution step of a resident reload or update. It waits, bounded by the handoff grace, for
// admitted RPCs to finish so the replacement does not switch the process image mid-RPC, then pauses admission so new
// work gets node_restarting during the exec gap. It never waits for an answering turn or a background task: every
// session runs in a detached session host and the exit handover (ArmRunnerHandover plus assistantKeeper.stopAll)
// hands busy conversations to the replacement mid-turn. Conversations this process still owns directly (no runner
// or not handover-capable) are stopped here as before; runner-hosted, registered sessions are left for the exit
// handover. A pre-transfer headless pause (SetHeadlessPaused) stays in force until the manager clears it.
func (r *ResidentReload) Prepare(ctx context.Context) error {
	r.mu.Lock()
	grace, graceSet := r.grace, r.graceSet
	r.preparing = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.preparing = false
		r.mu.Unlock()
	}()
	if !graceSet {
		grace = time.Duration(proto.DefaultNodeUpdateHandoffGraceSeconds) * time.Second
	}
	// grace == 0 is the documented "wait indefinitely for admitted work to drain" contract: the legacy deployment
	// path passes HandoffGraceSeconds: 0 and relies on Prepare not switching while an RPC is in flight. Only a
	// positive grace bounds the drain; a zero grace waits until active reaches zero or the context ends.
	var deadline time.Time
	if grace > 0 {
		deadline = time.Now().Add(grace)
	}
	for {
		if err := ctx.Err(); err != nil {
			r.Resume()
			return err
		}
		r.mu.Lock()
		ready := r.active == 0
		expired := !deadline.IsZero() && !time.Now().Before(deadline)
		if ready || expired {
			// Freeze admission atomically with the drain check: an RPC entering between observing active==0 and
			// pausing would be counted and then cut by the exec. enter/enterHeadless take the same lock and see
			// paused/prepareHeadlessPaused before incrementing active.
			r.paused = true
			r.prepareHeadlessPaused = true
			var revokes []func()
			for _, peer := range r.peers {
				if peer.revokeOutput != nil {
					revokes = append(revokes, peer.revokeOutput)
				}
			}
			r.mu.Unlock()
			for _, revoke := range revokes {
				revoke()
			}
			break
		}
		idle := r.idle
		r.mu.Unlock()
		var timer *time.Timer
		if !deadline.IsZero() {
			timer = time.NewTimer(min(time.Until(deadline), 200*time.Millisecond))
		} else {
			timer = time.NewTimer(200 * time.Millisecond) // grace 0: poll until the admitted RPCs drain
		}
		select {
		case <-idle:
			timer.Stop()
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			r.Resume()
			return ctx.Err()
		}
	}
	var procs []*assistantProc
	liveAssistants.Range(func(key, _ any) bool {
		p := key.(*assistantProc)
		if p.handoverCapable() && p.registered() {
			return true // handed to the next node process at the exit (assistantKeeper.stopAll)
		}
		procs = append(procs, p)
		return true
	})
	stopAndWait(procs)
	if err := ctx.Err(); err != nil {
		r.Resume()
		return err
	}
	return nil
}

// SetUpdateDraining records the committed update transaction currently waiting for idle handover,
// or clears it when id is empty.
func (r *ResidentReload) SetUpdateDraining(id, target string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if id == "" {
		r.draining = nil
	} else {
		r.draining = &proto.NodeUpdateDraining{ID: proto.NodeUpdateID(id), Target: target}
	}
	r.mu.Unlock()
}

// UpdateDraining returns a copy of the active committed update waiting for idle handover, or nil.
func (r *ResidentReload) UpdateDraining() *proto.NodeUpdateDraining {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.draining == nil {
		return nil
	}
	cp := *r.draining
	return &cp
}

// ReportUpdateDraining records draining state and notifies connected peers without stalling the reload worker.
func (r *ResidentReload) ReportUpdateDraining(ctx context.Context, id, target string) {
	if r == nil || id == "" {
		return
	}
	draining := proto.NodeUpdateDraining{ID: proto.NodeUpdateID(id), Target: target}
	r.mu.Lock()
	r.draining = &draining
	r.preflight.Clear()
	peers := make([]*rpc.Peer, 0, len(r.peers))
	for peer := range r.peers {
		peers = append(peers, peer)
	}
	r.mu.Unlock()
	for _, peer := range peers {
		go func(p *rpc.Peer) {
			send, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			_ = p.NotifyContext(send, nodeproto.EventUpdateDraining, draining)
		}(peer)
	}
}

func (r *ResidentReload) Announce(ctx context.Context) error {
	r.mu.Lock()
	var peers []*rpc.Peer
	for peer := range r.peers {
		peers = append(peers, peer)
	}
	var params map[string]any
	if r.draining != nil && r.draining.ID != "" {
		params = map[string]any{"id": string(r.draining.ID)}
		if r.draining.Target != "" {
			params["target"] = r.draining.Target
		}
	} else {
		params = map[string]any{}
	}
	r.mu.Unlock()
	for _, peer := range peers {
		err := r.exchange(ctx, peer, func() error {
			return peer.NotifyContext(ctx, nodeproto.EventRestarting, params)
		})
		if errors.Is(err, rpc.ErrClosed) {
			continue
		}
		if err != nil {
			return fmt.Errorf("send %s: %w", nodeproto.EventRestarting, err)
		}
		// The ordered request fences the announcement and drains manager calls before the old node closes.
		if err := r.exchange(ctx, peer, func() error {
			return peer.Call(ctx, "state.load", map[string]bool{"restart_barrier": true}, nil)
		}); err != nil && !errors.Is(err, rpc.ErrClosed) {
			return fmt.Errorf("restart barrier state.load: %w", err)
		}
	}
	return nil
}

// ReportUpdatePreflightFailure lets the manager stop waiting for a replacement while the current node keeps serving.
func (r *ResidentReload) ReportUpdatePreflightFailure(ctx context.Context, id string, err error) {
	failure := r.preflight.Store(id, err)
	r.mu.Lock()
	defer r.mu.Unlock()
	for peer := range r.peers {
		go r.preflight.Send(ctx, peer, failure)
	}
}

// exchange also bounds an already-started write. Aborting an unconfirmed announcement must close the physical
// connection: a queued or partially written control message must not arrive later and suspend a surviving manager.
func (r *ResidentReload) exchange(ctx context.Context, peer *rpc.Peer, send func() error) error {
	done := make(chan error, 1)
	go func() { done <- send() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		r.mu.Lock()
		disconnect := r.peers[peer].disconnect
		r.mu.Unlock()
		peer.Close(err)
		if disconnect != nil {
			disconnect()
		}
	}
	return err
}

func (r *ResidentReload) CancelAnnouncement() {
	r.mu.Lock()
	var peers []*rpc.Peer
	for peer := range r.peers {
		peers = append(peers, peer)
	}
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, peer := range peers {
		_ = r.exchange(ctx, peer, func() error {
			return peer.Call(ctx, "state.load", map[string]bool{"restart_barrier": false}, nil)
		})
	}
}
