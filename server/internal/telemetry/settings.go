package telemetry

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// The settings telemetry reads, by their OpenTelemetry names. Each comes from the environment first, then from the
// program's own configuration block with the same names (the hub's "telemetry" object in hub.json). Nothing is
// started unless an endpoint is set.
const (
	envDisabled       = "OTEL_SDK_DISABLED"
	envEndpoint       = "OTEL_EXPORTER_OTLP_ENDPOINT"
	envHeaders        = "OTEL_EXPORTER_OTLP_HEADERS"
	envProtocol       = "OTEL_EXPORTER_OTLP_PROTOCOL"
	envSampler        = "OTEL_TRACES_SAMPLER"
	envSamplerArg     = "OTEL_TRACES_SAMPLER_ARG"
	envResource       = "OTEL_RESOURCE_ATTRIBUTES"
	envMetricInterval = "OTEL_METRIC_EXPORT_INTERVAL"
)

// What is sent unless the settings say otherwise: a tenth of the traces (a single person's hub, so it is about disk,
// not load), the metrics once a minute.
const (
	defaultRatio    = 0.1
	defaultInterval = time.Minute
)

// signal is one kind of data sent: its name in the per-signal settings (OTEL_EXPORTER_OTLP_TRACES_ENDPOINT,
// OTEL_TRACES_EXPORTER) and the path appended to the shared endpoint.
type signal struct {
	upper, lower, path string
}

var (
	traces  = signal{"TRACES", "traces", "/v1/traces"}
	metrics = signal{"METRICS", "metrics", "/v1/metrics"}
	logs    = signal{"LOGS", "logs", "/v1/logs"}
)

// settings reads one setting: the environment first, then the block.
type settings func(name string) string

func newSettings(block map[string]string, getenv func(string) string) settings {
	return func(name string) string {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v
		}
		return strings.TrimSpace(block[name])
	}
}

// disabled says whether OTEL_SDK_DISABLED turns everything off.
func (s settings) disabled() bool { return strings.EqualFold(s(envDisabled), "true") }

// protocol says whether the protocol asked for is the one sent: http/protobuf, the default.
func (s settings) protocol() bool {
	p := s(envProtocol)
	return p == "" || p == "http/protobuf"
}

// endpoint is where sig goes: its own endpoint as written, or the shared one with sig's path appended. "" when
// neither is set, sig's exporter is "none", or the URL is not http(s) with a host.
func (s settings) endpoint(sig signal) string {
	if strings.EqualFold(s("OTEL_"+sig.upper+"_EXPORTER"), "none") {
		return ""
	}
	u := s("OTEL_EXPORTER_OTLP_" + sig.upper + "_ENDPOINT")
	if u == "" {
		base := s(envEndpoint)
		if base == "" {
			return ""
		}
		u = strings.TrimRight(base, "/") + sig.path
	}
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return ""
	}
	return u
}

// configured says whether any signal has somewhere to go.
func (s settings) configured() bool {
	return !s.disabled() && (s.endpoint(traces) != "" || s.endpoint(metrics) != "" || s.endpoint(logs) != "")
}

// headers are the headers sent with sig: the shared ones, then sig's own over them ("k=v,k2=v2", values URL-escaped).
func (s settings) headers(sig signal) map[string]string {
	out := map[string]string{}
	for _, name := range []string{envHeaders, "OTEL_EXPORTER_OTLP_" + sig.upper + "_HEADERS"} {
		for pair := range strings.SplitSeq(s(name), ",") {
			k, v, ok := strings.Cut(pair, "=")
			k = strings.TrimSpace(k)
			if !ok || k == "" {
				continue
			}
			if dec, err := url.PathUnescape(strings.TrimSpace(v)); err == nil {
				out[k] = dec
			}
		}
	}
	return out
}

// sampler is OTEL_TRACES_SAMPLER with its argument; parentbased_traceidratio at defaultRatio when unset or unknown.
func (s settings) sampler() sdktrace.Sampler {
	ratio := defaultRatio
	if f, err := strconv.ParseFloat(s(envSamplerArg), 64); err == nil && f >= 0 && f <= 1 {
		ratio = f
	}
	switch s(envSampler) {
	case "always_on":
		return sdktrace.AlwaysSample()
	case "always_off":
		return sdktrace.NeverSample()
	case "traceidratio":
		return sdktrace.TraceIDRatioBased(ratio)
	case "parentbased_always_on":
		return sdktrace.ParentBased(sdktrace.AlwaysSample())
	case "parentbased_always_off":
		return sdktrace.ParentBased(sdktrace.NeverSample())
	}
	return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))
}

// interval is how often metrics are sent: OTEL_METRIC_EXPORT_INTERVAL milliseconds, at least a second.
func (s settings) interval() time.Duration {
	if ms, err := strconv.Atoi(s(envMetricInterval)); err == nil && ms >= 1000 {
		return time.Duration(ms) * time.Millisecond
	}
	return defaultInterval
}

// resource is the resource attributes OTEL_RESOURCE_ATTRIBUTES sets ("k=v,k2=v2"), by key.
func (s settings) resource() map[string]string {
	out := map[string]string{}
	for pair := range strings.SplitSeq(s(envResource), ",") {
		if k, v, ok := strings.Cut(pair, "="); ok {
			if dec, err := url.PathUnescape(strings.TrimSpace(v)); err == nil {
				out[strings.TrimSpace(k)] = dec
			}
		}
	}
	return out
}
