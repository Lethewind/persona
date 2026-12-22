//go:build !windows

package daemonalerttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestDaemonAlertLocalSocketDeliveredAndOldManagerUnavailable(t *testing.T) {
	home, err := os.MkdirTemp("", "da-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	personaHome := filepath.Join(home, "p")
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", personaHome)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")

	ctx, cancel := context.WithCancel(t.Context())
	cfg := node.DefaultLocalConfig()
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	runtimes := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	extra := make(chan net.Conn, 1)
	attachDone := make(chan error, 1)
	go func() {
		attachDone <- node.AttachWithTransport(ctx, func() (*node.Node, error) {
			return node.New("test")
		}, extra, runtimes, transport)
	}()

	cNode, cMgr := net.Pipe()
	var (
		mu         sync.Mutex
		answer     func(context.Context, string, json.RawMessage) (any, error)
		stateReady = make(chan struct{})
		readyOnce  sync.Once
	)
	manager := rpc.New("manager", cMgr)
	manager.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
		if method == "state.load" {
			readyOnce.Do(func() { close(stateReady) })
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		mu.Lock()
		fn := answer
		mu.Unlock()
		if fn != nil {
			return fn(reqCtx, method, params)
		}
		return map[string]any{}, nil
	}
	mgrDone := make(chan struct{})
	go func() {
		defer close(mgrDone)
		_ = manager.Serve(ctx, cMgr)
	}()
	extra <- cNode

	var stopOnce sync.Once
	t.Cleanup(func() {
		stopOnce.Do(func() {
			cancel()
			_ = cMgr.Close()
			_ = cNode.Close()
			transport.Close()
			<-mgrDone
			<-attachDone
		})
	})

	infoCtx, infoCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer infoCancel()
	var info map[string]any
	if err := manager.Call(infoCtx, "node.info", map[string]any{}, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}
	select {
	case <-stateReady:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for node state.load")
	}

	fi, err := os.Stat(cfg.HookPath)
	if err != nil {
		t.Fatalf("stat node.sock: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("node.sock permissions = %04o, want 0600", perm)
	}

	req := assistantwire.DaemonAlertRequest{
		ConversationID: wireids.ConversationID("conv-direction"),
		Key:            "backup",
		Title:          "Backup stopped",
	}

	mu.Lock()
	answer = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != assistantwire.MethodConversationDaemonAlert {
			return nil, errors.New("unexpected method: " + method)
		}
		return assistantwire.DaemonAlertReply{
			Status:         assistantwire.DaemonAlertDelivered,
			ConversationID: wireids.ConversationID("conv-direction"),
		}, nil
	}
	mu.Unlock()

	callCtx, callCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer callCancel()
	rep, err := nodeclient.DaemonAlertNode(callCtx, nodeclient.Dial, req)
	if err != nil {
		t.Fatalf("DaemonAlertNode new manager: %v", err)
	}
	if rep.Status != assistantwire.DaemonAlertDelivered || rep.ConversationID != wireids.ConversationID("conv-direction") {
		t.Fatalf("new manager reply = %+v, want delivered to conv-direction", rep)
	}

	mu.Lock()
	answer = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return nil, errors.New("unknown kind")
	}
	mu.Unlock()

	oldCtx, oldCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer oldCancel()
	oldRep, err := nodeclient.DaemonAlertNode(oldCtx, nodeclient.Dial, req)
	if err != nil {
		t.Fatalf("DaemonAlertNode old manager: %v", err)
	}
	if oldRep.Status != assistantwire.DaemonAlertUnavailable {
		t.Fatalf("old manager reply = %+v, want unavailable", oldRep)
	}
}
