package telemetry

import (
	"context"
	"strconv"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// A message the hub sends to an Agent, as its send_timing log lines tell it (send.go in the hub): each line carries an
// opaque trace (a hash of the app's message id, never sent), a phase and the milliseconds since the hub received the
// message. Two histograms come from them, kept apart as Persona's design asks (docs/design/PRINCIPLES.md 7): feedback,
// receipt to the apps being told Processing, and execution, receipt to the Agent having the message. A traced send
// also becomes a span with a child span per phase.
const (
	phaseReceived   = "hub_received"
	phaseProcessing = "processing_sent"
	phaseDelivered  = "node_returned"
	// sendsMost bounds the sends followed at once; sendsLongest is when one that never finished is let go.
	sendsMost    = 256
	sendsLongest = 10 * time.Minute
)

// sendPhases are the child spans: the phase that starts each, the one that ends it, and the span's name.
var sendPhases = []struct{ from, to, name string }{
	{phaseReceived, phaseProcessing, spanProcessing},
	{"admission_started", "admission_done", spanAdmission},
	{"params_started", "params_done", spanPrepare},
	{"dispatch_started", phaseDelivered, spanDeliver},
}

// sendFlight is one traced send: when the hub received it, its span, and when each phase was marked.
type sendFlight struct {
	start time.Time
	ctx   context.Context
	root  trace.Span
	marks map[string]time.Time
}

// sends are the traced sends in flight, by trace.
type sends struct {
	mu      sync.Mutex
	flights map[string]*sendFlight
}

// sendTiming reads one send_timing line: the histograms, then the spans.
func (r *Run) sendTiming(f map[string]string) {
	ms, err := strconv.ParseInt(f["elapsed_ms"], 10, 64)
	if err != nil || ms < 0 {
		return
	}
	phase, ok := f["phase"], f["ok"] == "true"
	if in := r.inst; in != nil {
		switch {
		case phase == phaseProcessing:
			in.feedback.Record(context.Background(), ms)
		case phase == phaseDelivered && ok:
			in.execution.Record(context.Background(), ms)
		}
	}
	if r.tracer != nil && f["trace"] != "" && f["trace"] != "none" {
		r.sends.mark(r.tracer, f["trace"], phase, time.Now(), time.Duration(ms)*time.Millisecond, ok)
	}
}

// mark notes phase of the send trace at now, elapsed after its receipt.
func (s *sends) mark(tracer trace.Tracer, id, phase string, now time.Time, elapsed time.Duration, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(now)
	fl := s.flights[id]
	if phase == phaseReceived {
		if fl != nil || len(s.flights) >= sendsMost {
			return // a replay of a send in flight, or too many at once: not traced
		}
		start := now.Add(-elapsed)
		ctx, root := tracer.Start(context.Background(), spanSend, trace.WithTimestamp(start),
			trace.WithSpanKind(trace.SpanKindServer))
		if s.flights == nil {
			s.flights = map[string]*sendFlight{}
		}
		s.flights[id] = &sendFlight{start: start, ctx: ctx, root: root, marks: map[string]time.Time{phase: start}}
		return
	}
	if fl == nil {
		return
	}
	at := fl.start.Add(elapsed)
	fl.marks[phase] = at
	for _, p := range sendPhases {
		if p.to != phase {
			continue
		}
		from, seen := fl.marks[p.from]
		if !seen {
			continue
		}
		_, child := tracer.Start(fl.ctx, p.name, trace.WithTimestamp(from))
		outcome(child, ok)
		child.End(trace.WithTimestamp(at))
	}
	if phase == phaseDelivered {
		outcome(fl.root, ok)
		fl.root.End(trace.WithTimestamp(at))
		delete(s.flights, id)
	}
}

// sweep ends the sends that never finished, at their last mark.
func (s *sends) sweep(now time.Time) {
	for id, fl := range s.flights {
		if now.Sub(fl.start) < sendsLongest {
			continue
		}
		last := fl.start
		for _, at := range fl.marks {
			last = maxTime(last, at)
		}
		fl.root.SetAttributes(attribute.String(keySendOutcome.name, "unfinished"))
		fl.root.End(trace.WithTimestamp(last))
		delete(s.flights, id)
	}
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// outcome sets a span's outcome: ok, or failed with the error status (no description: it would be free text).
func outcome(span trace.Span, ok bool) {
	if ok {
		span.SetAttributes(attribute.String(keySendOutcome.name, "ok"))
		return
	}
	span.SetAttributes(attribute.String(keySendOutcome.name, "failed"))
	span.SetStatus(codes.Error, "")
}
