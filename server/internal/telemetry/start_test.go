package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/trace"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/proto"

	"github.com/nwverse/persona/server/internal/errreport"
)

// receiver is a fake OTLP Collector on the loopback: it keeps every request by path.
type receiver struct {
	mu      sync.Mutex
	bodies  map[string][][]byte
	headers []http.Header
}

func newReceiver(t *testing.T) (*receiver, string) {
	t.Helper()
	rc := &receiver{bodies: map[string][][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rc.mu.Lock()
		rc.bodies[r.URL.Path] = append(rc.bodies[r.URL.Path], body)
		rc.headers = append(rc.headers, r.Header.Clone())
		rc.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	t.Cleanup(srv.Close)
	return rc, srv.URL
}

// quietEnv clears the settings the environment could bring in, so only a test's block counts.
func quietEnv(t *testing.T) {
	for _, name := range []string{envDisabled, envEndpoint, envHeaders, envProtocol, envSampler, envSamplerArg, envResource,
		envMetricInterval, "OTEL_SERVICE_NAME", "OTEL_EXPORTER_OTLP_COMPRESSION", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "OTEL_TRACES_EXPORTER",
		"OTEL_METRICS_EXPORTER", "OTEL_LOGS_EXPORTER"} {
		t.Setenv(name, "")
	}
}

// Without an endpoint nothing starts: Start returns nil, says nothing, and recording costs a nil check.
func TestStartWithoutAnEndpointDoesNothing(t *testing.T) {
	quietEnv(t)
	said := 0
	r := Start("persona-hub", "v1", map[string]string{envHeaders: "authorization=x"}, nil, func(string, ...any) { said++ })
	if r != nil || current.Load() != nil || said != 0 {
		t.Fatalf("started without an endpoint: %v, said %d", r, said)
	}
	r.Stop()
	FirstToken(10)
	r = Start("persona-hub", "v1", map[string]string{envEndpoint: collector, envProtocol: "grpc"}, nil,
		func(string, ...any) { said++ })
	if r != nil || said != 1 {
		t.Errorf("started with a protocol it does not send: %v, said %d", r, said)
	}
}

// Everything the process records reaches the Collector only through the egress: by this package, by another
// OpenTelemetry API call, by a log line. Nothing private in it comes out, only listed names leave, and the resource is
// the program's own.
func TestEverythingLeavesThroughTheEgress(t *testing.T) {
	quietEnv(t)
	rc, url := newReceiver(t)
	var said []string
	logf := func(format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) }
	r := Start("persona-hub", "v1.2.3", map[string]string{envEndpoint: url, envHeaders: "authorization=Bearer%20test-key",
		envSampler: "always_on"}, func() []string { return []string{hostName, userName} }, logf)
	if r == nil {
		t.Fatalf("did not start: %q", said)
	}

	// Spans: one listed, one named after the user's words, with an error, an event and unlisted attributes.
	tracer := otel.Tracer("anything at all")
	ctx, span := tracer.Start(context.Background(), "GET /api/v1/agents/{id}", trace.WithAttributes(
		attribute.String("http.route", "GET /api/v1/agents/{id}"), attribute.Int("http.response.status_code", 500),
		attribute.String("user.email", mailAddr), attribute.String("http.route.raw", "/api/v1/agents/"+machine)))
	span.RecordError(errors.New(chatEnglish))
	span.SetStatus(codes.Error, "failed for "+chatEnglish)
	_, child := tracer.Start(ctx, chatEnglish)
	child.End()
	span.End()

	// Log lines, as a program's log writes them through errreport's tee; the hub's totals among them.
	tee := &errreport.Tee{W: io.Discard}
	for _, line := range append(slices.Clone(privateLines),
		`traffic minute=2026-12-18T10:00:00Z identity=9f86d081 registration=none platform=ios source=app `+
			`platform_basis=client-hello source_basis=header route="GET /api/v1/agents/{id}" event=http action=completed `+
			`status=200 count=3 body_bytes=120 max_body_bytes=80 elapsed_ms=45`,
		`traffic minute=2026-12-18T10:00:00Z identity=9f86d081 registration=none platform=`+machine+` source=app `+
			`platform_basis=x source_basis=y route="/api/v1/machines/`+machine+`" event=http action=completed `+
			`status=200 count=2 body_bytes=10 max_body_bytes=10 elapsed_ms=5`,
		`bus traffic minute=2026-12-18T10:00:00Z manager="`+machine+`" generation=4 direction=in method="assistant.http:resp" `+
			`route="GET /api/v1/inbox" count=7 frame_bytes=700 max_frame_bytes=200`) {
		fmt.Fprintf(tee, "2026/12/18 10:00:01 %s\n", line)
	}
	FirstToken(1234)
	// Another logger and an unlisted instrument, through the global API: neither leaves.
	var other otellog.Record
	other.SetBody(attribute.StringValue(chatEnglish))
	global.GetLoggerProvider().Logger("other").Emit(context.Background(), other)
	counter, _ := otel.Meter("other").Int64Counter("user." + userName + ".messages")
	counter.Add(context.Background(), 1)
	r.Stop()

	rc.mu.Lock()
	defer rc.mu.Unlock()
	for _, path := range []string{"/v1/traces", "/v1/metrics", "/v1/logs"} {
		if len(rc.bodies[path]) == 0 {
			t.Fatalf("nothing reached %s (said %q)", path, said)
		}
		for _, body := range rc.bodies[path] {
			for _, secret := range neverLeaves {
				if bytes.Contains(bytes.ToLower(body), bytes.ToLower([]byte(secret))) {
					t.Errorf("%s carries %q", path, secret)
				}
			}
		}
	}
	for _, h := range rc.headers {
		if got := h.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("the configured header did not go: %q", got)
		}
	}
	checkTraces(t, rc.bodies["/v1/traces"])
	checkMetrics(t, rc.bodies["/v1/metrics"])
	checkLogs(t, rc.bodies["/v1/logs"])
	if !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, "sending traces, metrics, logs") }) {
		t.Errorf("Start did not say what it sends: %q", said)
	}
	for _, s := range said {
		if strings.Contains(s, url) || strings.Contains(s, "test-key") {
			t.Errorf("a log line names the endpoint or a header: %q", s)
		}
	}
}

