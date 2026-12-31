package logicalhistory

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/db"
	"sync"
	"time"
)

// Execution leases (#18578). A logical conversation's execution authority used to be a FOR SHARE transaction held
// open across the node RPC (and, for cards, across a person's approval), which pinned a pool connection and let any
// MaxConns concurrent callers deadlock the pool. Now every path is:
//
//  1. a short transaction checks the route and epoch and records a lease, and commits (no connection is kept);
//  2. the node RPC runs with no transaction, under a PhysicalCtx made from the lease;
//  3. a short transaction settles by compare-and-set on the epoch, and the lease is released.
//
// A live lease blocks a switch, an activation and any epoch change in the database itself (triggers of migration
// 20261130180000), so a manager from before this change is fenced too. Deletion always wins: the lease cascades away
// and the holder's settlement fails closed. A held lease is renewed by a heartbeat; when renewal finds it gone the
// execution context is cancelled.

const (
	// LogicalLeaseTTL bounds a lease whose holder died: a switch waits at most this long for it.
	LogicalLeaseTTL = 60 * time.Second
	// logicalLeaseRenewEvery keeps a live holder's lease well ahead of its expiry.
	logicalLeaseRenewEvery = LogicalLeaseTTL / 3
	// LogicalLeaseOpTimeout bounds each short lease transaction, whatever the caller's context.
	LogicalLeaseOpTimeout = 5 * time.Second
)

// ErrLogicalLeaseLost cancels an execution whose lease is gone (its conversation was deleted or it expired).
var ErrLogicalLeaseLost = errors.New("logical conversation execution lease lost")

// HeldLease is one execution lease this manager holds. ctx is the caller's context, cancelled when the lease is lost.
type HeldLease struct {
	st     LogicalConversationStore
	lease  *db.ConversationLease
	ctx    context.Context
	cancel context.CancelCauseFunc
	stop   chan struct{}
	done   chan struct{}
	clock  leaseClock
}

func (c *Component) leaseHolder() string {
	if c.devices.Epoch() == "" {
		return "manager"
	}
	return "manager:" + c.devices.Epoch()
}

// AcquireLogicalLease takes an execution lease at epoch and starts its heartbeat. The returned conversation is the
// one the lease was granted against; callers act on it, never on an earlier read.
func (s *Component) AcquireLogicalLease(ctx context.Context, st LogicalConversationStore, machine, session string, epoch int64, kind db.ConversationLeaseKind, purpose, input string, drained bool) (*HeldLease, *db.LogicalConversation, error) {
	started := time.Now()
	short, cancel := context.WithTimeout(ctx, LogicalLeaseOpTimeout)
	lease, c, err := st.AcquireConversationLease(short, db.ConversationLeaseRequest{
		Machine: machine, Session: session, Epoch: epoch, Kind: kind, Holder: s.leaseHolder(),
		Purpose: purpose, InputMsgID: input, TTL: LogicalLeaseTTL, RequireDrained: drained,
	})
	cancel()
	if err != nil {
		return nil, nil, err
	}
	execCtx, stopExec := context.WithCancelCause(ctx)
	h := &HeldLease{st: st, lease: lease, ctx: execCtx, cancel: stopExec, stop: make(chan struct{}), done: make(chan struct{})}
	h.clock.extendTo(started, lease.ExpiresAt)
	go h.heartbeat()
	return h, c, nil
}

func (h *HeldLease) heartbeat() {
	defer close(h.done)
	tick := time.NewTicker(logicalLeaseRenewEvery)
	defer tick.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-h.ctx.Done():
			return
		case <-tick.C:
		}
		started := time.Now()
		renew, cancel := context.WithTimeout(context.WithoutCancel(h.ctx), LogicalLeaseOpTimeout)
		exp, err := h.st.RenewConversationLease(renew, h.lease, LogicalLeaseTTL)
		cancel()
		if err == nil {
			h.clock.extendTo(started, exp)
		}
		if errors.Is(err, db.ErrConversationLeaseLost) || err != nil && !h.clock.valid(time.Now().Add(logicalLeaseRenewEvery)) {
			// Gone, or about to expire unrenewed: whoever acts next must not find this holder still sending.
			h.cancel(ErrLogicalLeaseLost)
			return
		}
	}
}

// Release stops the heartbeat and deletes the lease. It runs on a context of its own: a cancelled caller still
// lets go, so a switch never waits out the TTL for a holder that finished.
func (h *HeldLease) Release() {
	if h == nil {
		return
	}
	select {
	case <-h.stop:
		return
	default:
		close(h.stop)
	}
	<-h.done
	ctx, cancel := context.WithTimeout(context.WithoutCancel(h.ctx), LogicalLeaseOpTimeout)
	defer cancel()
	_ = h.st.ReleaseConversationLease(ctx, h.lease)
	h.cancel(nil)
}

// ValidNow reports whether the lease is neither lost nor past its local deadline (a GC pause longer than the TTL
// ends it here even before the heartbeat runs again).
func (h *HeldLease) ValidNow() bool {
	return !h.lost() && h.clock.valid(time.Now())
}

// lost reports whether the lease was lost during the execution.
func (h *HeldLease) lost() bool {
	return errors.Is(context.Cause(h.ctx), ErrLogicalLeaseLost)
}

// CheckLogicalEpoch authenticates a call against the conversation's current epoch in one short read and holds
// nothing afterwards (tools, cards and answers whose fence is the pending card or a send's lease).
func CheckLogicalEpoch(ctx context.Context, st LogicalConversationStore, machine, session string, epoch int64) (*db.LogicalConversation, error) {
	short, cancel := context.WithTimeout(ctx, LogicalLeaseOpTimeout)
	defer cancel()
	return st.CheckConversationEpoch(short, machine, session, epoch)
}

// leaseClock is the holder's local view of its lease: a monotonic deadline a GC pause cannot stretch. It is set from
// the local clock at the start of each acquire or renewal, which is never later than the database's expiry.
type leaseClock struct {
	mu    sync.Mutex
	until time.Time
}

func (c *leaseClock) extend(from time.Time) { c.extendTo(from, time.Time{}) }

func (c *leaseClock) extendTo(from, expiresAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := from.Add(LogicalLeaseTTL - LogicalLeaseOpTimeout)
	if !expiresAt.IsZero() && expiresAt.Before(t) {
		t = expiresAt
	}
	if t.After(c.until) {
		c.until = t
	}
}

func (c *leaseClock) valid(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Before(c.until)
}

// LeaseCtx is the context a leased call runs under, cancelled when the lease is lost.
func (h *HeldLease) LeaseCtx() context.Context { return h.ctx }

// LeaseEpoch is the epoch the lease was granted at.
func (h *HeldLease) LeaseEpoch() int64 { return h.lease.Epoch }
