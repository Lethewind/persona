package nodecmd

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestQueryNodeRingByTraceLineageAndRecent(t *testing.T) {
	ring := causaltrace.NewRing(16)
	const (
		traceA = "4bf92f3577b34da6a3ce929d0e0e4736"
		traceB = "11112222333344445555666677778888"
		linA   = "lin_nodecmd_a"
		linB   = "lin_nodecmd_b"
	)

	ctxA, endA := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessNode, "mac-mini", "node", "session.send", "00-"+traceA+"-00f067aa0ba902b7-01", linA)
	linkA, _ := causaltrace.LinkFromTraceparent("00-" + traceA + "-00f067aa0ba902b7-01")
	_, endLink := causaltrace.StartLinkedSpan(ctxA, ring, causaltrace.ProcessNode, "mac-mini", "runtime", "runtime.exec", []causaltrace.Link{linkA}, linA)
	endLink(nil, "")
	endA(nil, "")

	_, endB := causaltrace.StartSpan(context.Background(), ring, causaltrace.ProcessNode, "mac-mini", "node", "fs.list", "00-"+traceB+"-00f067aa0ba902b7-01", linB)
	endB(nil, "")

	// Query by lineage_id should return both the primary span and the linked span.
	resLin := queryNodeRing(ring, proto.CausalTraceQuery{ID: proto.CausalTraceQueryID(linA), Limit: 10})
	if resLin.Truncated || len(resLin.Spans) != 2 {
		t.Fatalf("lineage query: len=%d truncated=%v, want 2 false", len(resLin.Spans), resLin.Truncated)
	}
	foundLink := false
	for _, s := range resLin.Spans {
		if len(s.Links) == 1 && string(s.Links[0].TraceID) == traceA {
			foundLink = true
		}
	}
	if !foundLink {
		t.Fatalf("expected linked span to preserve links in wire conversion: %+v", resLin.Spans)
	}

	// Query with limit=1 should report truncated=true.
	resCap := queryNodeRing(ring, proto.CausalTraceQuery{ID: proto.CausalTraceQueryID(linA), Limit: 1})
	if !resCap.Truncated || len(resCap.Spans) != 1 {
		t.Fatalf("capped query: len=%d truncated=%v, want 1 true", len(resCap.Spans), resCap.Truncated)
	}

	// Recent query (empty ID) should return newest spans across lineages.
	resRecent := queryNodeRing(ring, proto.CausalTraceQuery{Limit: 2})
	if len(resRecent.Spans) != 2 {
		t.Fatalf("recent query: len=%d, want 2", len(resRecent.Spans))
	}
}