// resourceOK fails t unless attrs are only the listed resource keys, with this program's name.
func resourceOK(t *testing.T, attrs []*commonpb.KeyValue) {
	t.Helper()
	var keys []string
	for _, kv := range attrs {
		keys = append(keys, kv.Key)
		if kv.Key == "service.name" && kv.Value.GetStringValue() != "persona-hub" {
			t.Errorf("service.name %q", kv.Value.GetStringValue())
		}
	}
	slices.Sort(keys)
	if want := []string{"service.instance.id", "service.name", "service.version"}; !slices.Equal(keys, want) {
		t.Errorf("resource keys %q, want %q", keys, want)
	}
}

func checkTraces(t *testing.T, bodies [][]byte) {
	var names []string
	for _, body := range bodies {
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			resourceOK(t, rs.Resource.Attributes)
			for _, ss := range rs.ScopeSpans {
				if ss.Scope.GetName() != scopeName {
					t.Errorf("span scope %q", ss.Scope.GetName())
				}
				for _, s := range ss.Spans {
					names = append(names, s.Name)
					if len(s.Events) > 0 || s.Status.GetMessage() != "" {
						t.Errorf("span %q left with %d events, status %q", s.Name, len(s.Events), s.Status.GetMessage())
					}
					for _, kv := range s.Attributes {
						if kv.Key != "http.route" && kv.Key != "http.response.status_code" {
							t.Errorf("span %q left with attribute %s", s.Name, kv.Key)
						}
					}
				}
			}
		}
	}
	slices.Sort(names)
	if want := []string{"GET /api/v1/agents/{id}", Unlisted}; !slices.Equal(names, want) {
		t.Errorf("span names %q, want %q", names, want)
	}
}

