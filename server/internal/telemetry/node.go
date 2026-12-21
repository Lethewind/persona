package telemetry

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// phaseInputWritten is the node's phase that ends its span of a send: the Agent has the message.
const phaseInputWritten = "input_written"

// The phases that end the span of a send typed into a terminal's Claude instead (Wrote, Confirmed): after typing, the
// node answers only once its look at the transcript is over (node/sendsafe_submit.go), which the transcript showing the
// message ends, or the window running out without it (#36087).
const (
	phaseConfirmed   = "transcript_confirmed"
	phaseUnconfirmed = "transcript_unconfirmed"
)

// The phases of a send handed to a runtime (Runtime): the node's call to it going out, and its answer.
const (
	phaseRuntimeCalled   = "runtime_called"
	phaseRuntimeAnswered = "runtime_answered"
)

// runtimeMarks are the marks a runtime may give with its answer to session.send, each with the phase it becomes: its
// timing (the runtime SDK's reply) holds the milliseconds after it had the call that it began the send's turn (after
// any queue), checked the sign-in, had its worker to itself, had the agent's process running, had the conversation
// loaded in it and wrote the prompt to it, and ready, when it answered. Ready is the node's runtime_answered: each mark
// is placed back from there (runtimeMarks).
var runtimeMarks = []struct{ key, phase string }{
	{"turn", "runtime_turn"}, {"credentials", "runtime_credentials"}, {"worker", "runtime_worker"},
	{"process", "runtime_process"}, {"session", "runtime_session"}, {"sent", "runtime_sent"},
}

// NodeSendTiming is a send's phase timings on the node (session.send in internal/node, whichever way the message then
// goes: assistantSend, a terminal, a Codex app-server, a runtime), as the hub has its own in hub/hubttft: each phase is
// logged as a send_timing line, and while traces are sent and the hub's call carried its trace, it is also a phase of
// the node's span of the send (nodeSend). The same marks feed both: there is no second clock. The zero NodeSendTiming
// (NodeSendOf a context that carries none) records nothing.
type NodeSendTiming struct {
	logf  func(string, ...any)
	id    string
	start time.Time
	span  *nodeSend
	state *nodeSendState
}

// nodeSendState is what the copies of one send's timing share: whether input_written was marked (a second mark, Handed
// after the terminal's own, records nothing) and whether the send ended (a later send in the same context, a retry,
// is timed apart: NodeSendIn).
type nodeSendState struct{ written, ended atomic.Bool }

// nodeSendKey is the context key of the timing a send carries (WithNodeSend).
type nodeSendKey struct{}

// BeginNodeSend starts the timing of a send now: id is the trace its lines carry (proto.SendTraceID of the client's
// message id), logf where they go, and parent the traceparent the hub's call carried (rpc.CallerTrace; "" for none).
func BeginNodeSend(logf func(string, ...any), id, parent string) NodeSendTiming {
	start := time.Now()
	return NodeSendTiming{logf: logf, id: id, start: start, span: startNodeSend(parent, start), state: &nodeSendState{}}
}

// NodeSendIn is the timing ctx carries (WithNodeSend) while its send is under way, or one begun now (BeginNodeSend):
// a send that came through session.send is timed from when the node received it, whichever way it then goes.
func NodeSendIn(ctx context.Context, logf func(string, ...any), id, parent string) NodeSendTiming {
	if t := NodeSendOf(ctx); t.state != nil && !t.state.written.Load() && !t.state.ended.Load() {
		return t
	}
	return BeginNodeSend(logf, id, parent)
}

// WithNodeSend is ctx carrying t, for the marks on the way (NodeSendOf).
func WithNodeSend(ctx context.Context, t NodeSendTiming) context.Context {
	return context.WithValue(ctx, nodeSendKey{}, t)
}

// NodeSendOf is the timing ctx carries; the zero NodeSendTiming, which records nothing, when it carries none.
func NodeSendOf(ctx context.Context) NodeSendTiming {
	t, _ := ctx.Value(nodeSendKey{}).(NodeSendTiming)
	return t
}

// Via notes the way the send goes in (persona.node.route; a value it does not list is left out) on its span, and
// returns t: the last way noted is the one it went.
func (t NodeSendTiming) Via(route string) NodeSendTiming {
	if slices.Contains(keyNodeRoute.values, route) {
		t.span.route(route)
	}
	return t
}

// Runtime times call, the node's session.send to the runtime that runs the send (node/assistant_runtime.go): runtime_called
// when it goes out, runtime_answered when the runtime answers, ok when call's error is nil, and between them the marks
// the runtime gave in its answer, which call put in answer (runtimeMarks; none when it gave none, #36136). It returns
// call's error.
func (t NodeSendTiming) Runtime(answer *json.RawMessage, call func() error) error {
	if t.state == nil {
		return call()
	}
	called := time.Since(t.start)
	t.mark(phaseRuntimeCalled, called, true)
	err := call()
	answered := time.Since(t.start)
	t.mark(phaseRuntimeAnswered, answered, err == nil)
	if err != nil || answer == nil {
		return err
	}
	var said struct {
		Timing map[string]float64 `json:"timing"`
	}
	ready, given := 0.0, false
	if json.Unmarshal(*answer, &said) == nil {
		ready, given = said.Timing["ready"]
	}
	for _, m := range runtimeMarks {
		if ms, ok := said.Timing[m.key]; given && ok && ms >= 0 && ms <= ready {
			// the runtime's clock between the call and its answer, never before the call went out
			t.mark(m.phase, max(called, answered-time.Duration((ready-ms)*float64(time.Millisecond))), true)
		}
	}
	return err
}

