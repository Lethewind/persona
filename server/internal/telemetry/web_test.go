package telemetry

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"

	"github.com/nwverse/persona/server/internal/extwire"
)

const (
	webTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	webOpID  = "00f067aa0ba902b7"
	webReqID = "a3ce929d0e0e4736"
	webLFID  = "b7ad6b7169203331"
)

// webAttrsOf is attrs as the page posts them.
func webAttrsOf(t *testing.T, attrs map[string]any) map[string]json.RawMessage {
	t.Helper()
	out := map[string]json.RawMessage{}
	for k, v := range attrs {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = b
	}
	return out
}

// fakeSource knows one script file: App's, whose first 1000 characters are web/src/App.tsx and the rest React's.
func fakeSource(file string, pos int64) string {
	switch {
	case file != "assets/App-P3jYeJwi.js":
		return ""
	case pos < 1000:
		return "web/src/App.tsx"
	}
	return "node_modules/react-dom"
}

// A span keeps the rules or is dropped whole: lowercase hex ids that are not all zeros, a parent for a request and a
// long frame, a kind, a name and a status from their sets, a start from ten minutes before to a minute after it is
// taken, a length of at most ten minutes. A page type or an operation never carries an id, a text or a path.
func TestWebSpanRules(t *testing.T) {
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	ms := float64(now.UnixMilli())
	good := webSpan{TraceID: webTrace, SpanID: webOpID, Kind: "op", Name: "chat.send", Start: ms - 900.5, Duration: 812,
		Status: "ok"}
	for name, c := range map[string]struct {
		edit func(*webSpan)
		ok   bool
	}{
		"an operation":             {func(*webSpan) {}, true},
		"a navigation":             {func(w *webSpan) { w.Name = "nav" }, true},
		"a region's action":        {func(w *webSpan) { w.Name = "sidebar.expand" }, true},
		"a page":                   {func(w *webSpan) { w.Kind, w.Name = "page", "settings/labs" }, true},
		"a module's page":          {func(w *webSpan) { w.Kind, w.Name = "page", "module/health" }, true},
		"a board page":             {func(w *webSpan) { w.Kind, w.Name = "page", "workspace-board" }, true},
		"a request":                {func(w *webSpan) { w.Kind, w.Name, w.ParentID = "http", "POST /sessions/:id/:id/messages", webOpID }, true},
		"a long frame":             {func(w *webSpan) { w.Kind, w.Name, w.ParentID = "long_frame", "long_frame", webOpID }, true},
		"a reply under its send":   {func(w *webSpan) { w.Name, w.ParentID = "chat.reply", webOpID }, true},
		"no status":                {func(w *webSpan) { w.Status = "" }, true},
		"an hour long":             {func(w *webSpan) { w.Duration = 3_600_000 }, false},
		"negative length":          {func(w *webSpan) { w.Duration = -1 }, false},
		"eleven minutes ago":       {func(w *webSpan) { w.Start = ms - 11*60_000 }, false},
		"two minutes ahead":        {func(w *webSpan) { w.Start = ms + 2*60_000 }, false},
		"seconds ahead":            {func(w *webSpan) { w.Start = ms + 5_000 }, true},
		"uppercase trace":          {func(w *webSpan) { w.TraceID = extwire.WebTraceID(strings.ToUpper(webTrace)) }, false},
		"zero trace":               {func(w *webSpan) { w.TraceID = extwire.WebTraceID(strings.Repeat("0", 32)) }, false},
		"short span id":            {func(w *webSpan) { w.SpanID = "00f067aa" }, false},
		"zero span id":             {func(w *webSpan) { w.SpanID = extwire.WebSpanID(strings.Repeat("0", 16)) }, false},
		"a bad parent":             {func(w *webSpan) { w.ParentID = "parent" }, false},
		"a request without parent": {func(w *webSpan) { w.Kind, w.Name = "http", "GET /agents" }, false},
		"a frame without parent":   {func(w *webSpan) { w.Kind, w.Name = "long_frame", "long_frame" }, false},
		"another kind":             {func(w *webSpan) { w.Kind = "event" }, false},
		"another status":           {func(w *webSpan) { w.Status = "crashed" }, false},
		"an op with text":          {func(w *webSpan) { w.Name = "Send to Grace" }, false},
		"an op with an id":         {func(w *webSpan) { w.Name = "title-4f3a9c" }, false},
		"a testid":                 {func(w *webSpan) { w.Name = "composer-send" }, false},
		"a page with an id":        {func(w *webSpan) { w.Kind, w.Name = "page", "session/4f3a9c21" }, false},
		"a page with a path":       {func(w *webSpan) { w.Kind, w.Name = "page", "settings/labs/x" }, false},
		"a page in capitals":       {func(w *webSpan) { w.Kind, w.Name = "page", "Inbox" }, false},
		"a request to an id":       {func(w *webSpan) { w.Kind, w.Name, w.ParentID = "http", "GET /machines/mac-42/sessions", webOpID }, false},
		"a request with a query":   {func(w *webSpan) { w.Kind, w.Name, w.ParentID = "http", "GET /search?q=trip", webOpID }, false},
		"a request with no method": {func(w *webSpan) { w.Kind, w.Name, w.ParentID = "http", "/agents", webOpID }, false},
		"a frame named otherwise":  {func(w *webSpan) { w.Kind, w.Name, w.ParentID = "long_frame", "chat.send", webOpID }, false},
		"a dropped socket":         {func(w *webSpan) { w.Kind, w.Name = "net", "ws.drop" }, true},
		"an offline stretch":       {func(w *webSpan) { w.Kind, w.Name = "net", "net.offline" }, true},
		"a connection change":      {func(w *webSpan) { w.Kind, w.Name, w.Duration = "net", "net.change", 0 }, true},
		"a retried request":        {func(w *webSpan) { w.Kind, w.Name = "net", "http.retry" }, true},
		"a link span named an op":  {func(w *webSpan) { w.Kind, w.Name = "net", "chat.send" }, false},
		"a link span with a route": {func(w *webSpan) { w.Kind, w.Name = "net", "GET /agents" }, false},
		"a layout probe":           {func(w *webSpan) { w.Kind, w.Name, w.ParentID, w.Status = "probe", "layout", webOpID, "" }, true},
		"a probe without parent":   {func(w *webSpan) { w.Kind, w.Name, w.Status = "probe", "layout", "" }, false},
		"a probe named otherwise":  {func(w *webSpan) { w.Kind, w.Name, w.ParentID = "probe", "chat.send", webOpID }, false},
	} {
		w := good
		c.edit(&w)
		if _, ok := w.span(resource.Empty(), nil, now); ok != c.ok {
			t.Errorf("%s: taken %v, want %v", name, ok, c.ok)
		}
	}
}

