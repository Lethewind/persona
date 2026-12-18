package telemetry

import (
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/nwverse/persona/server/internal/errreport"
)

// The hub's send_timing lines become a span per traced send with a child span per phase, and the feedback and
// execution latencies two histograms: feedback from every send that told the apps Processing, execution from every
// send the Agent got (a failed one is not counted).
func TestSendsBecomeSpansAndLatencies(t *testing.T) {
	quietEnv(t)
	rc, url := newReceiver(t)
	r := Start("persona-hub", "v1", map[string]string{envEndpoint: url, envSampler: "always_on"}, nil, t.Logf)
	if r == nil {
		t.Fatal("did not start")
	}
	tee := &errreport.Tee{W: io.Discard}
	for _, l := range []string{
		"a1b2 hub_received 0 true", "a1b2 processing_sent 3 true", "a1b2 admission_started 4 true",
		"a1b2 admission_done 20 true", "a1b2 params_started 21 true", "a1b2 params_done 40 true",
		"a1b2 dispatch_started 41 true", "a1b2 node_returned 120 true",
		"c3d4 hub_received 0 true", "c3d4 processing_sent 2 true", "c3d4 dispatch_started 5 true",
		"c3d4 node_returned 30 false",
		"none hub_received 0 true", "none processing_sent 7 true", "none node_returned 50 true",
	} {
		var trace, phase, ms, ok string
		fmt.Sscan(l, &trace, &phase, &ms, &ok)
		fmt.Fprintf(tee, "2026/12/18 10:00:00 send_timing trace=%s phase=%s elapsed_ms=%s ok=%s\n", trace, phase, ms, ok)
	}
	r.Stop()

	rc.mu.Lock()
	defer rc.mu.Unlock()
	spans := map[string][]*tracepb.Span{}
	for _, body := range rc.bodies["/v1/traces"] {
		var req coltrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					spans[s.Name] = append(spans[s.Name], s)
				}
			}
		}
	}
	count := map[string]int{}
	for name, ss := range spans {
		count[name] = len(ss)
	}
	want := map[string]int{spanSend: 2, spanProcessing: 2, spanAdmission: 1, spanPrepare: 1, spanDeliver: 2}
	if fmt.Sprint(count) != fmt.Sprint(want) {
		t.Errorf("spans %v, want %v", count, want)
	}
	for _, s := range spans[spanDeliver] {
		ms := (s.EndTimeUnixNano - s.StartTimeUnixNano) / uint64(time.Millisecond)
		if ms != 79 && ms != 25 {
			t.Errorf("message.deliver lasted %d ms, want 79 or 25", ms)
		}
	}
	failed := 0
	for _, s := range spans[spanSend] {
		if s.Status.GetCode() == tracepb.Status_STATUS_CODE_ERROR {
			failed++
		}
		if len(s.Attributes) != 1 || s.Attributes[0].Key != keySendOutcome.name {
			t.Errorf("message.send attributes %v", s.Attributes)
		}
	}
	if failed != 1 {
		t.Errorf("%d failed sends, want 1", failed)
	}

	counts, sums := map[string]uint64{}, map[string]float64{}
	for _, body := range rc.bodies["/v1/metrics"] {
		var req colmetrics.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rm := range req.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					for _, p := range m.GetHistogram().GetDataPoints() {
						counts[m.Name] += p.Count
						sums[m.Name] += p.GetSum()
					}
				}
			}
		}
	}
	if counts[metricFeedback.name] != 3 || sums[metricFeedback.name] != 12 {
		t.Errorf("feedback: %d sends, %v ms; want 3, 12", counts[metricFeedback.name], sums[metricFeedback.name])
	}
	if counts[metricExecution.name] != 2 || sums[metricExecution.name] != 170 {
		t.Errorf("execution: %d sends, %v ms; want 2, 170", counts[metricExecution.name], sums[metricExecution.name])
	}
}

// A send that never finishes ends as unfinished after sendsLongest, at its last mark; past sendsMost sends in flight
// a new one is not traced; a phase of an unknown send is ignored.
func TestSendsAreBounded(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)).Tracer("t")
	var s sends
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	s.mark(tracer, "old", phaseReceived, t0, 0, true)
	s.mark(tracer, "old", "dispatch_started", t0.Add(time.Second), time.Second, true)
	s.mark(tracer, "stranger", phaseDelivered, t0.Add(time.Second), time.Second, true)
	s.mark(tracer, "new", phaseReceived, t0.Add(sendsLongest), 0, true)
	ended := exp.GetSpans()
	if len(ended) != 1 || ended[0].Name != spanSend || !ended[0].EndTime.Equal(t0.Add(time.Second)) ||
		!slices.ContainsFunc(ended[0].Attributes, func(kv attribute.KeyValue) bool { return kv.Value.AsString() == "unfinished" }) {
		t.Fatalf("swept %v", ended)
	}
	for i := range sendsMost + 5 {
		s.mark(tracer, fmt.Sprint("s", i), phaseReceived, t0.Add(sendsLongest), 0, true)
	}
	if n := len(s.flights); n != sendsMost {
		t.Errorf("%d sends followed, want %d", n, sendsMost)
	}
}
