package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// renderStatus draws the Model Relay status page: configuration readiness,
// the sanitized upstream host, the active route families, device policy,
// in-memory counters and the client endpoint hint. The sealed key is never
// rendered.
func (a *app) renderStatus(_ context.Context, _ *ext.UIRequest) (*wire.View, error) {
	snap := a.current()
	total, denied, upstreamErr := a.counts.snapshot()

	v := &wire.View{
		Title:        "Model Relay",
		RefreshAfter: 30,
		Sections:     []wire.Section{},
	}

	// Readiness section.
	ready := snap != nil && snap.ready
	readinessTitle := "Not ready"
	readinessDetail := "Set the upstream base URL and the upstream API key to start relaying."
	if ready {
		readinessTitle = "Ready"
		readinessDetail = "Requests from full-role devices are being relayed."
	} else if snap != nil && snap.reason != "" {
		readinessDetail = snap.reason
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: readinessTitle,
		Items: []wire.Component{{
			Type: wire.ComponentText,
			Text: readinessDetail,
			Tone: map[bool]string{true: wire.TonePositive, false: wire.ToneCaution}[ready],
			Key:  "readiness",
		}},
	})

	// Configuration section: host only, never the key.
	cfg := Config{}
	deviceCount := 0
	authMode := defaultAuthMode
	openAI := false
	timeout := defaultTimeoutSecs
	host := ""
	if snap != nil {
		cfg = snap.cfg
		authMode = cfg.AuthMode
		openAI = cfg.EnableOpenAIRoutes
		timeout = cfg.UpstreamTimeoutSeconds
		deviceCount = len(snap.devices)
		if snap.base != nil {
			host = snap.base.Host
		}
	}
	if host == "" {
		if raw := strings.TrimSpace(cfg.UpstreamBaseURL); raw != "" {
			if u, err := url.Parse(raw); err == nil && u.Host != "" {
				host = u.Host
			} else {
				host = "invalid URL"
			}
		} else {
			host = "not configured"
		}
	}

	devicePolicy := "All full-role devices"
	if deviceCount > 0 {
		devicePolicy = fmt.Sprintf("%d allowed device(s)", deviceCount)
	}

	routes := "Anthropic Messages API"
	if openAI {
		routes = "Anthropic Messages API + OpenAI-compatible routes"
	}

	v.Sections = append(v.Sections, wire.Section{
		Title: "Configuration",
		Items: []wire.Component{
			textRow("upstream-host", "Upstream host", host),
			textRow("auth-mode", "Authentication", authMode),
			textRow("routes", "Route families", routes),
			textRow("devices", "Device policy", devicePolicy),
			textRow("timeout", "Header timeout", fmt.Sprintf("%d seconds", timeout)),
			textRow("api-key", "Upstream API key", map[bool]string{true: "configured", false: "not set"}[snap != nil && snap.apiKey != ""]),
		},
	})

	// Counters section.
	v.Sections = append(v.Sections, wire.Section{
		Title: "Traffic (since start)",
		Items: []wire.Component{
			textRow("count-total", "Requests seen", fmt.Sprintf("%d", total)),
			textRow("count-denied", "Denied by access control", fmt.Sprintf("%d", denied)),
			textRow("count-upstream", "Upstream errors", fmt.Sprintf("%d", upstreamErr)),
		},
	})

	// Client setup hint.
	hub := a.hubURL()
	baseHint := strings.TrimRight(hub, "/") + extensionPrefix
	if hub == "" {
		baseHint = "<hub-url>" + extensionPrefix
	}
	v.Sections = append(v.Sections, wire.Section{
		Title:  "Client setup",
		Footer: "Use a full-role Persona device token as the bearer token.",
		Items: []wire.Component{
			textRow("endpoint", "Relay base URL", baseHint),
			textRow("anthropic-env", "ANTHROPIC_BASE_URL", baseHint),
			textRow("anthropic-auth", "ANTHROPIC_AUTH_TOKEN", "Persona device token (full role)"),
			textRow("example", "Example path", baseHint+"/v1/messages"),
		},
	})

	return v, nil
}

// textRow builds a labelled text component with a unique key.
func textRow(key, label, value string) wire.Component {
	return wire.Component{
		Type:  wire.ComponentText,
		Key:   key,
		Label: label,
		Text:  value,
	}
}