// Each kind of span carries only its own attributes, each only when its value fits: a closed set's member, a page
// type, an operation, a route template, an integer in its range. A string for a number, a number for a string, a
// fraction, null or an unlisted key leaves nothing. A long frame's script names its source file, and the script file's
// hash never leaves.
func TestWebAttributes(t *testing.T) {
	op := webSpan{Kind: "op", Status: "failed", Attrs: webAttrsOf(t, map[string]any{
		"page": "session.chat", "input": "pointer", "requests": 1, "t.first_paint": 38, "t.rendered": 790,
		"frames": 61, "frame_p95": 17, "dropped": 2, "from": "inbox",
		"t.response": "210", "t.echo": 12.5, "t.data": -3, "t.processing": 700_000, "input2": "key", "route": "/agents",
		"chunk": "App", "requests ": 1, "text": "hello", "frame_max": nil,
	})}
	got := map[string]string{}
	for _, kv := range op.attributes(fakeSource) {
		got[string(kv.Key)] = kv.Value.Emit()
	}
	want := map[string]string{"persona.web.kind": "op", "persona.web.status": "failed", "persona.web.page": "session.chat",
		"persona.web.input": "pointer", "persona.web.requests": "1", "persona.web.t.first_paint": "38",
		"persona.web.t.rendered": "790", "persona.web.frames": "61", "persona.web.frame_p95": "17",
		"persona.web.dropped": "2", "persona.web.from": "inbox"}
	if !maps.Equal(got, want) {
		t.Errorf("an operation's attributes:\n got %v\nwant %v", got, want)
	}

	for name, c := range map[string]struct {
		attrs map[string]any
		want  string // persona.web.source, "" for none
	}{
		"the app's own":  {map[string]any{"chunk": "App", "chunk_hash": "P3jYeJwi", "char_pos": 12}, "web/src/App.tsx"},
		"a package":      {map[string]any{"chunk": "App", "chunk_hash": "P3jYeJwi", "char_pos": 4000}, "node_modules/react-dom"},
		"another build":  {map[string]any{"chunk": "App", "chunk_hash": "Cf3kGcM7", "char_pos": 12}, webUnknown},
		"no hash":        {map[string]any{"chunk": "App", "char_pos": 12}, webUnknown},
		"no position":    {map[string]any{"chunk": "App", "chunk_hash": "P3jYeJwi"}, webUnknown},
		"a bad hash":     {map[string]any{"chunk": "App", "chunk_hash": "../../x", "char_pos": 12}, webUnknown},
		"another script": {map[string]any{"chunk": "other"}, ""},
		"no script":      {map[string]any{"blocking": 80}, ""},
	} {
		w := webSpan{Kind: "long_frame", Attrs: webAttrsOf(t, c.attrs)}
		var src string
		for _, kv := range w.attributes(fakeSource) {
			if kv.Key == "persona.web.chunk_hash" {
				t.Errorf("%s: the script file's hash leaves", name)
			}
			if kv.Key == attribute.Key(keyWebSource.name) {
				src = kv.Value.AsString()
			}
		}
		if src != c.want {
			t.Errorf("%s: source %q, want %q", name, src, c.want)
		}
	}
	// a source that is not a file of the app's own source is unknown, never passed on
	w := webSpan{Kind: "long_frame", Attrs: webAttrsOf(t, map[string]any{"chunk": "App", "chunk_hash": "P3jYeJwi", "char_pos": 1})}
	for _, bad := range []string{"assets/App-P3jYeJwi.js", "App", "/Users/x/web/src/App.tsx", "web/src/../../etc/passwd",
		"node_modules/react-dom/cjs/react-dom.js"} {
		for _, kv := range w.attributes(func(string, int64) string { return bad }) {
			if kv.Key == attribute.Key(keyWebSource.name) && kv.Value.AsString() != webUnknown {
				t.Errorf("source %q left as %q", bad, kv.Value.AsString())
			}
		}
	}
}

