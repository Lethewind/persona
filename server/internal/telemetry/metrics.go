package telemetry

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// instruments are the running telemetry's instruments; every one is listed in metricDefs.
type instruments struct {
	requests, bodySize, time, busFrames, busSize metric.Int64Counter
	firstToken, feedback, execution              metric.Int64Histogram
	extensionCalls                               metric.Int64Counter
	extensionTime                                metric.Int64Histogram
	webTiming, webShift                          metric.Int64Histogram
	relayPulls                                   metric.Int64Counter

	extensionMu      sync.Mutex
	extensionMethods map[string]map[string]bool // by extension id, the methods sent apart in this run
	busNative        atomic.Bool                // set once BusFrame records natively; suppresses totals() regex double-count
}

// An extension's methods (an HTTP relay's routes, which its callers choose) are sent apart up to extensionMostMethods
// per extension in a run, the rest as extensionOther, as the admin page counts them (extmgr's metricsMostMethod):
// every value is a series the Collector keeps, and a caller trying paths must not grow them without bound.
const (
	extensionMostMethods = 64
	extensionOther       = "other"
)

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
		feedback:       histogram(metricFeedback, 5, 10, 25, 50, 100, 250, 500, 1000, 2000, 5000),
		execution:      histogram(metricExecution, seconds...),
		extensionCalls: counter(metricExtensionCalls),
		extensionTime:  histogram(metricExtensionTime, 1, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 30000),
		webTiming:      histogram(metricWebTiming, 50, 100, 200, 500, 1000, 2000, 2500, 4000, 8000, 15000, 30000),
		webShift:       histogram(metricWebShift, 10, 50, 100, 250, 500, 1000),
		relayPulls:     counter(metricRelayPulls)}
}

// extensionMethod is method as extension id's calls send it: itself while it is one of the id's first
// extensionMostMethods in this run, extensionOther after.
func (in *instruments) extensionMethod(id, method string) string {
	in.extensionMu.Lock()
	defer in.extensionMu.Unlock()
	if in.extensionMethods == nil {
		in.extensionMethods = map[string]map[string]bool{}
	}
	seen := in.extensionMethods[id]
	if seen == nil {
		seen = map[string]bool{}
		in.extensionMethods[id] = seen
	}
	if !seen[method] {
		if len(seen) >= extensionMostMethods {
			return extensionOther
		}
		seen[method] = true
	}
	return method
}

// FirstToken records the milliseconds from a message sent to an Agent to its first streamed token, while metrics are
// on.
func FirstToken(ms int64) {
	if in := meterOf(); in != nil && ms >= 0 {
		in.firstToken.Record(context.Background(), ms)
	}
}

// ExtensionCall records one call to the extension id, by method (an HTTP relay's route; past extensionMostMethods of
// them, extensionOther), while metrics are on; took < 0 is a call with no latency (a WebSocket).
func ExtensionCall(id, method string, took time.Duration, failed bool) {
	in := meterOf()
	if in == nil {
		return
	}
	outcome := "ok"
	if failed {
		outcome = "error"
	}
	attrs := metric.WithAttributes(attribute.String(keyExtension.name, id),
		attribute.String(keyExtensionMethod.name, in.extensionMethod(id, method)), attribute.String(keyExtensionOutcome.name, outcome))
	in.extensionCalls.Add(context.Background(), 1, attrs)
	if took >= 0 {
		in.extensionTime.Record(context.Background(), took.Milliseconds(), attrs)
	}
}

// RelayPull records one pull of a node's spans by its manager, while metrics are on: outcome is what it got, one of
// persona.relay.outcome's values ("ok", "empty", "refused", "error"); another is not recorded.
func RelayPull(outcome string) {
	if in := meterOf(); in != nil && slices.Contains(keyRelayOutcome.values, outcome) {
		in.relayPulls.Add(context.Background(), 1, metric.WithAttributes(attribute.String(keyRelayOutcome.name, outcome)))
	}
}

// BusFrame records one hub↔manager bus frame directly into OTel counters without PERSONA_BUS_STATS=1
// log-line regex parsing. Once called, totals() still consumes "bus traffic minute=" lines (preventing
// OTel log leakage) while skipping counter additions so PERSONA_BUS_STATS=1 never double-counts.
func BusFrame(inbound bool, kind, name string, frameBytes int) {
	in := meterOf()
	if in == nil {
		return
	}
	in.busNative.Store(true)
	dir := "out"
	if inbound {
		dir = "in"
	}
	switch kind {
	case "event", "method", "reply":
	default:
		kind = "method"
	}
	if name == "" {
		name = "unknown"
	}
	attrs := metric.WithAttributes(
		attribute.String(keyBusDirection.name, dir),
		attribute.String(keyBusKind.name, kind),
		attribute.String(keyBusName.name, name),
	)
	ctx := context.Background()
	in.busFrames.Add(ctx, 1, attrs)
	if frameBytes > 0 {
		in.busSize.Add(ctx, int64(frameBytes), attrs)
	}
}

// MetricsOn says whether metrics are being sent: what a program tells its apps (their feature) before they send their
// own measures.
func MetricsOn() bool { return meterOf() != nil }

// webMeasures are the measures WebMeasure takes, and the largest value of each kind it keeps: a timing in
// milliseconds (ten minutes), or "cls", the cumulative layout shift in thousandths.
var webMeasures = map[string]int64{"ttfb": 600000, "dom_ready": 600000, "load": 600000, "lcp": 600000, "inp": 600000,
	"long_frame": 600000, "cls": 100000}

// WebMeasure records one of the web app's measures, while metrics are on; one webMeasures does not name, or a value out
// of its range, is not recorded.
func WebMeasure(name string, value int64) bool {
	most, ok := webMeasures[name]
	in := meterOf()
	if !ok || in == nil || value < 0 || value > most {
		return false
	}
	if name == "cls" {
		in.webShift.Record(context.Background(), value)
	} else {
		in.webTiming.Record(context.Background(), value, metric.WithAttributes(attribute.String(keyWebMeasure.name, name)))
	}
	return true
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
// generations are left behind; the egress checks the rest on the way out. It says whether message is such a line.
func (in *instruments) totals(message string) bool {
	message = strings.TrimPrefix(message, "INFO ") // the level the hub states its totals at (traffic.go, bus_stats.go)
	bus := strings.HasPrefix(message, "bus traffic minute=")
	if !bus && !strings.HasPrefix(message, "traffic minute=") {
		return false
	}
	f := fields(message)
	count, err := strconv.ParseInt(f["count"], 10, 64)
	if err != nil {
		return true
	}
	ctx := context.Background()
	if bus {
		if in.busNative.Load() {
			return true
		}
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
		return true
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
	return true
}
