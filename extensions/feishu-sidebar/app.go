package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
)

// Config is the extension's configuration (the manifest's form): the hub address the apps and Feishu reach, and the
// default same-site path the page opens with.
type Config struct {
	HubURL string `json:"hub_url,omitempty"`
	Path   string `json:"path,omitempty"`
}

// app is the running extension: the settings, and the hub address they resolve to.
type app struct {
	mu     sync.RWMutex
	cfg    Config
	hubURL string // the hub's public address ("" until the user sets it)
	locale string
}

func newApp() *app { return &app{} }

// init reads the settings. hub_url comes only from the configuration; there is no hub-provided fallback.
func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	var cfg Config
	if err := in.Config(&cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	a.mu.Lock()
	a.cfg = cfg
	a.hubURL = strings.TrimSpace(cfg.HubURL)
	a.locale = in.Hub.Locale
	a.mu.Unlock()
	return nil, nil
}

func (a *app) snapshot() (hubURL, defaultPath string) {
	a.mu.RLock()
	hubURL = a.hubURL
	p := strings.TrimSpace(a.cfg.Path)
	a.mu.RUnlock()
	if p == "" {
		p = "/"
	}
	return hubURL, p
}

// defaultPath is the path the page opens with: the setting, or the site root.
func (a *app) defaultPath() string {
	_, p := a.snapshot()
	return p
}

// status answers connector.status from memory: the address is set or not, and whether it can be one.
func (a *app) status() map[string]any {
	a.mu.RLock()
	locale := a.locale
	a.mu.RUnlock()
	tr := textsFor(locale)
	hubURL, _ := a.snapshot()
	if hubURL == "" {
		return map[string]any{"state": "not_configured", "error": tr.statusNoHubErr,
			"guide": []string{tr.statusNoHubGuide}}
	}
	if _, err := normalizeBase(hubURL); err != nil {
		return map[string]any{"state": "error", "error": tr.formatLinkError(err),
			"guide": []string{tr.statusBadHubGuide}}
	}
	return map[string]any{"state": "ok", "account": tr.statusAccount}
}

// connector answers the connector namespace: status and the assistant's tool.
func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var p struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
	}
	if p.Contribution != "" && p.Contribution != connectorID {
		return nil, ext.NoContribution(p.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return map[string]any{"tools": tools}, nil
	case "tools.call":
		text, err := a.callTool(ctx, p.Name, p.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	}
	return nil, ext.UnknownMethod("connector." + method)
}