// The layout probe carries its times, the page's counts, whether the inbox was shown and its ages, each an integer in
// its range; a probe attribute on another kind of span, and an operation's on a probe, leave nothing.
func TestWebProbeAttributes(t *testing.T) {
	emitted := func(w webSpan) map[string]string {
		got := map[string]string{}
		for _, kv := range w.attributes(nil) {
			got[string(kv.Key)] = kv.Value.Emit()
		}
		return got
	}
	got := emitted(webSpan{Kind: "probe", Attrs: webAttrsOf(t, map[string]any{
		"page": "session.chat", "build": "6EAXKiiT", "layout_us": 24_100, "style_us": 3_000, "composer_us": 51_200,
		"counts_us": 2_100, "elements": 2_498, "sheets": 32, "rules": 5_115, "has_rules": 66, "fonts": 2, "fonts_loading": 0,
		"animations": 12, "inbox": 1, "since_route_s": 54, "age_s": 3_661,
		"inbox2": 1, "keys": 3, "rules_text": ".a:has(.b)", "elements_x": 1.5,
	})})
	want := map[string]string{"persona.web.kind": "probe", "persona.web.page": "session.chat", "persona.web.build": "6EAXKiiT",
		"persona.web.layout_us": "24100", "persona.web.style_us": "3000", "persona.web.composer_us": "51200",
		"persona.web.counts_us": "2100", "persona.web.elements": "2498", "persona.web.sheets": "32", "persona.web.rules": "5115",
		"persona.web.has_rules": "66", "persona.web.fonts": "2", "persona.web.fonts_loading": "0", "persona.web.animations": "12",
		"persona.web.inbox": "1", "persona.web.since_route_s": "54", "persona.web.age_s": "3661"}
	if !maps.Equal(got, want) {
		t.Errorf("a probe's attributes:\n got %v\nwant %v", got, want)
	}
	if got := emitted(webSpan{Kind: "probe", Attrs: webAttrsOf(t, map[string]any{"inbox": 2, "layout_us": "24100", "rules": -1})}); len(got) != 1 {
		t.Errorf("out of range or of the wrong kind, a probe left %v", got)
	}
	if got := emitted(webSpan{Kind: "op", Attrs: webAttrsOf(t, map[string]any{"layout_us": 24_100, "inbox": 1})}); len(got) != 1 {
		t.Errorf("probe attributes left on an operation: %v", got)
	}
}

