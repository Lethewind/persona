//go:build unix

package nodecmd

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// newHandoverCancelPeer backs the peer registered with the reload with a real
// rpc.Peer over a net.Pipe and a manager that answers the restart-barrier
// state.load call CancelAnnouncement issues on the failed-announce path. A
// zero rpc.Peer has nil pending/methods maps, so Peer.Call panics on the map
// write; rpc.New initializes them and the pipe makes the cancel call a real
// round trip instead of a nil-map assignment.
func newHandoverCancelPeer(t *testing.T) *rpc.Peer {
	t.Helper()
	peerConn, managerConn := net.Pipe()
	t.Cleanup(func() {
		_ = peerConn.Close()
		_ = managerConn.Close()
	})
	peer := rpc.New("node", peerConn)
	manager := rpc.New("manager", managerConn)
	manager.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]bool{"restart_barrier": false}, nil
		}
		return map[string]any{}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = manager.Serve(ctx, managerConn) }()
	go func() { _ = peer.Serve(ctx, peerConn) }()
	return peer
}

// A deployment handover whose ack fails because the hub connection closed tries again once that
// connection is serving, and the retry still waits out Prepare before it announces.
func TestDeploymentHandoverRetriesAfterClosedAck(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ackErr  error
		reason  string
		update  string
		retries bool
	}{
		{name: "connection-closed", ackErr: errors.New("rpc: connection closed"), reason: "deployment", retries: true},
		{name: "ack-deadline", ackErr: context.DeadlineExceeded, reason: "deployment", retries: true},
		{name: "wire-closed", ackErr: &rpc.Error{Message: rpc.ErrClosed.Error()}, reason: "tailcat update", retries: true},
		{name: "other-failure", ackErr: errors.New("peer timeout"), reason: "deployment", retries: false},
		{name: "canceled", ackErr: context.Canceled, reason: "deployment", retries: false},
		// An update id now gets the same one bounded retry (two announcements total); the exhausted case is
		// covered by TestUpdateHandoverRetriesBoundedThenReportsFailure below.
		{name: "update-id-retries-once", ackErr: errors.New("rpc: connection closed"), reason: "update", update: "upd-1", retries: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortResidentHome(t)
			t.Setenv("INVOCATION_ID", "")
			t.Setenv("XPC_SERVICE_NAME", "")
			transport, err := node.OpenResidentTransport(t.Context(), node.DefaultLocalConfig())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { transport.Close() })

			exe := filepath.Join(t.TempDir(), "persona-node")
			if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
				t.Fatal(err)
			}
			updater := nodeupdate.NewForTest("old", exe, func(string) {}, nodeupdate.Options{Supervised: true})
			t.Cleanup(updater.Close)

			reload := &node.ResidentReload{}
			var logs strings.Builder
			logger := log.New(&logs, "", 0)
			reload.SetLogger(logger)
			peer := newHandoverCancelPeer(t)

			var prepares atomic.Int32
			release := make(chan struct{})
			entered := make(chan struct{})
			failed := make(chan struct{})
			var announces atomic.Int32
			plan := residentHandoverPlan{
				updater:   updater,
				reload:    reload,
				transport: transport,
				logger:    logger,
				program:   "persona-node",
				preflight: func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error) {
					return &nodeupdate.Check{Version: "next", OS: runtime.GOOS, Arch: runtime.GOARCH, ResidentHandover: true}, nil
				},
				prepare: func(ctx context.Context) error {
					if prepares.Add(1) == 2 {
						close(entered)
						select {
						case <-release:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				},
				announce: func(context.Context) error {
					if announces.Add(1) == 1 {
						close(failed)
						return tc.ackErr
					}
					return nil
				},
			}

			type result struct {
				ok   bool
				stop bool
			}
			done := make(chan result, 1)
			go func() {
				files, ok, stop := plan.attempt(t.Context(), tc.reason, tc.update)
				if files != nil {
					files.Close()
				}
				done <- result{ok: ok, stop: stop}
			}()

			if tc.retries {
				select {
				case <-failed:
				case got := <-done:
					t.Fatalf("handover finished before the ack failed: %+v logs=%s", got, logs.String())
				case <-t.Context().Done():
					t.Fatal(t.Context().Err())
				}
				// The failed ack closed nothing here. The next serving connection is what lets the retry start.
				reload.SetTestPeer(peer)
				reload.MarkServing(peer)
				select {
				case <-entered:
				case got := <-done:
					t.Fatalf("handover finished before the retry drain: %+v logs=%s", got, logs.String())
				case <-t.Context().Done():
					t.Fatal(t.Context().Err())
				}
				if got := announces.Load(); got != 1 {
					t.Fatalf("announce calls while the retry is still draining = %d, want 1", got)
				}
				close(release)
			} else {
				close(release)
			}

			select {
			case got := <-done:
				if tc.retries {
					if !got.ok || got.stop {
						t.Fatalf("attempt = %+v, want handover logs=%s", got, logs.String())
					}
					if announces.Load() != 2 {
						t.Fatalf("announce calls = %d, want 2", announces.Load())
					}
				} else if got.ok || announces.Load() != 1 {
					t.Fatalf("attempt = %+v announces=%d, want one failed ack and no handover", got, announces.Load())
				}
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
		})
	}
}

