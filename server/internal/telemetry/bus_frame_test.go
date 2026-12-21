package telemetry

import (
	"fmt"
	"io"
	"testing"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"

	"github.com/nwverse/persona/server/internal/errreport"
)

// Native BusFrame counters emit persona.hub.bus.frames / persona.hub.bus.size directly, and when
// PERSONA_BUS_STATS=1 also logs "bus traffic minute=" lines, those lines neither double-count metrics
// nor leak out as OTel log records.
func TestBusFrameNativeNoDoubleCountAndNoLogLeak(t *testing.T) {
	quietEnv(t)
	rc, url := newReceiver(t)
	r := Start("persona-hub", "v1", map[string]string{envEndpoint: url, envSampler: "always_on"}, nil, t.Logf)
	if r == nil {
		t.Fatal("telemetry did not start")
	}

	BusFrame(true, "method", "http.request", 400)
	BusFrame(false, "reply", "http.request", 600)
	BusFrame(true, "event", "ws.broadcast", 120)

	// Simulate PERSONA_BUS_STATS=1 also flushing a per-minute summary line through errreport.Tee.
	tee := &errreport.Tee{W: io.Discard}
	_, _ = fmt.Fprintf(tee, "2026/12/19 22:00:00 INFO bus traffic minute=2026-12-19T22:00:00Z manager=\"m1\" generation=1 direction=in method=\"http.request\" count=50 frame_bytes=99999 max_frame_bytes=9999\n")
	r.Stop()

	rc.mu.Lock()
	defer rc.mu.Unlock()
	sums := map[string]int64{}
	for _, body := range rc.bodies["/v1/metrics"] {
		var req colmetrics.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rm := range req.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					for _, p := range m.GetSum().GetDataPoints() {
						sums[m.Name] += p.GetAsInt()
					}
				}
			}
		}
	}
	if sums["persona.hub.bus.frames"] != 3 || sums["persona.hub.bus.size"] != 1120 {
		t.Fatalf("native bus metrics = frames:%d size:%d, want 3 and 1120 (no regex double-count)",
			sums["persona.hub.bus.frames"], sums["persona.hub.bus.size"])
	}
	var logCount int
	for _, body := range rc.bodies["/v1/logs"] {
		var req collogs.ExportLogsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rl := range req.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				logCount += len(sl.LogRecords)
			}
		}
	}
	if logCount != 0 {
		t.Fatalf("bus traffic minute line leaked %d OTel log record(s)", logCount)
	}
}