// Handed marks input_written when err is nil and it was not marked already (the way the send went has the message:
// typed, a turn started or queued, a runtime's), and returns err.
func (t NodeSendTiming) Handed(err error) error {
	if err == nil {
		t.Mark(phaseInputWritten, true)
	}
	return err
}

// Wrote marks input_written. awaits: the message was typed into a terminal's Claude, whose send goes on to look for it
// in the transcript, so the span runs on to Confirmed and holds the node's whole part of the send.
func (t NodeSendTiming) Wrote(awaits bool) {
	if awaits && t.span != nil {
		t.span.awaiting.Store(true)
	}
	t.Mark(phaseInputWritten, true)
}

// Confirmed ends the span of a send that awaits its transcript (Wrote) once the node's look at the transcript is over: seen when the transcript
// showed the message (transcript_confirmed), not when the window ran out without it (transcript_unconfirmed); err is
// how the send ended.
func (t NodeSendTiming) Confirmed(seen bool, err error) {
	phase := phaseUnconfirmed
	if seen {
		phase = phaseConfirmed
	}
	t.Mark(phase, err == nil)
}

// Mark notes that the send reached phase, ok or not, with the time since the node received it: in the log, and on the
// send's span.
func (t NodeSendTiming) Mark(phase string, ok bool) {
	if t.state == nil || phase == phaseInputWritten && ok && t.state.written.Swap(true) {
		return
	}
	t.mark(phase, time.Since(t.start), ok)
}

// mark notes that the send reached phase, ok or not, elapsed after the node received it.
func (t NodeSendTiming) mark(phase string, elapsed time.Duration, ok bool) {
	t.logf("send_timing trace=%s phase=%s elapsed_ms=%d ok=%t", t.id, phase, elapsed.Milliseconds(), ok)
	t.span.phase(phase, elapsed, ok)
}

// Start is when the node received the send.
func (t NodeSendTiming) Start() time.Time { return t.start }

// End ends the send's span now if the Agent's input was never written: err is how the send ended, nil when it went
// through all the same (nothing to write, or the Agent had it another way).
func (t NodeSendTiming) End(err error) {
	if t.state != nil {
		t.state.ended.Store(true)
	}
	t.span.end(time.Now(), err == nil)
}

// nodeSend is the node's span of one send the hub handed it, message.node: from the node receiving it
// (assistant_received) to the Agent's input being written (input_written; for one that awaits its transcript, to the end of the node's
// look at the transcript after it), under the hub's message.send, whose
// traceparent the hub's call carried. Each phase on the way (nodePhaseKeys) is an integer attribute, its milliseconds
// since the node received the send; a phase reached twice keeps the later. A nil *nodeSend records nothing.
type nodeSend struct {
	span  trace.Span
	start time.Time
	ended atomic.Bool
	// awaiting: the send awaits its transcript (Wrote), and its look at the transcript ends the span, not input_written
	awaiting atomic.Bool
}

// startNodeSend starts the node's span of a send at start, under parent: the traceparent the hub's call carried. It is
// nil while traces are off, when parent is "" or not a traceparent (the node starts no trace of its own for a send),
// when the sampler does not record it (the hub's span was not sampled), and when the node has no Collector of its own
// and its manager is not asking for its spans (relay.go).
func startNodeSend(parent string, start time.Time) *nodeSend {
	r := current.Load()
	if r == nil || r.tracer == nil || parent == "" || r.relayOnly && !nodeRelay.armed() { // nowhere it would go
		return nil
	}
	ctx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{"traceparent": parent})
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return nil
	}
	_, span := r.tracer.Start(ctx, spanNode, trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindServer))
	if !span.IsRecording() {
		return nil
	}
	return &nodeSend{span: span, start: start}
}

// phase notes that the send reached phase, ok or not, elapsed after the node received it. An input_written that went
// through ends the span, unless the send awaits its transcript (Wrote): then its transcript_confirmed or transcript_unconfirmed does. A
// phase that is not one of the span's is left to the send_timing line.
func (s *nodeSend) phase(phase string, elapsed time.Duration, ok bool) {
	if s == nil || s.ended.Load() {
		return
	}
	name, listed := nodePhaseKeys[phase]
	if !listed {
		return
	}
	s.span.SetAttributes(attribute.Int64(name, elapsed.Milliseconds()))
	switch {
	case phase == phaseInputWritten && ok && !s.awaiting.Load():
		s.end(s.start.Add(elapsed), true)
	case phase == phaseConfirmed || phase == phaseUnconfirmed:
		s.end(s.start.Add(elapsed), ok)
	}
}

// route sets the span's persona.node.route, unless it ended.
func (s *nodeSend) route(route string) {
	if s != nil && !s.ended.Load() {
		s.span.SetAttributes(attribute.String(keyNodeRoute.name, route))
	}
}

// end ends the span at at unless it ended already: ok when the send went through, failed otherwise.
func (s *nodeSend) end(at time.Time, ok bool) {
	if s == nil || s.ended.Swap(true) {
		return
	}
	outcome(s.span, ok)
	s.span.End(trace.WithTimestamp(at))
}

// traceparent is sc as a W3C traceparent, "" unless it is valid and sampled: a span under an unsampled one would not
// be sent either. No propagator is set for the process (nothing the server sends out carries a trace); this one only
// writes Persona's own RPC field.
func traceparent(sc trace.SpanContext) string {
	if !sc.IsValid() || !sc.IsSampled() {
		return ""
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(trace.ContextWithSpanContext(context.Background(), sc), carrier)
	return carrier.Get("traceparent")
}
