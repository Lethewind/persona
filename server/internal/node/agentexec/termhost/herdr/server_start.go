// Classic herdr server start: the probe-then-lock-then-probe-again sequence
// that lets one start through only when the socket is absent, and what the
// Starter remembers of it. The caller finds the binary and launches it between
// Begin and Await; how a server is launched is the platform's.

package herdr

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Start is one start of the server on a socket, which was absent when Begin
// returned it. It holds the starter and the config directory until Release.
type Start struct {
	starter *Starter
	unlock  func()
	sock    string
	began   time.Time
}

// absent reports whether nothing answers on sock; ErrBusy when the probe
// cannot tell, so the server is left alone.
func absent(ctx context.Context, sock, why string, logf func(format string, args ...any)) (bool, error) {
	running, known := Probe(ctx, sock, nil)
	if !running && !known {
		logf("herdr: probe timed out on %s (%s); leaving server alone", sock, why)
		return false, ErrBusy
	}
	return !running, nil
}

// Begin claims the start of the server on sock, serialized by the starter's
// lock and the config directory's flock. No start and no error means that the
// server answers already.
func (s *Starter) Begin(ctx context.Context, sock, why string, logf func(format string, args ...any)) (*Start, error) {
	if gone, err := absent(ctx, sock, why, logf); !gone {
		return nil, err
	}
	s.Lock()
	start, err := s.beginLocked(ctx, sock, why, logf)
	if start == nil {
		s.Unlock()
	}
	return start, err
}

func (s *Starter) beginLocked(ctx context.Context, sock, why string, logf func(format string, args ...any)) (*Start, error) {
	if gone, err := absent(ctx, sock, why, logf); !gone {
		return nil, err
	}
	dir := filepath.Dir(sock)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("herdr: %w", err)
	}
	unlock, err := LockDir(dir)
	if err != nil {
		return nil, fmt.Errorf("herdr: lock %s: %w", dir, err)
	}
	if gone, err := absent(ctx, sock, why, logf); !gone {
		unlock()
		return nil, err
	}
	return &Start{starter: s, unlock: unlock, sock: sock}, nil
}

// Launching says that bin is about to be launched as the server, and why.
func (st *Start) Launching(bin, session, why string, logf func(format string, args ...any)) {
	logf("herdr: not running, starting its server (%s): %s%s", why, bin, SessionNote(session))
	st.began = time.Now()
}

// Release ends the claim, whether the start worked or not.
func (st *Start) Release() {
	st.unlock()
	st.starter.Unlock()
}

// Await waits for the launched server to answer and records it as one this
// process started. exited tells of a launch that ended.
func (st *Start) Await(ctx context.Context, exited <-chan error, logf func(format string, args ...any)) error {
	if err := WaitForProbe(ctx, st.sock, exited, answers); err != nil {
		logf("herdr: started but not ready: %v", err)
		return err
	}
	logf("herdr: server running after %s", time.Since(st.began).Round(10*time.Millisecond))
	st.starter.SetStartedSocketLocked(st.sock)
	return nil
}

// answers reports whether a server answers on sock.
func answers(ctx context.Context, sock string) bool {
	running, _ := Probe(ctx, sock, nil)
	return running
}
