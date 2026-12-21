package runtimeextras

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStartNodeSpanAndPropagateRuntimeTrace(t *testing.T) {
	ring := causaltrace.NewRing(32)
	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		parent  = "00f067aa0ba902b7"
		tp      = "00-" + traceID + "-" + parent + "-01"
		lin     = "lin_node_rt_1"
	)

	// Ping and debug.trace_query must not clutter the ring.
	for _, skipped := range []string{"ping", proto.MethodDebugTraceQuery} {
		_, end := StartNodeSpanIn(context.Background(), ring, skipped)
		end(nil)
	}
	if got := ring.Recent(10); len(got) != 0 {
		t.Fatalf("expected skipped methods not to record spans, got %d", len(got))
	}

	// Real Manager -> Node -> Runtime pipe to exercise rpc.CallerTrace + PropagateRuntimeTrace.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	mgrSide, nodeSide := net.Pipe()
	nodeRtSide, rtSide := net.Pipe()
	t.Cleanup(func() {
		_ = mgrSide.Close()
		_ = nodeSide.Close()
		_ = nodeRtSide.Close()
		_ = rtSide.Close()
	})

	mgrPeer, nodePeer := rpc.New("m", mgrSide), rpc.New("n", nodeSide)
	nodePeer.AcceptTrace = true
	nodeRtPeer, rtPeer := rpc.New("nr", nodeRtSide), rpc.New("rt", rtSide)
	rtPeer.AcceptTrace = true

	var rtSeenTP, rtSeenLin string
	rtPeer.OnRequest = func(rctx context.Context, _ string, _ json.RawMessage) (any, error) {
		rtSeenTP = rpc.CallerTrace(rctx)
		rtSeenLin = string(rpc.CallerLineage(rctx))
		return nil, &rpc.Error{Code: "busy", Message: "agent busy"}
	}
	nodePeer.OnRequest = func(nctx context.Context, method string, _ json.RawMessage) (any, error) {
		spanCtx, end := StartNodeSpanIn(nctx, ring, method)
		var out json.RawMessage
		err := nodeRtPeer.Call(PropagateRuntimeTrace(spanCtx), "runtime.exec", map[string]string{"op": "send"}, &out)
		end(err)
		return out, err
	}

	go func() { _ = mgrPeer.Serve(ctx, mgrSide) }()
	go func() { _ = nodePeer.Serve(ctx, nodeSide) }()
	go func() { _ = nodeRtPeer.Serve(ctx, nodeRtSide) }()
	go func() { _ = rtPeer.Serve(ctx, rtSide) }()

	var out json.RawMessage
	err := mgrPeer.Call(rpc.WithLineage(rpc.WithTrace(ctx, tp), rpc.LineageID(lin)), "session.send", map[string]string{}, &out)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "busy" {
		t.Fatalf("expected busy rpc error, got %v", err)
	}
	if !strings.HasPrefix(rtSeenTP, "00-"+traceID+"-") || rtSeenTP == tp {
		t.Fatalf("runtime expected child traceparent under %s, got %q", traceID, rtSeenTP)
	}
	if rtSeenLin != lin {
		t.Fatalf("runtime lineage = %q, want %q", rtSeenLin, lin)
	}

	spans, _ := ring.Query(traceID, 10)
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	s := spans[0]
	if s.ParentSpanID() != parent || s.LineageID() != lin || s.Method() != "session.send" || s.ErrorCode() != "busy" {
		t.Fatalf("unexpected span: parent=%q lineage=%q method=%q code=%q", s.ParentSpanID(), s.LineageID(), s.Method(), s.ErrorCode())
	}
}

func TestRuntimeLogHelpersRedactAndClassifyForErrreport(t *testing.T) {
	var lines []string
	logf := func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	LogNodeConnectionLost(logf, errors.New("eof"), 30*time.Second)
	LogRuntime(logf, "connected", "claude", 2, "ready", nil)
	LogRuntime(logf, "disconnected", "claude", 2, "", errors.New("broken pipe"))
	LogDaemon(logf, "started", "codex", "http://127.0.0.1:9999", nil)
	LogDaemon(logf, "failed", "codex", "http://127.0.0.1:9999", errors.New("timeout"))

	if len(lines) != 5 {
		t.Fatalf("expected 5 log lines, got %d", len(lines))
	}
	for i, line := range lines {
		// None of Info or Warn should be falsely classified as an error line by errreport.
		if errreport.IsErrorLine("node: 2026/12/20 00:00:00 " + line) {
			t.Errorf("line %d should not trigger errreport.IsErrorLine: %q", i, line)
		}
		if !strings.Contains(line, "component=") {
			t.Errorf("line %d missing component attr: %q", i, line)
		}
	}
}
