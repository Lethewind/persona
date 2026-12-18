package telemetry

import (
	"context"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// instruments are the running telemetry's instruments; every one is listed in metricDefs.
type instruments struct {
	requests, bodySize, time, busFrames, busSize metric.Int64Counter
	firstToken, feedback, execution              metric.Int64Histogram
}

func newInstruments(m metric.Meter) *instruments {
	counter := func(d metricDef) metric.Int64Counter {
		c, _ := m.Int64Counter(d.name, metric.WithUnit(d.unit), metric.WithDescription(d.desc)) // a listed name is valid
		return c
	}
	histogram := func(d metricDef, bounds ...float64) metric.Int64Histogram {
		h, _ := m.Int64Histogram(d.name, metric.WithUnit(d.unit), metric.WithDescription(d.desc),
			metric.WithExplicitBucketBoundaries(bounds...))
		return h
	}
	seconds := []float64{250, 500, 1000, 2000, 3000, 5000, 8000, 13000, 21000, 34000, 60000}
	return &instruments{requests: counter(metricRequests), bodySize: counter(metricBodySize), time: counter(metricTime),
		busFrames: counter(metricBusFrames), busSize: counter(metricBusSize), firstToken: histogram(metricFirstToken, seconds...),
		// feedback is meant to stay well under a second (docs/design/PRINCIPLES.md 7): its buckets are finer there
		feedback:  histogram(metricFeedback, 5, 10, 25, 50, 100, 250, 500, 1000, 2000, 5000),
		execution: histogram(metricExecution, seconds...)}
}

// FirstToken records the milliseconds from a message sent to an Agent to its first streamed token, while metrics are
// on.
func FirstToken(ms int64) {
	if in := meterOf(); in != nil && ms >= 0 {
		in.firstToken.Record(context.Background(), ms)
	}
}

// field is one key=value of a totals line; the value may be quoted (%q).
var field = lazyre.New(`(\w+)=("(?:\\.|[^"\\])*"|\S*)`)

// fields reads a totals line's key=value pairs.
func fields(line string) map[string]string {
	out := map[string]string{}
	for _, m := range field.FindAllStringSubmatch(line, -1) {
		v := m[2]
		if strings.HasPrefix(v, `"`) {
			if u, err := strconv.Unquote(v); err == nil {
				v = u
			}
		}
		out[m[1]] = v
	}
	return out
}

// totals reads the hub's per-minute totals out of one of its log messages into the counters: a "traffic minute=…"
// line (traffic.go in the hub) or a "bus traffic minute=…" line (bus_stats.go). Their identities, manager ids and
// generations are left behind; the egress checks the rest on the way out.
func (in *instruments) totals(message string) {
	bus := strings.HasPrefix(message, "bus traffic minute=")
	if !bus && !strings.HasPrefix(message, "traffic minute=") {
		return
	}
	f := fields(message)
	count, err := strconv.ParseInt(f["count"], 10, 64)
	if err != nil {
		return
	}
	ctx := context.Background()
	if bus {
		kind, name := "method", f["method"]
		if ev, ok := f["event"]; ok {
			kind, name = "event", ev
		} else if base, ok := strings.CutSuffix(name, ":resp"); ok {
			kind, name = "reply", base
		}
		attrs := metric.WithAttributes(attribute.String(keyBusDirection.name, f["direction"]),
			attribute.String(keyBusKind.name, kind), attribute.String(keyBusName.name, name))
		in.busFrames.Add(ctx, count, attrs)
		if n, err := strconv.ParseInt(f["frame_bytes"], 10, 64); err == nil {
			in.busSize.Add(ctx, n, attrs)
		}
		return
	}
	kvs := []attribute.KeyValue{attribute.String(keyRoute.name, f["route"]),
		attribute.String(keyPlatform.name, f["platform"]), attribute.String(keyEvent.name, f["event"]),
		attribute.String(keyAction.name, f["action"])}
	if status, err := strconv.ParseInt(f["status"], 10, 64); err == nil && status > 0 {
		kvs = append(kvs, attribute.Int64(keyStatus.name, status))
	}
	attrs := metric.WithAttributes(kvs...)
	in.requests.Add(ctx, count, attrs)
	if n, err := strconv.ParseInt(f["body_bytes"], 10, 64); err == nil {
		in.bodySize.Add(ctx, n, attrs)
	}
	if n, err := strconv.ParseInt(f["elapsed_ms"], 10, 64); err == nil {
		in.time.Add(ctx, n, attrs)
	}
}
