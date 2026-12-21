package proto

import (
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// MethodDebugTraceQuery queries a node's local bounded causal trace ring over the control lane.
const MethodDebugTraceQuery = "debug.trace_query"

// CausalTraceQueryID is a 32-hex W3C trace ID or a bounded causal lineage ID.
type CausalTraceQueryID string

// CausalTraceStatus is the completion status of a node-recorded span.
type CausalTraceStatus string

// CausalTraceProcess identifies which process recorded a span.
type CausalTraceProcess string

// CausalTraceErrCode is a bounded symbolic error code on a failed span.
type CausalTraceErrCode string

// CausalTraceLink references a triggering span across async boundaries.
type CausalTraceLink struct {
	TraceID RelayTraceID `json:"trace_id"`
	SpanID  RelaySpanID  `json:"span_id"`
}

// CausalTraceTag is one sanitized low-cardinality span metadata entry.
type CausalTraceTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// CausalTraceSpan is one bounded causal trace span collected from a node ring buffer.
type CausalTraceSpan struct {
	TraceID      RelayTraceID       `json:"trace_id"`
	SpanID       RelaySpanID        `json:"span_id"`
	ParentSpanID RelaySpanID        `json:"parent_span_id,omitempty"`
	LineageID    rpc.LineageID      `json:"lineage_id,omitempty"`
	Links        []CausalTraceLink  `json:"links,omitempty"`
	Process      CausalTraceProcess `json:"process"`
	Instance     string             `json:"instance,omitempty"`
	Component    string             `json:"component,omitempty"`
	Method       string             `json:"method"`
	StartedAt    time.Time          `json:"started_at"`
	DurationMS   int64              `json:"duration_ms"`
	Status       CausalTraceStatus  `json:"status"`
	ErrorCode    CausalTraceErrCode `json:"error_code,omitempty"`
	Tags         []CausalTraceTag   `json:"tags,omitempty"`
}

// CausalTraceQuery requests matching or recent spans from a node.
type CausalTraceQuery struct {
	ID    CausalTraceQueryID `json:"id,omitempty"`
	Limit int                `json:"limit,omitempty"`
}

// CausalTraceResult is returned by MethodDebugTraceQuery.
type CausalTraceResult struct {
	Spans     []CausalTraceSpan `json:"spans"`
	Truncated bool              `json:"truncated,omitempty"`
}
