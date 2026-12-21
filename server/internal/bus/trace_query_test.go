package bus

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestClientRecordsSpanAndAnswersTraceQuery(t *testing.T) {
	f := &fakeHub{}
	srv := httptest.NewServer(f)
	defer srv.Close()

	ring := causaltrace.NewRing(32)
	const (
		hubTP   = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		lineage = rpc.LineageID("lin_bus_fanout_1")
	)

	var seenLineage string
	c := &Client{
		Hub: srv.URL, Token: "t", HelloMethod: "manager.hello",
		HelloParams: func() any { return nil },
		OnHello:     func(json.RawMessage) error { return nil },
		TraceRing:   ring,
		OnRequest: func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			seenLineage = causaltrace.LineageOf(ctx)
			return map[string]string{"trace_id": causaltrace.TraceIDOf(ctx), "lineage_id": seenLineage}, nil
		},
		QueryNodeTraces: func(_ context.Context, q assistantwire.TraceQuery) ([]assistantwire.TraceSpan, []assistantwire.TraceSourceStatus, bool) {
			return []assistantwire.TraceSpan{{
					TraceID:    assistantwire.TraceQueryID(traceID),
					SpanID:     "1122334455667788",
					LineageID:  lineage,
					Process:    assistantwire.TraceProcessNode,
					Instance:   "node-box",
					Component:  "node",
					Method:     "session.send",
					StartedAt:  time.Now().UTC(),
					DurationMS: 4,
					Status:     assistantwire.TraceSpanOK,
				}},
				[]assistantwire.TraceSourceStatus{{
					Process:   assistantwire.TraceProcessNode,
					Instance:  "node-box",
					Outcome:   assistantwire.TraceSourceOK,
					SpanCount: 1,
				}},
				false
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	requireNoError(t, c.Wait(ctx))
	f.mu.Lock()
	hub := f.peers[len(f.peers)-1]
	f.mu.Unlock()

	var echo map[string]string
	if err := hub.Call(rpc.WithLineage(rpc.WithTrace(ctx, hubTP), lineage), "devices.call", map[string]any{"x": 1}, &echo); err != nil {
		t.Fatalf("traced call: %v", err)
	}
	if echo["trace_id"] != traceID || echo["lineage_id"] != string(lineage) {
		t.Fatalf("manager handler saw %+v, want trace=%s lineage=%s", echo, traceID, lineage)
	}

	// N-1 hub omits trace and lineage: manager auto-generates both.
	var autoEcho map[string]string
	if err := hub.Call(ctx, "http.request", map[string]any{}, &autoEcho); err != nil {
		t.Fatalf("untraced N-1 call: %v", err)
	}
	if !causaltrace.ValidTraceID(autoEcho["trace_id"]) || !causaltrace.ValidLineageID(autoEcho["lineage_id"]) {
		t.Fatalf("N-1 auto-generated trace/lineage invalid: %+v", autoEcho)
	}

	// Query by lineage_id with include_nodes=true.
	var res assistantwire.TraceQueryResult
	if err := hub.Call(ctx, assistantwire.MethodDebugTraceQuery, assistantwire.TraceQuery{
		ID:           assistantwire.TraceQueryID(lineage),
		Limit:        50,
		IncludeNodes: true,
	}, &res); err != nil {
		t.Fatalf("trace_query: %v", err)
	}
	if len(res.Spans) != 2 {
		t.Fatalf("got %d spans, want 2 (manager + node): %+v", len(res.Spans), res.Spans)
	}
	if len(res.Sources) != 2 {
		t.Fatalf("got %d sources, want 2: %+v", len(res.Sources), res.Sources)
	}

	// Verify control-lane inclusion.
	p := rpc.New("h", nil)
	ApplyLimits(p, MaxMessage, "mgr-test", nil)
	if !slices.Contains(p.Limits.ControlMethods, assistantwire.MethodDebugTraceQuery) {
		t.Fatalf("MethodDebugTraceQuery missing from bus control methods")
	}

	cancel()
	<-done
}

func TestHandleTraceQueryRecentWithNodesKeepsNewestAndNormalizesQuery(t *testing.T) {
	ring := causaltrace.NewRing(16)
	t0 := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	ring.Record(causaltrace.NewSpan("4bf92f3577b34da6a3ce929d0e0e4736", "0000000000000001", "", "lin_1", nil, causaltrace.ProcessManager, "mgr", "bus", "old-mgr", t0, 1, causaltrace.StatusOK, "", nil))
	ring.Record(causaltrace.NewSpan("4bf92f3577b34da6a3ce929d0e0e4736", "0000000000000002", "", "lin_2", nil, causaltrace.ProcessManager, "mgr", "bus", "mid-mgr", t0.Add(10*time.Millisecond), 1, causaltrace.StatusOK, "", nil))

	var seenQuery assistantwire.TraceQuery
	c := &Client{
		TraceRing: ring,
		QueryNodeTraces: func(_ context.Context, q assistantwire.TraceQuery) ([]assistantwire.TraceSpan, []assistantwire.TraceSourceStatus, bool) {
			seenQuery = q
			return []assistantwire.TraceSpan{
				{
					TraceID:    "4bf92f3577b34da6a3ce929d0e0e4736",
					SpanID:     "0000000000000003",
					LineageID:  "lin_3",
					Process:    assistantwire.TraceProcessNode,
					Instance:   "node-1",
					Method:     "newest-node",
					StartedAt:  t0.Add(20 * time.Millisecond),
					DurationMS: 2,
					Status:     assistantwire.TraceSpanOK,
				},
			}, []assistantwire.TraceSourceStatus{{Process: assistantwire.TraceProcessNode, Instance: "node-1", Outcome: assistantwire.TraceSourceOK, SpanCount: 1}}, false
		},
	}

	params, _ := json.Marshal(assistantwire.TraceQuery{ID: "  ", Limit: 2, IncludeNodes: true})
	res, err := c.handleTraceQuery(context.Background(), params)
	if err != nil {
		t.Fatalf("handleTraceQuery: %v", err)
	}
	if seenQuery.ID != "" || seenQuery.Limit != 2 {
		t.Fatalf("normalized query not passed to node querier: %+v", seenQuery)
	}
	if !res.Truncated {
		t.Fatalf("expected truncated=true when merged recent spans > limit")
	}
	if len(res.Spans) != 2 || res.Spans[0].Method != "mid-mgr" || res.Spans[1].Method != "newest-node" {
		t.Fatalf("expected newest 2 spans [mid-mgr, newest-node], got %+v", res.Spans)
	}
}

func TestClientNotifyContextPropagatesTraceAfterCancel(t *testing.T) {
	f := &fakeHub{}
	srv := httptest.NewServer(f)
	defer srv.Close()

	ring := causaltrace.NewRing(16)
	const (
		hubTP   = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		lineage = rpc.LineageID("lin_broadcast_ctx_1")
	)

	c := &Client{
		Hub: srv.URL, Token: "t", HelloMethod: "manager.hello",
		HelloParams: func() any { return nil },
		OnHello:     func(json.RawMessage) error { return nil },
		TraceRing:   ring,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	requireNoError(t, c.Wait(ctx))
	f.mu.Lock()
	hub := f.peers[len(f.peers)-1]
	f.mu.Unlock()

	type seenEvent struct {
		event   string
		trace   string
		lineage rpc.LineageID
	}
	gotCh := make(chan seenEvent, 2)
	hub.AcceptTrace = true
	hub.OnEventContext = func(evCtx context.Context, event string, _ json.RawMessage) {
		gotCh <- seenEvent{event: event, trace: rpc.CallerTrace(evCtx), lineage: rpc.CallerLineage(evCtx)}
	}

	// Simulate a request handler whose ctx carries an active manager span, then gets cancelled
	// while a detached broadcast notification proceeds via context.WithoutCancel.
	reqCtx, reqCancel := context.WithCancel(ctx)
	spanCtx, endSpan := causaltrace.StartSpan(reqCtx, ring, causaltrace.ProcessManager, "mgr-test", "bus", "http.request", hubTP, string(lineage))
	wantTP := causaltrace.TraceparentOf(spanCtx)
	reqCancel() // original request cancelled before notification executes
	requireNoError(t, c.NotifyContext(context.WithoutCancel(spanCtx), assistantwire.EventBroadcast, map[string]string{"type": "ping"}))
	endSpan(nil, "")

	select {
	case ev := <-gotCh:
		if ev.event != assistantwire.EventBroadcast || ev.trace != wantTP || ev.lineage != lineage {
			t.Fatalf("traced NotifyContext delivered %+v, want event=%s trace=%s lineage=%s", ev, assistantwire.EventBroadcast, wantTP, lineage)
		}
		if gotTID, _, _, ok := causaltrace.ParseTraceparent(ev.trace); !ok || gotTID != traceID {
			t.Fatalf("unexpected traceparent %q", ev.trace)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for traced broadcast event")
	}

	// Untraced Notify must carry empty trace and lineage.
	requireNoError(t, c.Notify(assistantwire.EventBroadcast, map[string]string{"type": "plain"}))
	select {
	case ev := <-gotCh:
		if ev.trace != "" || ev.lineage != "" {
			t.Fatalf("untraced Notify carried trace=%q lineage=%q", ev.trace, ev.lineage)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for plain broadcast event")
	}

	cancel()
	<-done
}
