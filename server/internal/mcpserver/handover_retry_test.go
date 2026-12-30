package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCallNodeHotHandoverBoundedRetryPreservesOpID(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "on")
	origDial, origRetry, origWindow := dialNode, retryEvery, handoverCallRetryWindow
	t.Cleanup(func() {
		dialNode, retryEvery, handoverCallRetryWindow = origDial, origRetry, origWindow
	})
	retryEvery = 5 * time.Millisecond
	handoverCallRetryWindow = 500 * time.Millisecond

	var dedup atomic.Bool
	dedup.Store(true)
	ctx := withOpIDDedup(t.Context(), &dedup)

	var attempts atomic.Int32
	var seenOpIDs []string
	dialNode = func(_ context.Context, req any) ([]byte, error) {
		m := req.(map[string]any)
		seenOpIDs = append(seenOpIDs, m["op_id"].(string))
		switch attempts.Add(1) {
		case 1:
			return nil, io.EOF // transport drop mid-handover (allowed because opIDDedupEnabled)
		case 2:
			b, _ := json.Marshal(proto.TextResult("Persona hub is not connected", true))
			return b, nil // unambiguous pre-dispatch offline reply
		case 3:
			b, _ := json.Marshal(proto.TextResult("Persona hub error: assistant_offline during manager handover", true))
			return b, nil
		default:
			b, _ := json.Marshal(proto.TextResult("ok-after-handover", false))
			return b, nil
		}
	}

	req := map[string]any{"kind": "mcp.call", "name": "phone_ping", "op_id": "op-handover-123"}
	line, err := callNode(ctx, req)
	if err != nil {
		t.Fatalf("callNode err = %v, want nil", err)
	}
	var res proto.ToolResult
	if err := json.Unmarshal(line, &res); err != nil || res.IsError || len(res.Content) != 1 || res.Content[0].Text != "ok-after-handover" {
		t.Fatalf("unexpected final result: %+v (err=%v)", res, err)
	}
	if attempts.Load() != 4 {
		t.Fatalf("attempts = %d, want 4", attempts.Load())
	}
	for i, id := range seenOpIDs {
		if id != "op-handover-123" {
			t.Fatalf("attempt %d op_id = %q, want op-handover-123", i, id)
		}
	}
}

func TestCallNodeHotHandoverP05RegressionGuards(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "on")
	origDial, origRetry, origWindow, origRedial := dialNode, retryEvery, handoverCallRetryWindow, callRedialFor
	t.Cleanup(func() {
		dialNode, retryEvery, handoverCallRetryWindow, callRedialFor = origDial, origRetry, origWindow, origRedial
	})
	retryEvery = 5 * time.Millisecond
	handoverCallRetryWindow = 60 * time.Millisecond
	callRedialFor = 5 * time.Second

	req := map[string]any{"kind": "mcp.call", "name": "mail_send", "op_id": "op-guard-1"}

	// 1. Without opIDDedupEnabled announcement, post-send io.EOF MUST NOT be retried even with hot handover on.
	var attempts atomic.Int32
	dialNode = func(_ context.Context, _ any) ([]byte, error) {
		attempts.Add(1)
		return nil, io.EOF
	}
	if _, err := callNode(t.Context(), req); !errors.Is(err, io.EOF) {
		t.Fatalf("unannounced io.EOF err = %v, want io.EOF", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("unannounced io.EOF attempts = %d, want 1", attempts.Load())
	}

	// 2. Broad external 503 / node_gone texts MUST NOT be retried even when opIDDedupEnabled is true.
	var dedup atomic.Bool
	dedup.Store(true)
	dedupCtx := withOpIDDedup(t.Context(), &dedup)
	for _, msg := range []string{
		"upstream API returned 503 Service Unavailable",
		"payment gateway temporarily unavailable",
		"node_gone after command started",
	} {
		attempts.Store(0)
		dialNode = func(_ context.Context, _ any) ([]byte, error) {
			attempts.Add(1)
			return json.Marshal(proto.TextResult(msg, true))
		}
		line, err := callNode(dedupCtx, req)
		if err != nil {
			t.Fatalf("msg=%q err = %v", msg, err)
		}
		var res proto.ToolResult
		_ = json.Unmarshal(line, &res)
		if !res.IsError || attempts.Load() != 1 {
			t.Fatalf("msg=%q should not retry: attempts=%d isError=%v", msg, attempts.Load(), res.IsError)
		}
	}

	// 3. Cancellation during transient-reply backoff MUST return non-nil ctx.Err() (never (nil, nil)).
	cctx, cancel := context.WithCancel(dedupCtx)
	retryEvery = 200 * time.Millisecond
	handoverCallRetryWindow = 5 * time.Second
	dialNode = func(_ context.Context, _ any) ([]byte, error) {
		go cancel()
		return json.Marshal(proto.TextResult("Persona hub is not connected", true))
	}
	if line, err := callNode(cctx, req); err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled transient retry = (%q, %v), want (nil, context.Canceled)", string(line), err)
	}

	// 4. ErrNoNode followed by transient handover reply clamps redialUntil to handoverCallRetryWindow (not 5s callRedialFor).
	retryEvery = 5 * time.Millisecond
	handoverCallRetryWindow = 40 * time.Millisecond
	callRedialFor = 5 * time.Second
	attempts.Store(0)
	dialNode = func(_ context.Context, _ any) ([]byte, error) {
		if attempts.Add(1) == 1 {
			return nil, nodeclient.ErrNoNode
		}
		return json.Marshal(proto.TextResult("Persona hub is not connected", true))
	}
	started := time.Now()
	_, err := callNode(dedupCtx, req)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("clamped retry err = %v, want nil (final transient reply)", err)
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("clamped retry took %s, expected <= handoverCallRetryWindow (~40ms)", elapsed)
	}
}

