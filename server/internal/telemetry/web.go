package telemetry

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// The web app's own spans (docs/web/web.md "Telemetry"): its page views, the operations the user started, their
// requests and the long frames in them, which the page posts to its manager (extmgr's web_telemetry.go) while traces
// are sent. Each leaves with the page's own trace and span ids, so the hub's spans for the same request join it in one
// trace, under service.name persona-web, through the same egress as the program's own spans (export.go): a span that
// breaks a rule below is dropped, an attribute that does not fit is left out, nothing leaves the allowlist lacks.
const (
	webProgram   = "persona-web"
	webPrefix    = "persona.web."
	webLongFrame = "long_frame"
	webProbe     = "probe"
	webProbeName = "layout" // the probe's one name: one forced layout and style pass, and the page's counts
	webUnknown   = "unknown"
	webMs        = 600000 // the longest a span, or any time a page measures, is: ten minutes in milliseconds
	webCount     = 100000 // the most of anything a page counts (long frames, operations, scripts)
	// a span starts no earlier than webPast before it is taken and no later than webAhead after (a page's clock may run
	// a little fast)
	webPast  = 10 * time.Minute
	webAhead = time.Minute
)

var (
	webMethods = []string{"DELETE", "GET", "HEAD", "PATCH", "POST", "PUT"}
	// the page's link (kind net): the connection changed, an offline stretch, the app's socket dropped until it was
	// back, a request sent again after it failed (docs/web/web.md "Telemetry")
	webNetNames = []string{"http.retry", "net.change", "net.offline", "ws.drop"}

	// a page's type: a route's name, then a view, a settings category or a built-in module's id
	webPage = lazyre.New(`^[a-z][a-z0-9-]*(?:\.[a-z]+|/[a-z0-9-]+)?$`)
	// an operation: a region or a feature and what was done in it ("chat.send", "sidebar.expand"), or a navigation
	webOp = lazyre.New(`^(?:[a-z][a-z_]*\.[a-z_]+|nav)$`)
	// the name of one of the app's own script files without its hash, and the hash
	webChunk = lazyre.New(`^[A-Za-z0-9_-]{1,64}$`)
	webHash  = lazyre.New(`^[A-Za-z0-9_-]{8}$`)
	// a JavaScript function's name, as minified
	webFunc = lazyre.New(`^[A-Za-z_$][\w$.]{0,63}$`)
	// a file of the app's own source, or a package it uses
	webSource = lazyre.New(`^(?:web/src/[A-Za-z0-9_@+-]+(?:[./][A-Za-z0-9_@+-]+)*|node_modules/(?:@[a-z0-9._-]+/)?[a-z0-9._-]+)$`)
)

// webFits says whether v has the shape of kind, one of the web app's kinds of value. A page type with three digits or
// more is taken for an id that slipped in, and is not one.
func webFits(kind int, v string) bool {
	switch kind {
	case kindPage:
		return len(v) <= 64 && webPage.MatchString(v) && len(strings.Map(digitOnly, v)) < 3
	case kindOp:
		return len(v) <= 64 && webOp.MatchString(v)
	case kindChunk:
		return webChunk.MatchString(v)
	case kindFunc:
		return webFunc.MatchString(v)
	case kindHash:
		return webHash.MatchString(v)
	case kindSource:
		return v == webUnknown || len(v) <= 200 && webSource.MatchString(v) && !strings.Contains(v, "..")
	}
	return false
}

// digitOnly keeps a digit and drops anything else (strings.Map).
func digitOnly(r rune) rune {
	if r >= '0' && r <= '9' {
		return r
	}
	return -1
}

// webSpan is one of the web app's spans as it posted it (extwire.WebSpan): ids in lowercase hex, its kind (page, op,
// http, long_frame) and name, its start in Unix milliseconds and its length in milliseconds, how it ended, and its
// attributes, each a JSON string or number.
type webSpan extwire.WebSpan

// WebSource names the file of the app's source the character pos of the script file (assets/<name>-<hash>.js) falls
// in, as the build that made the file indexed it: "web/src/…" or "node_modules/<package>"; "" when it does not know.
type WebSource func(file string, pos int64) string

// TraceRatio is the share of the traces it starts itself the running program's sampler keeps (OTEL_TRACES_SAMPLER and
// its argument; 1 for always_on, 0 for always_off): what the web app samples its operations at, so they are kept as the
// program's own are. 0 while traces are not sent.
func TraceRatio() float64 {
	if r := current.Load(); r != nil && r.tracer != nil {
		return r.ratio
	}
	return 0
}

// WebSpans sends those of spans that keep the rules, while traces are sent and the sampler keeps any, and says how
// many. source names the file a long frame's script position falls in (nil: none is known).
func WebSpans(spans []extwire.WebSpan, source WebSource) int {
	r := current.Load()
	if r == nil || r.webRes == nil || r.ratio <= 0 {
		return 0
	}
	now, sent := time.Now(), 0
	for _, w := range spans {
		if s, ok := webSpan(w).span(r.webRes, source, now); ok {
			r.spans.OnEnd(s)
			sent++
		}
	}
	return sent
}

