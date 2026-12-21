package turnfsm

import (
	"encoding/json"
	"os"
	"sync"
)

// Edge is one transition name, kept byte-for-byte aligned with the action names
// in tla/AgyTurnRecon.tla (the Python edge checker parses both and asserts the
// sets match). It is a distinct value object so edge names cannot be confused
// with ordinary strings.
type Edge struct{ name string }

// Name returns the canonical edge identifier.
func (e Edge) Name() string { return e.name }

// String returns the canonical edge identifier.
func (e Edge) String() string { return e.name }

// MarshalJSON emits the edge name as a bare JSON string.
func (e Edge) MarshalJSON() ([]byte, error) { return json.Marshal(e.name) }

func edgeOf(name string) Edge { return Edge{name: name} }

const (
	edgeEnqueueName        = "Enqueue"
	edgeAdmitFreshName     = "AdmitFresh"
	edgeSteerName          = "Steer"
	edgeFgWorkName         = "FgWork"
	edgeFgAlignName        = "FgAlign"
	edgeQuietElapseName    = "QuietElapse"
	edgeTsSettleName       = "TsSettle"
	edgeSkipPollName       = "SkipPoll"
	edgeGoApplyName        = "GoApply"
	edgeBgStartName        = "BgStart"
	edgeBgFinishName       = "BgFinish"
	edgeSendNowDeliverName = "SendNowDeliver"
	edgeSendNowRejectName  = "SendNowReject"
	edgeRedeliverName      = "Redeliver"
	edgeCrashTsName        = "CrashTs"
	edgeRestartTsName      = "RestartTs"
	edgeReconcileTsName    = "ReconcileTs"
	edgeCrashGoName        = "CrashGo"
	edgeRestartGoName      = "RestartGo"
	edgeReconcileGoName    = "ReconcileGo"
)

var (
	EdgeEnqueue        = edgeOf(edgeEnqueueName)
	EdgeAdmitFresh     = edgeOf(edgeAdmitFreshName)
	EdgeSteer          = edgeOf(edgeSteerName)
	EdgeFgWork         = edgeOf(edgeFgWorkName)
	EdgeFgAlign        = edgeOf(edgeFgAlignName)
	EdgeQuietElapse    = edgeOf(edgeQuietElapseName)
	EdgeTsSettle       = edgeOf(edgeTsSettleName)
	EdgeSkipPoll       = edgeOf(edgeSkipPollName)
	EdgeGoApply        = edgeOf(edgeGoApplyName)
	EdgeBgStart        = edgeOf(edgeBgStartName)
	EdgeBgFinish       = edgeOf(edgeBgFinishName)
	EdgeSendNowDeliver = edgeOf(edgeSendNowDeliverName)
	EdgeSendNowReject  = edgeOf(edgeSendNowRejectName)
	EdgeRedeliver      = edgeOf(edgeRedeliverName)
	EdgeCrashTs        = edgeOf(edgeCrashTsName)
	EdgeRestartTs      = edgeOf(edgeRestartTsName)
	EdgeReconcileTs    = edgeOf(edgeReconcileTsName)
	EdgeCrashGo        = edgeOf(edgeCrashGoName)
	EdgeRestartGo      = edgeOf(edgeRestartGoName)
	EdgeReconcileGo    = edgeOf(edgeReconcileGoName)
)

// AllEdges is the canonical Go edge set. The checker compares it against the
// TLA Next unions to catch model/code drift.
func AllEdges() []Edge {
	return []Edge{
		EdgeEnqueue, EdgeAdmitFresh, EdgeSteer, EdgeFgWork, EdgeFgAlign,
		EdgeQuietElapse, EdgeTsSettle, EdgeSkipPoll, EdgeGoApply, EdgeBgStart,
		EdgeBgFinish, EdgeSendNowDeliver, EdgeSendNowReject, EdgeRedeliver,
		EdgeCrashTs, EdgeRestartTs, EdgeReconcileTs, EdgeCrashGo, EdgeRestartGo,
		EdgeReconcileGo,
	}
}

