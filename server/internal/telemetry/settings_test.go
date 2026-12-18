package telemetry

import (
	"maps"
	"strings"
	"testing"
	"time"
)

// collector is an obviously fake Collector address: nothing in these tests reaches a real one.
const collector = "http://collector.invalid:4318"

func settingsOf(block, env map[string]string) settings {
	return newSettings(block, func(name string) string { return env[name] })
}

// Nothing is configured without an endpoint, or with the SDK disabled, or with every signal's exporter "none".
func TestNothingStartsWithoutAnEndpoint(t *testing.T) {
	for name, c := range map[string]struct{ block, env map[string]string }{
		"empty":            {},
		"headers only":     {block: map[string]string{envHeaders: "authorization=Bearer x"}},
		"disabled":         {block: map[string]string{envEndpoint: collector}, env: map[string]string{envDisabled: "true"}},
		"not a URL":        {block: map[string]string{envEndpoint: "collector.invalid:4318"}},
		"not http":         {block: map[string]string{envEndpoint: "ftp://collector.invalid"}},
		"exporters none":   {block: map[string]string{envEndpoint: collector, "OTEL_TRACES_EXPORTER": "none", "OTEL_METRICS_EXPORTER": "none", "OTEL_LOGS_EXPORTER": "none"}},
		"blank in the env": {env: map[string]string{envEndpoint: "  "}},
	} {
		if settingsOf(c.block, c.env).configured() {
			t.Errorf("%s: configured", name)
		}
	}
	if !settingsOf(map[string]string{envEndpoint: collector}, nil).configured() {
		t.Error("an endpoint in the block is not configured")
	}
}

// The shared endpoint gets each signal's path; a signal's own endpoint is used as written; the environment comes
// before the block.
func TestEndpoints(t *testing.T) {
	s := settingsOf(map[string]string{envEndpoint: collector + "/otlp/", "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "https://logs.invalid/ingest",
		"OTEL_METRICS_EXPORTER": "none"}, nil)
	for sig, want := range map[signal]string{traces: collector + "/otlp/v1/traces", metrics: "", logs: "https://logs.invalid/ingest"} {
		if got := s.endpoint(sig); got != want {
			t.Errorf("%s: %q, want %q", sig.lower, got, want)
		}
	}
	env := settingsOf(map[string]string{envEndpoint: collector}, map[string]string{envEndpoint: "http://env.invalid:7180"})
	if got := env.endpoint(traces); got != "http://env.invalid:7180/v1/traces" {
		t.Errorf("the environment does not come first: %q", got)
	}
}

// Headers are the shared ones with a signal's own over them, values URL-decoded; malformed pairs are skipped.
func TestHeaders(t *testing.T) {
	s := settingsOf(map[string]string{envHeaders: "authorization=Bearer%20abc, x-scope = one ,broken,=nokey",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS": "x-scope=traces"}, nil)
	want := map[string]string{"authorization": "Bearer abc", "x-scope": "traces"}
	if got := s.headers(traces); !maps.Equal(got, want) {
		t.Errorf("traces headers %v, want %v", got, want)
	}
	if got := s.headers(logs)["x-scope"]; got != "one" {
		t.Errorf("logs x-scope %q, want one", got)
	}
}

// A tenth of the traces by default; the standard samplers by name; only http/protobuf is sent.
func TestSamplerIntervalAndProtocol(t *testing.T) {
	if got := settingsOf(nil, nil).sampler().Description(); !strings.Contains(got, "TraceIDRatioBased{0.1}") ||
		!strings.HasPrefix(got, "ParentBased") {
		t.Errorf("default sampler %s", got)
	}
	if got := settingsOf(map[string]string{envSampler: "always_on"}, nil).sampler().Description(); got != "AlwaysOnSampler" {
		t.Errorf("always_on: %s", got)
	}
	if got := settingsOf(map[string]string{envSampler: "traceidratio", envSamplerArg: "0.5"}, nil).sampler().Description(); got != "TraceIDRatioBased{0.5}" {
		t.Errorf("traceidratio 0.5: %s", got)
	}
	if got := settingsOf(map[string]string{envSamplerArg: "7"}, nil).sampler().Description(); !strings.Contains(got, "{0.1}") {
		t.Errorf("an argument outside 0..1 is not ignored: %s", got)
	}
	if got := settingsOf(nil, nil).interval(); got != time.Minute {
		t.Errorf("default interval %s", got)
	}
	if got := settingsOf(map[string]string{envMetricInterval: "15000"}, nil).interval(); got != 15*time.Second {
		t.Errorf("interval 15000 ms: %s", got)
	}
	for p, ok := range map[string]bool{"": true, "http/protobuf": true, "grpc": false, "http/json": false} {
		if got := settingsOf(map[string]string{envProtocol: p}, nil).protocol(); got != ok {
			t.Errorf("protocol %q: %v", p, got)
		}
	}
}
