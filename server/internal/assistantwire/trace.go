package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// MethodDebugTraceQuery queries bounded in-memory causal trace spans from a manager (and optionally its nodes)
// over the bus control lane.
const MethodDebugTraceQuery = "assistant.debug.trace_query"

// DebugTraceQueryMethod is the typed bus descriptor for MethodDebugTraceQuery.
var DebugTraceQueryMethod = buswire.Method[TraceQuery, TraceQueryResult]{Name: MethodDebugTraceQuery}

// TraceQueryID is a 32-hex W3C trace ID or a bounded causal lineage ID.
type TraceQueryID string

// TraceSpanID is a 16-hex W3C span ID.
type TraceSpanID string

// TraceSpanStatus is the completion status of a causal span.
type TraceSpanStatus string

const (
	TraceSpanOK       TraceSpanStatus = "ok"
	TraceSpanError    TraceSpanStatus = "error"
	TraceSpanTimeout  TraceSpanStatus = "timeout"
	TraceSpanCanceled TraceSpanStatus = "canceled"
)

// TraceProcessKind identifies the Persona process that recorded a span.
type TraceProcessKind string

const (
	TraceProcessHub     TraceProcessKind = "hub"
	TraceProcessManager TraceProcessKind = "manager"
	TraceProcessNode    TraceProcessKind = "node"
	TraceProcessRuntime TraceProcessKind = "runtime"
)

// TraceSourceOutcome reports how one queried source answered a causal trace fanout.
type TraceSourceOutcome string

const (
	TraceSourceOK          TraceSourceOutcome = "ok"
	TraceSourceUnsupported TraceSourceOutcome = "unsupported"
	TraceSourceTimeout     TraceSourceOutcome = "timeout"
	TraceSourceError       TraceSourceOutcome = "error"
	TraceSourceOffline     TraceSourceOutcome = "offline"
)

// TraceErrCode is a bounded symbolic error code recorded on a failed span.
type TraceErrCode string

// TraceLink points from an async/workflow span back to its triggering span.
type TraceLink struct {
	TraceID TraceQueryID `json:"trace_id"`
	SpanID  TraceSpanID  `json:"span_id"`
}

// TraceTag is one sanitized low-cardinality metadata attribute on a span.
type TraceTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// TraceSpan is one bounded causal trace span returned by trace queries.
type TraceSpan struct {
	TraceID      TraceQueryID     `json:"trace_id"`
	SpanID       TraceSpanID      `json:"span_id"`
	ParentSpanID TraceSpanID      `json:"parent_span_id,omitempty"`
	LineageID    rpc.LineageID    `json:"lineage_id,omitempty"`
	Links        []TraceLink      `json:"links,omitempty"`
	Process      TraceProcessKind `json:"process"`
	Instance     string           `json:"instance,omitempty"`
	Component    string           `json:"component,omitempty"`
	Method       string           `json:"method"`
	StartedAt    time.Time        `json:"started_at"`
	DurationMS   int64            `json:"duration_ms"`
	Status       TraceSpanStatus  `json:"status"`
	ErrorCode    TraceErrCode     `json:"error_code,omitempty"`
	Tags         []TraceTag       `json:"tags,omitempty"`
}

// TraceQuery requests matching or recent spans from a manager (and optionally connected nodes).
type TraceQuery struct {
	ID           TraceQueryID `json:"id,omitempty"`
	Limit        int          `json:"limit,omitempty"`
	IncludeNodes bool         `json:"include_nodes,omitempty"`
}

// TraceSourceStatus records one process's participation in a causal trace query fanout.
type TraceSourceStatus struct {
	Process   TraceProcessKind   `json:"process"`
	Instance  string             `json:"instance"`
	Outcome   TraceSourceOutcome `json:"outcome"`
	SpanCount int                `json:"span_count,omitempty"`
	Detail    string             `json:"detail,omitempty"`
}

// TraceQueryResult is returned by MethodDebugTraceQuery and GET /api/v1/hub/traces[/{id}].
type TraceQueryResult struct {
	QueryID   TraceQueryID        `json:"query_id,omitempty"`
	Spans     []TraceSpan         `json:"spans"`
	Sources   []TraceSourceStatus `json:"sources,omitempty"`
	Truncated bool                `json:"truncated,omitempty"`
}

// BusFrameDirection is the direction of a bus RPC frame relative to the hub.
type BusFrameDirection string

const (
	BusDirIn  BusFrameDirection = "in"
	BusDirOut BusFrameDirection = "out"
)

// BusFrameCategory is the RPC frame category counted by native in-memory bus counters.
type BusFrameCategory string

const (
	BusCatEvent  BusFrameCategory = "event"
	BusCatMethod BusFrameCategory = "method"
	BusCatReply  BusFrameCategory = "reply"
)

// BusCounterBucket is one low-cardinality bus frame counter bucket for deep health inspection.
type BusCounterBucket struct {
	Direction BusFrameDirection `json:"direction"`
	Kind      BusFrameCategory  `json:"kind"`
	Name      string            `json:"name"`
	Frames    int64             `json:"frames"`
	Bytes     int64             `json:"bytes"`
	MaxBytes  int64             `json:"max_bytes"`
}

// BusCountersSummary exposes always-on native bus frame/byte counters on /api/v1/health/deep.
type BusCountersSummary struct {
	TotalFrames int64              `json:"total_frames"`
	TotalBytes  int64              `json:"total_bytes"`
	Overflowed  int64              `json:"overflowed,omitempty"`
	Buckets     []BusCounterBucket `json:"buckets,omitempty"`
}
