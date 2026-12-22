// Command model-relay is a Persona extension that streams model API traffic
// from authenticated Persona devices to a configured upstream while keeping
// the upstream key inside the hub.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

// packagedManifest projects the source manifest to the runtime form the hub
// accepts: tags, replaces and icon are source-only fields.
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

// app holds the hot configuration snapshot and the request counters.
type app struct {
	mu      sync.RWMutex
	snap    *snapshot
	counts  *counters
	hubBase string
}

func newApp() *app {
	return &app{counts: &counters{}}
}

// current returns the active snapshot for the proxy.
func (a *app) current() *snapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.snap
}

// hubURL returns the hub's own API base URL, used to build the client hint.
func (a *app) hubURL() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.hubBase
}

// init decodes settings and the hub-sealed secret and builds the validated
// snapshot the HTTP handler reads without taking the write lock per request.
func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	var cfg Config
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	apiKey := in.Secrets["upstream_api_key"]
	snap := buildSnapshot(cfg, apiKey)

	a.mu.Lock()
	a.snap = snap
	a.hubBase = in.Hub.URL
	a.mu.Unlock()
	return nil, nil
}

// httpHandler builds the relay bound to this app's snapshot source.
func (a *app) httpHandler() http.Handler {
	return newRelay(a.current, a.counts, a.hubURL())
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
			"status": {Render: a.renderStatus},
		},
	}
	// The hub only hands the program a socket when runtime.http is declared;
	// guard the wiring so direct program tests never require the environment.
	if ext.Env().Socket != "" {
		p.HTTP = a.httpHandler()
	}
	return p
}

func main() {
	ext.Main(newApp().program())
}
