package appserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// frameLimitTestFrame is a valid JSON-RPC response line well above the small
// limits used below.
func frameLimitTestFrame() []byte {
	return []byte(`{"jsonrpc":"2.0","id":1,"result":"` + strings.Repeat("a", 400) + `"}` + "\n")
}

// TestWithMaxFrameBytesPropagatesToTransport proves the option reaches the
// stdio transport's line reader instead of being stored on the client only.
func TestWithMaxFrameBytesPropagatesToTransport(t *testing.T) {
	tr := NewStdioTransport(bytes.NewReader(nil), io.Discard)
	c := NewClient(tr, WithMaxFrameBytes(128))

	st, ok := tr.(*stdioTransport)
	if !ok {
		t.Fatalf("transport = %T, want *stdioTransport", tr)
	}
	if st.maxLine != 128 {
		t.Fatalf("transport maxLine = %d, want 128 (option did not propagate)", st.maxLine)
	}
	if c.maxFrame != 128 {
		t.Fatalf("client maxFrame = %d, want 128", c.maxFrame)
	}
}

// TestWithMaxFrameBytesIgnoresNonPositive keeps the built-in default when the
// option is unset or invalid.
func TestWithMaxFrameBytesIgnoresNonPositive(t *testing.T) {
	for _, n := range []int{0, -1} {
		tr := NewStdioTransport(bytes.NewReader(nil), io.Discard)
		NewClient(tr, WithMaxFrameBytes(n))
		st := tr.(*stdioTransport)
		if st.maxLine != defaultMaxFrameBytes {
			t.Fatalf("WithMaxFrameBytes(%d) set maxLine = %d, want default %d", n, st.maxLine, defaultMaxFrameBytes)
		}
	}

	tr := NewStdioTransport(bytes.NewReader(nil), io.Discard)
	NewClient(tr)
	if tr.(*stdioTransport).maxLine != defaultMaxFrameBytes {
		t.Fatal("default client did not keep the transport default")
	}
}

// TestMaxFrameBytesShrinkAndGrowEnforced feeds one real frame under a tight
// limit (must be rejected) and a loose limit (must be accepted), proving the
// configured value is what the reader enforces in both directions.
func TestMaxFrameBytesShrinkAndGrowEnforced(t *testing.T) {
	frame := frameLimitTestFrame()

	t.Run("small limit rejects oversized real frame", func(t *testing.T) {
		tr := NewStdioTransport(bytes.NewReader(frame), io.Discard)
		NewClient(tr, WithMaxFrameBytes(64))
		_, err := tr.ReadFrame()
		if err == nil {
			t.Fatal("ReadFrame accepted a frame larger than the configured 64 bytes")
		}
		if !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("err = %v, want frame-exceeds error", err)
		}
	})

	t.Run("large limit accepts same frame", func(t *testing.T) {
		tr := NewStdioTransport(bytes.NewReader(frame), io.Discard)
		NewClient(tr, WithMaxFrameBytes(4096))
		line, err := tr.ReadFrame()
		if err != nil {
			t.Fatalf("ReadFrame with 4096-byte limit: %v", err)
		}
		if !bytes.Contains(line, []byte(strings.Repeat("a", 400))) {
			t.Fatalf("frame payload truncated: %d bytes", len(line))
		}
	})
}

// TestClientRunStopsOnOversizedFrame exercises the full read loop: a real
// oversized frame written to the transport makes Run return the limit error.
func TestClientRunStopsOnOversizedFrame(t *testing.T) {
	r, w := io.Pipe()
	tr := NewStdioTransport(r, io.Discard)
	c := NewClient(tr, WithMaxFrameBytes(64))

	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()

	frame := []byte(`{"jsonrpc":"2.0","id":1,"result":"` + strings.Repeat("x", 300) + `"}` + "\n")
	if _, err := w.Write(frame); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-runErr:
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("Run err = %v, want frame-exceeds error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop when the frame exceeded WithMaxFrameBytes")
	}

	_ = w.Close()
	_ = c.Close()
}