// span is w as it is sent, taken at now; false when it breaks a rule: an id that is not lowercase hex or is all zeros,
// a request, a long frame or a probe without a parent, a kind, name or status outside their sets, a start out of the window,
// a length out of range.
func (w webSpan) span(res *resource.Resource, source WebSource, now time.Time) (sdktrace.ReadOnlySpan, bool) {
	tid, terr := trace.TraceIDFromHex(string(w.TraceID))
	sid, serr := trace.SpanIDFromHex(string(w.SpanID))
	if terr != nil || serr != nil || !w.named() || w.Status != "" && !w.Status.Valid() {
		return nil, false
	}
	var parent trace.SpanContext
	if w.ParentID != "" {
		pid, err := trace.SpanIDFromHex(string(w.ParentID))
		if err != nil {
			return nil, false
		}
		parent = trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: pid, TraceFlags: trace.FlagsSampled})
	} else if w.Kind == "http" || w.Kind == webLongFrame || w.Kind == webProbe {
		return nil, false
	}
	if math.IsNaN(w.Start) || math.IsInf(w.Start, 0) || !(w.Duration >= 0 && w.Duration <= webMs) {
		return nil, false
	}
	start := time.UnixMicro(int64(math.Round(w.Start * 1000)))
	if start.Before(now.Add(-webPast)) || start.After(now.Add(webAhead)) {
		return nil, false
	}
	kind, status := trace.SpanKindInternal, sdktrace.Status{}
	if w.Kind == "http" {
		kind = trace.SpanKindClient
	}
	switch w.Status {
	case "failed":
		status.Code = codes.Error
	case "ok":
		status.Code = codes.Ok
	}
	return tracetest.SpanStub{
		Name:                 w.Name,
		SpanContext:          trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled}),
		Parent:               parent,
		SpanKind:             kind,
		StartTime:            start,
		EndTime:              start.Add(time.Duration(math.Round(w.Duration * float64(time.Millisecond)))),
		Attributes:           w.attributes(source),
		Status:               status,
		Resource:             res,
		InstrumentationScope: instrumentation.Scope{Name: scopeName},
	}.Snapshot(), true
}

// named says whether w's kind is one of the six and its name is one of that kind's: a page type, an operation's name,
// a request's method and route template ("POST /sessions/:id/:id/messages"), long_frame, one of webNetNames, layout.
func (w webSpan) named() bool {
	switch w.Kind {
	case extwire.WebSpanNet:
		return slices.Contains(webNetNames, w.Name)
	case "page":
		return webFits(kindPage, w.Name)
	case "op":
		return webFits(kindOp, w.Name)
	case "http":
		method, route, ok := strings.Cut(w.Name, " ")
		return ok && slices.Contains(webMethods, method) && strings.HasPrefix(route, "/") && routeShape.MatchString(route)
	case webLongFrame:
		return w.Name == webLongFrame
	case webProbe:
		return w.Name == webProbeName
	}
	return false
}

// attributes are w's kind and status, the attributes its kind carries whose values fit, and a long frame's source.
func (w webSpan) attributes(source WebSource) []attribute.KeyValue {
	out := []attribute.KeyValue{attribute.String(keyWebKind.name, string(w.Kind))}
	if w.Status != "" {
		out = append(out, attribute.String(keyWebStatus.name, string(w.Status)))
	}
	vals := w.values()
	for _, name := range slices.Sorted(maps.Keys(vals)) {
		a, ok := webAttrs[name]
		if !ok || !slices.Contains(a.on, string(w.Kind)) {
			continue
		}
		switch v := vals[name].(type) {
		case float64:
			if a.kind == kindInt && v >= 0 && v <= float64(a.most) && v == math.Trunc(v) {
				out = append(out, attribute.Int64(a.key.name, int64(v)))
			}
		case string:
			if a.kind != kindInt && a.key.fits(v) {
				out = append(out, attribute.String(a.key.name, v))
			}
		}
	}
	if src := w.source(vals, source); src != "" {
		out = append(out, attribute.String(keyWebSource.name, src))
	}
	return out
}

// values are w's attributes decoded: a string or a float64 each, left out when neither.
func (w webSpan) values() map[string]any {
	out := map[string]any{}
	for name, raw := range w.Attrs {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			switch v.(type) {
			case string, float64:
				out[name] = v
			}
		}
	}
	return out
}

// source is the file of the app's source a long frame's longest script ran in: what source says of the app's own
// script file (assets/<chunk>-<chunk_hash>.js) at char_pos, "unknown" when it cannot say, "" for another kind of span
// or a script that is not the app's own. The file's name never leaves (chunk_hash is not listed).
func (w webSpan) source(vals map[string]any, source WebSource) string {
	chunk, _ := vals["chunk"].(string)
	if w.Kind != webLongFrame || chunk == "" || chunk == "other" {
		return ""
	}
	hash, _ := vals["chunk_hash"].(string)
	pos, ok := vals["char_pos"].(float64)
	if source == nil || !ok || !webChunk.MatchString(chunk) || !webHash.MatchString(hash) || pos < 0 ||
		pos != math.Trunc(pos) {
		return webUnknown
	}
	if src := source("assets/"+chunk+"-"+hash+".js", int64(pos)); src != "" && webFits(kindSource, src) {
		return src
	}
	return webUnknown
}
