package noderunner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

func assertNoRunnerArtifacts(t *testing.T, dir, conv string) {
	t.Helper()
	socket, metaPath, err := paths(dir, conv)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(socket)
	for _, p := range []string{
		filepath.Join(root, conv+".ended"),
		metaPath,
		socket,
		socket + ".owner",
	} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected artifact %s after unacknowledged launch: err=%v", p, err)
		}
	}
}

func assertNoSessionReported(t *testing.T, dir, conv string) {
	t.Helper()
	ctx := context.Background()
	health, err := Probe(ctx, dir, conv)
	if err != nil {
		t.Fatalf("Probe(%q): %v", conv, err)
	}
	if health.Alive || health.Exited {
		t.Fatalf("Probe(%q) = %+v, want !Alive && !Exited", conv, health)
	}
	list, err := List(ctx, dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("List = %+v, want empty", list)
	}
}

func waitChildIdentityGone(t *testing.T, pid int, start string) {
	t.Helper()
	if pid <= 1 || start == "" {
		t.Fatalf("missing child identity pid=%d start=%q", pid, start)
	}
	id := osproc.ProcIdentity{Start: start}
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for id.StillIs(pid) {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("timed out waiting for child pid %d (%s) to exit", pid, start)
		}
	}
}

func TestUnacknowledgedLaunchLeavesNoEndedEvidence(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("live_child_ready_error", func(t *testing.T) {
		dir := runnerDir(t)
		const conv = "unack-live"
		t.Setenv("PERSONA_RUNNER_TEST_CHILD", "1")
		readyErr := errors.New("launch not acknowledged")
		err := Run(context.Background(), Options{
			dataDir: dir,
			conv:    conv,
			command: []string{binary, "-test.run=^TestRunnerChild$"},
			ready: func(m runnerproto.Metadata) error {
				if m.ChildPID <= 1 {
					t.Fatalf("expected live child PID, got %+v", m)
				}
				return readyErr
			},
		})
		if !errors.Is(err, readyErr) {
			t.Fatalf("Run error = %v, want %v", err, readyErr)
		}
		assertNoRunnerArtifacts(t, dir, conv)
		assertNoSessionReported(t, dir, conv)
	})

	t.Run("fast_exiting_child_ready_error", func(t *testing.T) {
		dir := runnerDir(t)
		const conv = "unack-fast"
		t.Setenv("PERSONA_RUNNER_TEST_CHILD", "1")
		t.Setenv("PERSONA_RUNNER_TEST_EXIT", "0")
		readyErr := errors.New("launch aborted after fast child exit")
		err := Run(context.Background(), Options{
			dataDir: dir,
			conv:    conv,
			command: []string{binary, "-test.run=^TestRunnerChild$"},
			ready: func(m runnerproto.Metadata) error {
				waitChildIdentityGone(t, m.ChildPID, m.ChildStartTime)
				return readyErr
			},
		})
		if !errors.Is(err, readyErr) {
			t.Fatalf("Run error = %v, want %v", err, readyErr)
		}
		assertNoRunnerArtifacts(t, dir, conv)
		assertNoSessionReported(t, dir, conv)
	})

	t.Run("metapath_error_fast_exiting_child", func(t *testing.T) {
		dir := runnerDir(t)
		const conv = "unack-meta"
		socket, metaPath, err := paths(dir, conv)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(metaPath, []byte("preexisting"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PERSONA_RUNNER_TEST_CHILD", "1")
		t.Setenv("PERSONA_RUNNER_TEST_EXIT", "0")
		err = Run(context.Background(), Options{
			dataDir: dir,
			conv:    conv,
			command: []string{binary, "-test.run=^TestRunnerChild$"},
		})
		if err == nil {
			t.Fatal("Run succeeded despite pre-existing metaPath")
		}
		for _, p := range []string{
			filepath.Join(filepath.Dir(socket), conv+".ended"),
			socket,
			socket + ".owner",
		} {
			if _, statErr := os.Lstat(p); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("unexpected artifact %s after metaPath failure: err=%v", p, statErr)
			}
		}
		assertNoSessionReported(t, dir, conv)
	})
}

func TestFastExitingChildAcknowledgedLaunchRecordsEndedEvidence(t *testing.T) {
	t.Parallel() // Run waits 5 real seconds for a first controller that never dials
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	assertEndedRecorded := func(t *testing.T, dir, conv string) {
		t.Helper()
		_, metaPath, err := paths(dir, conv)
		if err != nil {
			t.Fatal(err)
		}
		endedPath := filepath.Join(filepath.Dir(metaPath), conv+".ended")
		fi, err := os.Stat(endedPath)
		if err != nil {
			t.Fatalf("expected %s to be recorded: %v", endedPath, err)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Fatalf("ended mode = %v, want 0600", fi.Mode().Perm())
		}
		ctx := context.Background()
		health, err := Probe(ctx, dir, conv)
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if health.Alive || !health.Exited {
			t.Fatalf("Probe = %+v, want !Alive && Exited", health)
		}
		list, err := List(ctx, dir)
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(list) != 1 || list[0].Conv != sessionhost.ConvID(conv) || list[0].Phase != sessionhost.PhaseFinished {
			t.Fatalf("List = %+v, want 1 finished session for %q", list, conv)
		}
	}

	t.Run("ready_nil", func(t *testing.T) {
		dir := runnerDir(t)
		const conv = "ack-fast-nil"
		if err := Run(context.Background(), Options{
			dataDir:     dir,
			conv:        conv,
			command:     []string{binary, "-test.run=^TestRunnerChild$"},
			environment: append(os.Environ(), "PERSONA_RUNNER_TEST_CHILD=1", "PERSONA_RUNNER_TEST_EXIT=0"),
		}); err != nil {
			t.Fatalf("Run: %v", err)
		}
		assertEndedRecorded(t, dir, conv)
	})

	t.Run("ready_returns_nil_after_child_exit", func(t *testing.T) {
		dir := runnerDir(t)
		const conv = "ack-fast-ready"
		if err := Run(context.Background(), Options{
			dataDir:     dir,
			conv:        conv,
			command:     []string{binary, "-test.run=^TestRunnerChild$"},
			environment: append(os.Environ(), "PERSONA_RUNNER_TEST_CHILD=1", "PERSONA_RUNNER_TEST_EXIT=0"),
			ready: func(m runnerproto.Metadata) error {
				waitChildIdentityGone(t, m.ChildPID, m.ChildStartTime)
				return nil
			},
		}); err != nil {
			t.Fatalf("Run: %v", err)
		}
		assertEndedRecorded(t, dir, conv)
	})
}

type abortBeforeAckConn struct {
	net.Conn
	t          *testing.T
	cancel     context.CancelFunc
	waitExit   bool
	mu         sync.Mutex
	writes     int
	readBuf    []byte
	meta       runnerproto.Metadata
	haveMeta   bool
	abortedErr error
}

func (c *abortBeforeAckConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.mu.Lock()
		c.readBuf = append(c.readBuf, p[:n]...)
		var m runnerproto.Metadata
		if !c.haveMeta && json.Unmarshal(c.readBuf, &m) == nil && m.Conv != "" {
			c.meta = m
			c.haveMeta = true
		}
		c.mu.Unlock()
	}
	return n, err
}