func TestCallNodeHotHandoverOffKeepsOriginalNoRetryBehavior(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "off")
	origDial, origRetry := dialNode, retryEvery
	t.Cleanup(func() { dialNode, retryEvery = origDial, origRetry })
	retryEvery = 5 * time.Millisecond

	var attempts atomic.Int32
	dialNode = func(_ context.Context, _ any) ([]byte, error) {
		attempts.Add(1)
		return nil, io.EOF
	}
	req := map[string]any{"kind": "mcp.call", "name": "phone_ping", "op_id": "op-off-1"}
	if _, err := callNode(t.Context(), req); !errors.Is(err, io.EOF) {
		t.Fatalf("callNode with flag off err = %v, want io.EOF", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts with flag off = %d, want 1 (no retry)", attempts.Load())
	}

	// Transient tool error reply is also returned as-is when flag is off.
	attempts.Store(0)
	dialNode = func(_ context.Context, _ any) ([]byte, error) {
		attempts.Add(1)
		return json.Marshal(proto.TextResult("Persona hub is not connected", true))
	}
	line, err := callNode(t.Context(), req)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	var res proto.ToolResult
	_ = json.Unmarshal(line, &res)
	if !res.IsError || attempts.Load() != 1 {
		t.Fatalf("flag off should not retry tool error: isError=%v attempts=%d", res.IsError, attempts.Load())
	}
}

func TestCallNodeCanceledBeforeDialReturnReturnsCtxErr(t *testing.T) {
	origDial := dialNode
	t.Cleanup(func() { dialNode = origDial })

	transientJSON, err := json.Marshal(proto.TextResult("Persona hub is not connected", true))
	if err != nil {
		t.Fatal(err)
	}
	okJSON, err := json.Marshal(proto.TextResult("completed-ok", false))
	if err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"kind": "mcp.call", "name": "mail_send", "op_id": "op-sync-cancel-1"}

	t.Run("synchronous cancel with hot handover transient reply", func(t *testing.T) {
		t.Setenv(assistantwire.EnvHotHandover, "on")
		var dedup atomic.Bool
		dedup.Store(true)
		cctx, cancel := context.WithCancel(withOpIDDedup(t.Context(), &dedup))
		dialNode = func(_ context.Context, _ any) ([]byte, error) {
			cancel()
			return transientJSON, nil
		}
		line, err := callNode(cctx, req)
		if line != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("callNode = (%q, %v), want (nil, context.Canceled)", string(line), err)
		}
	})

	t.Run("deadline exceeded with hot handover transient reply", func(t *testing.T) {
		t.Setenv(assistantwire.EnvHotHandover, "on")
		dctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		t.Cleanup(cancel)
		dialNode = func(_ context.Context, _ any) ([]byte, error) {
			return transientJSON, nil
		}
		line, err := callNode(dctx, req)
		if line != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("callNode = (%q, %v), want (nil, context.DeadlineExceeded)", string(line), err)
		}
	})

	t.Run("non-nil dial error preserved on canceled ctx", func(t *testing.T) {
		t.Setenv(assistantwire.EnvHotHandover, "on")
		cctx, cancel := context.WithCancel(t.Context())
		dialNode = func(_ context.Context, _ any) ([]byte, error) {
			cancel()
			return []byte("partial"), io.EOF
		}
		line, err := callNode(cctx, req)
		if string(line) != "partial" || !errors.Is(err, io.EOF) {
			t.Fatalf("callNode = (%q, %v), want (%q, io.EOF)", string(line), err, "partial")
		}
	})

	t.Run("completed non-retryable reply preserved on canceled ctx", func(t *testing.T) {
		t.Setenv(assistantwire.EnvHotHandover, "on")
		cctx, cancel := context.WithCancel(t.Context())
		dialNode = func(_ context.Context, _ any) ([]byte, error) {
			cancel()
			return okJSON, nil
		}
		line, err := callNode(cctx, req)
		if err != nil || string(line) != string(okJSON) {
			t.Fatalf("hot handover on non-retryable callNode = (%q, %v), want (%q, nil)", string(line), err, string(okJSON))
		}

		t.Setenv(assistantwire.EnvHotHandover, "off")
		cctxOff, cancelOff := context.WithCancel(t.Context())
		dialNode = func(_ context.Context, _ any) ([]byte, error) {
			cancelOff()
			return transientJSON, nil
		}
		line, err = callNode(cctxOff, req)
		if err != nil || string(line) != string(transientJSON) {
			t.Fatalf("hot handover off callNode = (%q, %v), want (%q, nil)", string(line), err, string(transientJSON))
		}
	})
}
