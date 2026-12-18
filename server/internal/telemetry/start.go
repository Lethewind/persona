package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/nwverse/persona/server/internal/errreport"
)

const (
	// scopeName is the one instrumentation scope everything sent carries.
	scopeName = "persona"
	// exportTimeout bounds one export; stopTimeout bounds the last flush when a program stops.
	exportTimeout = 10 * time.Second
	stopTimeout   = 5 * time.Second
	// egressEvery is how often the names free text hides are read again (computers come and go).
	egressEvery = 30 * time.Second
	// errorEvery is how often an export failure is logged at most: an unreachable Collector is said once in a while,
	// not on every attempt.
	errorEvery = 10 * time.Minute
)

// Run is telemetry running in one program. A nil *Run is telemetry off; Stop does nothing then.
type Run struct {
	program string
	res     *resource.Resource
	names   func() []string
	logf    func(string, ...any)

	egress atomic.Pointer[Egress]
	built  atomic.Int64 // unix seconds the egress was built

	tracer trace.Tracer   // nil: traces off
	logger otellog.Logger // nil: logs off
	inst   *instruments   // nil: metrics off
	stops  []func(context.Context) error
	sends  sends // the hub's sends in flight, as spans (sends.go)

	errMu   sync.Mutex
	errLast time.Time
}

// current is the program's running telemetry, nil while off.
var current atomic.Pointer[Run]

// Start starts sending for program ("persona-hub", "persona-manager" or "persona-node") at version when the
// environment or block names an OTLP endpoint (settings.go); otherwise it does nothing and returns nil, and the
// program pays for nothing. names gives the program's own names of machines, hosts and users for the egress to hide,
// besides this machine's host and user names; it may be nil, and it is called again every egressEvery, never from a
// logging call. logf says once what was started, never an endpoint or a header.
func Start(program, version string, block map[string]string, names func() []string, logf func(string, ...any)) *Run {
	s := newSettings(block, os.Getenv)
	if !s.configured() {
		return nil
	}
	if !s.protocol() {
		logf("telemetry: off: only the http/protobuf OTLP protocol is sent; %s asks for another", envProtocol)
		return nil
	}
	r := &Run{program: program, names: names, logf: logf}
	r.res = r.resource(version, s)
	ctx := context.Background()
	var on []string
	if u := s.endpoint(traces); u != "" {
		exp, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(u), otlptracehttp.WithHeaders(s.headers(traces)),
			otlptracehttp.WithTimeout(exportTimeout))
		if r.started(traces, err) {
			tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(spanExporter{next: exp, run: r}),
				sdktrace.WithSampler(s.sampler()), sdktrace.WithResource(r.res))
			otel.SetTracerProvider(tp)
			r.tracer, r.stops, on = tp.Tracer(scopeName), append(r.stops, tp.Shutdown), append(on, traces.lower)
		}
	}
	if u := s.endpoint(metrics); u != "" {
		exp, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(u), otlpmetrichttp.WithHeaders(s.headers(metrics)),
			otlpmetrichttp.WithTimeout(exportTimeout))
		if r.started(metrics, err) {
			mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(r.res), sdkmetric.WithReader(
				sdkmetric.NewPeriodicReader(metricExporter{Exporter: exp, run: r}, sdkmetric.WithInterval(s.interval()))))
			otel.SetMeterProvider(mp)
			r.inst, r.stops, on = newInstruments(mp.Meter(scopeName)), append(r.stops, mp.Shutdown), append(on, metrics.lower)
		}
	}
	if u := s.endpoint(logs); u != "" && r.logsResource() {
		exp, err := otlploghttp.New(ctx, otlploghttp.WithEndpointURL(u), otlploghttp.WithHeaders(s.headers(logs)),
			otlploghttp.WithTimeout(exportTimeout))
		if r.started(logs, err) {
			lp := sdklog.NewLoggerProvider(sdklog.WithResource(r.res),
				sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter{next: exp, run: r})))
			global.SetLoggerProvider(lp)
			r.logger, r.stops, on = lp.Logger(scopeName), append(r.stops, lp.Shutdown), append(on, logs.lower)
		}
	}
	if len(on) == 0 {
		return nil
	}
	otel.SetErrorHandler(otel.ErrorHandlerFunc(r.exportFailed))
	current.Store(r)
	if r.logger != nil || r.inst != nil || r.tracer != nil {
		errreport.ObserveLines(r.line) // the program's log lines, its traffic totals and its sends among them
	}
	logf("telemetry: sending %s to the OTLP Collector", strings.Join(on, ", "))
	return r
}

