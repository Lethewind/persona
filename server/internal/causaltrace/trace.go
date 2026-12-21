// Package causaltrace provides a bounded per-process causal trace ring buffer, W3C traceparent
// and lineage context helpers, sanitized log/slog adapters, and native atomic bus counters.
//
//persona:layer library
package causaltrace

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"
)

const (
	// HeaderTraceparent is the standard W3C Trace Context HTTP header.
	HeaderTraceparent = "traceparent"
	// HeaderLineageID is the optional Persona causal lineage HTTP header.
	HeaderLineageID = "X-Persona-Lineage-Id"
	// HeaderTraceID is the optional diagnostic response header carrying the 32-hex W3C trace ID.
	HeaderTraceID = "X-Persona-Trace-Id"

	maxLineageLen   = 64
	maxTagValLen    = 128
	maxTagsPerSpan  = 8
	maxLinksPerSpan = 4
)

// Process identifies which Persona process recorded a span.
type Process struct{ name string }

var (
	ProcessHub     = Process{"hub"}
	ProcessManager = Process{"manager"}
	ProcessNode    = Process{"node"}
	ProcessRuntime = Process{"runtime"}
)

func (p Process) String() string { return cmp.Or(p.name, ProcessHub.name) }

// SpanStatus is the closed completion status of one bounded span.
type SpanStatus struct{ name string }

var (
	StatusOK       = SpanStatus{"ok"}
	StatusError    = SpanStatus{"error"}
	StatusTimeout  = SpanStatus{"timeout"}
	StatusCanceled = SpanStatus{"canceled"}
)

func (s SpanStatus) String() string { return cmp.Or(s.name, StatusOK.name) }

func statusFromErr(err error) SpanStatus {
	switch {
	case err == nil:
		return StatusOK
	case errors.Is(err, context.DeadlineExceeded):
		return StatusTimeout
	case errors.Is(err, context.Canceled):
		return StatusCanceled
	default:
		return StatusError
	}
}

// Link references a triggering span across asynchronous or long-lived workflow boundaries.
type Link struct {
	trace string
	span  string
}

// LinkFromTraceparent parses a W3C traceparent into a Span link.
func LinkFromTraceparent(tp string) (Link, bool) {
	tid, sid, _, ok := ParseTraceparent(tp)
	if !ok {
		return Link{}, false
	}
	return Link{trace: tid, span: sid}, true
}

func (l Link) TraceID() string { return l.trace }
func (l Link) SpanID() string  { return l.span }

// Tag is one sanitized low-cardinality span metadata attribute.
type Tag struct {
	key string
	val string
}

// NewTag builds a sanitized Tag, returning false if the key is empty or sensitive.
func NewTag(key, val string) (Tag, bool) {
	key = strings.TrimSpace(key)
	if key == "" || isSensitiveKey(key) {
		return Tag{}, false
	}
	if len(key) > 64 {
		key = key[:64]
	}
	return Tag{key: key, val: sanitizeString(val, maxTagValLen)}, true
}

func (t Tag) Key() string   { return t.key }
func (t Tag) Value() string { return t.val }

// Span is one immutable bounded causal trace record stored in a local ring buffer.
type Span struct {
	trace      string
	span       string
	parent     string
	lineage    string
	links      []Link
	proc       Process
	instance   string
	component  string
	method     string
	startedAt  time.Time
	durationMS int64
	stat       SpanStatus
	errCode    string
	tags       []Tag
}

// NewSpan constructs a normalized immutable Span.
func NewSpan(traceID, spanID, parentSpanID, lineageID string, links []Link, proc Process, instance, component, method string, startedAt time.Time, durationMS int64, status SpanStatus, errCode string, tags []Tag) Span {
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	} else {
		startedAt = startedAt.UTC()
	}
	if durationMS < 0 {
		durationMS = 0
	}
	var cleanLinks []Link
	for _, l := range links {
		if ValidTraceID(l.trace) && validSpanID(l.span) {
			cleanLinks = append(cleanLinks, l)
			if len(cleanLinks) >= maxLinksPerSpan {
				break
			}
		}
	}
	var cleanTags []Tag
	for _, t := range tags {
		if ct, ok := NewTag(t.key, t.val); ok {
			cleanTags = append(cleanTags, ct)
			if len(cleanTags) >= maxTagsPerSpan {
				break
			}
		}
	}
	return Span{
		trace:      traceID,
		span:       spanID,
		parent:     parentSpanID,
		lineage:    lineageID,
		links:      cleanLinks,
		proc:       proc,
		instance:   sanitizeString(instance, 64),
		component:  sanitizeString(component, 64),
		method:     sanitizeString(method, 128),
		startedAt:  startedAt,
		durationMS: durationMS,
		stat:       status,
		errCode:    sanitizeString(errCode, 64),
		tags:       cleanTags,
	}
}

