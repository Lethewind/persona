package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "enkeepinfo"

type app struct {
	mu         sync.RWMutex
	client     *client
	configured bool
	lastKind   string
}

func newApp() *app {
	return &app{client: newClient("", ""), lastKind: kindNotConfigured}
}

func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	token := ""
	if in != nil {
		if err := in.Config(&cfg); err != nil {
			return nil, errors.New("invalid Enkeep info configuration")
		}
		token = strings.TrimSpace(in.Secrets["info_token"])
	}
	baseRaw := strings.TrimSpace(cfg.InstanceURL)
	if token != "" && !validToken(token) {
		return nil, errors.New("info_token contains unsupported characters or is too long")
	}
	if baseRaw == "" {
		if token != "" {
			return nil, errors.New("instance_url is required when info_token is set")
		}
		a.mu.Lock()
		a.client = newClient("", "")
		a.configured = false
		a.lastKind = kindNotConfigured
		a.mu.Unlock()
		return nil, nil
	}
	base, err := instanceURL(baseRaw)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.client = newClient(base, token)
	a.configured = token != ""
	if token == "" {
		a.lastKind = kindNotConfigured
	} else {
		a.lastKind = ""
	}
	a.mu.Unlock()
	return nil, nil
}

func (a *app) record(err error) {
	kind := ""
	if err != nil {
		kind = errorKind(err)
	}
	a.mu.Lock()
	a.lastKind = kind
	a.mu.Unlock()
}

func (a *app) status(ctx context.Context) map[string]any {
	a.mu.RLock()
	configured := a.configured
	c := a.client
	a.mu.RUnlock()

	if !configured || c == nil || c.token == "" {
		a.record(errNotConfigured)
		return statusBody(false, false, kindNotConfigured)
	}
	err := c.ping(ctx)
	a.record(err)
	if err != nil {
		kind := errorKind(err)
		return statusBody(true, false, kind)
	}
	return statusBody(true, true, "")
}

func statusBody(configured, ok bool, kind string) map[string]any {
	state, message := statusPresentation(kind)
	out := map[string]any{
		"state":           state,
		"configured":      configured,
		"ok":              ok,
		"last_error_kind": kind,
	}
	if message != "" {
		out["error"] = message
	}
	return out
}

func statusPresentation(kind string) (string, string) {
	switch kind {
	case "":
		return "ok", ""
	case kindNotConfigured:
		return "not_configured", "Set the Enkeep instance URL and a read-only info token."
	case kindUnauthorized:
		return "not_signed_in", "The info token was rejected; replace it in extension settings."
	case kindForbidden:
		return "no_permission", "The info token does not have permission for this information."
	case kindRateLimited:
		return "rate_limited", "Enkeep rate limited the status check; try again later."
	default:
		return "error", "Enkeep info is unavailable; try again later."
	}
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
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
		return a.status(ctx), nil
	case "tools.list":
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	default:
		return nil, ext.UnknownMethod("connector." + method)
	}
}
