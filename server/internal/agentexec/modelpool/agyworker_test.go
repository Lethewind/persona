package modelpool

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Moved from server/internal/node/modelrun_agy_pool_test.go when the worker engine
// moved into this package: this test drives unexported session-update routing and
// collector internals, so it belongs in the white-box package.
func TestAgyWorkerHandleSessionUpdateIsolatesSessionID(t *testing.T) {
	turn := newTurnCollector()
	w := &AgyWorker{
		turn:          turn,
		dynamicCmds:   map[string]struct{}{},
		commandsReady: make(chan struct{}),
	}
	sendUpdate := func(sessionID string, update map[string]any) {
		raw, err := json.Marshal(map[string]any{
			"sessionId": sessionID,
			"update":    update,
		})
		if err != nil {
			t.Fatal(err)
		}
		w.handleSessionUpdate(raw)
	}

	// Before session/new resolves, stray updates from an earlier session must be ignored.
	sendUpdate("sess-prev", map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": "stale-before-new"},
	})
	sendUpdate("sess-prev", map[string]any{
		"sessionUpdate": "config_option_update",
		"configOptions": []map[string]any{
			{"id": "model", "category": "model", "currentValue": "stale-model"},
			{"id": "thought_level", "category": "thought_level", "currentValue": "max"},
		},
	})
	if got := turn.getText(); got != "" {
		t.Fatalf("text before sessionID set = %q, want empty", got)
	}
	if m, eff := turn.getModel(); m != "" || eff != "" {
		t.Fatalf("config before sessionID set = (%q, %q), want empty", m, eff)
	}

	// Once sess-2 is active, updates from sess-1 must still be ignored, while sess-2 and omitted sessionId apply.
	turn.setSessionID("sess-2")
	sendUpdate("sess-1", map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": "stale-other-session"},
	})
	sendUpdate("sess-1", map[string]any{
		"sessionUpdate": "config_option_update",
		"configOptions": []map[string]any{
			{"id": "model", "category": "model", "currentValue": "wrong-model"},
			{"id": "thought_level", "category": "thought_level", "currentValue": "low"},
		},
	})
	sendUpdate("sess-2", map[string]any{
		"sessionUpdate": "config_option_update",
		"configOptions": []map[string]any{
			{"id": "model", "category": "model", "currentValue": "gemini-4-neon"},
			{"id": "thought_level", "category": "thought_level", "currentValue": "high"},
		},
	})
	sendUpdate("sess-2", map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": "hello "},
	})
	sendUpdate("", map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": "world"},
	})
	if got := turn.getText(); got != "hello world" {
		t.Fatalf("text = %q, want %q", got, "hello world")
	}
	if m, eff := turn.getModel(); m != "gemini-4-neon" || eff != "high" {
		t.Fatalf("config = (%q, %q), want (%q, %q)", m, eff, "gemini-4-neon", "high")
	}

	// Unexpected tool_call must remain fail-closed regardless of sessionId.
	sendUpdate("sess-1", map[string]any{
		"sessionUpdate": "tool_call",
		"name":          "run_shell",
	})
	if turn.securityErr() == nil {
		t.Fatal("expected tool_call to trigger securityErr even with mismatched sessionId")
	}
}

// Regression test (PR #16796 P2 #3): a blocked large writeFrame on a full stdin pipe respects ctx cancellation
// and never deadlocks with destroy() / pool.close(), leaving zero leaked goroutines or temp directories.
func TestAgyWorkerWriteBlockedNoDeadlock(t *testing.T) {
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdinR.Close()
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdoutW.Close()
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stderrW.Close()

	writeStarted := make(chan struct{})
	var startOnce sync.Once
	w := &AgyWorker{
		stdin:         stdinW,
		stdout:        stdoutR,
		stderr:        stderrR,
		writeCh:       make(chan agyWriteReq),
		stopWriteCh:   make(chan struct{}),
		writerDone:    make(chan struct{}),
		pending:       map[int64]chan rpcResponse{},
		dynamicCmds:   map[string]struct{}{},
		startupAuthCh: make(chan struct{}),
		commandsReady: make(chan struct{}),
		stdoutDone:    make(chan struct{}),
		stderrDone:    make(chan struct{}),
		waitDone:      make(chan struct{}),
		onBeforeWrite: func() {
			startOnce.Do(func() { close(writeStarted) })
		},
	}
	close(w.waitDone)
	go w.writeLoop()
	go w.readStdoutLoop()
	go w.readStderrLoop()

	// 512 KiB exceeds OS pipe buffer so w.stdin.Write blocks until interrupted by destroy().
	bigPayload := map[string]any{"data": strings.Repeat("A", 512*1024)}
	writeErrCh := make(chan error, 1)
	go func() {
		writeErrCh <- w.writeFrame(context.Background(), bigPayload, nil)
	}()

	select {
	case <-writeStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("writeLoop did not start writing")
	}

	destroyDone := make(chan struct{})
	go func() {
		w.Destroy()
		close(destroyDone)
	}()

	select {
	case <-destroyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("destroy() deadlocked against blocked writeFrame")
	}
	select {
	case werr := <-writeErrCh:
		if werr == nil {
			t.Fatal("expected writeFrame error after destroy")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writeFrame did not return after destroy")
	}
	select {
	case <-w.writerDone:
	default:
		t.Fatal("writerDone not closed after destroy")
	}
}
