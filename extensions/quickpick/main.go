// Quick Pick: a proactive quick-decision deck extension for Persona.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

func packagedManifest(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		panic("invalid embedded persona-extension.json")
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic("cannot marshal packaged manifest")
	}
	return out
}

type app struct {
	mu       sync.RWMutex
	store    *Store
	executor *Executor
	proposer *Proposer
	hub      *ext.Hub
	now      func() time.Time
	runner   Runner
}

func newApp(now func() time.Time, runner Runner) *app {
	if now == nil {
		now = time.Now
	}
	return &app{now: now, runner: runner}
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	dir := in.Info().DataDir
	if dir == "" {
		dir = ext.Env().Data
	}
	if dir == "" {
		return nil, errors.New("the hub gave no data directory")
	}
	cfg := DefaultConfig()
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	cfg = cfg.Normalized()

	store, err := OpenStore(dir, cfg, a.now)
	if err != nil {
		return nil, err
	}

	sessions := newHubSessionClient(in.Hub.URL, in.Hub.Token)

	a.mu.Lock()
	a.hub = hub
	a.store = store
	a.executor = NewExecutor(store, a.runner, a.syncUI)
	a.proposer = NewProposer(store, hub, sessions, a.now, a.syncUI)
	a.mu.Unlock()

	a.proposer.StartDigestLoop(ctx)
	go func() {
		<-ctx.Done()
		a.close()
	}()
	a.syncUI()
	return nil, nil
}

func (a *app) close() {
	a.mu.RLock()
	ex := a.executor
	a.mu.RUnlock()
	if ex != nil {
		ex.Close()
	}
}

func (a *app) syncUI() {
	a.mu.RLock()
	hub := a.hub
	store := a.store
	a.mu.RUnlock()
	if hub == nil || store == nil {
		return
	}
	_, stats, _, err := store.Deck()
	if err != nil {
		return
	}
	badge := ""
	if stats.PendingCount > 0 {
		badge = fmt.Sprintf("%d", stats.PendingCount)
	}
	_ = hub.Badge("quickpick", badge, wire.ToneNeutral)
	_ = hub.Invalidate("")
}

func (a *app) program() ext.Program {
	var m struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	_ = json.Unmarshal(manifest, &m)
	p := ext.Program{
		ID:       m.ID,
		Version:  m.Version,
		Manifest: manifest,
		Init:     a.init,
		UI: map[string]ext.Page{
			"quickpick":      {Render: a.renderPage, Action: a.actPage},
			"quickpick-card": {Render: a.renderOverviewCard},
		},
		Namespaces: map[string]ext.Handler{
			ext.ConnectorNamespace: a.connectorHandler(),
			"event": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				a.mu.RLock()
				pr := a.proposer
				a.mu.RUnlock()
				if pr == nil {
					return struct{}{}, nil
				}
				return pr.HandleEvent(ctx, method, params)
			},
		},
	}
	if ext.Env().Socket != "" {
		p.HTTP = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.routes().ServeHTTP(w, r)
		})
	}
	return p
}

func main() {
	ext.Main(newApp(time.Now, nil).program())
}
