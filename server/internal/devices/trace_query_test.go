package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestQueryNodeTracesFanoutAndNMinus1Unsupported(t *testing.T) {
	d := newTestDevices(t)
	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		lineage = rpc.LineageID("lin_node_fanout")
	)

	// Node 1: supports debug.trace_query.
	m1 := newMachine(d, MachineConfig{ID: "node-new", Name: "New Node", Kind: "local"})
	m1Side, n1Side := net.Pipe()
	t.Cleanup(func() { _ = m1Side.Close(); _ = n1Side.Close() })
	m1Peer, n1Peer := rpc.New("m", m1Side), rpc.New("n", n1Side)
	n1Peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != proto.MethodDebugTraceQuery {
			return nil, &rpc.Error{Code: "unknown_method", Message: "unknown method " + method}
		}
		var q proto.CausalTraceQuery
		_ = json.Unmarshal(params, &q)
		return proto.CausalTraceResult{
			Spans: []proto.CausalTraceSpan{{
				TraceID:    proto.RelayTraceID(traceID),
				SpanID:     "1111222233334444",
				LineageID:  lineage,
				Process:    "node",
				Instance:   "node-new",
				Component:  "node",
				Method:     "session.send",
				StartedAt:  time.Now().UTC(),
				DurationMS: 7,
				Status:     "ok",
			}},
		}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = m1Peer.Serve(ctx, m1Side) }()
	go func() { _ = n1Peer.Serve(ctx, n1Side) }()
	m1.peer = m1Peer

	// Node 2: N-1 legacy node returning unknown method.
	m2 := newMachine(d, MachineConfig{ID: "node-old", Name: "Old Node", Kind: "local"})
	m2Side, n2Side := net.Pipe()
	t.Cleanup(func() { _ = m2Side.Close(); _ = n2Side.Close() })
	m2Peer, n2Peer := rpc.New("m", m2Side), rpc.New("n", n2Side)
	n2Peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: "unknown_method", Message: "unknown method " + method}
	}
	go func() { _ = m2Peer.Serve(ctx, m2Side) }()
	go func() { _ = n2Peer.Serve(ctx, n2Side) }()
	m2.peer = m2Peer

	// Node 3: offline node.
	m3 := newMachine(d, MachineConfig{ID: "node-offline", Name: "Offline Node", Kind: "local"})

	d.mu.Lock()
	d.entries = []*Machine{m1, m2, m3}
	d.byID = map[string]*Machine{"node-new": m1, "node-old": m2, "node-offline": m3}
	d.mu.Unlock()

	spans, sources, trunc := d.QueryNodeTraces(ctx, assistantwire.TraceQuery{
		ID:           assistantwire.TraceQueryID(lineage),
		Limit:        50,
		IncludeNodes: true,
	})
	if trunc {
		t.Fatalf("unexpected truncated=true")
	}
	if len(spans) != 1 || spans[0].Instance != "node-new" || spans[0].LineageID != lineage {
		t.Fatalf("spans = %+v, want 1 span from node-new", spans)
	}
	gotOutcome := map[string]assistantwire.TraceSourceOutcome{}
	for _, s := range sources {
		gotOutcome[s.Instance] = s.Outcome
	}
	if gotOutcome["node-new"] != assistantwire.TraceSourceOK ||
		gotOutcome["node-old"] != assistantwire.TraceSourceUnsupported ||
		gotOutcome["node-offline"] != assistantwire.TraceSourceOffline {
		t.Fatalf("unexpected node outcomes: %+v", gotOutcome)
	}

	// Verify direct hub devices.call to debug.trace_query is reserved/forbidden.
	_, err := d.Call(ctx, devicewire.NodeCall{MachineID: "node-new", Method: proto.MethodDebugTraceQuery})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "forbidden" {
		t.Fatalf("expected forbidden rpc error for reserved debug.trace_query, got %v", err)
	}
}
