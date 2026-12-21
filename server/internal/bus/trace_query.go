package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/rpc"
)

// NodeTraceQuerier is implemented by internal/devices.Devices to fan out trace queries to connected nodes.
type NodeTraceQuerier interface {
	QueryNodeTraces(ctx context.Context, q assistantwire.TraceQuery) ([]assistantwire.TraceSpan, []assistantwire.TraceSourceStatus, bool)
}

// NodeTraceQuerierFrom adapts a lazy getter returning any Devices implementation into Client.QueryNodeTraces.
func NodeTraceQuerierFrom(get func() any) func(context.Context, assistantwire.TraceQuery) ([]assistantwire.TraceSpan, []assistantwire.TraceSourceStatus, bool) {
	return func(ctx context.Context, q assistantwire.TraceQuery) ([]assistantwire.TraceSpan, []assistantwire.TraceSourceStatus, bool) {
		if get == nil {
			return nil, nil, false
		}
		if tq, ok := get().(NodeTraceQuerier); ok {
			return tq.QueryNodeTraces(ctx, q)
		}
		return nil, nil, false
	}
}

func (c *Client) handleTraceQuery(ctx context.Context, params json.RawMessage) (assistantwire.TraceQueryResult, error) {
	var q assistantwire.TraceQuery
	if len(params) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &q); err != nil {
			return assistantwire.TraceQueryResult{}, &rpc.Error{Code: CodeInvalidParams, Message: "trace_query: " + err.Error()}
		}
	}
	id := strings.TrimSpace(string(q.ID))
	q.ID = assistantwire.TraceQueryID(id)
	limit := q.Limit
	if limit <= 0 {
		if id == "" {
			limit = causaltrace.DefaultRecentLimit
		} else {
			limit = causaltrace.DefaultQueryLimit
		}
	}
	if limit > causaltrace.MaxQueryLimit {
		limit = causaltrace.MaxQueryLimit
	}
	q.Limit = limit

	ring := c.TraceRing
	if ring == nil {
		ring = causaltrace.Default()
	}
	local, truncated := ring.Query(id, limit)
	spans := spansToWire(local)
	sources := []assistantwire.TraceSourceStatus{{
		Process:   assistantwire.TraceProcessManager,
		Instance:  c.InstanceTag(),
		Outcome:   assistantwire.TraceSourceOK,
		SpanCount: len(spans),
	}}

	if q.IncludeNodes && c.QueryNodeTraces != nil {
		nodeSpans, nodeSources, nodeTrunc := c.QueryNodeTraces(ctx, q)
		spans = append(spans, nodeSpans...)
		sources = append(sources, nodeSources...)
		truncated = truncated || nodeTrunc
	}

	spans, extraTrunc := mergeWireSpans(spans, limit, id == "")
	return assistantwire.TraceQueryResult{
		QueryID:   q.ID,
		Spans:     spans,
		Sources:   sources,
		Truncated: truncated || extraTrunc,
	}, nil
}

func spansToWire(in []causaltrace.Span) []assistantwire.TraceSpan {
	out := make([]assistantwire.TraceSpan, 0, len(in))
	for _, s := range in {
		var links []assistantwire.TraceLink
		if src := s.Links(); len(src) > 0 {
			links = make([]assistantwire.TraceLink, len(src))
			for i, l := range src {
				links[i] = assistantwire.TraceLink{
					TraceID: assistantwire.TraceQueryID(l.TraceID()),
					SpanID:  assistantwire.TraceSpanID(l.SpanID()),
				}
			}
		}
		var tags []assistantwire.TraceTag
		if src := s.Tags(); len(src) > 0 {
			tags = make([]assistantwire.TraceTag, len(src))
			for i, tg := range src {
				tags[i] = assistantwire.TraceTag{Key: tg.Key(), Value: tg.Value()}
			}
		}
		out = append(out, assistantwire.TraceSpan{
			TraceID:      assistantwire.TraceQueryID(s.TraceID()),
			SpanID:       assistantwire.TraceSpanID(s.SpanID()),
			ParentSpanID: assistantwire.TraceSpanID(s.ParentSpanID()),
			LineageID:    rpc.LineageID(s.LineageID()),
			Links:        links,
			Process:      assistantwire.TraceProcessKind(s.Process().String()),
			Instance:     s.Instance(),
			Component:    s.Component(),
			Method:       s.Method(),
			StartedAt:    s.StartedAt(),
			DurationMS:   s.DurationMS(),
			Status:       assistantwire.TraceSpanStatus(s.Status().String()),
			ErrorCode:    assistantwire.TraceErrCode(s.ErrorCode()),
			Tags:         tags,
		})
	}
	return out
}

type spanDedupeKey struct {
	proc     assistantwire.TraceProcessKind
	instance string
	trace    assistantwire.TraceQueryID
	span     assistantwire.TraceSpanID
}

func mergeWireSpans(in []assistantwire.TraceSpan, limit int, keepNewest bool) ([]assistantwire.TraceSpan, bool) {
	if len(in) == 0 {
		return []assistantwire.TraceSpan{}, false
	}
	seen := make(map[spanDedupeKey]struct{}, len(in))
	out := make([]assistantwire.TraceSpan, 0, len(in))
	for _, s := range in {
		k := spanDedupeKey{proc: s.Process, instance: s.Instance, trace: s.TraceID, span: s.SpanID}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b assistantwire.TraceSpan) int {
		return cmp.Or(
			a.StartedAt.Compare(b.StartedAt),
			strings.Compare(string(a.TraceID), string(b.TraceID)),
			strings.Compare(string(a.SpanID), string(b.SpanID)),
			strings.Compare(string(a.Process), string(b.Process)),
			strings.Compare(a.Instance, b.Instance),
		)
	})
	if limit > 0 && len(out) > limit {
		if keepNewest {
			return out[len(out)-limit:], true
		}
		return out[:limit:limit], true
	}
	return out, false
}
