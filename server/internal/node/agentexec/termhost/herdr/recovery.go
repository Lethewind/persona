// Bounded self-recovery for a stale classic herdr server that answers
// pane_not_found on a fresh start (#19711). The node's start wrapper owns the
// pane_not_found gate, the secret-ticket and named-session exemptions, the
// localized refusal and the resync around a recycle; the Starter decides who
// recycles the server, and lets everyone else wait for that verdict.

package herdr

import (
	"context"
	"errors"
	"time"
)

// RecycleCooldown bounds how often one server is recycled for pane_not_found.
// The first recycle is immediate; a repeat inside the window assumes a recycle
// already happened and lets the start retry against the recovered server.
const RecycleCooldown = 30 * time.Second

// recycleRestartWait is how long a recent-recycle path waits for the socket to
// answer before giving up.
const recycleRestartWait = 15 * time.Second

// recyclePollInterval is the liveness poll interval while waiting.
const recyclePollInterval = 100 * time.Millisecond

// RecoveryWait bounds a whole recovery. It is detached from the caller's
// cancellation: a hub that gave up waiting must not leave herdr half-recycled.
const RecoveryWait = 30 * time.Second

// Recycle claims the one recycle of the server on sock. A caller that gets
// finish stops and restarts the server and reports how that went, once. Without
// finish there is nothing to recycle: err is the verdict of the recycle that was
// in flight, or nil once the server recycled within cooldown answers, and the
// start may be retried.
func (s *Starter) Recycle(ctx context.Context, sock string, cooldown time.Duration, logf func(format string, args ...any)) (finish func(error), err error) {
	s.Lock()
	if flight := s.recycle; flight != nil {
		s.Unlock()
		logf("herdr pane recovery: a recycle is already in flight; waiting for it before retrying the start")
		select {
		case <-flight.Done():
			return nil, flight.Err()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if last := s.lastRecycle; !last.IsZero() && time.Since(last) < cooldown {
		s.Unlock()
		logf("herdr pane recovery: a recycle happened within %s; waiting for the server and retrying the start", cooldown)
		return nil, awaitRecycled(ctx, sock)
	}
	flight := newRecycleFlight()
	s.recycle = flight
	s.Unlock()
	return func(err error) {
		flight.SetErr(err)
		s.Lock()
		if err == nil {
			s.MarkRecycle(time.Now().UTC())
		}
		if s.recycle == flight {
			s.recycle = nil
		}
		s.Unlock()
		flight.Finish()
	}, nil
}

// awaitRecycled waits for a server recycled a moment ago to answer.
func awaitRecycled(ctx context.Context, sock string) error {
	deadline := time.Now().Add(recycleRestartWait)
	for time.Now().Before(deadline) {
		if answers(ctx, sock) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(recyclePollInterval):
		}
	}
	return errors.New("herdr pane recovery: recycled server did not answer within 15s")
}
