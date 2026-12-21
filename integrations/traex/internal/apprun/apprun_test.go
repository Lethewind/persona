package apprun

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
)

// TestHelperAppServer is re-executed by Start tests as a minimal fake
// app-server subprocess. It is a no-op during normal test runs.
func TestHelperAppServer(t *testing.T) {
	if os.Getenv("APPRUN_HELPER_MODE") != "exit_after_initialized" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		os.Exit(2)
	}
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
		os.Exit(3)
	}
	resp := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"serverInfo":{"name":"fake","version":"0.1.0"}}}`+"\n", string(req.ID))
	if _, err := os.Stdout.WriteString(resp); err != nil {
		os.Exit(4)
	}
	// Wait for the initialized notification, emit a final turn/completed
	// frame, and exit immediately.
	if !scanner.Scan() {
		os.Exit(5)
	}
	finalNote := `{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"t-final","turnId":"turn-final"}}` + "\n"
	if _, err := os.Stdout.WriteString(finalNote); err != nil {
		os.Exit(6)
	}
	os.Exit(0)
}

type gatedTransport struct {
	inner     appserver.Transport
	reads     atomic.Int32
	gateAfter int32
	release   <-chan struct{}
}

func (g *gatedTransport) ReadFrame() ([]byte, error) {
	if g.reads.Add(1) > g.gateAfter {
		<-g.release
	}
	return g.inner.ReadFrame()
}

func (g *gatedTransport) WriteFrame(line []byte) error {
	return g.inner.WriteFrame(line)
}

func (g *gatedTransport) Close() error {
	return g.inner.Close()
}

func TestStartDrainsBufferedStdoutAfterChildExits(t *testing.T) {
	release := make(chan struct{})
	var released atomic.Bool
	unblock := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}
	defer unblock()

	gotCompleted := make(chan string, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srv, err := Start(ctx, Config{
		Bin:          os.Args[0],
		Args:         []string{"-test.run=^TestHelperAppServer$", "--"},
		Env:          []string{"APPRUN_HELPER_MODE=exit_after_initialized"},
		StartTimeout: 5 * time.Second,
		NewClient: func(tr appserver.Transport) *appserver.Client {
			gated := &gatedTransport{
				inner:     tr,
				gateAfter: 1, // let initialize response pass, then hold until child exits
				release:   release,
			}
			return appserver.NewClient(gated, appserver.WithEventHandler(func(method string, p *appserver.EventParams) {
				if method == appserver.NotifyTurnCompleted && p != nil {
					select {
					case gotCompleted <- p.TurnID:
					default:
					}
				}
			}))
		},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() {
		unblock()
		_ = srv.Close()
	}()

	// Wait deterministically until the child has emitted turn/completed, exited,
	// and cmd.Wait() has reaped it.
	if err := srv.WaitExit(5 * time.Second); err != nil {
		t.Fatalf("WaitExit: %v", err)
	}

	// Release client.Run() to drain the buffered stdout frame. When Start uses
	// cmd.StdoutPipe() with a concurrent cmd.Wait(), Wait already closed the
	// pipe read end and the final turn/completed frame is lost.
	unblock()

	select {
	case turnID := <-gotCompleted:
		if turnID != "turn-final" {
			t.Fatalf("turnID = %q, want %q", turnID, "turn-final")
		}
	case <-srv.Client().Done():
		select {
		case turnID := <-gotCompleted:
			if turnID != "turn-final" {
				t.Fatalf("turnID = %q, want %q", turnID, "turn-final")
			}
		default:
			t.Fatal("client read loop ended without receiving buffered turn/completed notification after child exit")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for buffered turn/completed notification")
	}
}

func TestCloseReturnsBoundedWhenEventHandlerBlocks(t *testing.T) {
	inHandler := make(chan struct{})
	releaseHandler := make(chan struct{})
	var enteredOnce, releasedOnce atomic.Bool
	release := func() {
		if releasedOnce.CompareAndSwap(false, true) {
			close(releaseHandler)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srv, err := Start(ctx, Config{
		Bin:          os.Args[0],
		Args:         []string{"-test.run=^TestHelperAppServer$", "--"},
		Env:          []string{"APPRUN_HELPER_MODE=exit_after_initialized"},
		StartTimeout: 5 * time.Second,
		NewClient: func(tr appserver.Transport) *appserver.Client {
			return appserver.NewClient(tr, appserver.WithEventHandler(func(method string, p *appserver.EventParams) {
				if method == appserver.NotifyTurnCompleted {
					if enteredOnce.CompareAndSwap(false, true) {
						close(inHandler)
					}
					<-releaseHandler
				}
			}))
		},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() {
		release()
		select {
		case <-srv.runDone:
		case <-time.After(5 * time.Second):
		}
	})

	select {
	case <-inHandler:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for event handler entry")
	}
	if err := srv.WaitExit(5 * time.Second); err != nil {
		t.Fatalf("WaitExit: %v", err)
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- srv.Close()
	}()

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-time.After(6 * time.Second):
		release()
		<-closeDone
		t.Fatal("Server.Close hung indefinitely on runDone while synchronous event handler was blocked")
	}
}
