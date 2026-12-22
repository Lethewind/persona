package main

import (
	"net/url"
	"strings"
	"sync/atomic"
)

// Config is the extension's settings as the hub sends them in initialize.
type Config struct {
	UpstreamBaseURL        string `json:"upstream_base_url"`
	AuthMode               string `json:"auth_mode"`
	AllowedDevices         string `json:"allowed_devices"`
	EnableOpenAIRoutes     bool   `json:"enable_openai_routes"`
	UpstreamTimeoutSeconds int    `json:"upstream_timeout_seconds"`
}

// Defaults applied before validation. The manifest declares the same defaults;
// applying them here keeps direct handler tests and older hubs well behaved.
const (
	defaultAuthMode    = "x-api-key"
	defaultTimeoutSecs = 300
	minTimeoutSecs     = 10
	maxTimeoutSecs     = 600
)

// normalized returns a copy with empty values filled by their defaults.
func (c Config) normalized() Config {
	if strings.TrimSpace(c.AuthMode) == "" {
		c.AuthMode = defaultAuthMode
	}
	if c.UpstreamTimeoutSeconds == 0 {
		c.UpstreamTimeoutSeconds = defaultTimeoutSecs
	}
	return c
}

// parseDevices splits the comma/newline-separated allowlist into a set.
// An empty result means every authenticated full-role caller is allowed.
func parseDevices(raw string) map[string]struct{} {
	devices := make(map[string]struct{})
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	}) {
		id := strings.TrimSpace(part)
		if id != "" {
			devices[id] = struct{}{}
		}
	}
	if len(devices) == 0 {
		return nil
	}
	return devices
}

// snapshot is the validated, immutable view of the configuration the proxy uses.
type snapshot struct {
	cfg     Config
	devices map[string]struct{}
	base    *url.URL
	apiKey  string

	// ready is false when the relay cannot serve: missing or malformed upstream
	// configuration. reason is a public, non-secret explanation for the UI and 503.
	ready  bool
	reason string
}

// buildSnapshot validates the configuration and seals the secret into the
// snapshot. The API key is never copied into logs, views or error messages.
func buildSnapshot(cfg Config, apiKey string) *snapshot {
	cfg = cfg.normalized()
	s := &snapshot{cfg: cfg, devices: parseDevices(cfg.AllowedDevices), apiKey: apiKey}

	if cfg.AuthMode != "x-api-key" && cfg.AuthMode != "bearer" {
		s.reason = "auth_mode must be x-api-key or bearer"
		return s
	}
	if cfg.UpstreamTimeoutSeconds < minTimeoutSecs || cfg.UpstreamTimeoutSeconds > maxTimeoutSecs {
		s.reason = "upstream_timeout_seconds must be between 10 and 600"
		return s
	}

	rawBase := strings.TrimSpace(cfg.UpstreamBaseURL)
	if rawBase == "" {
		s.reason = "upstream_base_url is not set"
		return s
	}
	u, err := url.Parse(rawBase)
	if err != nil {
		s.reason = "upstream_base_url is not a valid URL"
		return s
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		s.reason = "upstream_base_url must use http or https"
		return s
	}
	if u.Host == "" || u.Hostname() == "" {
		s.reason = "upstream_base_url must include a host"
		return s
	}
	if u.User != nil {
		s.reason = "upstream_base_url must not contain user credentials"
		return s
	}
	if strings.TrimSpace(apiKey) == "" {
		s.reason = "upstream_api_key is not set"
		return s
	}

	s.base = u
	s.ready = true
	return s
}

// counters are the in-memory totals shown on the status page. They reset with
// the process; the extension is stateless between restarts.
type counters struct {
	requestsTotal       atomic.Int64
	requestsDenied      atomic.Int64
	requestsUpstreamErr atomic.Int64
}

func (c *counters) snapshot() (total, denied, upstreamErr int64) {
	return c.requestsTotal.Load(), c.requestsDenied.Load(), c.requestsUpstreamErr.Load()
}
