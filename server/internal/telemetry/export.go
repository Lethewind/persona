package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// The egress in front of each exporter: whatever a program records, by this package's instruments or by any other
// OpenTelemetry API call in the process, reaches the OTLP exporter only through these. Each keeps a listed name, the
// listed attributes whose values fit, the program's resource and one scope; it drops events, links' attributes,
// status descriptions, exemplars and anything unlisted, and scrubs a log record's text.

// spanExporter is the egress of spans.
type spanExporter struct {
	next sdktrace.SpanExporter
	run  *Run
}

func (x spanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	e := x.run.egressNow()
	out := make([]sdktrace.ReadOnlySpan, 0, len(spans))
	for _, s := range spans {
		out = append(out, egressSpan{ReadOnlySpan: s, name: e.SpanName(s.Name()), attrs: e.attributes(s.Attributes()),
			res: x.run.res})
	}
	return x.next.ExportSpans(ctx, out)
}

func (x spanExporter) Shutdown(ctx context.Context) error { return x.next.Shutdown(ctx) }

// egressSpan is a span as it leaves: what the egress let through, nothing it did not.
type egressSpan struct {
	sdktrace.ReadOnlySpan
	name  string
	attrs []attribute.KeyValue
	res   *resource.Resource
}

func (s egressSpan) Name() string                     { return s.name }
func (s egressSpan) Attributes() []attribute.KeyValue { return s.attrs }
func (s egressSpan) Resource() *resource.Resource     { return s.res }

// Events: none leave. An exception event carries the error's text, and the error goes through error reports.
func (s egressSpan) Events() []sdktrace.Event { return nil }

// Links leave as the spans they point at, without attributes.
func (s egressSpan) Links() []sdktrace.Link {
	var out []sdktrace.Link
	for _, l := range s.ReadOnlySpan.Links() {
		out = append(out, sdktrace.Link{SpanContext: l.SpanContext})
	}
	return out
}

// Status leaves as its code: a description is free text.
func (s egressSpan) Status() sdktrace.Status {
	return sdktrace.Status{Code: s.ReadOnlySpan.Status().Code}
}

func (s egressSpan) InstrumentationScope() instrumentation.Scope {
	return instrumentation.Scope{Name: scopeName}
}

//nolint:staticcheck // the deprecated form must say the same
func (s egressSpan) InstrumentationLibrary() instrumentation.Library {
	return instrumentation.Library{Name: scopeName}
}

func (s egressSpan) DroppedEvents() int { return 0 }

func (s egressSpan) SpanContext() trace.SpanContext {
	return s.ReadOnlySpan.SpanContext().WithTraceState(trace.TraceState{})
}

// metricExporter is the egress of metrics.
type metricExporter struct {
	sdkmetric.Exporter
	run *Run
}

func (x metricExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	e := x.run.egressNow()
	var kept []metricdata.Metrics
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			def, ok := metricDefs[m.Name]
			if !ok {
				continue
			}
			if data := e.points(m.Data, def); data != nil {
				kept = append(kept, metricdata.Metrics{Name: def.name, Description: def.desc, Unit: def.unit, Data: data})
			}
		}
	}
	out := metricdata.ResourceMetrics{Resource: x.run.res}
	if len(kept) > 0 {
		out.ScopeMetrics = []metricdata.ScopeMetrics{{Scope: instrumentation.Scope{Name: scopeName}, Metrics: kept}}
	}
	return x.Exporter.Export(ctx, &out)
}

// points is data with each point's attributes cut to the metric's keys and their fitting values, and no exemplars;
// nil for a kind of aggregation this package never makes.
func (e *Egress) points(data metricdata.Aggregation, def metricDef) metricdata.Aggregation {
	switch d := data.(type) {
	case metricdata.Sum[int64]:
		return metricdata.Sum[int64]{DataPoints: plainPoints(e, d.DataPoints, def), Temporality: d.Temporality,
			IsMonotonic: d.IsMonotonic}
	case metricdata.Sum[float64]:
		return metricdata.Sum[float64]{DataPoints: plainPoints(e, d.DataPoints, def), Temporality: d.Temporality,
			IsMonotonic: d.IsMonotonic}
	case metricdata.Gauge[int64]:
		return metricdata.Gauge[int64]{DataPoints: plainPoints(e, d.DataPoints, def)}
	case metricdata.Gauge[float64]:
		return metricdata.Gauge[float64]{DataPoints: plainPoints(e, d.DataPoints, def)}
	case metricdata.Histogram[int64]:
		return metricdata.Histogram[int64]{DataPoints: histogramPoints(e, d.DataPoints, def), Temporality: d.Temporality}
	case metricdata.Histogram[float64]:
		return metricdata.Histogram[float64]{DataPoints: histogramPoints(e, d.DataPoints, def), Temporality: d.Temporality}
	}
	return nil
}

