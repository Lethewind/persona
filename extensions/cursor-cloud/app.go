package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	connectorID = "cursorcloud"
	pageUI      = "cursor-cloud"
	cardUI      = "cursor-cloud-card"
)

type config struct {
	DefaultModel        string `json:"default_model"`
	DefaultRef          string `json:"default_ref"`
	DefaultAutoCreatePR *bool  `json:"default_auto_create_pr"`
	Proxy               string `json:"proxy"`
}

// autoCreatePR is the configured default; the manifest default is true.
func (c config) autoCreatePR() bool { return c.DefaultAutoCreatePR == nil || *c.DefaultAutoCreatePR }

type hubNotifier interface{ Invalidate(string) error }

type app struct {
	mu       sync.RWMutex
	client   *client
	cfg      config
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	repos    []repository
	reposAt  time.Time
}

func newApp() *app {
	return &app{client: newClient(apiBase, "", ""), receipts: newWriteStore("")}
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	var cfg config
	if err := in.Config(&cfg); err != nil {
		return nil, errors.New("invalid Cursor Cloud Agents configuration")
	}
	cfg.DefaultModel = strings.TrimSpace(cfg.DefaultModel)
	cfg.DefaultRef = strings.TrimSpace(cfg.DefaultRef)
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.client = newClient(apiBase, in.Secrets["api_key"], cfg.Proxy)
	a.cfg, a.receipts = cfg, store
	if hub != nil {
		a.hub = hub
	}
	a.repos, a.reposAt, a.lastErr = nil, time.Time{}, a.client.err
	return nil, nil
}

func (a *app) api() (*client, config) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.cfg
}

func (a *app) store() *writeStore {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.receipts
}

func (a *app) record(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else if !requestOnly(err) {
		a.lastErr = err
	}
}

// requestOnly reports an error about one request's target or state (no such agent, no run, a 409 conflict), which says
// nothing about the connection.
func requestOnly(err error) bool {
	var ae *apiError
	return errors.Is(err, errNotFound) || errors.Is(err, errNoRun) || errors.As(err, &ae) && ae.Status == 409
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := map[string]any{"state": "ok", "account": "Cursor Cloud Agents"}
	if a.client.key == "" {
		out["state"] = "not_configured"
	}
	if a.lastErr != nil {
		out["error"] = clipText(a.client.redact(a.lastErr.Error()), 200)
		switch {
		case errors.Is(a.lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case out["state"] == "ok":
			out["state"] = "error"
		}
	}
	if st := out["state"]; st == "not_configured" || st == "not_signed_in" {
		out["guide"], out["guide_url"] = slices.Clone(keyGuide), dashboardURL
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
}

func (a *app) invalidate() {
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	if hub != nil {
		_ = hub.Invalidate(pageUI)
		_ = hub.Invalidate(cardUI)
	}
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, a.scrub(err)
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		out, err := a.describeAction(in.Name, in.Args)
		return out, a.scrub(err)
	case "actions.do":
		if len(in.RequestID) == 0 || len(in.RequestID) > 128 || strings.TrimSpace(in.RequestID) == "" {
			return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
		}
		ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		out, err := a.doAction(ctx, in.RequestID, in.Name, in.Args)
		return out, a.scrub(err)
	}
	return nil, ext.UnknownMethod("connector." + method)
}

// scrub is the last guard before an error leaves the program: it never carries the key or proxy credentials.
func (a *app) scrub(err error) error {
	if err == nil {
		return nil
	}
	c, _ := a.api()
	text := c.redact(err.Error())
	if text == err.Error() {
		return err
	}
	return errors.New(text)
}
