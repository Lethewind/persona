package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "linear"
const pageUI = "linear"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	teams    []team
	teamsAt  time.Time
	ws       workspace
	wsAt     time.Time
	cache    map[string]cached
	focus    *focusIssue
}

// cached is a short-lived read the page reuses while one moves between tabs; writes drop it.
type cached struct {
	at  time.Time
	val any
}

const (
	cacheTTL  = 45 * time.Second
	cacheMost = 64
)

// focusIssue is the issue the owner handed to the assistant from the page (linear_focus).
type focusIssue struct {
	ID, Identifier, Title, URL string
	At                         time.Time
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient(apiURL, ""), receipts: newWriteStore("")} }

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.client, a.hub, a.receipts = newClient(apiURL, in.Secrets["api_key"]), hub, store
	a.teams, a.teamsAt = nil, time.Time{}
	a.ws, a.wsAt, a.cache = workspace{}, time.Time{}, nil
	return nil, nil
}

func (a *app) record(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

// invalidate drops cached reads after a write so the next render shows it.
func (a *app) invalidate() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cache, a.teamsAt, a.wsAt = nil, time.Time{}, time.Time{}
}

// cachedRead returns a recent result for key, or loads and remembers it.
func cachedRead[T any](a *app, key string, load func() (T, error)) (T, error) {
	a.mu.RLock()
	c, ok := a.cache[key]
	a.mu.RUnlock()
	if ok && time.Since(c.at) < cacheTTL {
		if v, ok := c.val.(T); ok {
			return v, nil
		}
	}
	v, err := load()
	a.record(err)
	if err != nil {
		return v, err
	}
	a.mu.Lock()
	if a.cache == nil || len(a.cache) >= cacheMost {
		a.cache = map[string]cached{}
	}
	a.cache[key] = cached{at: time.Now(), val: v}
	a.mu.Unlock()
	return v, nil
}

// workspaceRead returns viewer, members, labels, project statuses, open projects, current
// and upcoming cycles and initiatives, cached for two minutes.
func (a *app) workspaceRead(ctx context.Context) (workspace, error) {
	a.mu.RLock()
	ws, at := a.ws, a.wsAt
	a.mu.RUnlock()
	if !at.IsZero() && time.Since(at) < 2*time.Minute {
		return ws, nil
	}
	ws, err := a.client.meta(ctx)
	a.record(err)
	if err != nil {
		return workspace{}, err
	}
	a.mu.Lock()
	a.ws, a.wsAt = ws, time.Now()
	a.mu.Unlock()
	return ws, nil
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := "ok"
	if a.client.key == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Linear 分配给我的工作项"}
	if a.lastErr != nil {
		out["error"] = clipText(a.lastErr.Error(), 200)
		switch {
		case errors.Is(a.lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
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
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		return describeAction(in.Name, in.Args)
	case "actions.do":
		if len(in.RequestID) == 0 || len(in.RequestID) > 128 || strings.TrimSpace(in.RequestID) == "" {
			return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.doAction(ctx, in.RequestID, in.Name, in.Args)
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func main() {
	log.SetFlags(0)
	ext.Main(program(newApp()))
}

var about = func() (out struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &out); err != nil {
		panic(err)
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
