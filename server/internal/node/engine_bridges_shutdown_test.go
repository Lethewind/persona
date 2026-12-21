//go:build !node_shard || node_launcher

package node

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/rpc"
)

func stubEngineBridgesForShutdownTest(t *testing.T, home string) (started <-chan struct{}, ctxDone <-chan struct{}, release func()) {
	t.Helper()
	startedCh := make(chan struct{}, 1)
	ctxDoneCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var ctxDoneOnce, releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	t.Setenv("CINDY_HOME", filepath.Join(home, "empty-cindy"))
	t.Setenv("CINDY_BIN", "")
	t.Setenv("CINDY_HOST_DATA_DIR", "")
	t.Setenv("XDT_USER_DATA_DIR", "")
	t.Setenv("T3CODE_HOME", filepath.Join(home, "empty-t3"))
	swap(t, &orcaClient, func() *orcart.Client {
		return &orcart.Client{MetaPath: filepath.Join(home, "missing-orca-meta.json")}
	})
	swap(t, &paseoBridgeCommand, func(ctx context.Context, _ *RuntimeHost) (*exec.Cmd, error) {
		select {
		case startedCh <- struct{}{}:
		default:
		}
		<-ctx.Done()
		ctxDoneOnce.Do(func() { close(ctxDoneCh) })
		<-releaseCh
		return nil, errors.New("test stop")
	})
	t.Cleanup(releaseFn)
	return startedCh, ctxDoneCh, releaseFn
}

func assertEngineBridgesStopped(t *testing.T, where string, rh *RuntimeHost) {
	t.Helper()
	for _, b := range []struct {
		name   string
		mu     *sync.Mutex
		cancel *context.CancelFunc
		done   *chan struct{}
	}{
		{"paseo", &rh.paseo().mu, &rh.paseo().cancel, &rh.paseo().done},
		{"orca", &rh.orca().mu, &rh.orca().cancel, &rh.orca().done},
		{"cindy", &rh.cindy().mu, &rh.cindy().cancel, &rh.cindy().done},
		{"t3code", &rh.t3code().mu, &rh.t3code().cancel, &rh.t3code().done},
	} {
		b.mu.Lock()
		active := *b.cancel != nil
		ch := *b.done
		b.mu.Unlock()
		if active {
			t.Fatalf("%s: %s bridge still marked active", where, b.name)
		}
		if ch != nil {
			select {
			case <-ch:
			default:
				t.Fatalf("%s: %s bridge done channel still open", where, b.name)
			}
		}
	}
}

func setEngineBridgesForTest(rh *RuntimeHost, on bool) {
	for _, d := range bridgeDrivers {
		if d.engine != "" {
			d.enable(rh, on)
		}
	}
}

func TestAttachStopsEngineBridgesOnShutdown(t *testing.T) {
	home := shortHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".persona"), 0o700); err != nil {
		t.Fatal(err)
	}
	paseoStarted, paseoCtxDone, release := stubEngineBridgesForShutdownTest(t, home)

	ctx, cancel := context.WithCancel(t.Context())
	rh := testRuntimeHost(t, "test", filepath.Join(home, ".persona", "runtime.sock"))
	extra := make(chan net.Conn, 1)
	listened := make(chan struct{}, 1)
	attachDone := make(chan struct{})
	var attachErr error

	t.Cleanup(func() {
		release()
		cancel()
		<-attachDone
		setEngineBridgesForTest(rh, false)
		rh.waitDone()
	})

	go func() {
		defer close(attachDone)
		attachErr = attachTestResident(ctx, func() (*Node, error) {
			select {
			case listened <- struct{}{}:
			default:
			}
			return nil, io.EOF
		}, extra, rh)
	}()

	// Trigger a dummy extra connection so we know Attach has finished listenTestRuntime(ctx, rh) before touching rh.
	clientSide, serverSide := net.Pipe()
	t.Cleanup(func() {
		_ = clientSide.Close()
		_ = serverSide.Close()
	})
	extra <- serverSide
	go func() {
		_, _ = clientSide.Write([]byte("\n"))
		_ = clientSide.Close()
	}()
	select {
	case <-listened:
	case <-time.After(10 * time.Second):
		t.Fatal("Attach did not become ready")
	}

	setEngineBridgesForTest(rh, true)

	select {
	case <-paseoStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("paseo bridge did not start")
	}

	cancel()
	select {
	case <-paseoCtxDone:
	case <-time.After(10 * time.Second):
		t.Fatal("paseo bridge context was not cancelled on Attach shutdown")
	}

	select {
	case <-attachDone:
		t.Fatalf("Attach returned before engine bridges finished stopping (err=%v)", attachErr)
	case <-time.After(100 * time.Millisecond):
	}

	release()
	select {
	case <-attachDone:
		if attachErr != nil {
			t.Fatalf("Attach: %v", attachErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Attach did not return after engine bridges stopped")
	}

	assertEngineBridgesStopped(t, "Attach", rh)
}

func TestNodeServeStopsEngineBridgesOnEOF(t *testing.T) {
	home := shortHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CODEX_CONFIG_DIR", "")
	t.Setenv("HERDR_CONFIG_PATH", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("PATH", os.Getenv("PATH"))
	paseoStarted, paseoCtxDone, release := stubEngineBridgesForShutdownTest(t, home)

	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.codices.scan = func() []codexProcess { return nil }
	n.codices.checked = func() ([]codexProcess, bool) { return nil, true }

	ctx, cancel := context.WithCancel(t.Context())
	hubSide, nodeSide := net.Pipe()
	serveDone := make(chan struct{})
	var serveErr error

	t.Cleanup(func() {
		release()
		_ = hubSide.Close()
		_ = nodeSide.Close()
		cancel()
		<-serveDone
		if n.runtimeHost != nil {
			setEngineBridgesForTest(n.runtimeHost, false)
			n.runtimeHost.waitDone()
		}
	})

	go func() {
		defer close(serveDone)
		serveErr = serveStandalone(ctx, n, DefaultLocalConfig(), nodeSide, nodeSide)
	}()

	hubPeer := rpc.New("hub", hubSide)
	hubCtx, hubCancel := context.WithCancel(t.Context())
	defer hubCancel()
	go func() { _ = hubPeer.Serve(hubCtx, hubSide) }()
	var info any
	if err := hubPeer.Call(hubCtx, "node.info", nil, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}

	rh := n.runtimeHost
	if rh == nil {
		t.Fatal("expected standalone RuntimeHost")
	}
	setEngineBridgesForTest(rh, true)

	select {
	case <-paseoStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("paseo bridge did not start")
	}

	// Disconnect the hub stream (EOF) without cancelling ctx.
	hubCancel()
	_ = hubSide.Close()

	select {
	case <-serveDone:
		t.Fatalf("Node.Serve returned on EOF before engine bridges finished stopping (err=%v)", serveErr)
	case <-paseoCtxDone:
	case <-time.After(10 * time.Second):
		t.Fatal("paseo bridge was not cancelled on Node.Serve EOF")
	}

	select {
	case <-serveDone:
		t.Fatalf("Node.Serve returned before paseo bridge exited (err=%v)", serveErr)
	case <-time.After(100 * time.Millisecond):
	}

	release()
	select {
	case <-serveDone:
	case <-time.After(10 * time.Second):
		t.Fatal("Node.Serve did not return after engine bridges stopped")
	}

	assertEngineBridgesStopped(t, "Node.Serve", rh)
}