// started says whether sig's exporter could be made, and logs why not.
func (r *Run) started(sig signal, err error) bool {
	if err != nil {
		r.logf("telemetry: %s off: %v", sig.lower, NewEgress(baseNames()...).Text(err.Error()))
	}
	return err == nil
}

// Stop sends what is still queued, for at most stopTimeout, and stops sending.
func (r *Run) Stop() {
	if r == nil {
		return
	}
	errreport.ObserveLines(nil)
	current.CompareAndSwap(r, nil)
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	for _, stop := range r.stops {
		_ = stop(ctx) // nothing left to tell: the program is stopping
	}
}

// resource is what the program says of itself on everything it sends, and nothing else: no detector runs.
func (r *Run) resource(version string, s settings) *resource.Resource {
	e := NewEgress(baseNames()...)
	id := make([]byte, 8)
	_, _ = rand.Read(id) // crypto/rand.Read never fails
	var attrs []attribute.KeyValue
	for _, kv := range [][2]string{{keyServiceName.name, r.program}, {keyServiceVersion.name, version},
		{keyEnvironment.name, s.resource()[keyEnvironment.name]}, {keyInstance.name, hex.EncodeToString(id)}} {
		if e.String(kv[0], kv[1]) {
			attrs = append(attrs, attribute.String(kv[0], kv[1]))
		}
	}
	return resource.NewSchemaless(attrs...)
}

// logsResource says whether the log records would carry only the resource: the SDK merges OTEL_RESOURCE_ATTRIBUTES
// and OTEL_SERVICE_NAME into a log record's resource, and an exporter cannot take a key out of it again. Spans and
// metrics have theirs replaced on the way out (export.go).
func (r *Run) logsResource() bool {
	merged, err := resource.Merge(resource.Environment(), r.res)
	if err == nil && merged.Equal(r.res) {
		return true
	}
	var extra []string
	if err == nil {
		for _, kv := range merged.Attributes() {
			if v, ok := r.res.Set().Value(kv.Key); !ok || v.Emit() != kv.Value.Emit() {
				extra = append(extra, string(kv.Key))
			}
		}
	}
	slices.Sort(extra)
	r.logf("telemetry: logs off: the environment adds resource attributes telemetry does not send (%s)",
		NewEgress(baseNames()...).Text(strings.Join(extra, " ")))
	return false
}

// egressNow is the egress with the names as they are now, built again every egressEvery.
func (r *Run) egressNow() *Egress {
	now := time.Now().Unix()
	if e := r.egress.Load(); e != nil && now-r.built.Load() < int64(egressEvery/time.Second) {
		return e
	}
	names := baseNames()
	if r.names != nil {
		names = append(names, r.names()...)
	}
	e := NewEgress(names...)
	r.egress.Store(e)
	r.built.Store(now)
	return e
}

// exportFailed logs an export failure at most every errorEvery, scrubbed.
func (r *Run) exportFailed(err error) {
	r.errMu.Lock()
	quiet := time.Since(r.errLast) < errorEvery
	if !quiet {
		r.errLast = time.Now()
	}
	r.errMu.Unlock()
	if !quiet && !errors.Is(err, context.Canceled) {
		r.logf("telemetry: sending failed (said again at most every %s): %s", errorEvery, r.egressNow().Text(err.Error()))
	}
}

// baseNames are this machine's names: its host name and its user's, which free text never carries out.
func baseNames() []string {
	var names []string
	if host, err := os.Hostname(); err == nil {
		names = append(names, host)
	}
	if home, err := os.UserHomeDir(); err == nil {
		names = append(names, filepath.Base(home))
	}
	if u, err := user.Current(); err == nil {
		names = append(names, u.Username, u.Name)
	}
	return names
}

// meterOf is the running telemetry's instruments, nil while metrics are off.
func meterOf() *instruments {
	if r := current.Load(); r != nil {
		return r.inst
	}
	return nil
}
