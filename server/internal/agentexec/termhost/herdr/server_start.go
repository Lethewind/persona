// Classic herdr server start orchestration: the probe-then-lock-then-launch
// sequence that starts the detached server only when its socket is absent. The
// node keeps the replaceable dial/binary/launch seams (tests swap the package
// vars) and the platform flock; this core owns the ordered, double-checked
// state machine and the Starter bookkeeping. Faithful move; ordering unchanged.

package herdr

import (
	"context"
	"fmt"
	"path/filepath"
	"time"
)

// StartDeps supplies the live node seams for starting one classic server.
type StartDeps interface {
	Logf(format string, args ...any)
	// Probe distinguishes a live server from an absent/inconclusive listener.
	Probe(ctx context.Context, sock string) (running, known bool)
	MkdirAll(dir string) error
	LockDir(dir string) (unlock func(), err error)
	FindBinary(ctx context.Context, configuredBin string) string
	Launch(ctx context.Context, bin, sock string) (<-chan error, error)
	WaitReady(ctx context.Context, sock string, exited <-chan error) error
	SessionNote(session string) string
}

// StartServer starts herdr's server unless it already answers or its probe
// timed out (busy), serialized by the starter lock and the config-dir flock.
// bin is the host's configured binary; session is the named-session suffix.
func StartServer(d StartDeps, ctx context.Context, s *Starter, sock, bin, session, why string) error {
	if running, known := d.Probe(ctx, sock); running {
		return nil
	} else if !known {
		d.Logf("herdr: probe timed out on %s (%s); leaving server alone", sock, why)
		return ErrBusy
	}
	s.Lock()
	defer s.Unlock()
	if running, known := d.Probe(ctx, sock); running {
		return nil
	} else if !known {
		d.Logf("herdr: probe timed out on %s (%s); leaving server alone", sock, why)
		return ErrBusy
	}
	dir := filepath.Dir(sock)
	if err := d.MkdirAll(dir); err != nil {
		return fmt.Errorf("herdr: %w", err)
	}
	unlock, err := d.LockDir(dir)
	if err != nil {
		return fmt.Errorf("herdr: lock %s: %w", dir, err)
	}
	defer unlock()
	if running, known := d.Probe(ctx, sock); running {
		return nil
	} else if !known {
		d.Logf("herdr: probe timed out on %s (%s); leaving server alone", sock, why)
		return ErrBusy
	}
	resolved := d.FindBinary(ctx, bin)
	if resolved == "" {
		d.Logf("herdr: not running and not installed, not started (%s)", why)
		return ErrNotInstalled
	}
	d.Logf("herdr: not running, starting its server (%s): %s%s", why, resolved, d.SessionNote(session))
	start := time.Now()
	exited, err := d.Launch(ctx, resolved, sock)
	if err != nil {
		d.Logf("herdr: could not start: %v", err)
		return err
	}
	if err := d.WaitReady(ctx, sock, exited); err != nil {
		d.Logf("herdr: started but not ready: %v", err)
		return err
	}
	d.Logf("herdr: server running after %s", time.Since(start).Round(10*time.Millisecond))
	s.SetStartedSocketLocked(sock)
	return nil
}