// TraceEvent is one JSONL edge record. Fields that do not apply to an edge are
// left zero; the checker interprets only the fields its rules need. The fields
// are unexported because the JSONL shape is a wire projection (see
// traceEventWire), not an application record.
type TraceEvent struct {
	seq int
	// seed records the rapid seed that produced the event, when known.
	seed int64
	edge Edge

	genBefore    Round
	genAfter     Round
	markerBefore Round // marker generation; 0 = none
	markerAfter  Round

	queueLenBefore int
	queueLenAfter  int

	appliedBefore Round
	appliedAfter  Round
	// completionGen is the durable completion record generation (TLA disk.comp.g).
	// It is zero on edges that do not write a completion; on TsSettle it equals
	// genAfter. The checker enforces CGen <= round (I5).
	completionGen Round

	fg string
	bg string

	decision string
	reason   string
}

// traceEventWire is the exact JSONL wire shape consumed by the edge checker.
// It is unexported so it does not add an application record to the ratchet.
type traceEventWire struct {
	Seq int `json:"seq"`
	// Seed records the rapid seed that produced the event, when known.
	Seed int64  `json:"seed,omitempty"`
	Edge string `json:"edge"`

	GenBefore    uint64 `json:"gen_before"`
	GenAfter     uint64 `json:"gen_after"`
	MarkerBefore uint64 `json:"marker_before"` // marker generation; 0 = none
	MarkerAfter  uint64 `json:"marker_after"`

	QueueLenBefore int `json:"queue_len_before"`
	QueueLenAfter  int `json:"queue_len_after"`

	AppliedBefore uint64 `json:"applied_before"`
	AppliedAfter  uint64 `json:"applied_after"`
	// CompletionGen is the durable completion record generation (TLA disk.comp.g).
	CompletionGen uint64 `json:"completion_gen,omitempty"`

	FG string `json:"fg,omitempty"`
	BG string `json:"bg,omitempty"`

	Decision string `json:"decision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// MarshalJSON projects the event onto the stable JSONL wire shape.
func (e TraceEvent) MarshalJSON() ([]byte, error) {
	return json.Marshal(traceEventWire{
		Seq:            e.seq,
		Seed:           e.seed,
		Edge:           e.edge.name,
		GenBefore:      e.genBefore.n,
		GenAfter:       e.genAfter.n,
		MarkerBefore:   e.markerBefore.n,
		MarkerAfter:    e.markerAfter.n,
		QueueLenBefore: e.queueLenBefore,
		QueueLenAfter:  e.queueLenAfter,
		AppliedBefore:  e.appliedBefore.n,
		AppliedAfter:   e.appliedAfter.n,
		CompletionGen:  e.completionGen.n,
		FG:             e.fg,
		BG:             e.bg,
		Decision:       e.decision,
		Reason:         e.reason,
	})
}

// TraceRecorder appends JSONL trace events. It is default-off: NewEnvRecorder
// returns nil unless AGY_TRACE_OUT is set, and a nil *TraceRecorder's Record is
// a no-op, so production paths pay no IO and no allocation.
type TraceRecorder struct {
	mu   sync.Mutex
	file *os.File
	seq  int
	seed int64
}

// NewEnvRecorder opens AGY_TRACE_OUT for append. It returns nil when the
// variable is unset/empty so callers can hold a nil recorder safely.
func NewEnvRecorder() *TraceRecorder {
	path := os.Getenv("AGY_TRACE_OUT")
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil
	}
	return &TraceRecorder{file: f}
}

// SetSeed tags subsequent events with the rapid seed.
func (r *TraceRecorder) SetSeed(seed int64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seed = seed
}

// Record writes one event as a single JSON line. It is safe on a nil recorder.
func (r *TraceRecorder) Record(ev TraceEvent) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	ev.seq = r.seq
	if ev.seed == 0 {
		ev.seed = r.seed
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = r.file.Write(b)
}

// Close flushes/closes the underlying file.
func (r *TraceRecorder) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.file.Close()
}
