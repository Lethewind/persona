package cursor

import (
	"context"
	"net"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCursorACPNilProcGuardNoPanic(t *testing.T) {
	t.Parallel()

	// 1. Nil receiver guards on cursorACPProc must return errors / false without panicking.
	var nilProc *cursorACPProc
	if err := nilProc.Call(context.Background(), "session/prompt", nil, nil); err == nil {
		t.Fatal("expected error from (*cursorACPProc)(nil).Call, got nil")
	}
	if err := nilProc.Notify("session/cancel", nil); err == nil {
		t.Fatal("expected error from (*cursorACPProc)(nil).Notify, got nil")
	}
	if nilProc.Alive() {
		t.Fatal("expected (*cursorACPProc)(nil).Alive() == false")
	}
	nilProc.Close()

	// 2. runOnePrompt when s.proc == nil due to session close/stop must settle silently
	//    with StatusIdle, StopUser, TurnErrorStopped, and no error item.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := c1.Read(buf); err != nil {
				return
			}
		}
	}()
	b := newCursorACPBridge(t.TempDir(), c2, func(string, ...any) {})

	closedSession := newCursorSessionForTest("cursor-cli-closed-test", "closed-test", proto.StatusWorking, true, nil)
	b.runOnePrompt(context.Background(), closedSession, cursorACPQueuedPrompt{text: "hello"}, false)

	closedSession.mu.Lock()
	if closedSession.status != proto.StatusIdle {
		t.Fatalf("closed session status = %q, want %q", closedSession.status, proto.StatusIdle)
	}
	if closedSession.stopCause != proto.StopUser {
		t.Fatalf("closed session stopCause = %q, want %q", closedSession.stopCause, proto.StopUser)
	}
	if closedSession.turnErrorKind != proto.TurnErrorStopped {
		t.Fatalf("closed session turnErrorKind = %q, want %q", closedSession.turnErrorKind, proto.TurnErrorStopped)
	}
	for _, it := range closedSession.items {
		if it.IsError {
			t.Fatalf("expected no error item on closed session, got %+v", it)
		}
	}
	closedSession.mu.Unlock()

	// 3. settlePromptWithoutProc when s.proc == nil due to unexpected process exit
	//    (not closed/canceled) must record a visible assistant error item and set
	//    non-empty stopCause and turnErrorKind so users and supervisors see the failure.
	exitedSession := newCursorSessionForTest("cursor-cli-exited-test", "exited-test", proto.StatusIdle, false, nil)
	b.settlePromptWithoutProc(context.Background(), exitedSession)

	exitedSession.mu.Lock()
	if exitedSession.status != proto.StatusIdle {
		t.Fatalf("exited session status = %q, want %q", exitedSession.status, proto.StatusIdle)
	}
	if exitedSession.stopCause == "" || exitedSession.stopCause == proto.StopUnknown {
		t.Fatalf("exited session stopCause = %q, want non-empty failure cause", exitedSession.stopCause)
	}
	if exitedSession.turnErrorKind == "" || exitedSession.turnError == "" {
		t.Fatalf("exited session turnErrorKind=%q turnError=%q, want both non-empty", exitedSession.turnErrorKind, exitedSession.turnError)
	}
	var errCount int
	for _, it := range exitedSession.items {
		if it.IsError && it.Role == "assistant" {
			errCount++
		}
	}
	if errCount != 1 {
		t.Fatalf("exited session assistant error items = %d, want 1", errCount)
	}
	exitedSession.mu.Unlock()

	// 4. runOnePrompt end-to-end when the subprocess has already closed (not explicitly
	//    closed/canceled): proc.Call returns the process-closed error and records one
	//    visible assistant error item with non-empty stopCause and turnErrorKind.
	deadProc := &cursorACPProc{closed: true, closeErr: errCursorACPProcUnavailable, done: make(chan struct{})} // simulates process dying right after ensureLoaded check
	deadSession := newCursorSessionForTest("cursor-cli-dead-proc-test", "dead-proc-test", proto.StatusIdle, false, deadProc)
	deadSession.loaded = true
	b.runOnePrompt(context.Background(), deadSession, cursorACPQueuedPrompt{text: "ping"}, true)

	deadSession.mu.Lock()
	if deadSession.status != proto.StatusIdle {
		t.Fatalf("dead proc session status = %q, want %q", deadSession.status, proto.StatusIdle)
	}
	if deadSession.stopCause == "" || deadSession.stopCause == proto.StopUnknown {
		t.Fatalf("dead proc session stopCause = %q, want non-empty failure cause", deadSession.stopCause)
	}
	if deadSession.turnErrorKind == "" || deadSession.turnError == "" {
		t.Fatalf("dead proc session turnErrorKind=%q turnError=%q, want both non-empty", deadSession.turnErrorKind, deadSession.turnError)
	}
	var deadErrCount int
	for _, it := range deadSession.items {
		if it.IsError && it.Role == "assistant" {
			deadErrCount++
		}
	}
	if deadErrCount != 1 {
		t.Fatalf("dead proc session assistant error items = %d, want 1", deadErrCount)
	}
	deadSession.mu.Unlock()
}
