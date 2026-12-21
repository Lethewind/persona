package nodecmd

import (
	"context"
	"log"
	"strings"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// bindTelemetryRelay answers the manager's proto.MethodTelemetrySpans with the spans this node kept for it
// (telemetry/relay.go, docs/protocol/protocol.md "Spans a node relays") and proto.MethodDebugTraceQuery
// with bounded local causal trace spans: bound here, beside the machine probes, so the node's root package
// stays as it is.
func bindTelemetryRelay(methods *node.Methods, _, _ string, _ *log.Logger) {
	node.Bind(methods, proto.MethodTelemetrySpans, telemetry.TakeRelayed)
	node.Bind(methods, proto.MethodDebugTraceQuery, queryLocalNodeTraces)
}

func queryLocalNodeTraces(_ context.Context, q proto.CausalTraceQuery) (proto.CausalTraceResult, error) {
	return queryNodeRing(causaltrace.Default(), q), nil
}

func queryNodeRing(ring *causaltrace.Ring, q proto.CausalTraceQuery) proto.CausalTraceResult {
	limit := q.Limit
	if limit <= 0 {
		if q.ID == "" {
			limit = causaltrace.DefaultRecentLimit
		} else {
			limit = causaltrace.DefaultQueryLimit
		}
	}
	if limit > causaltrace.MaxQueryLimit {
		limit = causaltrace.MaxQueryLimit
	}
	raw, truncated := ring.Query(strings.TrimSpace(string(q.ID)), limit)
	spans := make([]proto.CausalTraceSpan, 0, len(raw))
	for _, s := range raw {
		var links []proto.CausalTraceLink
		if src := s.Links(); len(src) > 0 {
			links = make([]proto.CausalTraceLink, len(src))
			for i, l := range src {
				links[i] = proto.CausalTraceLink{
					TraceID: proto.RelayTraceID(l.TraceID()),
					SpanID:  proto.RelaySpanID(l.SpanID()),
				}
			}
		}
		var tags []proto.CausalTraceTag
		if src := s.Tags(); len(src) > 0 {
			tags = make([]proto.CausalTraceTag, len(src))
			for i, tg := range src {
				tags[i] = proto.CausalTraceTag{Key: tg.Key(), Value: tg.Value()}
			}
		}
		spans = append(spans, proto.CausalTraceSpan{
			TraceID:      proto.RelayTraceID(s.TraceID()),
			SpanID:       proto.RelaySpanID(s.SpanID()),
			ParentSpanID: proto.RelaySpanID(s.ParentSpanID()),
			LineageID:    rpc.LineageID(s.LineageID()),
			Links:        links,
			Process:      proto.CausalTraceProcess(s.Process().String()),
			Instance:     s.Instance(),
			Component:    s.Component(),
			Method:       s.Method(),
			StartedAt:    s.StartedAt(),
			DurationMS:   s.DurationMS(),
			Status:       proto.CausalTraceStatus(s.Status().String()),
			ErrorCode:    proto.CausalTraceErrCode(s.ErrorCode()),
			Tags:         tags,
		})
	}
	return proto.CausalTraceResult{Spans: spans, Truncated: truncated}
}
