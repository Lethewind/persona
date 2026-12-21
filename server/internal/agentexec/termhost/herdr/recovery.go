// Bounded self-recovery for a stale classic herdr server that answers
// pane_not_found on a fresh start (#19711). The node's start wrapper owns the
// pane_not_found gate, the secret-ticket and named-session exemptions and the
// localized refusal; this core owns the resync + one serialized, cooldown-rate
// limited server recycle and the bounded wait for the restarted socket. The
// Node supplies the inventory refresh, server stop/restart and probe seams
// through RecoveryDeps and the Starter state machine already in this package.
// Faithful move; ordering and timings unchanged.

package herdr

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// RecycleCooldown bounds how often one server is recycled for pane_not_found.
// The first recycle is immediate; a repeat inside the window assumes a recycle
// already happened and lets the start retry against the recovered server.
const RecycleCooldown = 30 * time.Second

// RecycleRestartWait is how long a recent-recycle path waits for the socket to
// answer before giving up.
const RecycleRestartWait = 15 * time.Second

// RecyclePollInterval is the liveness poll interval while waiting.
const RecyclePollInterval = 100 * time.Millisecond

// RecoveryHost is the classic herdr server surface recovery recycles.
type RecoveryHost interface {
	RecycleSocket() string
	RecycleStop(ctx context.Context) error
}

// RecoveryDeps supplies the node-owned inventory, start and probe seams.
type RecoveryDeps interface {
	Logf(format string, args ...any)
	// StrictRefresh resyncs the node inventory from a fresh host snapshot.
	StrictRefresh(ctx context.Context, h RecoveryHost) error
	// StartServer starts the classic server for h after a stop.
	StartServer(ctx context.Context, h RecoveryHost, why string) error
	// Alive reports whether the socket answers (the node's replaceable dial seam).
	Alive(ctx context.Context, sock string) bool
}

// RecoverStartPane performs the resync + one serialized server recycle after a
// pane_not_found start failure. It returns nil when the start may be retried
// (recycle done, or a cooldown recycle already in flight/done); a non-nil error
// means recovery could not recycle and the caller surfaces the refusal.
func RecoverStartPane(d RecoveryDeps, ctx context.Context, s *Starter, h RecoveryHost, cooldown time.Duration) error {
	// Bounded, detached from the caller's cancellation: a hub that gave up
	// waiting must not leave the node's herdr half-recycled.
	rcctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	// 1. Resync the node's own inventory from a guaranteed-fresh snapshot.
	// A failure here is logged but does not block the recycle, the actual fix.
	if err := d.StrictRefresh(rcctx, h); err != nil {
		d.Logf("herdr pane recovery: strict inventory refresh failed: %v", err)
	}

	// 2. One rate-limited, serialized recycle of the classic server.
	s.Lock()
	if flight := s.Recycle(); flight != nil {
		s.Unlock()
		d.Logf("herdr pane recovery: a recycle is already in flight; waiting for it before retrying the start")
		select {
		case <-flight.Done():
			return flight.Err()
		case <-rcctx.Done():
			return rcctx.Err()
		}
	}
	if last := s.LastRecycle(); !last.IsZero() && time.Since(last) < cooldown {
		s.Unlock()
		d.Logf("herdr pane recovery: a recycle happened within %s; waiting for the server and retrying the start", cooldown)
		deadline := time.Now().Add(RecycleRestartWait)
		for time.Now().Before(deadline) {
			if d.Alive(rcctx, h.RecycleSocket()) {
				return nil
			}
			select {
			case <-rcctx.Done():
				return rcctx.Err()
			case <-time.After(RecyclePollInterval):
			}
		}
		return errors.New("herdr pane recovery: recycled server did not answer within 15s")
	}
	flight := NewRecycleFlight()
	s.SetRecycle(flight)
	s.Unlock()

	recycleErr := errors.New("herdr pane recovery aborted")
	defer func() {
		flight.SetErr(recycleErr)
		s.Lock()
		if recycleErr == nil {
			s.MarkRecycle(time.Now().UTC())
		}
		if s.Recycle() == flight {
			s.SetRecycle(nil)
		}
		s.Unlock()
		flight.Finish()
	}()

	if err := h.RecycleStop(rcctx); err != nil {
		recycleErr = fmt.Errorf("stop the degraded herdr server: %w", err)
		return recycleErr
	}
	d.Logf("herdr pane recovery: stopped the degraded server on %s for #19711; restarting it", h.RecycleSocket())
	if err := d.StartServer(rcctx, h, "pane_not_found start recovery (#19711)"); err != nil {
		recycleErr = fmt.Errorf("restart herdr after pane_not_found: %w", err)
		return recycleErr
	}
	// Resync again against the restarted server; best effort.
	if err := d.StrictRefresh(rcctx, h); err != nil {
		d.Logf("herdr pane recovery: post-restart inventory refresh failed: %v", err)
	}
	d.Logf("herdr pane recovery: herdr server is back on %s; the start will be retried", h.RecycleSocket())
	recycleErr = nil
	return nil
}