// The ratio the web app samples at is the one the sampler keeps a trace it starts at.
// The page's own build leaves on every kind of span when it is an 8-character hash, and a stretch of typing's key
// count and latencies on an operation, each within its range; anything else of them leaves nothing.
func TestWebBuildAndTyping(t *testing.T) {
	emitted := func(w webSpan) map[string]string {
		got := map[string]string{}
		for _, kv := range w.attributes(nil) {
			got[string(kv.Key)] = kv.Value.Emit()
		}
		return got
	}
	for _, kind := range []string{"page", "op", "http", "long_frame", "net", "probe"} {
		got := emitted(webSpan{Kind: extwire.WebSpanKind(kind), Attrs: webAttrsOf(t, map[string]any{"build": "6EAXKiiT"})})
		if got["persona.web.build"] != "6EAXKiiT" {
			t.Errorf("%s: build %q", kind, got["persona.web.build"])
		}
	}
	for _, bad := range []any{"6EAXKiiT0", "6EAX", "../../x", "6EAX KiT", "6EAX/KiT", 12345678} {
		if got := emitted(webSpan{Kind: "op", Attrs: webAttrsOf(t, map[string]any{"build": bad})}); got["persona.web.build"] != "" {
			t.Errorf("build %v left as %q", bad, got["persona.web.build"])
		}
	}
	got := emitted(webSpan{Kind: "op", Attrs: webAttrsOf(t, map[string]any{"keys": 42, "key_p50": 16, "key_max": 120})})
	if got["persona.web.keys"] != "42" || got["persona.web.key_p50"] != "16" || got["persona.web.key_max"] != "120" {
		t.Errorf("typing: %v", got)
	}
	got = emitted(webSpan{Kind: "op", Attrs: webAttrsOf(t, map[string]any{"keys": 1001, "key_p50": 1.5, "key_max": "120"})})
	if got["persona.web.keys"] != "" || got["persona.web.key_p50"] != "" || got["persona.web.key_max"] != "" {
		t.Errorf("out of range or of the wrong kind, typing left: %v", got)
	}
	if got := emitted(webSpan{Kind: "page", Attrs: webAttrsOf(t, map[string]any{"keys": 3})}); got["persona.web.keys"] != "" {
		t.Error("keys left on a page view")
	}
}

// The page's link: the connection on an operation, a page view and a net span, each value from its closed set or an
// integer in its range; a drop's or a retry's own numbers only on a net span, and an operation's retried requests only on
// it. A value out of its set or range, or on another kind of span, leaves nothing.
func TestWebNetAttributes(t *testing.T) {
	emitted := func(w webSpan) map[string]string {
		got := map[string]string{}
		for _, kv := range w.attributes(nil) {
			got[string(kv.Key)] = kv.Value.Emit()
		}
		return got
	}
	conn := map[string]any{"net.state": "online", "net.type": "cellular", "net.effective_type": "3g", "net.rtt": 450,
		"net.downlink_kbps": 1450, "net.save_data": "on"}
	for _, kind := range []string{"op", "page", "net"} {
		got := emitted(webSpan{Kind: extwire.WebSpanKind(kind), Attrs: webAttrsOf(t, conn)})
		for k, v := range map[string]string{"state": "online", "type": "cellular", "effective_type": "3g", "rtt": "450",
			"downlink_kbps": "1450", "save_data": "on"} {
			if got["persona.web.net."+k] != v {
				t.Errorf("%s: net.%s %q, want %q", kind, k, got["persona.web.net."+k], v)
			}
		}
	}
	for _, kind := range []string{"http", "long_frame"} {
		if got := emitted(webSpan{Kind: extwire.WebSpanKind(kind), Attrs: webAttrsOf(t, conn)}); got["persona.web.net.rtt"] != "" {
			t.Errorf("the connection left on a %s span: %v", kind, got)
		}
	}
	bad := emitted(webSpan{Kind: "op", Attrs: webAttrsOf(t, map[string]any{"net.state": "true", "net.type": "5g",
		"net.effective_type": "5g", "net.rtt": -25, "net.downlink_kbps": 1.5, "net.save_data": true})})
	for k := range bad {
		if strings.HasPrefix(k, "persona.web.net.") {
			t.Errorf("%s left: %s", k, bad[k])
		}
	}
	drop := emitted(webSpan{Kind: "net", Name: "ws.drop", Status: "ok", Attrs: webAttrsOf(t, map[string]any{"attempts": 3,
		"cause": "restart", "hidden_ms": 0, "offline_ms": 1200, "down_ms": 4_200, "retries": 2})})
	want := map[string]string{"persona.web.kind": "net", "persona.web.status": "ok", "persona.web.attempts": "3",
		"persona.web.cause": "restart", "persona.web.hidden_ms": "0", "persona.web.offline_ms": "1200",
		"persona.web.down_ms": "4200"}
	if !maps.Equal(drop, want) {
		t.Errorf("a dropped socket:\n got %v\nwant %v", drop, want)
	}
	retry := emitted(webSpan{Kind: "net", Name: "http.retry", Status: "failed", Attrs: webAttrsOf(t, map[string]any{
		"route": "/sessions/:id/:id/items", "method": "GET", "attempts": 3, "status_code": 0, "cause": "sometimes"})})
	want = map[string]string{"persona.web.kind": "net", "persona.web.status": "failed", "persona.web.route": "/sessions/:id/:id/items",
		"persona.web.method": "GET", "persona.web.attempts": "3", "persona.web.status_code": "0"}
	if !maps.Equal(retry, want) {
		t.Errorf("a retried request:\n got %v\nwant %v", retry, want)
	}
	op := emitted(webSpan{Kind: "op", Attrs: webAttrsOf(t, map[string]any{"retries": 2, "attempts": 3, "down_ms": 5})})
	if op["persona.web.retries"] != "2" || op["persona.web.attempts"] != "" || op["persona.web.down_ms"] != "" {
		t.Errorf("an operation's link numbers: %v", op)
	}
	if got := emitted(webSpan{Kind: "net", Attrs: webAttrsOf(t, map[string]any{"down_ms": webWeekMs + 1})}); got["persona.web.down_ms"] != "" {
		t.Errorf("a drop over a week left: %v", got)
	}
}

