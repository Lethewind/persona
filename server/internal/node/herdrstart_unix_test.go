//go:build !windows && (!node_shard || node_host)

package node

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The systemd/ops white-box tests (LauncherOps injection, unit-state parsing,
// argv and fallback branches) moved to the herdr core package as
// launcher_unix_test.go, where the unexported ops fields are reachable. These
// node tests keep the orchestration-level contract: concurrent ensureHerdr
// callers share one start, including the case where the managed unit is already
// activating and the launcher returns no exit channel.

func TestEnsureHerdrConcurrentCallersWithManagedSystemdUnit(t *testing.T) {
	t.Run("enabled inactive invokes one start across concurrent callers", func(t *testing.T) {
		n, sock := downHerdrNode(t)

		var starts atomic.Int32
		startEntered := make(chan struct{}, 1)
		releaseStart := make(chan struct{})
		t.Cleanup(func() {
			select {
			case <-releaseStart:
			default:
				close(releaseStart)
			}
		})

		prevLaunch, prevFind, prevWait := launchHerdr, findHerdr, herdrReadyWait
		launchHerdr = func(ctx context.Context, bin, s string) (<-chan error, error) {
			starts.Add(1)
			select {
			case startEntered <- struct{}{}:
			default:
			}
			<-releaseStart
			serveSocket(t, s) // the managed unit binds only after the start call returns
			return nil, nil
		}
		findHerdr = func(context.Context, string) string { return "/opt/test/bin/herdr" }
		herdrReadyWait = 5 * time.Second
		t.Cleanup(func() { launchHerdr, findHerdr, herdrReadyWait = prevLaunch, prevFind, prevWait })

		const callers = 8
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = n.ensureHerdr(context.Background(), "concurrent-test")
			}()
		}

		select {
		case <-startEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for start")
		}
		close(releaseStart)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Errorf("caller %d: %v", i, err)
			}
		}
		if got := starts.Load(); got != 1 {
			t.Fatalf("start called %d times, want 1", got)
		}
		if !herdrAlive(context.Background(), sock) {
			t.Fatal("herdr socket not alive after managed systemd start")
		}
		if got := n.hstart.StartedSocket(); got != sock {
			t.Fatalf("started socket = %q, want %q", got, sock)
		}
	})

	t.Run("already activating skips start and waits for socket across concurrent callers", func(t *testing.T) {
		n, sock := downHerdrNode(t)

		var starts atomic.Int32
		probed := make(chan struct{}, 1)

		prevLaunch, prevFind, prevWait := launchHerdr, findHerdr, herdrReadyWait
		// The core launcher probed an activating unit and returned handled with
		// no child exit channel; the node still waits for the socket.
		launchHerdr = func(context.Context, string, string) (<-chan error, error) {
			starts.Add(1)
			select {
			case probed <- struct{}{}:
			default:
			}
			return nil, nil
		}
		findHerdr = func(context.Context, string) string { return "/opt/test/bin/herdr" }
		herdrReadyWait = 5 * time.Second
		t.Cleanup(func() { launchHerdr, findHerdr, herdrReadyWait = prevLaunch, prevFind, prevWait })

		const callers = 8
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = n.ensureHerdr(context.Background(), "activating-test")
			}()
		}

		select {
		case <-probed:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for unit probe")
		}
		// Simulate the activating service finishing startup and binding the socket.
		serveSocket(t, sock)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Errorf("caller %d: %v", i, err)
			}
		}
		if got := starts.Load(); got != 1 {
			t.Fatalf("launch called %d times, want 1", got)
		}
	})
}
