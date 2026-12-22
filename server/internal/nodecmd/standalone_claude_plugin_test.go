package nodecmd

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
)

func TestStandaloneLocalConfigWiresStartClaudePlugin(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	logger := log.New(io.Discard, "", 0)
	var called atomic.Bool
	var gotLogger *log.Logger
	local := standaloneLocalConfig(logger, func(ctx context.Context, l *log.Logger) {
		if ctx == nil {
			t.Error("expected non-nil context")
		}
		gotLogger = l
		called.Store(true)
	})
	if local.OnStandaloneClaimed == nil {
		t.Fatal("OnStandaloneClaimed is nil")
	}
	local.OnStandaloneClaimed(t.Context())
	if !called.Load() {
		t.Fatal("startPlugin was not invoked")
	}
	if gotLogger != logger {
		t.Fatalf("logger = %p, want %p", gotLogger, logger)
	}
}

func TestServeStandaloneRunsOnStandaloneClaimed(t *testing.T) {
	// Keep Unix socket paths under macOS's 104-byte sun_path limit.
	dir, err := os.MkdirTemp("", "pnc-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("PERSONA_HOME", dir)

	cfg := node.LocalConfig{
		DataDir:     dir,
		AttachPath:  filepath.Join(dir, "a.sock"),
		HookPath:    filepath.Join(dir, "h.sock"),
		RuntimePath: filepath.Join(dir, "r.sock"),
	}

	claimed := make(chan context.Context, 1)
	cfg.OnStandaloneClaimed = func(ctx context.Context) {
		claimed <- ctx
	}

	n, err := node.New("test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- node.ServeStandalone(t.Context(), n, cfg, pr, io.Discard)
	}()

	var pluginCtx context.Context
	select {
	case pluginCtx = <-claimed:
	case err := <-done:
		t.Fatalf("ServeStandalone exited before claiming: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for OnStandaloneClaimed")
	}
	if pluginCtx.Err() != nil {
		t.Fatalf("claimed context already cancelled: %v", pluginCtx.Err())
	}

	// A second standalone node competing for the same lock must fail without invoking OnStandaloneClaimed.
	var secondCalled atomic.Bool
	cfg2 := cfg
	cfg2.OnStandaloneClaimed = func(context.Context) { secondCalled.Store(true) }
	n2, err := node.New("test")
	if err != nil {
		t.Fatalf("node.New(2): %v", err)
	}
	pr2, pw2 := io.Pipe()
	defer pw2.Close()
	if err := node.ServeStandalone(t.Context(), n2, cfg2, pr2, io.Discard); err == nil {
		t.Fatal("expected second ServeStandalone to fail while lock is held")
	}
	if secondCalled.Load() {
		t.Fatal("OnStandaloneClaimed called despite claimStandalone failure")
	}

	_ = pw.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeStandalone did not exit after stdin closed")
	}
	select {
	case <-pluginCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("claimed context was not cancelled after ServeStandalone exited")
	}
}