func plainPoints[N int64 | float64](e *Egress, in []metricdata.DataPoint[N], def metricDef) []metricdata.DataPoint[N] {
	out := make([]metricdata.DataPoint[N], 0, len(in))
	for _, p := range in {
		p.Attributes, p.Exemplars = e.pointAttributes(p.Attributes, def), nil
		out = append(out, p)
	}
	return out
}

func histogramPoints[N int64 | float64](e *Egress, in []metricdata.HistogramDataPoint[N],
	def metricDef) []metricdata.HistogramDataPoint[N] {
	out := make([]metricdata.HistogramDataPoint[N], 0, len(in))
	for _, p := range in {
		p.Attributes, p.Exemplars = e.pointAttributes(p.Attributes, def), nil
		out = append(out, p)
	}
	return out
}

// pointAttributes are set's attributes the metric lists and the egress lets through.
func (e *Egress) pointAttributes(set attribute.Set, def metricDef) attribute.Set {
	var kept []attribute.KeyValue
	for _, kv := range e.attributes(set.ToSlice()) {
		if def.carries(string(kv.Key)) {
			kept = append(kept, kv)
		}
	}
	return attribute.NewSet(kept...)
}

// attributes are kvs the egress lets through: listed keys, values of their kind.
func (e *Egress) attributes(kvs []attribute.KeyValue) []attribute.KeyValue {
	var out []attribute.KeyValue
	for _, kv := range kvs {
		key := string(kv.Key)
		var ok bool
		switch kv.Value.Type() {
		case attribute.STRING:
			ok = e.String(key, kv.Value.AsString())
		case attribute.INT64:
			ok = e.Int(key)
		case attribute.FLOAT64:
			ok = e.Float(key)
		case attribute.BOOL:
			ok = e.Bool(key)
		}
		if ok {
			out = append(out, kv)
		}
	}
	return out
}

// logExporter is the egress of log records.
type logExporter struct {
	next sdklog.Exporter
	run  *Run
}

func (x logExporter) Export(ctx context.Context, records []sdklog.Record) error {
	e := x.run.egressNow()
	out := make([]sdklog.Record, 0, len(records))
	for _, rec := range records {
		// A record from another logger, or with a resource the environment widened, is not sent at all.
		if rec.InstrumentationScope().Name != scopeName || !rec.Resource().Equal(x.run.res) {
			continue
		}
		c := rec.Clone()
		body := attribute.Value{}
		if rec.Body().Type() == attribute.STRING {
			body = attribute.StringValue(e.Text(rec.Body().AsString()))
		}
		c.SetBody(body)
		c.SetEventName("")
		c.SetSeverityText(severityText(rec.Severity()))
		var attrs []attribute.KeyValue
		rec.WalkAttributes(func(kv attribute.KeyValue) bool {
			attrs = append(attrs, kv)
			return true
		})
		c.SetAttributes(e.attributes(attrs)...) // an error's exception.* attributes are not listed: they stay
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil
	}
	return x.next.Export(ctx, out)
}

func (x logExporter) Shutdown(ctx context.Context) error   { return x.next.Shutdown(ctx) }
func (x logExporter) ForceFlush(ctx context.Context) error { return x.next.ForceFlush(ctx) }

// severityText is the standard short name of a severity: the only text a record's severity leaves with.
func severityText(s otellog.Severity) string {
	switch {
	case s >= otellog.SeverityFatal:
		return "FATAL"
	case s >= otellog.SeverityError:
		return "ERROR"
	case s >= otellog.SeverityWarn:
		return "WARN"
	case s >= otellog.SeverityInfo:
		return "INFO"
	case s >= otellog.SeverityDebug:
		return "DEBUG"
	case s > otellog.SeverityUndefined:
		return "TRACE"
	}
	return ""
}