func (c *abortBeforeAckConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.writes++
	writeNum := c.writes
	m := c.meta
	haveMeta := c.haveMeta
	c.mu.Unlock()
	if writeNum == 2 {
		if c.waitExit && haveMeta {
			waitChildIdentityGone(c.t, m.ChildPID, m.ChildStartTime)
		}
		c.cancel()
		_ = c.Conn.Close()
		return 0, c.abortedErr
	}
	return c.Conn.Write(p)
}

func TestPreparedLaunchAbortLeavesNoEndedEvidence(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("pre_canceled_launch_ctx", func(t *testing.T) {
		t.Setenv("PERSONA_TEST_REAL_RUNNER", "1")
		dir := runnerDir(t)
		const conv = "prep-precanceled"
		prepCtx, prepCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer prepCancel()
		p, err := Prepare(prepCtx, binary, dir, filepath.Join(dir, "logs"), conv, runnerproto.Resources{})
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		launchCtx, launchCancel := context.WithCancel(context.Background())
		launchCancel()
		_, _, err = p.Launch(launchCtx, runnerproto.Child{
			Argv: []string{binary, "-test.run=^TestRunnerChild$"},
			Env:  append(os.Environ(), "PERSONA_RUNNER_TEST_CHILD=1"),
			Cwd:  dir,
		})
		if err == nil {
			t.Fatal("Launch succeeded despite pre-canceled launchCtx")
		}
		p.Wait()
		assertNoRunnerArtifacts(t, dir, conv)
		assertNoSessionReported(t, dir, conv)
	})

	for _, tc := range []struct {
		name     string
		exitCode string
		waitExit bool
	}{
		{name: "abort_before_ack_live_child"},
		{name: "abort_before_ack_fast_exiting_child", exitCode: "0", waitExit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_TEST_REAL_RUNNER", "1")
			dir := runnerDir(t)
			conv := tc.name
			prepCtx, prepCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer prepCancel()
			p, err := Prepare(prepCtx, binary, dir, filepath.Join(dir, "logs"), conv, runnerproto.Resources{})
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			launchCtx, launchCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer launchCancel()
			wrapped := &abortBeforeAckConn{
				Conn:       p.conn,
				t:          t,
				cancel:     launchCancel,
				waitExit:   tc.waitExit,
				abortedErr: errors.New("aborted before ack"),
			}
			p.conn = wrapped
			p.dec = json.NewDecoder(io.LimitReader(wrapped, maxFrame))

			env := append(os.Environ(), "PERSONA_RUNNER_TEST_CHILD=1")
			if tc.exitCode != "" {
				env = append(env, "PERSONA_RUNNER_TEST_EXIT="+tc.exitCode)
			}
			_, _, err = p.Launch(launchCtx, runnerproto.Child{
				Argv: []string{binary, "-test.run=^TestRunnerChild$"},
				Env:  env,
				Cwd:  dir,
			})
			if err == nil {
				t.Fatal("Launch succeeded despite abort before ack")
			}
			p.Wait()
			assertNoRunnerArtifacts(t, dir, conv)
			assertNoSessionReported(t, dir, conv)
		})
	}
}