// TestCallOversizedFramePreservesHealthyClient proves an oversized outbound
// Call returns the frame-limit error without closing the stdio client,
// failing concurrent in-flight calls, or breaking subsequent RPCs.
func TestCallOversizedFramePreservesHealthyClient(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	defer inW.Close()
	defer outR.Close()
	defer outW.Close()

	c := NewClient(NewStdioTransport(outR, inW), WithMaxFrameBytes(256))
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = c.Run()
	}()
	defer func() {
		_ = outW.Close()
		_ = c.Close()
		<-runDone
	}()

	serverTr := NewStdioTransport(inR, outW)
	firstReceived := make(chan struct{})
	releaseFirst := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		for i := 0; i < 2; i++ {
			line, rErr := serverTr.ReadFrame()
			if rErr != nil {
				return
			}
			var req Request
			if err := json.Unmarshal(line, &req); err != nil {
				return
			}
			if i == 0 {
				close(firstReceived)
				<-releaseFirst
			}
			b, _ := json.Marshal(Response{JSONRPC: JSONRPCVersion, ID: req.ID, Result: json.RawMessage(`{}`)})
			if wErr := serverTr.WriteFrame(b); wErr != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Start a concurrent normal call and wait until the server has received it.
	firstErr := make(chan error, 1)
	go func() {
		firstErr <- c.Call(ctx, MethodThreadNameSet, ThreadNameSetParams{ThreadID: "th1", Name: "first"}, nil)
	}()
	select {
	case <-firstReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive concurrent sibling call")
	}

	// Send an oversized call; it must fail with the frame-limit error without closing c.
	oversizedErr := c.Call(ctx, MethodTurnStart, map[string]string{"prompt": strings.Repeat("a", 400)}, nil)
	if oversizedErr == nil {
		close(releaseFirst)
		t.Fatal("oversized Call succeeded, want frame-limit error")
	}
	if errors.Is(oversizedErr, ErrClosed) {
		close(releaseFirst)
		t.Fatalf("oversized Call returned ErrClosed (%v), want frame-limit error", oversizedErr)
	}
	if !strings.Contains(oversizedErr.Error(), "exceeds") {
		close(releaseFirst)
		t.Fatalf("oversized Call err = %v, want frame-exceeds error", oversizedErr)
	}
	select {
	case <-c.Done():
		close(releaseFirst)
		t.Fatal("client closed after oversized outbound Call")
	default:
	}

	// The concurrent sibling call and a subsequent call must both still succeed.
	close(releaseFirst)
	select {
	case err := <-firstErr:
		if err != nil {
			t.Fatalf("concurrent sibling call failed after oversized Call: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent sibling call did not complete")
	}

	if err := c.Call(ctx, MethodThreadNameSet, ThreadNameSetParams{ThreadID: "th1", Name: "second"}, nil); err != nil {
		t.Fatalf("subsequent call after oversized Call failed: %v", err)
	}
	<-serverDone
}

// TestApprovalOversizedResultSendsRPCError proves an approval/user-input reply
// exceeding the frame limit falls back to a JSON-RPC error response instead of
// being silently dropped and hanging the server request.
func TestApprovalOversizedResultSendsRPCError(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	defer inW.Close()
	defer outR.Close()
	defer outW.Close()

	c := NewClient(
		NewStdioTransport(outR, inW),
		WithMaxFrameBytes(256),
		WithApprovalHandler(func(ctx context.Context, req *ServerRequest, p *ApprovalRequest) (any, error) {
			return NewUserInputAnswer(map[string][]string{"q1": {strings.Repeat("x", 400)}}), nil
		}),
	)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = c.Run()
	}()
	defer func() {
		_ = outW.Close()
		_ = c.Close()
		<-runDone
	}()

	serverTr := NewStdioTransport(inR, outW)
	reqBytes, err := json.Marshal(map[string]any{
		"jsonrpc": JSONRPCVersion,
		"id":      "req-oversized",
		"method":  RequestUserInput,
		"params":  map[string]any{"threadId": "th1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := serverTr.WriteFrame(reqBytes); err != nil {
		t.Fatal(err)
	}

	replyCh := make(chan []byte, 1)
	readErrCh := make(chan error, 1)
	go func() {
		line, rErr := serverTr.ReadFrame()
		if rErr != nil {
			readErrCh <- rErr
			return
		}
		replyCh <- line
	}()

	select {
	case line := <-replyCh:
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.ID.String() != "s:req-oversized" {
			t.Fatalf("resp id = %s, want s:req-oversized", resp.ID.String())
		}
		if resp.Error == nil || resp.Error.Code != CodeInternalError {
			t.Fatalf("resp error = %+v, want CodeInternalError", resp.Error)
		}
		if !strings.Contains(resp.Error.Message, "exceeds") {
			t.Fatalf("resp error message = %q, want frame-exceeds detail", resp.Error.Message)
		}
	case rErr := <-readErrCh:
		t.Fatalf("server ReadFrame error: %v", rErr)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected JSON-RPC error response for oversized approval result")
	}
}