func TestRootRatio(t *testing.T) {
	for _, c := range []struct {
		sampler, arg string
		want         float64
	}{
		{"", "", defaultRatio}, {"", "0.25", 0.25}, {"parentbased_traceidratio", "1", 1}, {"traceidratio", "0.5", 0.5},
		{"traceidratio", "2", defaultRatio}, {"always_on", "0", 1}, {"parentbased_always_on", "", 1},
		{"always_off", "1", 0}, {"parentbased_always_off", "", 0}, {"jaeger_remote", "0.3", 0.3},
	} {
		if got := settingsOf(map[string]string{envSampler: c.sampler, envSamplerArg: c.arg}, nil).rootRatio(); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.sampler, c.arg, got, c.want)
		}
	}
}

// The web app's spans leave as it sent them, in the same request as the program's own and through the same egress:
// its trace, span and parent ids and times, under service.name persona-web with the program's version and no instance,
// their attributes under persona.web., a request as a client span, a failure as an error. Nothing leaves while traces
// are off or the sampler keeps none.
func TestWebSpansLeaveAsSent(t *testing.T) {
	quietEnv(t)
	start := float64(time.Now().Add(-2*time.Second).UnixMilli()) + 0.5
	spans := []extwire.WebSpan{
		{TraceID: webTrace, SpanID: webOpID, Kind: "op", Name: "chat.send", Start: start, Duration: 812, Status: "failed",
			Attrs: webAttrsOf(t, map[string]any{"page": "session.chat", "t.rendered": 790})},
		{TraceID: webTrace, SpanID: webReqID, ParentID: webOpID, Kind: "http", Name: "POST /sessions/:id/:id/messages",
			Start: start + 5, Duration: 180, Status: "ok", Attrs: webAttrsOf(t, map[string]any{"status_code": 202,
				"method": "POST", "route": "/sessions/:id/:id/messages"})},
		{TraceID: webTrace, SpanID: webLFID, ParentID: webOpID, Kind: "long_frame", Name: "long_frame", Start: start + 200,
			Duration: 120, Attrs: webAttrsOf(t, map[string]any{"chunk": "App", "chunk_hash": "P3jYeJwi", "char_pos": 12,
				"fn": "Xe", "blocking": 70, "op": "chat.send"})},
		{TraceID: webTrace, SpanID: "c7ad6b7169203331", Kind: "op", Name: "Send to Grace", Start: start, Duration: 1},
	}
	if WebSpans(spans, fakeSource) != 0 || TraceRatio() != 0 {
		t.Fatal("web spans taken while telemetry is off")
	}
	off := Start("persona-manager", "v1", map[string]string{envEndpoint: collector, envSampler: "always_off"}, nil, t.Logf)
	if TraceRatio() != 0 || WebSpans(spans, fakeSource) != 0 {
		t.Error("web spans taken while the sampler keeps none")
	}
	off.Stop()

	rc, url := newReceiver(t)
	r := Start("persona-manager", "v1.2.3", map[string]string{envEndpoint: url, envSamplerArg: "0.5"}, nil, t.Logf)
	if r == nil {
		t.Fatal("did not start")
	}
	if got := TraceRatio(); got != 0.5 {
		t.Errorf("TraceRatio %v, want 0.5", got)
	}
	if got := WebSpans(spans, fakeSource); got != 3 {
		t.Errorf("took %d spans, want 3", got)
	}
	_, own := r.tracer.Start(t.Context(), "message.send") // the program's own, kept or not by its sampler
	own.End()
	r.Stop()

	rc.mu.Lock()
	defer rc.mu.Unlock()
	got := map[string]*tracepb.Span{}
	for _, body := range rc.bodies["/v1/traces"] {
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			res := attrMap(rs.Resource.Attributes)
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					if res["service.name"] != webProgram {
						if s.Name != "message.send" || res["service.name"] != "persona-manager" {
							t.Errorf("span %q under %v", s.Name, res)
						}
						continue
					}
					if fmt.Sprint(res) != "map[service.name:persona-web service.version:v1.2.3]" {
						t.Errorf("web resource %v", res)
					}
					got[fmt.Sprintf("%x", s.SpanId)] = s
				}
			}
		}
	}
	if keys, want := slices.Sorted(maps.Keys(got)), []string{webOpID, webReqID, webLFID}; !slices.Equal(keys, slices.Sorted(slices.Values(want))) {
		t.Fatalf("web spans %v, want %v", keys, want)
	}
	for id, s := range got {
		if fmt.Sprintf("%x", s.TraceId) != webTrace {
			t.Errorf("%s: trace %x", id, s.TraceId)
		}
		if id != webOpID && fmt.Sprintf("%x", s.ParentSpanId) != webOpID || id == webOpID && len(s.ParentSpanId) != 0 {
			t.Errorf("%s: parent %x", id, s.ParentSpanId)
		}
	}
	opSpan, req, lf := got[webOpID], got[webReqID], got[webLFID]
	if opSpan.Name != "chat.send" || opSpan.Status.GetCode() != tracepb.Status_STATUS_CODE_ERROR ||
		opSpan.Kind != tracepb.Span_SPAN_KIND_INTERNAL || (opSpan.EndTimeUnixNano-opSpan.StartTimeUnixNano) != uint64(812*time.Millisecond) ||
		opSpan.StartTimeUnixNano/1000 != uint64(math.Round(start*1000)) {
		t.Errorf("chat.send left as %v", opSpan)
	}
	if a := attrMap(opSpan.Attributes); fmt.Sprint(a) !=
		"map[persona.web.kind:op persona.web.page:session.chat persona.web.status:failed persona.web.t.rendered:790]" {
		t.Errorf("chat.send's attributes %v", a)
	}
	if req.Name != "POST /sessions/:id/:id/messages" || req.Kind != tracepb.Span_SPAN_KIND_CLIENT ||
		req.Status.GetCode() != tracepb.Status_STATUS_CODE_OK {
		t.Errorf("the request left as %v", req)
	}
	if a := attrMap(lf.Attributes); fmt.Sprint(a) != "map[persona.web.blocking:70 persona.web.char_pos:12 "+
		"persona.web.chunk:App persona.web.fn:Xe persona.web.kind:long_frame persona.web.op:chat.send "+
		"persona.web.source:web/src/App.tsx]" {
		t.Errorf("the long frame's attributes %v", a)
	}
}

// attrMap is attrs by key, each value as text.
func attrMap(attrs []*commonpb.KeyValue) map[string]string {
	out := map[string]string{}
	for _, kv := range attrs {
		switch v := kv.Value.Value.(type) {
		case *commonpb.AnyValue_StringValue:
			out[kv.Key] = v.StringValue
		case *commonpb.AnyValue_IntValue:
			out[kv.Key] = fmt.Sprint(v.IntValue)
		default:
			out[kv.Key] = kv.Value.String()
		}
	}
	return out
}