func (s Span) TraceID() string      { return s.trace }
func (s Span) SpanID() string       { return s.span }
func (s Span) ParentSpanID() string { return s.parent }
func (s Span) LineageID() string    { return s.lineage }
func (s Span) Links() []Link        { return append([]Link(nil), s.links...) }
func (s Span) Process() Process     { return s.proc }
func (s Span) Instance() string     { return s.instance }
func (s Span) Component() string    { return s.component }
func (s Span) Method() string       { return s.method }
func (s Span) StartedAt() time.Time { return s.startedAt }
func (s Span) DurationMS() int64    { return s.durationMS }
func (s Span) Status() SpanStatus   { return s.stat }
func (s Span) ErrorCode() string    { return s.errCode }
func (s Span) Tags() []Tag          { return append([]Tag(nil), s.tags...) }

// TraceContext carries active trace and lineage coordinates inside context.Context.
type TraceContext struct {
	trace   string
	span    string
	parent  string
	lineage string
	flags   byte
}

func (tc TraceContext) Valid() bool          { return ValidTraceID(tc.trace) && validSpanID(tc.span) }
func (tc TraceContext) TraceID() string      { return tc.trace }
func (tc TraceContext) SpanID() string       { return tc.span }
func (tc TraceContext) ParentSpanID() string { return tc.parent }
func (tc TraceContext) LineageID() string    { return tc.lineage }
func (tc TraceContext) Traceparent() string {
	if !tc.Valid() {
		return ""
	}
	return formatTraceparent(tc.trace, tc.span, tc.flags&1 != 0)
}

type traceContextKey struct{}
type requestSlotKey struct{}

// WithContext binds tc onto ctx.
func WithContext(ctx context.Context, tc TraceContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if !tc.Valid() {
		return ctx
	}
	return context.WithValue(ctx, traceContextKey{}, tc)
}

// FromContext returns the active TraceContext from ctx, falling back to an attached RequestSlot.
func FromContext(ctx context.Context) (TraceContext, bool) {
	if ctx == nil {
		return TraceContext{}, false
	}
	if tc, ok := ctx.Value(traceContextKey{}).(TraceContext); ok && tc.Valid() {
		return tc, true
	}
	if slot := SlotOf(ctx); slot != nil {
		return slot.Context(), true
	}
	return TraceContext{}, false
}

// TraceparentOf returns the active W3C traceparent from ctx, or "" if none is present.
func TraceparentOf(ctx context.Context) string {
	if tc, ok := FromContext(ctx); ok {
		return tc.Traceparent()
	}
	return ""
}

// LineageOf returns the active causal lineage ID from ctx, or "" if none is present.
func LineageOf(ctx context.Context) string {
	if tc, ok := FromContext(ctx); ok {
		return tc.lineage
	}
	return ""
}

// TraceIDOf returns the active 32-hex W3C trace ID from ctx, or "".
func TraceIDOf(ctx context.Context) string {
	if tc, ok := FromContext(ctx); ok {
		return tc.trace
	}
	return ""
}

// RequestSnapshot is a consistent point-in-time read of a RequestSlot taken under a single lock.
type RequestSnapshot struct {
	trace          string
	span           string
	parent         string
	lineage        string
	route          string
	clientObserved bool
}

func (s RequestSnapshot) TraceID() string      { return s.trace }
func (s RequestSnapshot) SpanID() string       { return s.span }
func (s RequestSnapshot) ParentSpanID() string { return s.parent }
func (s RequestSnapshot) LineageID() string    { return s.lineage }
func (s RequestSnapshot) Route() string        { return s.route }
func (s RequestSnapshot) ClientObserved() bool { return s.clientObserved }

// RequestSlot holds a mutable ingress trace context so outer HTTP middleware can auto-generate a trace
// and authenticated inner middleware can safely adopt a trusted full-device traceparent/lineage_id.
type RequestSlot struct {
	mu             sync.Mutex
	trace          string
	span           string
	parent         string
	lineage        string
	route          string
	clientObserved bool
}