func checkMetrics(t *testing.T, bodies [][]byte) {
	sums := map[string]int64{}
	for _, body := range bodies {
		var req colmetrics.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rm := range req.ResourceMetrics {
			resourceOK(t, rm.Resource.Attributes)
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					def, ok := metricDefs[m.Name]
					if !ok {
						t.Errorf("unlisted metric %q left", m.Name)
						continue
					}
					for _, p := range m.GetSum().GetDataPoints() {
						sums[m.Name] += p.GetAsInt()
						for _, kv := range p.Attributes {
							if !def.carries(kv.Key) {
								t.Errorf("%s left with attribute %s", m.Name, kv.Key)
							}
						}
					}
					for _, p := range m.GetHistogram().GetDataPoints() {
						sums[m.Name] += int64(p.GetSum())
					}
				}
			}
		}
	}
	want := map[string]int64{"persona.hub.requests": 5, "persona.hub.body.size": 130, "persona.hub.request.time": 50,
		"persona.hub.bus.frames": 7, "persona.hub.bus.size": 700, "persona.turn.first_token": 1234}
	for name, n := range want {
		if sums[name] != n {
			t.Errorf("%s = %d, want %d", name, sums[name], n)
		}
	}
}

func checkLogs(t *testing.T, bodies [][]byte) {
	records, errorsSeen := 0, 0
	for _, body := range bodies {
		var req collogs.ExportLogsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rl := range req.ResourceLogs {
			resourceOK(t, rl.Resource.Attributes)
			for _, sl := range rl.ScopeLogs {
				if sl.Scope.GetName() != scopeName {
					t.Errorf("log scope %q", sl.Scope.GetName())
				}
				for _, l := range sl.LogRecords {
					records++
					if l.SeverityText == "ERROR" {
						errorsSeen++
					}
					if n := len([]rune(l.Body.GetStringValue())); n == 0 || n > TextMost {
						t.Errorf("log body of %d characters", n)
					}
				}
			}
		}
	}
	if want := len(privateLines) + 3; records != want {
		t.Errorf("%d log records, want %d (one per line, none from another logger)", records, want)
	}
	if errorsSeen == 0 {
		t.Error("no error line left as ERROR")
	}
}

// When the environment would widen the resource (OTEL_RESOURCE_ATTRIBUTES), logs stay off, and traces leave with the
// program's own resource all the same.
func TestAWidenedResourceKeepsLogsOff(t *testing.T) {
	quietEnv(t)
	t.Setenv(envResource, "host.name="+hostName+",deployment.environment.name=staging")
	rc, url := newReceiver(t)
	var said []string
	r := Start("persona-hub", "v1", map[string]string{envEndpoint: url, envSampler: "always_on"}, nil,
		func(format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) })
	_, span := otel.Tracer("x").Start(context.Background(), "GET /api/v1/inbox")
	span.End()
	fmt.Fprintf(&errreport.Tee{W: io.Discard}, "hub: started\n")
	r.Stop()
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if len(rc.bodies["/v1/logs"]) > 0 {
		t.Error("logs left with a widened resource")
	}
	if !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, "logs off") && strings.Contains(s, "host.name") }) {
		t.Errorf("did not say why logs are off: %q", said)
	}
	for _, body := range rc.bodies["/v1/traces"] {
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			for _, kv := range rs.Resource.Attributes {
				if kv.Key == "host.name" {
					t.Error("host.name left on a span's resource")
				}
				if kv.Key == "deployment.environment.name" && kv.Value.GetStringValue() != "staging" {
					t.Errorf("environment %q", kv.Value.GetStringValue())
				}
			}
		}
	}
	if len(rc.bodies["/v1/traces"]) == 0 {
		t.Error("no traces left")
	}
}