// An update id gets exactly one retry: when both acknowledgements are abandoned, the second attempt is terminal,
// rolls the update back and delivers the real preflight failure to the connected manager instead of waiting out the
// manager confirmation window and reporting a misleading version mismatch.
func TestUpdateHandoverRetriesBoundedThenReportsFailure(t *testing.T) {
	shortResidentHome(t)
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("XPC_SERVICE_NAME", "")
	transport, err := node.OpenResidentTransport(t.Context(), node.DefaultLocalConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transport.Close() })

	exe := filepath.Join(t.TempDir(), "persona-node")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	updater := nodeupdate.NewForTest("old", exe, func(string) {}, nodeupdate.Options{Supervised: true})
	t.Cleanup(updater.Close)

	reload := &node.ResidentReload{}
	var logs strings.Builder
	logger := log.New(&logs, "", 0)
	reload.SetLogger(logger)

	// Real pipe so the terminal failure is a genuine event the manager endpoint receives, and the
	// CancelAnnouncement state.load on the failure path is answered.
	peerConn, managerConn := net.Pipe()
	t.Cleanup(func() {
		_ = peerConn.Close()
		_ = managerConn.Close()
	})
	nodePeer := rpc.New("node", peerConn)
	manager := rpc.New("manager", managerConn)
	failures := make(chan proto.NodeUpdatePreflightFailure, 1)
	manager.OnEvent = func(event string, raw json.RawMessage) {
		if event == nodeproto.EventUpdatePreflightFailed {
			var failure proto.NodeUpdatePreflightFailure
			if json.Unmarshal(raw, &failure) == nil {
				failures <- failure
			}
		}
	}
	manager.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]bool{"restart_barrier": false}, nil
		}
		return map[string]any{}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = manager.Serve(ctx, managerConn) }()
	go func() { _ = nodePeer.Serve(ctx, peerConn) }()

	var prepares atomic.Int32
	release := make(chan struct{})
	entered := make(chan struct{})
	var announces atomic.Int32
	firstFailed := make(chan struct{})
	plan := residentHandoverPlan{
		updater:   updater,
		reload:    reload,
		transport: transport,
		logger:    logger,
		program:   "persona-node",
		preflight: func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error) {
			return &nodeupdate.Check{Version: "next", OS: runtime.GOOS, Arch: runtime.GOARCH, ResidentHandover: true}, nil
		},
		prepare: func(prepareCtx context.Context) error {
			if prepares.Add(1) == 2 {
				close(entered)
				select {
				case <-release:
					return nil
				case <-prepareCtx.Done():
					return prepareCtx.Err()
				}
			}
			return nil
		},
		announce: func(context.Context) error {
			if announces.Add(1) == 1 {
				close(firstFailed)
			}
			return errors.New("rpc: connection closed") // abandoned on every attempt
		},
	}

	type result struct {
		ok   bool
		stop bool
	}
	done := make(chan result, 1)
	go func() {
		files, ok, stop := plan.attempt(t.Context(), "update", "upd-exhaust")
		if files != nil {
			files.Close()
		}
		done <- result{ok: ok, stop: stop}
	}()

	select {
	case <-firstFailed:
	case got := <-done:
		t.Fatalf("attempt finished before the first ack failed: %+v logs=%s", got, logs.String())
	case <-time.After(5 * time.Second):
		t.Fatal("first announcement did not fail")
	}

	// The hub reconnects and serves; the retry may proceed.
	reload.SetTestPeer(nodePeer)
	reload.MarkServing(nodePeer)
	select {
	case <-entered:
	case got := <-done:
		t.Fatalf("attempt finished before the retry drain: %+v logs=%s", got, logs.String())
	case <-time.After(5 * time.Second):
		t.Fatal("retry Prepare was not entered")
	}
	if got := announces.Load(); got != 1 {
		t.Fatalf("announce calls while retrying drain = %d, want 1", got)
	}
	close(release)

	select {
	case got := <-done:
		if got.ok || got.stop {
			t.Fatalf("attempt = %+v, want terminal (handover=false, stop=false) after exhaustion logs=%s", got, logs.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("attempt did not finish after bounded exhaustion; logs=%s", logs.String())
	}
	if got := announces.Load(); got != int32(residentHandoverUpdateAttempts) {
		t.Fatalf("announce calls = %d, want exactly %d", got, residentHandoverUpdateAttempts)
	}

	select {
	case failure := <-failures:
		if failure.ID != "upd-exhaust" || !strings.Contains(failure.Error, "not acknowledged") {
			t.Fatalf("preflight failure = %+v, want ID upd-exhaust and the ack reason", failure)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("manager did not receive the exhausted-update failure; logs=%s", logs.String())
	}
}

// An update acknowledgement that hits the generous timeout is terminal after one attempt: retrying would repeat the
// drain grace and overrun the manager's confirmation window. The real reason is reported immediately.
func TestUpdateHandoverDeadlineIsTerminalAndReportsImmediately(t *testing.T) {
	shortResidentHome(t)
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("XPC_SERVICE_NAME", "")
	transport, err := node.OpenResidentTransport(t.Context(), node.DefaultLocalConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transport.Close() })

	exe := filepath.Join(t.TempDir(), "persona-node")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	updater := nodeupdate.NewForTest("old", exe, func(string) {}, nodeupdate.Options{Supervised: true})
	t.Cleanup(updater.Close)
	reload := &node.ResidentReload{}

	peerConn, managerConn := net.Pipe()
	t.Cleanup(func() {
		_ = peerConn.Close()
		_ = managerConn.Close()
	})
	nodePeer := rpc.New("node", peerConn)
	manager := rpc.New("manager", managerConn)
	failures := make(chan proto.NodeUpdatePreflightFailure, 1)
	manager.OnEvent = func(event string, raw json.RawMessage) {
		if event == nodeproto.EventUpdatePreflightFailed {
			var failure proto.NodeUpdatePreflightFailure
			if json.Unmarshal(raw, &failure) == nil {
				failures <- failure
			}
		}
	}
	manager.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]bool{"restart_barrier": false}, nil
		}
		return map[string]any{}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = manager.Serve(ctx, managerConn) }()
	go func() { _ = nodePeer.Serve(ctx, peerConn) }()
	reload.SetTestPeer(nodePeer)

	var announces atomic.Int32
	plan := residentHandoverPlan{
		updater:   updater,
		reload:    reload,
		transport: transport,
		logger:    log.New(&strings.Builder{}, "", 0),
		program:   "persona-node",
		preflight: func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error) {
			return &nodeupdate.Check{Version: "next", OS: runtime.GOOS, Arch: runtime.GOARCH, ResidentHandover: true}, nil
		},
		prepare: func(context.Context) error { return nil },
		announce: func(context.Context) error {
			announces.Add(1)
			return context.DeadlineExceeded
		},
	}

	done := make(chan struct{}, 1)
	go func() {
		files, handover, stop := plan.attempt(t.Context(), "update", "upd-deadline")
		if files != nil {
			files.Close()
		}
		if handover || stop {
			t.Errorf("attempt = handover=%v stop=%v, want both false", handover, stop)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadline attempt did not terminate promptly")
	}
	if got := announces.Load(); got != 1 {
		t.Fatalf("announce calls = %d, want exactly 1 (deadline is terminal)", got)
	}
	select {
	case failure := <-failures:
		if failure.ID != "upd-deadline" || !strings.Contains(failure.Error, "not acknowledged") {
			t.Fatalf("preflight failure = %+v, want the ack deadline reason", failure)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("manager did not receive the terminal deadline failure")
	}
}

// Widening the acknowledgement bound must not weaken cancellation: cancelling the worker context aborts a blocked
// announcement immediately rather than waiting for the full timeout.
func TestHandoverAnnounceCancelAbortsPromptly(t *testing.T) {
	shortResidentHome(t)
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("XPC_SERVICE_NAME", "")
	transport, err := node.OpenResidentTransport(t.Context(), node.DefaultLocalConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transport.Close() })

	exe := filepath.Join(t.TempDir(), "persona-node")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	updater := nodeupdate.NewForTest("old", exe, func(string) {}, nodeupdate.Options{Supervised: true})
	t.Cleanup(updater.Close)
	reload := &node.ResidentReload{}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	plan := residentHandoverPlan{
		updater:         updater,
		reload:          reload,
		transport:       transport,
		logger:          log.New(&strings.Builder{}, "", 0),
		program:         "persona-node",
		announceTimeout: 30 * time.Second, // far above the cancel delay; cancellation must win
		preflight: func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error) {
			return &nodeupdate.Check{Version: "next", OS: runtime.GOOS, Arch: runtime.GOARCH, ResidentHandover: true}, nil
		},
		prepare: func(context.Context) error { return nil },
		announce: func(announceCtx context.Context) error {
			close(entered)
			<-announceCtx.Done()
			return announceCtx.Err()
		},
	}

	done := make(chan error, 1)
	go func() {
		_, _, _, announceErr := plan.run(ctx, "update", "upd-cancel", true)
		done <- announceErr
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("announcement did not start")
	}
	cancel()
	select {
	case announceErr := <-done:
		if !errors.Is(announceErr, context.Canceled) {
			t.Fatalf("run error = %v, want context.Canceled", announceErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not abort the announcement promptly")
	}
}