// BeginRequest attaches a freshly generated RequestSlot to ctx without trusting any caller headers.
func BeginRequest(ctx context.Context) (context.Context, *RequestSlot) {
	if ctx == nil {
		ctx = context.Background()
	}
	tid := newTraceID()
	slot := &RequestSlot{
		trace:   tid,
		span:    newSpanID(),
		lineage: defaultLineageID(tid),
	}
	return context.WithValue(ctx, requestSlotKey{}, slot), slot
}

// SlotOf retrieves the RequestSlot attached by BeginRequest, or nil.
func SlotOf(ctx context.Context) *RequestSlot {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(requestSlotKey{}).(*RequestSlot)
	return s
}

// AdoptTrusted updates the slot from an authenticated full device's validated traceparent and/or lineage_id,
// returning the resolved trace ID. Invalid or empty inputs leave auto-generated values intact.
func (s *RequestSlot) AdoptTrusted(traceparent, lineage, route string) string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clientObserved = true
	if route != "" {
		s.route = sanitizeString(route, 128)
	}
	if tid, pid, _, ok := ParseTraceparent(traceparent); ok {
		s.trace = tid
		s.parent = pid
		if !ValidLineageID(lineage) {
			s.lineage = defaultLineageID(tid)
		}
	}
	if ValidLineageID(lineage) {
		s.lineage = lineage
	}
	return s.trace
}

// MarkClientObserved marks the request as an observed authenticated client request, records its route template,
// and returns the active trace ID.
func (s *RequestSlot) MarkClientObserved(route string) string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clientObserved = true
	if route != "" {
		s.route = sanitizeString(route, 128)
	}
	return s.trace
}

// Snapshot returns an atomic copy of all slot fields under a single lock acquisition.
func (s *RequestSlot) Snapshot() RequestSnapshot {
	if s == nil {
		return RequestSnapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return RequestSnapshot{
		trace:          s.trace,
		span:           s.span,
		parent:         s.parent,
		lineage:        s.lineage,
		route:          s.route,
		clientObserved: s.clientObserved,
	}
}

// Context snapshots the slot as an immutable TraceContext.
func (s *RequestSlot) Context() TraceContext {
	snap := s.Snapshot()
	return TraceContext{trace: snap.trace, span: snap.span, parent: snap.parent, lineage: snap.lineage, flags: 1}
}

func newTraceID() string { return randomNonZeroHex(16) }
func newSpanID() string  { return randomNonZeroHex(8) }

func defaultLineageID(traceID string) string {
	if len(traceID) >= 16 {
		return "lin_" + traceID[:16]
	}
	return "lin_" + newSpanID()
}

func randomNonZeroHex(n int) string {
	var buf [16]byte
	b := buf[:n]
	for {
		_, _ = rand.Read(b)
		for _, v := range b {
			if v != 0 {
				return hex.EncodeToString(b)
			}
		}
	}
}

// ValidTraceID reports whether s is 32 lowercase hex digits and not all zero.
func ValidTraceID(s string) bool { return len(s) == 32 && lowerHex(s, true) }

func validSpanID(s string) bool { return len(s) == 16 && lowerHex(s, true) }

// ParseTraceparent parses a strict lowercase W3C version-00 traceparent.
func ParseTraceparent(s string) (traceID, spanID string, flags byte, ok bool) {
	if len(s) != 55 || s[:3] != "00-" || s[35] != '-' || s[52] != '-' {
		return "", "", 0, false
	}
	tid, sid, fl := s[3:35], s[36:52], s[53:55]
	if !lowerHex(tid, true) || !lowerHex(sid, true) || !lowerHex(fl, false) {
		return "", "", 0, false
	}
	b, err := hex.DecodeString(fl)
	if err != nil || len(b) != 1 {
		return "", "", 0, false
	}
	return tid, sid, b[0], true
}

func formatTraceparent(traceID, spanID string, sampled bool) string {
	if !ValidTraceID(traceID) || !validSpanID(spanID) {
		return ""
	}
	flags := "00"
	if sampled {
		flags = "01"
	}
	return "00-" + traceID + "-" + spanID + "-" + flags
}

// ValidLineageID reports whether s is a safe 1..64 ASCII lineage identifier ([a-zA-Z0-9._:-]).
func ValidLineageID(s string) bool {
	if len(s) == 0 || len(s) > maxLineageLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == ':' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func lowerHex(s string, nonZero bool) bool {
	zero := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '0':
		case (c >= '1' && c <= '9') || (c >= 'a' && c <= 'f'):
			zero = false
		default:
			return false
		}
	}
	return !nonZero || !zero
}
