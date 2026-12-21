package rpc

import "context"

// A request or event may carry a trace: the W3C traceparent ("00-<trace id>-<span id>-<flags>") of the span it
// belongs to in the envelope's optional "trace" field, and an optional causal "lineage_id" correlating work across
// hops and long-running workflows. Both fields are written only when explicitly placed on the call context (WithTrace,
// WithLineage) and handed to a handler only by a peer that accepts traces (Peer.AcceptTrace): the connection to the
// program whose trace this one continues. Both go before params, so an older peer never reads the line through its
// fast path (canonicalEnvelope wants params right after the method/event) and encoding/json skips unknown fields.

const (
	traceMid   = `","trace":"`
	lineageMid = `","lineage_id":"`
)

type traceKey struct{}
type callerTraceKey struct{}
type lineageKey struct{}
type callerLineageKey struct{}

// WithTrace is ctx with the trace the calls made with it carry: traceparent, a W3C traceparent of version 00. Only a
// Persona program's own span belongs here (the hub's send, a manager passing on what the hub sent), never a value a
// client, an extension or a model gave. One that is not valid is not carried, and "" carries none.
func WithTrace(ctx context.Context, traceparent string) context.Context {
	if !validTraceparent(traceparent) {
		traceparent = ""
	}
	if traceparent == traceOf(ctx) {
		return ctx
	}
	return context.WithValue(ctx, traceKey{}, traceparent)
}

// WithTraceIfUnset sets traceparent on ctx only when ctx does not already carry an explicit outbound trace.
func WithTraceIfUnset(ctx context.Context, traceparent string) context.Context {
	if traceOf(ctx) != "" || !validTraceparent(traceparent) {
		return ctx
	}
	return context.WithValue(ctx, traceKey{}, traceparent)
}

func traceOf(ctx context.Context) string {
	s, _ := ctx.Value(traceKey{}).(string)
	return s
}

// WithLineage is ctx with the causal lineage_id outbound calls and events carry.
// Invalid values are dropped (treated as "").
func WithLineage(ctx context.Context, lineage LineageID) context.Context {
	if !ValidLineageID(lineage) {
		lineage = ""
	}
	if lineage == lineageOf(ctx) {
		return ctx
	}
	return context.WithValue(ctx, lineageKey{}, lineage)
}

// WithLineageIfUnset sets lineage on ctx only when ctx does not already carry an explicit outbound lineage.
func WithLineageIfUnset(ctx context.Context, lineage LineageID) context.Context {
	if lineageOf(ctx) != "" || !ValidLineageID(lineage) {
		return ctx
	}
	return context.WithValue(ctx, lineageKey{}, lineage)
}

func lineageOf(ctx context.Context) LineageID {
	id, _ := ctx.Value(lineageKey{}).(LineageID)
	return id
}

// CallerTrace is the trace the request a handler answers carried, when its peer accepts traces (Peer.AcceptTrace)
// and the value was a valid traceparent; "" otherwise. It is for telemetry only: a span's parent, never a key, an id
// or a decision. It is not passed on by itself: a call carries it only through WithTrace.
func CallerTrace(ctx context.Context) string {
	s, _ := ctx.Value(callerTraceKey{}).(string)
	return s
}

// CallerLineage is the causal lineage_id the incoming request or event carried when its peer accepts traces
// (Peer.AcceptTrace) and the value was valid; "" otherwise. It is not passed on automatically.
func CallerLineage(ctx context.Context) LineageID {
	id, _ := ctx.Value(callerLineageKey{}).(LineageID)
	return id
}

// withCallerTrace is the handler's context for m: with its trace and lineage when p accepts traces.
func (p *Peer) withCallerTrace(ctx context.Context, m message) context.Context {
	if !p.AcceptTrace {
		return ctx
	}
	if validTraceparent(m.Trace) {
		ctx = context.WithValue(ctx, callerTraceKey{}, m.Trace)
	}
	if ValidLineageID(m.Lineage) {
		ctx = context.WithValue(ctx, callerLineageKey{}, m.Lineage)
	}
	return ctx
}

// envelopeField formats the optional trace and lineage_id fields between method/event and params.
// When both are empty it returns eventMid so untraced wire lines stay byte-for-byte identical.
func envelopeField(trace string, lineage LineageID) string {
	if trace == "" && lineage == "" {
		return eventMid
	}
	var out string
	if trace != "" {
		out += traceMid + trace
	}
	if lineage != "" {
		out += lineageMid + string(lineage)
	}
	return out + eventMid
}

// ValidLineageID reports whether id is 1..64 ASCII bytes from [a-zA-Z0-9._:-].
// That guarantees plain(...) == true and zero JSON escaping inside rawEnvelope.
func ValidLineageID(id LineageID) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == ':' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

// validTraceparent says whether s is a W3C traceparent of version 00, lowercase, with ids that are not all zero:
// "00-" 32 hex digits "-" 16 hex digits "-" 2 hex digits. Nothing else is carried or accepted, so the field is always
// plain ASCII the envelope holds as it is.
func validTraceparent(s string) bool {
	if len(s) != 55 || s[:3] != "00-" || s[35] != '-' || s[52] != '-' {
		return false
	}
	return lowerHex(s[3:35], true) && lowerHex(s[36:52], true) && lowerHex(s[53:], false)
}

// lowerHex says whether s is lowercase hex digits, and not all zero when nonZero.
func lowerHex(s string, nonZero bool) bool {
	zero := true
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '0':
		case '1' <= c && c <= '9' || 'a' <= c && c <= 'f':
			zero = false
		default:
			return false
		}
	}
	return !nonZero || !zero
}
